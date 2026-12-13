//go:build freebsd

package pfsync

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestNativeReadOnly runs anywhere: it needs neither privilege nor
// pfsync(4).
func TestNativeReadOnly(t *testing.T) {
	c, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx := context.Background()
	caps, err := c.Available(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("capabilities: %+v", caps)
	if len(caps.Versions) == 0 {
		t.Fatalf("no versions for osreldate %d", caps.OSRelDate)
	}
	if _, err := c.List(ctx); err != nil {
		t.Fatal(err)
	}
}

// ifconfigPfsync parses ifconfig(8)'s view of a pfsync interface, the
// test oracle: syncdev, syncpeer (absent for the IPv4 group), maxupd,
// defer, version, syncok, and "up" from the flags.
func ifconfigPfsync(t *testing.T, name string) map[string]string {
	t.Helper()
	out, err := exec.Command("ifconfig", name).CombinedOutput()
	if err != nil {
		t.Fatalf("ifconfig %s: %v\n%s", name, err, out)
	}
	m := map[string]string{"up": "false"}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) > 1 && f[0] == name+":" && (strings.Contains(f[1], "<UP,") || strings.Contains(f[1], "<UP>")) {
			m["up"] = "true"
		}
		for i := 0; i+1 < len(f); i++ {
			if k, ok := strings.CutSuffix(f[i], ":"); ok {
				switch k {
				case "syncdev", "syncpeer", "maxupd", "defer", "version", "syncok":
					m[k] = f[i+1]
				}
			}
		}
	}
	return m
}

func checkOracle(t *testing.T, s Status) {
	t.Helper()
	m := ifconfigPfsync(t, s.Interface)
	want := map[string]string{
		"maxupd":  strconv.Itoa(int(s.MaxUpdates)),
		"defer":   onOff(s.Defer),
		"version": strconv.Itoa(int(s.Version)),
		"syncok":  map[bool]string{true: "1", false: "0"}[s.SyncOK],
		"up":      map[bool]string{true: "true", false: "false"}[s.Enabled],
	}
	if s.SyncDevice != "" {
		want["syncdev"] = s.SyncDevice
	}
	if s.SyncPeer.IsValid() && s.SyncPeer != MulticastGroup {
		want["syncpeer"] = s.SyncPeer.String()
		if s.SyncPeer == MulticastGroup6 && s.SyncDevice != "" {
			// ifconfig prints the group with its scope, the sync device.
			want["syncpeer"] += "%" + s.SyncDevice
		}
	}
	for k, w := range want {
		g := m[k]
		if k == "syncok" && g != w {
			// syncok can flip between the two reads (a bulk update
			// ending); report, do not fail.
			t.Logf("syncok: library %s, ifconfig %s", w, g)
			continue
		}
		if g != w {
			t.Errorf("%s: ifconfig %q, library %q (ifconfig: %v)", k, g, w, m)
		}
	}
	if _, ok := want["syncdev"]; !ok && m["syncdev"] != "" {
		t.Errorf("syncdev: ifconfig %q, library none", m["syncdev"])
	}
	if !s.SyncPeer.IsValid() && m["syncpeer"] != "" {
		// When the kernel sends no peer, ifconfig's pfsync_status prints
		// its uninitialized struct sockaddr_storage if the garbage looks
		// like AF_INET (seen on 15.1): not an oracle for this case.
		t.Logf("syncpeer: ifconfig %q from uninitialized memory, library none", m["syncpeer"])
	} else if _, ok := want["syncpeer"]; !ok && m["syncpeer"] != "" {
		t.Errorf("syncpeer: ifconfig %q, library %v", m["syncpeer"], s.SyncPeer)
	}
}

