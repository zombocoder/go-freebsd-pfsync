package pfsync

import (
	"context"
	"net"
	"net/netip"
	"time"

	"github.com/zombocoder/go-freebsd-pfsync/internal/abi"
)

// backend is the kernel as the client sees it. The native one issues
// ioctls and reads sysctls; tests use an in-memory one with pfsync(4)'s
// semantics.
type backend interface {
	probe(ctx context.Context) (modules, error)
	get(ifname string) (abi.Config, error)
	// set replaces the configuration (SIOCSETPFSYNCNV).
	set(ifname string, c abi.Config) error
	// flags and setFlags read and write IFF_* (all 32 bits).
	flags(ifname string) (uint32, error)
	setFlags(ifname string, f uint32) error
	interfaces() ([]iface, error)
	// stats returns net.pfsync.stats raw; settings the pfsync sysctls.
	stats(ctx context.Context) ([]byte, error)
	settings(ctx context.Context) (rawSettings, error)
	// pfStatus reads pf's status (DIOCGETSTATUSNV); it needs read
	// access to /dev/pf.
	pfStatus() (abi.PFStatus, error)
	close() error
}

type rawSettings struct {
	CarpDemotionFactor int64
	DeferDelayMS       uint64
	Buckets            uint64
	BootTime           time.Time // kern.boottime: counters start at zero then
}

type modules struct {
	PF, PFSync bool
	OSRelDate  int
}

type iface struct {
	Index int
	Name  string
	Flags net.Flags
	MTU   int
	Addrs []netip.Prefix
}

const iffUp = 0x1 // IFF_UP

const (
	flagUp       = net.FlagUp
	flagLoopback = net.FlagLoopback
)
