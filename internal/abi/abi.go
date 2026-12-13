// Package abi converts pfsync(4)'s nvlist configuration (the
// SIOCGETPFSYNCNV and SIOCSETPFSYNCNV ioctls) to and from Go values.
//
// Sources: sys/netpfil/pf/if_pfsync.c (pfsyncioctl,
// pfsync_kstatus_to_softc), sys/netpfil/pf/pfsync_nv.c, sys/net/if_pfsync.h
// and sbin/ifconfig/ifpfsync.c, identical in releng/14.5 and releng/15.1
// except for the 1500 message version and the default version.
package abi

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"

	"github.com/zombocoder/go-freebsd-pfsync/internal/nvlist"
)

// Keys of the configuration list.
const (
	KeySyncDev    = "syncdev"
	KeySyncPeer   = "syncpeer"
	KeyMaxUpdates = "maxupdates"
	KeyFlags      = "flags"
	KeyVersion    = "version"
	KeyAF         = "af"
	KeyAddress    = "address"
)

// Flags (sys/net/if_pfsync.h).
const (
	FlagOK    = 0x1 // PFSYNCF_OK: no bulk update is pending
	FlagDefer = 0x2 // PFSYNCF_DEFER
)

// Address families, sizes and limits.
const (
	AFUnspec    = 0
	AFInet      = 2
	AFInet6     = 28
	SizeofSin   = 16
	SizeofSin6  = 28
	IFNAMSIZ    = 16
	MaxUpdates  = 255
	MaxNVBuffer = 2 * 1024 * 1024 // IFR_CAP_NV_MAXBUFSIZE
)

// Message versions (enum pfsync_msg_versions).
const (
	VersionUnspecified = 0
	Version1301        = 1301
	Version1400        = 1400
	Version1500        = 1500
)

// Multicast groups the kernel uses when no unicast peer is set.
var (
	GroupInet  = netip.AddrFrom4([4]byte{224, 0, 0, 240})         // INADDR_PFSYNC_GROUP
	GroupInet6 = netip.AddrFrom16([16]byte{0xff, 0x12, 15: 0xf0}) // in6addr_linklocal_pfsync_group
)

// ErrMalformed: the kernel's list does not have the documented shape.
var ErrMalformed = errors.New("pfsync abi: malformed configuration")

// Peer is the sync peer as the kernel holds it.
type Peer struct {
	// Addr is the peer; invalid when the kernel has none (a new
	// interface before its first configuration).
	Addr netip.Addr
	// ScopeID is the IPv6 scope (interface index) of a link-local peer.
	ScopeID uint32
}

// Config is the kernel's pfsync configuration (struct pfsync_kstatus).
type Config struct {
	SyncDev    string // "" when none
	Peer       Peer
	MaxUpdates uint8
	Flags      uint32 // FlagOK, FlagDefer
	Version    uint32
}

// Decode reads the list SIOCGETPFSYNCNV returns. maxupdates, flags and
// version are always present; syncdev only when set, and syncpeer only
// once the kernel has a peer.
func Decode(l *nvlist.List) (Config, error) {
	var c Config
	mu, ok := l.Number(KeyMaxUpdates)
	if !ok || mu > MaxUpdates {
		return c, fmt.Errorf("%w: maxupdates missing or out of range", ErrMalformed)
	}
	c.MaxUpdates = uint8(mu)
	f, ok := l.Number(KeyFlags)
	if !ok || f > 0xffffffff {
		return c, fmt.Errorf("%w: flags missing", ErrMalformed)
	}
	c.Flags = uint32(f)
	v, ok := l.Number(KeyVersion)
	if !ok || v > 0xffffffff {
		return c, fmt.Errorf("%w: version missing", ErrMalformed)
	}
	c.Version = uint32(v)
	if l.Has(KeySyncDev) {
		s, ok := l.String(KeySyncDev)
		if !ok || len(s) >= IFNAMSIZ {
			return c, fmt.Errorf("%w: bad syncdev", ErrMalformed)
		}
		c.SyncDev = s
	}
	if l.Has(KeySyncPeer) {
		p, ok := l.List(KeySyncPeer)
		if !ok {
			return c, fmt.Errorf("%w: syncpeer is not a list", ErrMalformed)
		}
		peer, err := decodePeer(p)
		if err != nil {
			return c, err
		}
		c.Peer = peer
	}
	return c, nil
}

