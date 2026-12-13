package pfsync

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"

	"github.com/zombocoder/go-freebsd-pfsync/internal/abi"
)

// Defaults of a new interface (pfsync_clone_create).
const (
	defaultMaxUpdates = 128
	defaultMTU        = 1500 // ETHERMTU
)

// plan is a validated configuration and what it takes to reach it.
type plan struct {
	name     string
	exists   bool
	mtu      int // the pfsync interface's MTU
	cur      abi.Config
	curUp    bool
	want     abi.Config
	wantUp   bool
	changes  []string // configuration fields that change
	warnings []string
}

func (p *plan) configure() bool { return len(p.changes) > 0 }
func (p *plan) enable() bool    { return p.wantUp && !p.curUp }
func (p *plan) disable() bool   { return !p.wantUp && p.curUp }

// disruptive: the plan interrupts replication. Any configuration write
// with a sync device before or after it makes the kernel request a bulk
// update (and demote CARP until it ends); removing the device or taking
// the interface down stops replication.
func (p *plan) disruptive() bool {
	if p.configure() && (p.cur.SyncDev != "" || p.want.SyncDev != "") {
		return true
	}
	return p.disable() && p.cur.SyncDev != ""
}

// Validate checks a configuration against the system without changing
// anything. The error joins every problem found; each matches its
// sentinel (ErrInvalid, ErrNotFound, ErrUnsupported).
func (c *Client) Validate(ctx context.Context, cfg Config) (Report, error) {
	done, err := c.use()
	if err != nil {
		return Report{}, err
	}
	defer done()
	p, err := c.plan(ctx, cfg, true)
	r := Report{Interface: p.name, Warnings: p.warnings}
	return r, opErr("validate", p.name, err)
}

// plan reads the system and validates cfg against it. With create, a
// missing interface is planned with the kernel's defaults.
func (c *Client) plan(ctx context.Context, cfg Config, create bool) (plan, error) {
	p := plan{name: cfg.Interface}
	if p.name == "" {
		p.name = DefaultInterface
	}
	if !isPfsyncName(p.name) {
		return p, fmt.Errorf("%w: %q is not a pfsync interface name", ErrInvalid, p.name)
	}
	caps, err := c.ready(ctx)
	if err != nil {
		return p, err
	}
	ifs, err := c.b.interfaces()
	if err != nil {
		return p, err
	}
	self, exists := findIface(ifs, p.name)
	p.exists = exists
	p.mtu = defaultMTU
	switch {
	case exists:
		p.mtu = self.MTU
		if p.cur, err = c.b.get(p.name); err != nil {
			return p, err
		}
		f, err := c.b.flags(p.name)
		if err != nil {
			return p, err
		}
		p.curUp = f&iffUp != 0
	case create:
		p.cur = abi.Config{MaxUpdates: defaultMaxUpdates, Flags: abi.FlagOK, Version: uint32(caps.DefaultVersion)}
	default:
		return p, fmt.Errorf("%w: %s does not exist", ErrNotFound, p.name)
	}
	p.want, p.wantUp = p.cur, p.curUp

	var problems []error
	bad := func(sentinel error, format string, a ...any) {
		problems = append(problems, fmt.Errorf("%w: %s", sentinel, fmt.Sprintf(format, a...)))
	}
	warn := func(format string, a ...any) { p.warnings = append(p.warnings, fmt.Sprintf(format, a...)) }

	if cfg.SyncDevice != nil {
		d := *cfg.SyncDevice
		switch dev, found := findIface(ifs, d); {
		case d == "":
		case len(d) >= abi.IFNAMSIZ:
			bad(ErrInvalid, "sync device %q is longer than %d bytes", d, abi.IFNAMSIZ-1)
		case isPfsyncName(d):
			bad(ErrInvalid, "sync device %s is a pfsync interface", d)
		case !found:
			bad(ErrNotFound, "sync device %s does not exist", d)
		case dev.Flags&flagLoopback != 0:
			bad(ErrInvalid, "sync device %s is a loopback interface", d)
		}
		p.want.SyncDev = d
	}
	dev, haveDev := findIface(ifs, p.want.SyncDev)
	if p.want.SyncDev != "" && haveDev {
		if dev.Flags&flagUp == 0 {
			warn("sync device %s is down", dev.Name)
		}
		if dev.MTU < p.mtu {
			warn("the MTU of %s (%d) is below %s's (%d): larger pfsync packets are dropped", dev.Name, dev.MTU, p.name, p.mtu)
		}
	}

	if cfg.SyncPeer != nil {
		peer, err := checkPeer(*cfg.SyncPeer, p.want.SyncDev, ifs)
		if err != nil {
			problems = append(problems, err)
		} else {
			p.want.Peer = peer
		}
	}
	if peer := normPeer(p.want.Peer); p.want.SyncDev != "" && haveDev {
		hasFamily := false
		onLink := false
		for _, a := range dev.Addrs {
			if a.Addr().Is4() == peer.Addr.Is4() {
				hasFamily = true
			}
			if a.Contains(peer.Addr.WithZone("")) {
				onLink = true
			}
		}
		fam := "IPv4"
		if peer.Addr.Is6() {
			fam = "IPv6"
		}
		switch {
		case !hasFamily:
			warn("sync device %s has no %s address for the peer %v", dev.Name, fam, peer.Addr)
		case !peer.Addr.IsMulticast() && !peer.Addr.IsLinkLocalUnicast() && !onLink:
			warn("peer %v is not on a subnet of %s: updates follow the routing table", peer.Addr, dev.Name)
		}
	} else if cfg.SyncPeer != nil && p.want.SyncDev == "" {
		warn("a sync peer has no effect without a sync device")
	}

	if cfg.MaxUpdates != nil {
		p.want.MaxUpdates = *cfg.MaxUpdates
	}
	if cfg.Defer != nil {
		p.want.Flags &^= abi.FlagDefer
		if *cfg.Defer {
			p.want.Flags |= abi.FlagDefer
		}
	}
	if cfg.Version != nil {
		v := *cfg.Version
		switch {
		case !slices.Contains(caps.Versions, v):
			bad(ErrUnsupported, "message version %d is not supported by this release (supported: %v)", v, caps.Versions)
		case v != caps.DefaultVersion:
			warn("message version %d is not this release's default (%d): the peer must use %d too", v, caps.DefaultVersion, v)
		}
		p.want.Version = uint32(v)
	}
	if cfg.Enabled != nil {
		p.wantUp = *cfg.Enabled
	}
	if err := errors.Join(problems...); err != nil {
		return p, err
	}
	p.changes = diff(p.cur, p.want)
	return p, nil
}

