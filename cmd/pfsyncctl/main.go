// Command pfsyncctl inspects and configures pfsync(4) interfaces.
//
//	pfsyncctl probe [--json]
//	pfsyncctl list [--json]
//	pfsyncctl status [IFACE] [--json]
//	pfsyncctl create [--interface pfsync0] [--apply]
//	pfsyncctl configure [--interface pfsync0] [settings] [--create] [--allow-disruption] [--apply] [--json]
//	pfsyncctl validate [--interface pfsync0] [settings] [--json]
//	pfsyncctl destroy IFACE [--allow-configured] [--apply]
//
// settings: --sync-device IF | --no-sync-device, --sync-peer ADDR |
// --multicast[=6], --maxupd N, --defer on|off, --version N, --up | --down.
//
// Changes are planned and shown unless --apply is given. pfsyncctl never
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
  pfsyncctl create [--interface pfsync0] [--apply]
  pfsyncctl configure [--interface pfsync0] [settings] [--create] [--allow-disruption] [--apply] [--json]
  pfsyncctl validate [--interface pfsync0] [settings] [--json]
  pfsyncctl destroy IFACE [--allow-configured] [--apply]

settings:
  --sync-device IF | --no-sync-device
  --sync-peer ADDR | --multicast | --multicast=6
  --maxupd N   --defer on|off   --version N   --up | --down

A configuration write while a sync device is set makes the kernel request
a full state table from the peer and demote CARP until it arrives; such
changes need --allow-disruption.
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
	var apply, create, allowDisruption, allowConfigured *bool
	var iface *string
	switch cmd {
	case "configure", "validate":
		set.register(fs)
		if cmd == "configure" {
			apply = fs.Bool("apply", false, "make the changes (default: show the plan)")
			fs.Bool("dry-run", false, "show the plan (the default)")
			create = fs.Bool("create", false, "create the interface when it does not exist")
			allowDisruption = fs.Bool("allow-disruption", false, "permit changes that interrupt replication")
		}
	case "create":
		iface = fs.String("interface", pfsync.DefaultInterface, "pfsync interface")
		apply = fs.Bool("apply", false, "create it (default: show what would be done)")
	case "destroy":
		apply = fs.Bool("apply", false, "destroy it (default: show what would be done)")
		allowConfigured = fs.Bool("allow-configured", false, "permit destroying an interface with a sync device")
	case "probe", "list", "status":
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
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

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
	case "status":
		if len(pos) > 1 {
			return badUsage(stderr)
		}
		name := pfsync.DefaultInterface
		if len(pos) == 1 {
			name = pos[0]
		}
		s, err := c.Get(ctx, name)
		if err != nil {
			return fail(stderr, err)
		}
		return out(s, func() { printStatus(stdout, s) })
	case "create":
		if len(pos) != 0 {
			return badUsage(stderr)
		}
		if !*apply {
			fmt.Fprintf(stdout, "would create %s\ndry run: pass --apply to create it\n", *iface)
			return 0
		}
		name, err := c.Create(ctx, *iface)
		if err != nil {
			return fail(stderr, err)
		}
		fmt.Fprintln(stdout, "created", name)
		return 0
	case "destroy":
		if len(pos) != 1 {
			return badUsage(stderr)
		}
		s, err := c.Get(ctx, pos[0])
		if err != nil {
			return fail(stderr, err)
		}
		if s.SyncDevice != "" {
			fmt.Fprintf(stderr, "warning: %s replicates over %s; destroying it stops replication\n", s.Interface, s.SyncDevice)
		}
		if !*apply {
			fmt.Fprintf(stdout, "would destroy %s\ndry run: pass --apply to destroy it\n", s.Interface)
			return 0
		}
		if err := c.Destroy(ctx, s.Interface, pfsync.DestroyOptions{AllowConfigured: *allowConfigured}); err != nil {
			return fail(stderr, err)
		}
		fmt.Fprintln(stdout, "destroyed", s.Interface)
		return 0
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
			DryRun: !*apply, Create: *create, AllowDisruption: *allowDisruption,
		})
		return result(stdout, stderr, *asJSON, res, err)
	}
	return badUsage(stderr)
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
