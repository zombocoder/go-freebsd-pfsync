package pfsync

import (
	"errors"
	"net"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zombocoder/go-freebsd-pfsync/internal/abi"
)

// counter indexes in struct pfsyncstats.
const (
	cIpackets = 0
	cBadver   = 5
	cStale    = 9
)

func TestStatistics(t *testing.T) {
	c, k := setup(t)
	k.boot = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	k.setCounter(cIpackets, 10)
	a, err := c.Statistics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if a.Scope != ScopeVNET || a.Actions != 17 || len(a.Names) != 16+34 || a.Counters["ipackets"] != 10 || a.Names[len(a.Names)-1] != "out.upd_1500" {
		t.Fatalf("%+v", a)
	}
	if _, ok := a.Counters["in.ins_1500"]; !ok {
		t.Error("in.ins_1500 missing")
	}

	k.setCounter(cIpackets, 15)
	k.setCounter(cBadver, 2)
	k.setCounter(cStale, 7)
	b, _ := c.Statistics(ctx)
	d := Diff(a, b)
	if d.Reset || d.Increase["ipackets"] != 5 || d.Increase["badver"] != 2 || len(d.Increase) != 3 {
		t.Fatalf("delta %+v", d)
	}
	p := d.Problems()
	if len(p) != 1 || p[0].Counter != "badver" || p[0].Increase != 2 || !strings.Contains(p[0].Meaning, "header") {
		t.Fatalf("problems %+v (stale is not a problem)", p)
	}

	// netstat -z: everything back to zero.
	k.mu.Lock()
	k.statsRaw = nil
	k.mu.Unlock()
	z, _ := c.Statistics(ctx)
	if d := Diff(b, z); !d.Reset || d.Increase != nil || !strings.Contains(d.Reason, "went down") {
		t.Fatalf("reset: %+v", d)
	}
	// Another boot.
	k.boot = k.boot.Add(time.Hour)
	e, _ := c.Statistics(ctx)
	if d := Diff(z, e); !d.Reset || !strings.Contains(d.Reason, "epoch") {
		t.Fatalf("epoch: %+v", d)
	}
	// 14.x layout against 15.x.
	k.mu.Lock()
	k.statsRaw = make([]byte, 8*(16+2*15))
	k.mu.Unlock()
	f, _ := c.Statistics(ctx)
	if f.Actions != 15 || !Diff(e, f).Reset {
		t.Fatalf("layout: %+v", Diff(e, f))
	}
	// A kernel that exposes something else is an ABI error.
	k.mu.Lock()
	k.statsRaw = make([]byte, 12)
	k.mu.Unlock()
	if _, err := c.Statistics(ctx); !errors.Is(err, ErrABI) {
		t.Errorf("malformed: %v", err)
	}

	s, err := c.Settings(ctx)
	if err != nil || s.CarpDemotionFactor != 240 || s.DeferDelay != 20*time.Millisecond {
		t.Fatalf("settings %+v %v", s, err)
	}
}

func evidence(r Readiness, src string) Evidence {
	for _, e := range r.Evidence {
		if e.Source == src {
			return e
		}
	}
	return Evidence{}
}

func TestReadiness(t *testing.T) {
	c, k := setup(t)
	k.pf = abi.PFStatus{Running: true, States: 3}

	// The kernel's default: down, no sync device.
	r, err := c.Readiness(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if r.Local != HealthUnavailable || r.Peer != HealthUnknown || r.Bulk != BulkUnknown || r.LinkUp != nil || r.PFEnabled == nil || !*r.PFEnabled {
		t.Fatalf("default: %+v", r)
	}
	if e := evidence(r, "sync-device"); e.Health != HealthUnavailable || e.Confidence != "observed" {
		t.Errorf("sync-device: %+v", e)
	}
	if e := evidence(r, "peer"); e.Health != HealthUnknown || e.Confidence != "none" {
		t.Errorf("peer: %+v", e)
	}

	if _, err := c.Ensure(ctx, full(), EnsureOptions{AllowDisruption: true}); err != nil {
		t.Fatal(err)
	}
	// Bulk update pending.
	r, _ = c.Readiness(ctx, "pfsync0")
	if r.Local != HealthDegraded || r.Bulk != BulkPending || r.LinkUp == nil || !*r.LinkUp {
		t.Fatalf("pending: %+v", r)
	}
	k.bulkDone("pfsync0")
	r, _ = c.Readiness(ctx, "pfsync0")
	if r.Local != HealthReady || r.Bulk != BulkIdle || r.Peer != HealthUnknown {
		t.Fatalf("ready: %+v", r)
	}

	// Sync device without a link, then down.
	setIfFlags(k, "vlan100", net.FlagUp)
	r, _ = c.Readiness(ctx, "")
	if r.Local != HealthDegraded || *r.LinkUp {
		t.Fatalf("no link: %+v", r)
	}
	setIfFlags(k, "vlan100", 0)
	if r, _ = c.Readiness(ctx, ""); r.Local != HealthUnavailable {
		t.Fatalf("down: %+v", r)
	}
	setIfFlags(k, "vlan100", net.FlagUp|net.FlagRunning)

	// pf disabled, then unreadable.
	k.pf.Running = false
	if r, _ = c.Readiness(ctx, ""); r.Local != HealthUnavailable || *r.PFEnabled {
		t.Fatalf("pf disabled: %+v", r)
	}
	k.pfErr = syscall.EACCES
	r, _ = c.Readiness(ctx, "")
	if r.Local != HealthUnknown || r.PFEnabled != nil || !strings.Contains(evidence(r, "pf").Observation, "/dev/pf") {
		t.Fatalf("pf unreadable: %+v", r)
	}

	if _, err := c.Readiness(ctx, "pfsync1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("pfsync1: %v", err)
	}
}

func setIfFlags(k *fakeKernel, name string, f net.Flags) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for i := range k.ifs {
		if k.ifs[i].Name == name {
			k.ifs[i].Flags = f
		}
	}
}

