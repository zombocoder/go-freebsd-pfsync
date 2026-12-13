// Command pfsyncctl inspects and configures pfsync(4) interfaces.
//
//	pfsyncctl probe [--json]
//	pfsyncctl list [--json]
//	pfsyncctl status [IFACE] [--json]
//	pfsyncctl configure [--interface pfsync0] [settings] [--allow-disruption] [--apply] [--json]
//	pfsyncctl validate [--interface pfsync0] [settings] [--json]
//
// settings: --sync-device IF | --no-sync-device, --sync-peer ADDR |
// --multicast[=6], --maxupd N, --defer on|off, --version N, --up | --down.
//
// pfsync(4) creates pfsync0 in every VNET; it cannot be created or
// destroyed. Changes are planned and shown unless --apply is given.
// pfsyncctl never
// changes pf(4) itself: it does not enable or disable pf, load rules or
// flush states.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	pfsync "github.com/zombocoder/go-freebsd-pfsync"
)

const usage = `usage:
  pfsyncctl probe [--json]
  pfsyncctl list [--json]
  pfsyncctl status [IFACE] [--json]
  pfsyncctl configure [--interface pfsync0] [settings] [--allow-disruption] [--apply] [--json]
  pfsyncctl validate [--interface pfsync0] [settings] [--json]
  pfsyncctl stats [--json]
  pfsyncctl settings [--json]
  pfsyncctl health [IFACE] [--json]
  pfsyncctl compat [IFACE] [--peer-version N] [--peer-versions N,N] [--peer-pf-checksum HEX] [--json]
  pfsyncctl monitor [IFACE] [--interval 2s] [--count N] [--json]

settings:
  --sync-device IF | --no-sync-device
  --sync-peer ADDR | --multicast | --multicast=6
  --maxupd N   --defer on|off   --version N   --up | --down

A configuration write while a sync device is set makes the kernel request
a full state table from the peer and demote CARP until it arrives; such
changes need --allow-disruption.

Exit codes: 0 success (health: locally ready; compat: compatible),
1 error, 2 usage, 3 partially applied or indeterminate, 4 not ready
(health) or not proven compatible (compat).
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

// settings collects the configuration flags; unset flags leave the
// field alone.
type settings struct {
	cfg  pfsync.Config
	errs []error
}

func (s *settings) register(fs *flag.FlagSet) {
	fs.StringVar(&s.cfg.Interface, "interface", pfsync.DefaultInterface, "pfsync interface")
	fs.Func("sync-device", "interface to send updates on", func(v string) error {
		if v == "" {
			return errors.New("empty; use --no-sync-device")
		}
		s.cfg.SyncDevice = &v
		return nil
	})
	fs.BoolFunc("no-sync-device", "remove the sync device (stops replication)", func(string) error {
		empty := ""
		s.cfg.SyncDevice = &empty
		return nil
	})
	fs.Func("sync-peer", "unicast peer address (link-local IPv6: ADDR%SYNCDEV)", func(v string) error {
		a, err := netip.ParseAddr(v)
		if err != nil {
			return err
		}
		s.cfg.SyncPeer = &a
		return nil
	})
	fs.BoolFunc("multicast", "send to the multicast group (224.0.0.240; =6 for ff12::f0)", func(v string) error {
		var a netip.Addr
		switch v {
		case "true", "4":
			a = pfsync.MulticastGroup
		case "6":
			a = pfsync.MulticastGroup6
		default:
			return fmt.Errorf("want 4 or 6, not %q", v)
		}
		s.cfg.SyncPeer = &a
		return nil
	})
	fs.Func("maxupd", "updates merged before one is sent (0-255)", func(v string) error {
		n, err := strconv.ParseUint(v, 10, 8)
		if err != nil {
			return errors.New("want 0-255")
		}
		u := uint8(n)
		s.cfg.MaxUpdates = &u
		return nil
	})
	fs.Func("defer", "on or off", func(v string) error {
		var b bool
		switch v {
		case "on":
			b = true
		case "off":
		default:
			return errors.New("want on or off")
		}
		s.cfg.Defer = &b
		return nil
	})
	fs.Func("version", "message version (1301, 1400, 1500)", func(v string) error {
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			return err
		}
		ver := pfsync.Version(n)
		s.cfg.Version = &ver
		return nil
	})
	fs.BoolFunc("up", "bring the interface up", func(string) error { t := true; s.cfg.Enabled = &t; return nil })
	fs.BoolFunc("down", "bring the interface down (stops replication)", func(string) error {
		f := false
		s.cfg.Enabled = &f
		return nil
	})
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	cmd, args := args[0], args[1:]
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print JSON")
	timeout := fs.Duration("timeout", 10*time.Second, "time limit")
	var set settings
	var apply, allowDisruption *bool
	var peerVersion *uint
	var peerVersions, peerSum *string
	var interval *time.Duration
	var count *int
	switch cmd {
	case "configure", "validate":
		set.register(fs)
		if cmd == "configure" {
			apply = fs.Bool("apply", false, "make the changes (default: show the plan)")
			fs.Bool("dry-run", false, "show the plan (the default)")
			allowDisruption = fs.Bool("allow-disruption", false, "permit changes that interrupt replication")
		}
	case "probe", "list", "status", "stats", "settings", "health":
	case "compat":
		peerVersion = fs.Uint("peer-version", 0, "the peer's message version")
		peerVersions = fs.String("peer-versions", "", "versions the peer's kernel supports, comma-separated")
		peerSum = fs.String("peer-pf-checksum", "", "the peer's pf ruleset checksum (pfctl -si -v)")
	case "monitor":
		interval = fs.Duration("interval", 2*time.Second, "poll interval")
		count = fs.Int("count", 0, "stop after this many events (0: until interrupted)")
	case "-h", "--help", "help":
		fmt.Fprint(stdout, usage)
		return 0
	default:
		fmt.Fprintf(stderr, "pfsyncctl: unknown command %q\n%s", cmd, usage)
		return 2
	}
	// Flags may follow positional arguments.
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return 2
		}
		args = fs.Args()
		if len(args) == 0 {
			break
		}
		pos, args = append(pos, args[0]), args[1:]
	}
	if cmd != "monitor" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *timeout)
		defer cancel()
	}
	name := pfsync.DefaultInterface
	if len(pos) == 1 {
		name = pos[0]
	}
	var peer pfsync.PeerInfo
	if cmd == "compat" {
		peer = pfsync.PeerInfo{Version: pfsync.Version(*peerVersion), PFChecksum: *peerSum}
		if *peerVersions != "" {
			for _, f := range strings.Split(*peerVersions, ",") {
				v, err := strconv.ParseUint(strings.TrimSpace(f), 10, 32)
				if err != nil {
					fmt.Fprintf(stderr, "pfsyncctl: --peer-versions: %q is not a version\n", f)
					return 2
				}
				peer.Versions = append(peer.Versions, pfsync.Version(v))
			}
		}
	}

	c, err := pfsync.New()
	if err != nil {
		return fail(stderr, err)
	}
	defer c.Close()

	out := func(v any, text func()) int {
		if *asJSON {
			e := json.NewEncoder(stdout)
			e.SetIndent("", "  ")
			if err := e.Encode(v); err != nil {
				return fail(stderr, err)
			}
			return 0
		}
		text()
		return 0
	}

	switch cmd {
	case "probe":
		if len(pos) != 0 {
			return badUsage(stderr)
		}
		caps, err := c.Available(ctx)
		if err != nil {
			return fail(stderr, err)
		}
		code := out(caps, func() {
			fmt.Fprintf(stdout, "pf: %v\npfsync: %v\ninterfaces: %s\nversions: %v (default %d)\nosreldate: %d\n",
				caps.PF, caps.PFSync, strings.Join(caps.Interfaces, " "), caps.Versions, caps.DefaultVersion, caps.OSRelDate)
			if caps.Reason != "" {
				fmt.Fprintln(stdout, "reason:", caps.Reason)
			}
		})
		if caps.Reason != "" {
			return 1
		}
		return code
	case "list":
		if len(pos) != 0 {
			return badUsage(stderr)
		}
		list, err := c.List(ctx)
		if err != nil {
			return fail(stderr, err)
		}
		return out(list, func() {
			if len(list) == 0 {
				fmt.Fprintln(stdout, "no pfsync interfaces")
			}
			for _, s := range list {
				printStatus(stdout, s)
			}
		})
	case "stats":
		if len(pos) != 0 {
			return badUsage(stderr)
		}
		st, err := c.Statistics(ctx)
		if err != nil {
			return fail(stderr, err)
		}
		return out(st, func() {
			fmt.Fprintf(stdout, "scope: %s (all pfsync traffic of this VNET)\nepoch: %s\n", st.Scope, st.Epoch)
			for _, n := range st.Names {
				fmt.Fprintf(stdout, "%-14s %d\n", n, st.Counters[n])
			}
		})
	case "settings":
		if len(pos) != 0 {
			return badUsage(stderr)
		}
		st, err := c.Settings(ctx)
		if err != nil {
			return fail(stderr, err)
		}
		return out(st, func() {
			fmt.Fprintf(stdout, "carp_demotion_factor: %d\ndefer_delay: %v\nbuckets: %d\n", st.CarpDemotionFactor, st.DeferDelay, st.Buckets)
		})
	case "health":
		if len(pos) > 1 {
			return badUsage(stderr)
		}
		r, err := c.Readiness(ctx, name)
		if err != nil {
			return fail(stderr, err)
		}
		code := out(r, func() {
			fmt.Fprintf(stdout, "%s: local %s, peer %s, bulk %s\n", r.Status.Interface, r.Local, r.Peer, r.Bulk)
			for _, e := range r.Evidence {
				fmt.Fprintf(stdout, "  %-11s %-11s %s: %s\n", e.Health, e.Source, e.Condition, e.Observation)
			}
		})
		if code == 0 && r.Local != pfsync.HealthReady {
			return 4
		}
		return code
	case "compat":
		if len(pos) > 1 {
			return badUsage(stderr)
		}
		r, err := c.Compatibility(ctx, name, peer)
		if err != nil {
			return fail(stderr, err)
		}
		code := out(r, func() {
			fmt.Fprintf(stdout, "%s: %s (local version %d, supported %v)\n", r.Interface, r.Verdict, r.LocalVersion, r.LocalVersions)
			for _, f := range r.Findings {
				fmt.Fprintf(stdout, "  %-7s %s\n", f.Severity, f.Message)
			}
		})
		if code == 0 && r.Verdict != pfsync.Compatible {
			return 4
		}
		return code
	case "monitor":
		if len(pos) > 1 {
			return badUsage(stderr)
		}
		w, err := c.Watch(ctx, pfsync.WatchOptions{Interface: name, PollInterval: *interval})
		if err != nil {
			return fail(stderr, err)
		}
		defer w.Close()
		enc := json.NewEncoder(stdout)
		n := 0
		for e := range w.Events() {
			if *asJSON {
				if err := enc.Encode(e); err != nil {
					return fail(stderr, err)
				}
			} else {
				printEvent(stdout, e)
			}
			if n++; *count > 0 && n >= *count {
				return 0
			}
		}
		if ctx.Err() != nil {
			return 0 // interrupted
		}
		return 1
	case "status":
		if len(pos) > 1 {
			return badUsage(stderr)
		}
		s, err := c.Get(ctx, name)
		if err != nil {
			return fail(stderr, err)
		}
		return out(s, func() { printStatus(stdout, s) })
	case "validate":
		if len(pos) != 0 {
			return badUsage(stderr)
		}
		r, err := c.Validate(ctx, set.cfg)
		code := out(r, func() {
			for _, w := range r.Warnings {
				fmt.Fprintln(stdout, "warning:", w)
			}
			if err == nil {
				fmt.Fprintln(stdout, "valid")
			}
		})
		if err != nil {
			return fail(stderr, err)
		}
		return code
	case "configure":
		if len(pos) != 0 {
			return badUsage(stderr)
		}
		res, err := c.Ensure(ctx, set.cfg, pfsync.EnsureOptions{
			DryRun: !*apply, AllowDisruption: *allowDisruption,
		})
		return result(stdout, stderr, *asJSON, res, err)
	}
	return badUsage(stderr)
}

func printEvent(w io.Writer, e pfsync.Event) {
	at := e.At.Format(time.RFC3339)
	switch e.Kind {
	case pfsync.EventSnapshot:
		fmt.Fprintf(w, "%s snapshot: link %s, bulk %s\n", at, e.Link, e.Bulk)
	case pfsync.EventConfig:
		fmt.Fprintf(w, "%s config: %s\n", at, strings.Join(e.Changes, ", "))
	case pfsync.EventLink:
		fmt.Fprintf(w, "%s link: %s\n", at, e.Link)
	case pfsync.EventBulk:
		fmt.Fprintf(w, "%s bulk: %s\n", at, e.Bulk)
	case pfsync.EventProblem:
		for _, p := range e.Problems {
			fmt.Fprintf(w, "%s problem: %s +%d: %s\n", at, p.Counter, p.Increase, p.Meaning)
		}
	case pfsync.EventReset:
		fmt.Fprintf(w, "%s reset: %s\n", at, e.Delta.Reason)
	case pfsync.EventError:
		fmt.Fprintf(w, "%s error: %s\n", at, e.Error)
	}
}

func printStatus(w io.Writer, s pfsync.Status) {
	state := "down"
	if s.Enabled {
		state = "up"
	}
	dev := s.SyncDevice
	if dev == "" {
		dev = "none"
	}
	peer := "multicast"
	if s.SyncPeer.IsValid() {
		peer = s.SyncPeer.String()
		if s.Multicast {
			peer += " (multicast)"
		}
	}
	defr := "off"
	if s.Defer {
		defr = "on"
	}
	fmt.Fprintf(w, "%s: %s syncdev %s syncpeer %s maxupd %d defer %s version %d syncok %v mtu %d\n",
		s.Interface, state, dev, peer, s.MaxUpdates, defr, s.Version, s.SyncOK, s.MTU)
}

func result(stdout, stderr io.Writer, asJSON bool, res pfsync.Result, err error) int {
	if asJSON {
		e := json.NewEncoder(stdout)
		e.SetIndent("", "  ")
		e.Encode(res)
	} else {
		for _, w := range res.Warnings {
			fmt.Fprintln(stdout, "warning:", w)
		}
		if len(res.Steps) == 0 && err == nil {
			fmt.Fprintln(stdout, "no changes")
		}
		for _, s := range res.Steps {
			fmt.Fprintf(stdout, "%-15s %-16s", s.Status, s.Op)
			if len(s.Changes) > 0 {
				fmt.Fprintf(stdout, " %s", strings.Join(s.Changes, ", "))
			}
			fmt.Fprintln(stdout)
			if s.Error != "" {
				fmt.Fprintln(stdout, "    error:", s.Error)
			}
			if s.Recovery != "" {
				fmt.Fprintln(stdout, "    recovery:", s.Recovery)
			}
		}
		if res.Disruptive {
			fmt.Fprintln(stdout, "disruptive: this starts a bulk update (CARP is demoted until it ends) or stops replication")
		}
		if res.DryRun && len(res.Steps) > 0 {
			fmt.Fprintln(stdout, "dry run: pass --apply to make these changes")
		}
	}
	if err != nil {
		return fail(stderr, err)
	}
	return 0
}

func badUsage(stderr io.Writer) int {
	fmt.Fprint(stderr, usage)
	return 2
}

func fail(stderr io.Writer, err error) int {
	fmt.Fprintln(stderr, "pfsyncctl:", err)
	switch {
	case errors.Is(err, pfsync.ErrPartialApply), errors.Is(err, pfsync.ErrIndeterminate):
		return 3
	}
	return 1
}
