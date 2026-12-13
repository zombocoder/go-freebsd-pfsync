package pfsync

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"syscall"
	"testing"

	"github.com/zombocoder/go-freebsd-pfsync/internal/abi"
)

func ptr[T any](v T) *T { return &v }

func setup(t *testing.T) (*Client, *fakeKernel) {
	t.Helper()
	k := newFake()
	c := newWithBackend(k)
	t.Cleanup(func() { c.Close() })
	return c, k
}

var ctx = context.Background()

func full() Config {
	return Config{
		SyncDevice: ptr("vlan100"),
		SyncPeer:   ptr(netip.MustParseAddr("172.16.100.2")),
		MaxUpdates: ptr(uint8(64)),
		Defer:      ptr(true),
		Enabled:    ptr(true),
	}
}

func TestAvailable(t *testing.T) {
	c, k := setup(t)
	caps, err := c.Available(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !caps.PF || !caps.PFSync || caps.Reason != "" || caps.DefaultVersion != Version1500 || len(caps.Versions) != 3 || caps.MaxInterfaces != 1 || len(caps.Interfaces) != 1 {
		t.Fatalf("caps = %+v", caps)
	}
	k.mods = modules{PF: true, OSRelDate: 1405000}
	caps, _ = c.Available(ctx)
	if caps.PFSync || !strings.Contains(caps.Reason, "pfsync(4) is not loaded") || caps.DefaultVersion != Version1400 {
		t.Fatalf("14.5 without pfsync: %+v", caps)
	}
	k.mods = modules{}
	caps, _ = c.Available(ctx)
	if !strings.Contains(caps.Reason, "FreeBSD 0") {
		t.Fatalf("no osreldate: %+v", caps)
	}
	k.mods = modules{OSRelDate: 1501000}
	if _, err := c.Ensure(ctx, Config{}, EnsureOptions{}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Ensure without pf: %v", err)
	}
}

func TestEnsureLifecycle(t *testing.T) {
	c, k := setup(t)
	// Dry run: planned, nothing written.
	res, err := c.Ensure(ctx, full(), EnsureOptions{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Steps) != 2 || res.Steps[0].Op != OpConfigure || res.Steps[1].Op != OpEnable || !res.Disruptive || res.Changed || k.sets != 0 {
		t.Fatalf("dry run: %+v", res)
	}
	// A sync device needs AllowDisruption: it starts a bulk update.
	if _, err := c.Ensure(ctx, full(), EnsureOptions{}); !errors.Is(err, ErrConflict) || k.sets != 0 {
		t.Fatalf("without AllowDisruption: %v", err)
	}
	res, err = c.Ensure(ctx, full(), EnsureOptions{AllowDisruption: true})
	if err != nil {
		t.Fatalf("%v\n%+v", err, res)
	}
	for _, s := range res.Steps {
		if s.Status != StepApplied {
			t.Fatalf("step %+v", s)
		}
	}
	if !res.Changed || k.demotions != 1 {
		t.Fatalf("changed %v demotions %d", res.Changed, k.demotions)
	}
	st, err := c.Get(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	want := Status{Interface: "pfsync0", Index: 9, Enabled: true, SyncDevice: "vlan100", SyncPeer: netip.MustParseAddr("172.16.100.2"),
		MaxUpdates: 64, Defer: true, Version: Version1500, MTU: 1500, ObservedAt: st.ObservedAt}
	if st != want {
		t.Fatalf("status\n got %+v\nwant %+v", st, want)
	}
	k.bulkDone("pfsync0")
	// Idempotent: nothing to do, nothing written.
	sets := k.sets
	res, err = c.Ensure(ctx, full(), EnsureOptions{})
	if err != nil || len(res.Steps) != 0 || res.Changed || res.Disruptive || k.sets != sets {
		t.Fatalf("second Ensure: %+v %v (sets %d -> %d)", res, err, sets, k.sets)
	}
	// Unspecified fields are kept.
	res, err = c.Ensure(ctx, Config{MaxUpdates: ptr(uint8(32))}, EnsureOptions{AllowDisruption: true})
	if err != nil || len(res.Steps) != 1 || res.Steps[0].Changes[0] != "maxupd 64 -> 32" {
		t.Fatalf("maxupd: %+v %v", res, err)
	}
	st, _ = c.Get(ctx, "pfsync0")
	if st.SyncDevice != "vlan100" || st.SyncPeer != netip.MustParseAddr("172.16.100.2") || !st.Defer || !st.Enabled || st.MaxUpdates != 32 {
		t.Fatalf("fields not kept: %+v", st)
	}
	if st.SyncOK {
		t.Fatal("a write with a sync device leaves a bulk update pending")
	}
	// Back to multicast.
	res, err = c.Ensure(ctx, Config{SyncPeer: ptr(MulticastGroup)}, EnsureOptions{AllowDisruption: true})
	if err != nil || res.Steps[0].Changes[0] != "syncpeer 172.16.100.2 -> 224.0.0.240" {
		t.Fatalf("multicast: %+v %v", res, err)
	}
	if st, _ = c.Get(ctx, "pfsync0"); !st.Multicast || st.SyncPeer != MulticastGroup {
		t.Fatalf("multicast status: %+v", st)
	}
	// Disabling a configured interface is disruptive.
	if _, err := c.Ensure(ctx, Config{Enabled: ptr(false)}, EnsureOptions{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("disable: %v", err)
	}
	// Removing the sync device.
	res, err = c.Ensure(ctx, Config{SyncDevice: ptr(""), Enabled: ptr(false)}, EnsureOptions{AllowDisruption: true})
	if err != nil || len(res.Steps) != 2 {
		t.Fatalf("remove syncdev: %+v %v", res, err)
	}
	if _, err := c.Get(ctx, "pfsync1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("pfsync1: %v", err)
	}
}

func TestEnsureFreshWithoutSyncDev(t *testing.T) {
	c, _ := setup(t)
	// No sync device before or after: not disruptive.
	res, err := c.Ensure(ctx, Config{MaxUpdates: ptr(uint8(10)), Enabled: ptr(true)}, EnsureOptions{})
	if err != nil || res.Disruptive {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := c.Ensure(ctx, Config{Interface: "pfsync1"}, EnsureOptions{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("pfsync1: %v", err)
	}
}

func TestValidate(t *testing.T) {
	c, k := setup(t)
	cases := map[string]struct {
		cfg  Config
		want error
	}{
		"bad name":            {Config{Interface: "em0"}, ErrInvalid},
		"leading zero":        {Config{Interface: "pfsync00"}, ErrInvalid},
		"missing syncdev":     {Config{SyncDevice: ptr("em9")}, ErrNotFound},
		"long syncdev":        {Config{SyncDevice: ptr("abcdefghijklmnop")}, ErrInvalid},
		"pfsync syncdev":      {Config{SyncDevice: ptr("pfsync0")}, ErrInvalid},
		"loopback syncdev":    {Config{SyncDevice: ptr("lo0")}, ErrInvalid},
		"self peer":           {Config{SyncDevice: ptr("vlan100"), SyncPeer: ptr(netip.MustParseAddr("172.16.100.1"))}, ErrInvalid},
		"loopback peer":       {Config{SyncPeer: ptr(netip.MustParseAddr("127.0.0.2"))}, ErrInvalid},
		"unspecified peer":    {Config{SyncPeer: ptr(netip.IPv4Unspecified())}, ErrInvalid},
		"invalid peer":        {Config{SyncPeer: ptr(netip.Addr{})}, ErrInvalid},
		"link-local no zone":  {Config{SyncDevice: ptr("vlan100"), SyncPeer: ptr(netip.MustParseAddr("fe80::2"))}, ErrInvalid},
		"link-local bad zone": {Config{SyncDevice: ptr("vlan100"), SyncPeer: ptr(netip.MustParseAddr("fe80::2%em0"))}, ErrInvalid},
		"global with zone":    {Config{SyncDevice: ptr("vlan100"), SyncPeer: ptr(netip.MustParseAddr("2001:db8::2%vlan100"))}, ErrInvalid},
		"version 1300":        {Config{Version: ptr(Version(1300))}, ErrUnsupported},
	}
	for name, tc := range cases {
		_, err := c.Validate(ctx, tc.cfg)
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", name, err, tc.want)
		}
	}
	// Every problem is reported.
	_, err := c.Validate(ctx, Config{SyncDevice: ptr("em9"), Version: ptr(Version(1))})
	if !errors.Is(err, ErrNotFound) || !errors.Is(err, ErrUnsupported) {
		t.Errorf("joined: %v", err)
	}
	// 14.5 does not accept 1500.
	k.mods.OSRelDate = 1405000
	if _, err := c.Validate(ctx, Config{Version: ptr(Version1500)}); !errors.Is(err, ErrUnsupported) {
		t.Errorf("1500 on 14.5: %v", err)
	}
	k.mods.OSRelDate = 1501000
	// Warnings.
	r, err := c.Validate(ctx, Config{SyncDevice: ptr("em1"), SyncPeer: ptr(netip.MustParseAddr("198.51.100.7")), Version: ptr(Version1400)})
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{"em1 is down", "MTU of em1 (1280)", "no IPv4 address", "version 1400 is not this release's default"} {
		if !containsWarning(r.Warnings, w) {
			t.Errorf("no warning %q in %q", w, r.Warnings)
		}
	}
	r, _ = c.Validate(ctx, Config{SyncDevice: ptr("vlan100"), SyncPeer: ptr(netip.MustParseAddr("198.51.100.7"))})
	if !containsWarning(r.Warnings, "not on a subnet of vlan100") {
		t.Errorf("off-link: %q", r.Warnings)
	}
	r, _ = c.Validate(ctx, Config{SyncPeer: ptr(netip.MustParseAddr("198.51.100.7"))})
	if !containsWarning(r.Warnings, "no effect without a sync device") {
		t.Errorf("peer without device: %q", r.Warnings)
	}
	// A valid link-local peer converts its zone to the scope.
	if _, err := c.Ensure(ctx, Config{SyncDevice: ptr("vlan100"), SyncPeer: ptr(netip.MustParseAddr("fe80::2%vlan100"))}, EnsureOptions{AllowDisruption: true}); err != nil {
		t.Fatal(err)
	}
	st, _ := c.Get(ctx, "pfsync0")
	if st.SyncPeer != netip.MustParseAddr("fe80::2%vlan100") || k.cfg["pfsync0"].Peer.ScopeID != 3 {
		t.Fatalf("link-local: %v %+v", st.SyncPeer, k.cfg["pfsync0"].Peer)
	}
}

func containsWarning(ws []string, sub string) bool {
	for _, w := range ws {
		if strings.Contains(w, sub) {
			return true
		}
	}
	return false
}

func TestEnsureFailedWrite(t *testing.T) {
	c, k := setup(t)
	k.setErr = syscall.EPERM
	res, err := c.Ensure(ctx, full(), EnsureOptions{AllowDisruption: true})
	if !errors.Is(err, ErrPermission) || errors.Is(err, ErrPartialApply) || res.Changed {
		t.Fatalf("err = %v", err)
	}
	if res.Steps[0].Status != StepFailed || res.Steps[1].Status != StepSkipped {
		t.Fatalf("steps %+v", res.Steps)
	}
}

func TestEnsurePartial(t *testing.T) {
	c, k := setup(t)
	if _, err := c.Ensure(ctx, Config{Enabled: ptr(true)}, EnsureOptions{}); err != nil {
		t.Fatal(err)
	}
	// The kernel fails after applying part of the change.
	k.partialErr = syscall.ENOMEM
	res, err := c.Ensure(ctx, full(), EnsureOptions{AllowDisruption: true})
	if !errors.Is(err, ErrPartialApply) || !errors.Is(err, ErrBusy) || res.Steps[0].Status != StepPartial || res.Steps[0].Recovery == "" {
		t.Fatalf("partial: %+v %v", res, err)
	}
	k.partialErr = nil
	// The kernel silently drops the peer.
	k.ignorePeer = true
	res, err = c.Ensure(ctx, full(), EnsureOptions{AllowDisruption: true})
	if !errors.Is(err, ErrInvalid) || !errors.Is(err, ErrPartialApply) || res.Steps[0].Status != StepPartial ||
		!strings.Contains(res.Steps[0].Error, "syncpeer 224.0.0.240 -> 172.16.100.2") {
		t.Fatalf("ignored peer: %+v %v", res, err)
	}
	k.ignorePeer = false
	// Enabling fails after the configuration was written: it stays.
	if _, err := c.Ensure(ctx, Config{Enabled: ptr(false)}, EnsureOptions{AllowDisruption: true}); err != nil {
		t.Fatal(err)
	}
	k.setFlagErr = syscall.EBUSY
	res, err = c.Ensure(ctx, Config{MaxUpdates: ptr(uint8(1)), Enabled: ptr(true)}, EnsureOptions{AllowDisruption: true})
	if !errors.Is(err, ErrPartialApply) || res.Steps[0].Status != StepNotRolledBack || res.Steps[0].Recovery == "" || res.Steps[1].Status != StepFailed {
		t.Fatalf("enable failure: %+v %v", res, err)
	}
	// A failed write that changed nothing.
	k.setFlagErr = nil
	k.setErr = syscall.EINVAL
	res, err = c.Ensure(ctx, Config{MaxUpdates: ptr(uint8(2))}, EnsureOptions{AllowDisruption: true})
	if !errors.Is(err, ErrInvalid) || errors.Is(err, ErrPartialApply) || res.Steps[0].Status != StepFailed || res.Changed {
		t.Fatalf("failed write: %+v %v", res, err)
	}
}

func TestClosed(t *testing.T) {
	c, _ := setup(t)
	c.Close()
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Available(ctx); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
	if _, err := c.Ensure(ctx, Config{}, EnsureOptions{}); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
}

func TestErrorMapping(t *testing.T) {
	cases := map[syscall.Errno]error{
		syscall.EPERM: ErrPermission, syscall.ENXIO: ErrNotFound, syscall.EINVAL: ErrInvalid,
		syscall.EEXIST: ErrConflict, syscall.EBUSY: ErrBusy, syscall.ENOTTY: ErrUnsupported,
	}
	for errno, want := range cases {
		err := opErr("x", "pfsync0", errno)
		if !errors.Is(err, want) || !errors.Is(err, errno) {
			t.Errorf("%v: %v", errno, err)
		}
	}
	if err := opErr("x", "", abi.ErrMalformed); !errors.Is(err, ErrABI) {
		t.Errorf("malformed: %v", err)
	}
}

func TestPeerAddr(t *testing.T) {
	ifs := []iface{{Index: 3, Name: "vlan100"}}
	if a := peerAddr(abi.Peer{Addr: MulticastGroup6, ScopeID: 3}, ifs); a != MulticastGroup6 {
		t.Errorf("group: %v", a)
	}
	if a := peerAddr(abi.Peer{Addr: netip.MustParseAddr("fe80::2"), ScopeID: 3}, ifs); a.String() != "fe80::2%vlan100" {
		t.Errorf("link-local: %v", a)
	}
	if a := peerAddr(abi.Peer{Addr: netip.MustParseAddr("fe80::2"), ScopeID: 7}, ifs); a.String() != "fe80::2%7" {
		t.Errorf("unknown scope: %v", a)
	}
}

func TestIsPfsyncName(t *testing.T) {
	for name, want := range map[string]bool{"pfsync0": true, "pfsync1": true, "pfsync": false, "pfsync01": false, "pfsyncx": false, "em0": false, "pfsync123456789": false} {
		if isPfsyncName(name) != want {
			t.Errorf("%s: %v", name, !want)
		}
	}
}