// checkPeer validates a requested peer and converts it to the kernel's
// form; syncdev is the effective sync device.
func checkPeer(a netip.Addr, syncdev string, ifs []iface) (abi.Peer, error) {
	inv := func(format string, args ...any) (abi.Peer, error) {
		return abi.Peer{}, fmt.Errorf("%w: sync peer %v: %s", ErrInvalid, a, fmt.Sprintf(format, args...))
	}
	if !a.IsValid() {
		return inv("not an address")
	}
	zone := a.Zone()
	a = a.Unmap()
	bare := a.WithZone("")
	switch {
	case bare.IsUnspecified():
		return inv("unspecified; use MulticastGroup or MulticastGroup6 for multicast")
	case bare.IsLoopback():
		return inv("loopback")
	case bare == MulticastGroup || bare == MulticastGroup6:
		return abi.Peer{Addr: bare}, nil
	case bare.Is4() && bare == netip.AddrFrom4([4]byte{255, 255, 255, 255}):
		return inv("broadcast")
	}
	for _, i := range ifs {
		for _, p := range i.Addrs {
			if p.Addr() == bare {
				return inv("a local address (on %s)", i.Name)
			}
		}
	}
	scoped := bare.Is6() && (bare.IsLinkLocalUnicast() || bare.IsLinkLocalMulticast() || bare.IsInterfaceLocalMulticast())
	switch {
	case scoped && zone == "":
		return inv("a link-local address needs the sync device as zone (%%%s)", syncdev)
	case !scoped && zone != "":
		return inv("only link-local IPv6 addresses take a zone")
	case scoped && zone != syncdev:
		return inv("zone %s is not the sync device %q", zone, syncdev)
	case scoped:
		i, ok := findIface(ifs, zone)
		if !ok {
			return abi.Peer{}, fmt.Errorf("%w: sync peer %v: interface %s does not exist", ErrNotFound, a, zone)
		}
		return abi.Peer{Addr: bare, ScopeID: uint32(i.Index)}, nil
	}
	return abi.Peer{Addr: bare}, nil
}

// normPeer is the peer the kernel ends up with: no peer means the IPv4
// group, and the IPv6 group carries no scope.
func normPeer(p abi.Peer) abi.Peer {
	switch {
	case !p.Addr.IsValid():
		return abi.Peer{Addr: MulticastGroup}
	case p.Addr == MulticastGroup6:
		return abi.Peer{Addr: MulticastGroup6}
	}
	return p
}

func peerString(p abi.Peer) string {
	p = normPeer(p)
	s := p.Addr.String()
	if p.ScopeID != 0 {
		s += fmt.Sprintf("%%%d", p.ScopeID)
	}
	return s
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func devString(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// diff lists the configuration fields that differ.
func diff(a, b abi.Config) []string {
	var out []string
	if a.SyncDev != b.SyncDev {
		out = append(out, fmt.Sprintf("syncdev %s -> %s", devString(a.SyncDev), devString(b.SyncDev)))
	}
	if normPeer(a.Peer) != normPeer(b.Peer) {
		out = append(out, fmt.Sprintf("syncpeer %s -> %s", peerString(a.Peer), peerString(b.Peer)))
	}
	if a.MaxUpdates != b.MaxUpdates {
		out = append(out, fmt.Sprintf("maxupd %d -> %d", a.MaxUpdates, b.MaxUpdates))
	}
	if da, db := a.Flags&abi.FlagDefer != 0, b.Flags&abi.FlagDefer != 0; da != db {
		out = append(out, fmt.Sprintf("defer %s -> %s", onOff(da), onOff(db)))
	}
	if a.Version != b.Version {
		out = append(out, fmt.Sprintf("version %d -> %d", a.Version, b.Version))
	}
	return out
}
