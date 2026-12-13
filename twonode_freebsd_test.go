//go:build freebsd

package pfsync

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestTwoNode runs on the host, as root, against the jails
// scripts/vnet-test.sh builds: A and B are pfsync peers over an epair
// (192.0.2.1 and .2), C (198.51.100.2) is a target A sends traffic to.
// pf runs in A and B with the same rules: ICMP to C is replicated, TCP to
// C is no-sync. Each node runs pfsyncctl in its own VNET; pfctl(8) and
// sysctl(8) in the jails are the oracles.
func TestTwoNode(t *testing.T) {
	if os.Getenv("PFSYNC_TWONODE") == "" {
		t.Skip("set PFSYNC_TWONODE=1 (scripts/vnet-test.sh does)")
	}
	env := func(k string) string {
		v := os.Getenv(k)
		if v == "" {
			t.Fatalf("%s not set", k)
		}
		return v
	}
	a, b := env("PFSYNC_JAIL_A"), env("PFSYNC_JAIL_B")
	epA, epB := env("PFSYNC_SYNC_A"), env("PFSYNC_SYNC_B")
	target := env("PFSYNC_TARGET")
	ctl := env("PFSYNC_CTL")
	ev := map[string]any{"jails": []string{a, b}}
	defer func() { writeEvidence(t, "twonode.json", ev) }()

	jx := func(jail string, args ...string) (string, error) {
		out, err := exec.Command("jexec", append([]string{jail}, args...)...).CombinedOutput()
		return string(out), err
	}
	must := func(jail string, args ...string) string {
		t.Helper()
		out, err := jx(jail, args...)
		if err != nil {
			t.Fatalf("%s: %v: %v\n%s", jail, args, err, out)
		}
		return out
	}
	// run runs pfsyncctl --json in a jail and decodes its output; exit
	// codes other than 0 and those in ok fail the test.
	run := func(jail string, v any, ok []int, args ...string) int {
		t.Helper()
		cmd := exec.Command("jexec", append([]string{jail, ctl}, append(args, "--json")...)...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		code := 0
		if ee, isExit := err.(*exec.ExitError); isExit {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatalf("%s: pfsyncctl %v: %v", jail, args, err)
		}
		if code != 0 && !slices.Contains(ok, code) {
			t.Fatalf("%s: pfsyncctl %v: exit %d\n%s%s", jail, args, code, out, stderr.String())
		}
		if v != nil {
			if err := json.Unmarshal(out, v); err != nil {
				t.Fatalf("%s: pfsyncctl %v: %v\n%s", jail, args, err, out)
			}
		}
		return code
	}
	health := func(jail string) Readiness {
		t.Helper()
		var r Readiness
		run(jail, &r, []int{4}, "health")
		return r
	}
	stats := func(jail string) Statistics {
		t.Helper()
		var s Statistics
		run(jail, &s, nil, "stats")
		s.CollectedAt = time.Now()
		return s
	}
	demotion := func(jail string) int {
		t.Helper()
		n, err := strconv.Atoi(strings.TrimSpace(must(jail, "sysctl", "-n", "net.inet.carp.demotion")))
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	states := func(jail, proto string) bool {
		out, _ := jx(jail, "pfctl", "-ss")
		for _, l := range strings.Split(out, "\n") {
			if strings.Contains(l, " "+proto+" ") && strings.Contains(l, target) {
				return true
			}
		}
		return false
	}
	waitFor := func(what string, d time.Duration, f func() bool) time.Duration {
		t.Helper()
		start := time.Now()
		for !f() {
			if time.Since(start) > d {
				t.Fatalf("%s: not within %v", what, d)
			}
			time.Sleep(200 * time.Millisecond)
		}
		return time.Since(start)
	}

	var caps Capabilities
	run(a, &caps, nil, "probe")
	ver := strconv.Itoa(int(caps.DefaultVersion))
	var set Settings
	run(b, &set, nil, "settings")
	ev["versions"], ev["carp_demotion_factor"] = caps.Versions, set.CarpDemotionFactor

	// B first: its bulk request goes unanswered while A is down, and
	// pfsync raises B's CARP demotion meanwhile.
	run(b, nil, nil, "configure", "--sync-device", epB, "--sync-peer", "192.0.2.1", "--up", "--allow-disruption", "--apply")
	r := health(b)
	if r.Bulk != BulkPending || r.Local != HealthDegraded || r.PFEnabled == nil || !*r.PFEnabled {
		t.Fatalf("B before A: %+v", r)
	}
	if d := demotion(b); d != int(set.CarpDemotionFactor) {
		t.Fatalf("B's CARP demotion during the bulk update: %d, want %d", d, set.CarpDemotionFactor)
	}
	ev["demotion_while_pending"] = demotion(b)

	run(a, nil, nil, "configure", "--sync-device", epA, "--sync-peer", "192.0.2.2", "--up", "--allow-disruption", "--apply")
	// B retries every 5 s; A answers now.
	took := waitFor("B's bulk update", 15*time.Second, func() bool { return health(b).Bulk == BulkIdle })
	ev["b_bulk_completed_after"] = took.String()
	if d := demotion(b); d != 0 {
		t.Fatalf("B's CARP demotion after the bulk update: %d", d)
	}
	waitFor("A's bulk update", 15*time.Second, func() bool { return health(a).Bulk == BulkIdle })
	if bus := stats(b).Counters["in.bus"]; bus == 0 {
		t.Fatal("B saw no bulk update status message: the update was given up, not completed")
	}
	for _, j := range []string{a, b} {
		if r := health(j); r.Local != HealthReady || r.Peer != HealthUnknown {
			t.Fatalf("%s: %+v", j, r)
		}
	}

	// Traffic from A: ICMP is replicated, TCP is no-sync.
	sa0, sb0 := stats(a), stats(b)
	must(a, "ping", "-c", "2", "-t", "3", target)
	jx(a, "nc", "-z", "-w", "2", target, "7") // refused; the state exists
	if !states(a, "icmp") || !states(a, "tcp") {
		t.Fatalf("A has no states to %s:\n%s", target, must(a, "pfctl", "-ss"))
	}
	ev["icmp_replicated_after"] = waitFor("the ICMP state on B", 10*time.Second, func() bool { return states(b, "icmp") }).String()
	time.Sleep(2 * time.Second)
	if states(b, "tcp") {
		t.Fatalf("a no-sync TCP state reached B:\n%s", must(b, "pfctl", "-ss"))
	}
	da, db := Diff(sa0, stats(a)), Diff(sb0, stats(b))
	if da.Increase["out.ins_"+ver] == 0 || db.Increase["in.ins_"+ver] == 0 {
		t.Fatalf("insert counters: A %+v, B %+v", da, db)
	}
	if p := db.Problems(); len(p) > 0 {
		t.Fatalf("B's error counters grew: %+v", p)
	}
	ev["a_delta"], ev["b_delta"] = da.Increase, db.Increase

	// A restart of B: its states are gone, and the bulk update brings
	// them back from A.
	must(b, "pfctl", "-q", "-F", "states")
	if states(b, "icmp") {
		t.Fatal("B still has the state after flushing")
	}
	bus0 := stats(b).Counters["in.bus"]
	run(b, nil, nil, "configure", "--maxupd", "100", "--allow-disruption", "--apply")
	ev["restart_bulk_after"] = waitFor("the bulk update after B's restart", 15*time.Second, func() bool {
		return health(b).Bulk == BulkIdle && states(b, "icmp")
	}).String()
	if stats(b).Counters["in.bus"] <= bus0 {
		t.Fatal("no bulk update status message after the restart")
	}
	if states(b, "tcp") {
		t.Fatal("the bulk update carried a no-sync state")
	}

	// Compatibility, with the peer's facts as orchestration supplies them.
	var ca Compatibility
	// Nothing known about the peer: not proven, exit 4.
	if code := run(a, &ca, []int{4}, "compat"); code != 4 || ca.Verdict != VerdictUnknown {
		t.Fatalf("compat without peer facts: exit %d, %+v", code, ca)
	}
	if ca.LocalPFChecksum == "" {
		t.Fatal("A's pf checksum not read")
	}
	peerVs := make([]string, len(caps.Versions))
	for i, v := range caps.Versions {
		peerVs[i] = strconv.Itoa(int(v))
	}
	var cb Compatibility
	run(b, &cb, nil, "compat", "--peer-version", ver, "--peer-versions", strings.Join(peerVs, ","), "--peer-pf-checksum", "0x"+ca.LocalPFChecksum)
	if cb.Verdict != Compatible || hasSeverity(cb, "warning") || cb.LocalPFChecksum != ca.LocalPFChecksum {
		t.Fatalf("B against A: %+v", cb)
	}

	// Mixed versions, as in a rolling upgrade: A sends the oldest
	// version, B decodes it.
	old := strconv.Itoa(int(caps.Versions[0]))
	run(a, nil, nil, "configure", "--version", old, "--allow-disruption", "--apply")
	sb1 := stats(b)
	must(a, "ping", "-c", "1", "-t", "3", target)
	waitFor("B decoding version "+old, 10*time.Second, func() bool {
		return Diff(sb1, stats(b)).Increase["in.ins_"+old] > 0
	})
	if p := Diff(sb1, stats(b)).Problems(); len(p) > 0 {
		t.Fatalf("mixed versions: %+v", p)
	}
	run(b, &cb, nil, "compat", "--peer-version", old, "--peer-versions", strings.Join(peerVs, ","))
	if cb.Verdict != Compatible || !hasSeverity(cb, "warning") {
		t.Fatalf("mixed versions: %+v", cb)
	}
	run(a, nil, nil, "configure", "--version", ver, "--allow-disruption", "--apply")
	ev["mixed_version"] = old

	// monitor sees a configuration change.
	mon := exec.Command("jexec", b, ctl, "monitor", "--json", "--interval", "200ms", "--count", "2")
	pipe, err := mon.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := mon.Start(); err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(pipe)
	var kinds []EventKind
	var changes []string
	for sc.Scan() {
		var e Event
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatal(err)
		}
		kinds = append(kinds, e.Kind)
		changes = append(changes, e.Changes...)
		if e.Kind == EventSnapshot {
			run(b, nil, nil, "configure", "--maxupd", "90", "--allow-disruption", "--apply")
		}
	}
	if err := mon.Wait(); err != nil {
		t.Fatalf("monitor: %v", err)
	}
	if !slices.Equal(kinds, []EventKind{EventSnapshot, EventConfig}) || !slices.Contains(changes, "maxupd 100 -> 90") {
		t.Fatalf("monitor: %v %v", kinds, changes)
	}

	for _, j := range []string{a, b} {
		run(j, nil, nil, "configure", "--no-sync-device", "--down", "--allow-disruption", "--apply")
	}
	ev["result"] = "pass"
	ev["at"] = fmt.Sprint(time.Now().UTC().Format(time.RFC3339))
}