func TestCompatibility(t *testing.T) {
	c, k := setup(t)
	sum := []byte("0123456789abcdef")
	hexSum := "30313233343536373839616263646566"
	k.pf = abi.PFStatus{Running: true, Checksum: sum}

	r, err := c.Compatibility(ctx, "", PeerInfo{})
	if err != nil || r.Verdict != VerdictUnknown || r.LocalVersion != Version1500 || r.LocalPFChecksum != hexSum {
		t.Fatalf("unknown peer: %+v %v", r, err)
	}
	r, _ = c.Compatibility(ctx, "", PeerInfo{Version: Version1500, PFChecksum: "0x" + strings.ToUpper(hexSum)})
	if r.Verdict != Compatible || hasSeverity(r, "warning") {
		t.Fatalf("same: %+v", r)
	}
	// A 14.x peer cannot decode 1500, which this side sends.
	r, _ = c.Compatibility(ctx, "", PeerInfo{Version: Version1400, Versions: []Version{Version1301, Version1400}})
	if r.Verdict != Incompatible || !slices.Equal(r.Common, []Version{Version1301, Version1400}) {
		t.Fatalf("14.x peer: %+v", r)
	}
	// A 15.x peer sending 1400: both decode both, with a warning.
	r, _ = c.Compatibility(ctx, "", PeerInfo{Version: Version1400, Versions: []Version{Version1301, Version1400, Version1500}})
	if r.Verdict != Compatible || !hasSeverity(r, "warning") {
		t.Fatalf("mixed: %+v", r)
	}
	// Supported versions unknown and a different version: not proven.
	if r, _ = c.Compatibility(ctx, "", PeerInfo{Version: Version1400}); r.Verdict != VerdictUnknown {
		t.Fatalf("unproven: %+v", r)
	}
	// A version this kernel cannot decode.
	if r, _ = c.Compatibility(ctx, "", PeerInfo{Version: 1600}); r.Verdict != Incompatible {
		t.Fatalf("newer peer: %+v", r)
	}
	// Different rulesets: a warning, not incompatibility.
	r, _ = c.Compatibility(ctx, "", PeerInfo{Version: Version1500, PFChecksum: strings.Repeat("ab", 16)})
	if r.Verdict != Compatible || !hasSeverity(r, "warning") {
		t.Fatalf("rulesets: %+v", r)
	}
	if _, err := c.Compatibility(ctx, "", PeerInfo{PFChecksum: "0x12"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad checksum: %v", err)
	}
	if k.sets != 0 {
		t.Error("Compatibility wrote")
	}
}

func hasSeverity(r Compatibility, sev string) bool {
	return slices.ContainsFunc(r.Findings, func(f Finding) bool { return f.Severity == sev })
}

func TestWatch(t *testing.T) {
	c, k := setup(t)
	w, err := c.Watch(ctx, WatchOptions{PollInterval: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	next := func(kind EventKind) Event {
		t.Helper()
		select {
		case e := <-w.Events():
			if e.Kind != kind {
				t.Fatalf("got %+v, want %s", e, kind)
			}
			return e
		case <-time.After(3 * time.Second):
			t.Fatalf("no %s event", kind)
		}
		return Event{}
	}
	if e := next(EventSnapshot); e.Status == nil || e.Link != "none" {
		t.Fatalf("snapshot %+v", e)
	}
	if _, err := c.Ensure(ctx, full(), EnsureOptions{AllowDisruption: true}); err != nil {
		t.Fatal(err)
	}
	e := next(EventConfig)
	if !slices.Contains(e.Changes, "maxupd 128 -> 64") || !slices.Contains(e.Changes, "enabled false -> true") {
		t.Fatalf("config %+v", e)
	}
	if e := next(EventLink); e.Link != "up" {
		t.Fatalf("link %+v", e)
	}
	if e := next(EventBulk); e.Bulk != BulkPending {
		t.Fatalf("bulk %+v", e)
	}
	k.bulkDone("pfsync0")
	if e := next(EventBulk); e.Bulk != BulkIdle {
		t.Fatalf("bulk %+v", e)
	}
	k.setCounter(cBadver, 4)
	if e := next(EventProblem); len(e.Problems) != 1 || e.Problems[0].Counter != "badver" {
		t.Fatalf("problem %+v", e)
	}
	k.mu.Lock()
	k.statsRaw = nil
	k.mu.Unlock()
	next(EventReset)
	// A read error, then a snapshot on recovery.
	k.mu.Lock()
	k.mods.PFSync = false
	k.mu.Unlock()
	next(EventError)
	k.mu.Lock()
	k.mods.PFSync = true
	k.mu.Unlock()
	next(EventSnapshot)

	if _, err := c.Watch(ctx, WatchOptions{PollInterval: time.Millisecond}); !errors.Is(err, ErrInvalid) {
		t.Errorf("interval: %v", err)
	}
	w.Close()
	if _, ok := <-w.Events(); ok {
		t.Error("events not closed")
	}
}