func decodePeer(l *nvlist.List) (Peer, error) {
	af, ok := l.Number(KeyAF)
	if !ok {
		return Peer{}, fmt.Errorf("%w: syncpeer without af", ErrMalformed)
	}
	b, ok := l.Binary(KeyAddress)
	if !ok {
		return Peer{}, fmt.Errorf("%w: syncpeer without address", ErrMalformed)
	}
	switch af {
	case AFInet:
		// struct sockaddr_in: len, family, port, addr[4], zero[8]
		if len(b) != SizeofSin || b[1] != AFInet {
			return Peer{}, fmt.Errorf("%w: bad sockaddr_in", ErrMalformed)
		}
		return Peer{Addr: netip.AddrFrom4([4]byte(b[4:8]))}, nil
	case AFInet6:
		// struct sockaddr_in6: len, family, port, flowinfo, addr[16], scope_id
		if len(b) != SizeofSin6 || b[1] != AFInet6 {
			return Peer{}, fmt.Errorf("%w: bad sockaddr_in6", ErrMalformed)
		}
		return Peer{
			Addr:    netip.AddrFrom16([16]byte(b[8:24])),
			ScopeID: binary.NativeEndian.Uint32(b[24:28]),
		}, nil
	}
	return Peer{}, fmt.Errorf("%w: syncpeer family %d", ErrMalformed, af)
}

// Encode builds the list for SIOCSETPFSYNCNV. The kernel replaces its
// whole configuration with it, so every field is sent.
//
// It always sends maxupdates, flags and version: the kernel rejects a
// list without maxupdates or flags (after zeroing nothing, but it then
// applies an all-zero configuration), and reads version without checking
// that it exists, which aborts in libnv. syncdev is always sent ("" for
// none). A peer is sent when c.Peer.Addr is valid; the multicast groups
// are sent as the unspecified address, which the kernel maps to them.
func Encode(c Config) (*nvlist.List, error) {
	if len(c.SyncDev) >= IFNAMSIZ {
		return nil, fmt.Errorf("syncdev %q is longer than %d bytes", c.SyncDev, IFNAMSIZ-1)
	}
	l := nvlist.New().
		AddString(KeySyncDev, c.SyncDev).
		AddNumber(KeyMaxUpdates, uint64(c.MaxUpdates)).
		AddNumber(KeyFlags, uint64(c.Flags&FlagDefer)).
		AddNumber(KeyVersion, uint64(c.Version))
	if c.Peer.Addr.IsValid() {
		p, err := encodePeer(c.Peer)
		if err != nil {
			return nil, err
		}
		l.AddList(KeySyncPeer, p)
	}
	return l, l.Err()
}

func encodePeer(p Peer) (*nvlist.List, error) {
	a := p.Addr.Unmap()
	switch {
	case a.Is4():
		if a == GroupInet {
			a = netip.IPv4Unspecified()
		}
		b := make([]byte, SizeofSin)
		b[0], b[1] = SizeofSin, AFInet
		copy(b[4:8], a.AsSlice())
		return nvlist.New().AddNumber(KeyAF, AFInet).AddBinary(KeyAddress, b), nil
	case a.Is6():
		if a.WithZone("") == GroupInet6 {
			a, p.ScopeID = netip.IPv6Unspecified(), 0
		}
		b := make([]byte, SizeofSin6)
		b[0], b[1] = SizeofSin6, AFInet6
		copy(b[8:24], a.AsSlice())
		binary.NativeEndian.PutUint32(b[24:28], p.ScopeID)
		return nvlist.New().AddNumber(KeyAF, AFInet6).AddBinary(KeyAddress, b), nil
	}
	return nil, fmt.Errorf("invalid peer address %v", p.Addr)
}

// SupportedVersions returns the message versions a kernel accepts, by
// its __FreeBSD_version (kern.osreldate), and the default it uses. The
// version list is a property of the release (pfsync_kstatus_to_softc's
// switch); the default is also visible on a new interface.
func SupportedVersions(osreldate int) (versions []uint32, def uint32) {
	switch {
	case osreldate >= 1500000:
		return []uint32{Version1301, Version1400, Version1500}, Version1500
	case osreldate >= 1400000:
		return []uint32{Version1301, Version1400}, Version1400
	}
	return nil, 0
}