// TestNativeLifecycle needs root, pf(4) and pfsync(4), and runs only in
// a disposable VNET jail (PFSYNC_LIVE=1), with PFSYNC_SYNCDEV naming an
// interface of the jail with PFSYNC_LOCAL4/PFSYNC_LOCAL6 configured and
// PFSYNC_PEER4/PFSYNC_PEER6 on its subnet (see scripts/vnet-test.sh).
func TestNativeLifecycle(t *testing.T) {
	if os.Getenv("PFSYNC_LIVE") != "1" {
		t.Skip("set PFSYNC_LIVE=1 inside a disposable VNET jail (scripts/vnet-test.sh)")
	}
	dev := os.Getenv("PFSYNC_SYNCDEV")
	peer4 := netip.MustParseAddr(os.Getenv("PFSYNC_PEER4"))
	peer6 := netip.MustParseAddr(os.Getenv("PFSYNC_PEER6"))
	local4 := netip.MustParseAddr(os.Getenv("PFSYNC_LOCAL4"))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	caps, err := c.Available(ctx)
	if err != nil || caps.Reason != "" {
		t.Fatalf("not available: %+v %v", caps, err)
	}
	// pfsync(4) creates pfsync0 in every VNET, with the defaults of
	// pfsync_clone_create, and refuses to destroy it or create another.
	if len(caps.Interfaces) != 1 || caps.Interfaces[0] != DefaultInterface {
		t.Fatalf("interfaces in a new VNET: %v", caps.Interfaces)
	}
	initial, err := c.Get(ctx, DefaultInterface)
	if err != nil {
		t.Fatal(err)
	}
	if initial.SyncDevice != "" || initial.Enabled || initial.MaxUpdates != 128 || initial.Defer || initial.Version != caps.DefaultVersion || !initial.SyncOK || initial.SyncPeer.IsValid() {
		t.Fatalf("initial state %+v", initial)
	}
	checkOracle(t, initial)
	ev := map[string]any{"capabilities": caps, "initial": initial}
	for _, args := range [][]string{{DefaultInterface, "destroy"}, {DefaultInterface, "create"}, {"pfsync1", "create"}} {
		out, err := exec.Command("ifconfig", args...).CombinedOutput()
		if err == nil {
			t.Fatalf("ifconfig %v succeeded", args)
		}
		ev["ifconfig "+strings.Join(args, " ")] = strings.TrimSpace(string(out))
	}
	defer func() {
		// Back to the defaults.
		c.Ensure(context.Background(), Config{SyncDevice: ptr(""), SyncPeer: ptr(MulticastGroup), MaxUpdates: ptr(uint8(128)),
			Defer: ptr(false), Version: &caps.DefaultVersion, Enabled: ptr(false)}, EnsureOptions{AllowDisruption: true})
	}()

	// Dry run first.
	cfg := Config{SyncDevice: &dev, SyncPeer: &peer4, MaxUpdates: ptr(uint8(64)), Defer: ptr(true), Enabled: ptr(true)}
	res, err := c.Ensure(ctx, cfg, EnsureOptions{DryRun: true})
	if err != nil || len(res.Steps) != 2 || !res.Disruptive {
		t.Fatalf("dry run: %+v %v", res, err)
	}
	if st, _ := c.Get(ctx, DefaultInterface); st.SyncDevice != "" {
		t.Fatalf("dry run wrote: %+v", st)
	}
	if _, err := c.Ensure(ctx, cfg, EnsureOptions{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("without AllowDisruption: %v", err)
	}
	res, err = c.Ensure(ctx, cfg, EnsureOptions{AllowDisruption: true})
	if err != nil {
		t.Fatalf("ensure: %v\n%+v", err, res)
	}
	st, err := c.Get(ctx, DefaultInterface)
	if err != nil {
		t.Fatal(err)
	}
	if st.SyncDevice != dev || st.SyncPeer != peer4 || st.MaxUpdates != 64 || !st.Defer || !st.Enabled || st.Version != caps.DefaultVersion {
		t.Fatalf("status %+v", st)
	}
	checkOracle(t, st)
	ev["configured"] = st

	// Idempotent: nothing written.
	res, err = c.Ensure(ctx, cfg, EnsureOptions{})
	if err != nil || len(res.Steps) != 0 || res.Changed {
		t.Fatalf("second ensure: %+v %v", res, err)
	}
	// One field; the rest kept.
	res, err = c.Ensure(ctx, Config{MaxUpdates: ptr(uint8(0))}, EnsureOptions{AllowDisruption: true})
	if err != nil || len(res.Steps) != 1 {
		t.Fatalf("maxupd: %+v %v", res, err)
	}
	st, _ = c.Get(ctx, DefaultInterface)
	if st.MaxUpdates != 0 || st.SyncDevice != dev || st.SyncPeer != peer4 || !st.Defer {
		t.Fatalf("fields not kept: %+v", st)
	}
	checkOracle(t, st)

	// Every supported version, then back to the default.
	for _, v := range append(append([]Version{}, caps.Versions...), caps.DefaultVersion) {
		if _, err := c.Ensure(ctx, Config{Version: &v}, EnsureOptions{AllowDisruption: true}); err != nil {
			t.Fatalf("version %d: %v", v, err)
		}
		st, _ = c.Get(ctx, DefaultInterface)
		if st.Version != v {
			t.Fatalf("version %d: kernel has %d", v, st.Version)
		}
		checkOracle(t, st)
	}
	if _, err := c.Ensure(ctx, Config{Version: ptr(Version(1300))}, EnsureOptions{AllowDisruption: true}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("version 1300: %v", err)
	}

	// Peers: IPv6 global, IPv6 link-local with zone, IPv6 and IPv4
	// multicast.
	ll := linkLocal(t, dev)
	peers := []netip.Addr{peer6, ll, MulticastGroup6, MulticastGroup, peer4}
	for _, p := range peers {
		if _, err := c.Ensure(ctx, Config{SyncPeer: &p, Defer: ptr(false)}, EnsureOptions{AllowDisruption: true}); err != nil {
			t.Fatalf("peer %v: %v", p, err)
		}
		st, _ = c.Get(ctx, DefaultInterface)
		if st.SyncPeer != p {
			t.Fatalf("peer %v: kernel has %v", p, st.SyncPeer)
		}
		if st.Multicast != p.IsMulticast() {
			t.Fatalf("peer %v: multicast %v", p, st.Multicast)
		}
		checkOracle(t, st)
	}

	// Rejected before reaching the kernel.
	for name, bad := range map[string]Config{
		"missing device": {SyncDevice: ptr("epair999b")},
		"loopback":       {SyncDevice: ptr("lo0")},
		"self peer":      {SyncPeer: &local4},
		"zone-less ll":   {SyncPeer: ptr(ll.WithZone(""))},
	} {
		if _, err := c.Ensure(ctx, bad, EnsureOptions{AllowDisruption: true}); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := c.Get(ctx, "pfsync1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("pfsync1: %v", err)
	}

	// Down needs AllowDisruption while configured; up again.
	if _, err := c.Ensure(ctx, Config{Enabled: ptr(false)}, EnsureOptions{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("down without AllowDisruption: %v", err)
	}
	if _, err := c.Ensure(ctx, Config{Enabled: ptr(false)}, EnsureOptions{AllowDisruption: true}); err != nil {
		t.Fatal(err)
	}
	st, _ = c.Get(ctx, DefaultInterface)
	checkOracle(t, st)
	if st.Enabled {
		t.Fatal("still up")
	}

	// Remove the sync device.
	if _, err := c.Ensure(ctx, Config{SyncDevice: ptr("")}, EnsureOptions{AllowDisruption: true}); err != nil {
		t.Fatal(err)
	}
	st, _ = c.Get(ctx, DefaultInterface)
	if st.SyncDevice != "" {
		t.Fatalf("syncdev kept: %+v", st)
	}
	checkOracle(t, st)
	ev["result"] = "pass"
	writeEvidence(t, "live.json", ev)
}

// linkLocal returns the link-local address of dev's peer: the jail's own
// link-local address with the last byte changed, zoned to dev.
func linkLocal(t *testing.T, dev string) netip.Addr {
	t.Helper()
	out, err := exec.Command("ifconfig", dev, "inet6").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range strings.Fields(string(out)) {
		a, err := netip.ParseAddr(f)
		if err == nil && a.IsLinkLocalUnicast() {
			b := a.WithZone("").As16()
			b[15] ^= 0xff
			return netip.AddrFrom16(b).WithZone(dev)
		}
	}
	t.Fatalf("%s has no link-local address", dev)
	return netip.Addr{}
}

// TestNativeUnprivileged runs as an unprivileged user
// (PFSYNC_UNPRIV=1): reads work, writes fail with ErrPermission.
func TestNativeUnprivileged(t *testing.T) {
	if os.Getenv("PFSYNC_UNPRIV") != "1" {
		t.Skip("set PFSYNC_UNPRIV=1 as an unprivileged user with pfsync0 present")
	}
	if os.Geteuid() == 0 {
		t.Fatal("running as root")
	}
	c, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx := context.Background()
	if _, err := c.Get(ctx, DefaultInterface); err != nil {
		t.Fatalf("read: %v", err)
	}
	_, err = c.Ensure(ctx, Config{MaxUpdates: ptr(uint8(7))}, EnsureOptions{AllowDisruption: true})
	if !errors.Is(err, ErrPermission) || errors.Is(err, ErrPartialApply) {
		t.Fatalf("write: %v", err)
	}
	if _, err := c.Ensure(ctx, Config{Enabled: ptr(true)}, EnsureOptions{AllowDisruption: true}); !errors.Is(err, ErrPermission) {
		t.Fatalf("up: %v", err)
	}
}

// TestNativeM2 checks statistics, settings, readiness and Watch against
// sysctl(8) in the jail (root, pf and pfsync loaded).
func TestNativeM2(t *testing.T) {
	if os.Getenv("PFSYNC_LIVE") == "" {
		t.Skip("set PFSYNC_LIVE=1 in a disposable VNET jail (scripts/vnet-test.sh)")
	}
	c, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx := context.Background()
	ev := map[string]any{}
	defer func() { writeEvidence(t, "m2.json", ev) }()

	st, err := c.Statistics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := 15
	if osreldate(t) >= 1500000 {
		want = 17
	}
	if st.Actions != want || st.Scope != ScopeVNET || len(st.Names) != 16+2*want {
		t.Fatalf("statistics: %d actions, %d counters", st.Actions, len(st.Names))
	}
	ev["actions"], ev["epoch"] = st.Actions, st.Epoch
	sysctlN := func(name string) string {
		out, err := exec.Command("sysctl", "-n", name).Output()
		if err != nil {
			t.Fatalf("sysctl %s: %v", name, err)
		}
		return strings.TrimSpace(string(out))
	}
	set, err := c.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if strconv.FormatInt(set.CarpDemotionFactor, 10) != sysctlN("net.pfsync.carp_demotion_factor") ||
		strconv.FormatInt(set.DeferDelay.Milliseconds(), 10) != sysctlN("net.pfsync.defer_delay") ||
		strconv.FormatUint(set.Buckets, 10) != sysctlN("net.pfsync.pfsync_buckets") {
		t.Fatalf("settings %+v differ from sysctl", set)
	}
	ev["settings"] = set

	// The kernel's default pfsync0: down, no sync device, pf disabled in
	// this jail.
	r, err := c.Readiness(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if r.Local != HealthUnavailable || r.PFEnabled == nil || *r.PFEnabled || r.Peer != HealthUnknown {
		t.Fatalf("readiness: %+v", r)
	}
	ev["readiness_default"] = r.Evidence

	w, err := c.Watch(ctx, WatchOptions{PollInterval: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if e := <-w.Events(); e.Kind != EventSnapshot {
		t.Fatalf("first event %+v", e)
	}
	defer c.Ensure(ctx, Config{MaxUpdates: ptr(uint8(128))}, EnsureOptions{AllowDisruption: true})
	if _, err := c.Ensure(ctx, Config{MaxUpdates: ptr(uint8(7))}, EnsureOptions{AllowDisruption: true}); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-w.Events():
		if e.Kind != EventConfig || !slices.Contains(e.Changes, "maxupd 128 -> 7") {
			t.Fatalf("event %+v", e)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no config event")
	}
}
