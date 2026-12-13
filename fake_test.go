package pfsync

import (
	"context"
	"encoding/binary"
	"net"
	"net/netip"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/zombocoder/go-freebsd-pfsync/internal/abi"
)

// fakeKernel is an in-memory kernel with pfsync(4)'s semantics as
// pfsync_clone_create and pfsync_kstatus_to_softc implement them.
type fakeKernel struct {
	mu        sync.Mutex
	mods      modules
	ifs       []iface
	cfg       map[string]abi.Config
	ifflags   map[string]uint32
	sets      int // SIOCSETPFSYNCNV calls that reached the kernel
	demotions int // bulk updates started while PFSYNCF_OK was set

	// Fault injection.
	setErr     error // returned by set before changing anything
	partialErr error // returned by set after applying maxupdates only
	ignorePeer bool  // the kernel drops the peer (as it does on a scope error)
	setFlagErr error

	statsRaw []byte // net.pfsync.stats; nil: zeros with 17 actions
	boot     time.Time
	pf       abi.PFStatus
	pfErr    error
}

func newFake() *fakeKernel {
	return &fakeKernel{
		mods: modules{PF: true, PFSync: true, OSRelDate: 1501000},
		ifs: []iface{
			{Index: 1, Name: "em0", Flags: net.FlagUp | net.FlagRunning, MTU: 1500, Addrs: []netip.Prefix{netip.MustParsePrefix("192.0.2.1/24")}},
			{Index: 2, Name: "lo0", Flags: net.FlagUp | net.FlagLoopback, MTU: 16384, Addrs: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/8")}},
			{Index: 3, Name: "vlan100", Flags: net.FlagUp | net.FlagRunning, MTU: 1500, Addrs: []netip.Prefix{
				netip.MustParsePrefix("172.16.100.1/30"), netip.MustParsePrefix("fe80::1/64"), netip.MustParsePrefix("2001:db8:100::1/64")}},
			{Index: 4, Name: "em1", Flags: 0, MTU: 1280},
			// pfsync(4) creates pfsync0 in every VNET when it loads.
			{Index: 9, Name: "pfsync0", MTU: 1500},
		},
		cfg:     map[string]abi.Config{"pfsync0": {MaxUpdates: 128, Flags: abi.FlagOK, Version: abi.Version1500}},
		ifflags: map[string]uint32{"pfsync0": 0x8000}, // IFF_MULTICAST
	}
}

func (k *fakeKernel) probe(context.Context) (modules, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.mods, nil
}

func (k *fakeKernel) get(name string) (abi.Config, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	c, ok := k.cfg[name]
	if !ok {
		return abi.Config{}, syscall.ENXIO
	}
	return c, nil
}

func (k *fakeKernel) set(name string, want abi.Config) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	c, ok := k.cfg[name]
	if !ok {
		return syscall.ENXIO
	}
	if k.setErr != nil {
		return k.setErr
	}
	k.sets++
	if k.partialErr != nil {
		c.MaxUpdates = want.MaxUpdates
		k.cfg[name] = c
		return k.partialErr
	}
	if want.SyncDev != "" && !slices.ContainsFunc(k.ifs, func(i iface) bool { return i.Name == want.SyncDev }) {
		return syscall.EINVAL
	}
	vs, _ := abi.SupportedVersions(k.mods.OSRelDate)
	switch {
	case want.Version == 0:
		_, want.Version = abi.SupportedVersions(k.mods.OSRelDate)
	case !slices.Contains(vs, want.Version):
		return syscall.EINVAL
	}
	peer := want.Peer
	if k.ignorePeer {
		peer = abi.Peer{}
	}
	switch {
	case peer.Addr == netip.IPv4Unspecified():
		peer = abi.Peer{Addr: abi.GroupInet}
	case peer.Addr == netip.IPv6Unspecified():
		peer = abi.Peer{Addr: abi.GroupInet6}
	case !peer.Addr.IsValid() && want.SyncDev != "":
		peer = abi.Peer{Addr: abi.GroupInet}
	case !peer.Addr.IsValid():
		peer = c.Peer
	}
	c.Peer = peer
	c.MaxUpdates = want.MaxUpdates
	c.Version = want.Version
	c.Flags = c.Flags&^abi.FlagDefer | want.Flags&abi.FlagDefer
	c.SyncDev = want.SyncDev
	if want.SyncDev != "" {
		if c.Flags&abi.FlagOK != 0 {
			k.demotions++
		}
		c.Flags &^= abi.FlagOK // bulk update requested
	}
	k.cfg[name] = c
	return nil
}

// bulkDone completes the pending bulk update.
func (k *fakeKernel) bulkDone(name string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	c := k.cfg[name]
	c.Flags |= abi.FlagOK
	k.cfg[name] = c
}

func (k *fakeKernel) flags(name string) (uint32, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	f, ok := k.ifflags[name]
	if !ok {
		return 0, syscall.ENXIO
	}
	return f, nil
}

func (k *fakeKernel) setFlags(name string, f uint32) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if _, ok := k.ifflags[name]; !ok {
		return syscall.ENXIO
	}
	if k.setFlagErr != nil {
		return k.setFlagErr
	}
	k.ifflags[name] = f
	for i := range k.ifs {
		if k.ifs[i].Name == name {
			k.ifs[i].Flags &^= net.FlagUp
			if f&iffUp != 0 {
				k.ifs[i].Flags |= net.FlagUp
			}
		}
	}
	return nil
}

func (k *fakeKernel) interfaces() ([]iface, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.ifs), nil
}

func (k *fakeKernel) stats(context.Context) ([]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.statsRaw == nil {
		return make([]byte, 8*(16+2*17)), nil
	}
	return slices.Clone(k.statsRaw), nil
}

// setCounter sets one counter of net.pfsync.stats by index.
func (k *fakeKernel) setCounter(i int, v uint64) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.statsRaw == nil {
		k.statsRaw = make([]byte, 8*(16+2*17))
	}
	binary.NativeEndian.PutUint64(k.statsRaw[8*i:], v)
}

func (k *fakeKernel) settings(context.Context) (rawSettings, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return rawSettings{CarpDemotionFactor: 240, DeferDelayMS: 20, Buckets: 4, BootTime: k.boot}, nil
}

func (k *fakeKernel) pfStatus() (abi.PFStatus, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.pf, k.pfErr
}

func (k *fakeKernel) close() error { return nil }
