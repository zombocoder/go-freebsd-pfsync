//go:build freebsd

package pfsync

import (
	"context"
	"errors"
	"net"
	"net/netip"

	"github.com/zombocoder/go-freebsd-pfsync/internal/abi"
	"github.com/zombocoder/go-freebsd-pfsync/internal/native"
	"github.com/zombocoder/go-freebsd-pfsync/internal/nvlist"
	"github.com/zombocoder/go-freebsd-sysctl"
)

type nativeBackend struct {
	conn *native.Conn
	sys  *sysctl.Client
}

func newNative() (backend, error) {
	c, err := native.Open()
	if err != nil {
		return nil, err
	}
	s, err := sysctl.New()
	if err != nil {
		c.Close()
		return nil, err
	}
	return &nativeBackend{conn: c, sys: s}, nil
}

func (b *nativeBackend) probe(ctx context.Context) (modules, error) {
	var m modules
	var err error
	if m.PF, err = b.sys.Exists(ctx, "net.pf"); err != nil {
		return m, err
	}
	if m.PFSync, err = b.sys.Exists(ctx, "net.pfsync"); err != nil {
		return m, err
	}
	v, err := b.sys.GetInt(ctx, "kern.osreldate")
	if err != nil {
		return m, err
	}
	m.OSRelDate = int(v)
	return m, nil
}

func (b *nativeBackend) get(ifname string) (abi.Config, error) {
	raw, err := b.conn.GetNV(ifname)
	if err != nil {
		return abi.Config{}, err
	}
	l, err := nvlist.Unmarshal(raw)
	if err != nil {
		return abi.Config{}, err
	}
	return abi.Decode(l)
}

func (b *nativeBackend) set(ifname string, c abi.Config) error {
	l, err := abi.Encode(c)
	if err != nil {
		return err
	}
	packed, err := l.Marshal()
	if err != nil {
		return err
	}
	return b.conn.SetNV(ifname, packed)
}

func (b *nativeBackend) create(ifname string) (string, error) { return b.conn.Create(ifname) }
func (b *nativeBackend) destroy(ifname string) error          { return b.conn.Destroy(ifname) }
func (b *nativeBackend) flags(ifname string) (uint32, error)  { return b.conn.Flags(ifname) }
func (b *nativeBackend) setFlags(ifname string, f uint32) error {
	return b.conn.SetFlags(ifname, f)
}

func (b *nativeBackend) interfaces() ([]iface, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	out := make([]iface, 0, len(ifs))
	for _, ifc := range ifs {
		i := iface{Index: ifc.Index, Name: ifc.Name, Flags: ifc.Flags, MTU: ifc.MTU}
		addrs, err := ifc.Addrs()
		if err != nil {
			// The interface may have gone away since the listing.
			continue
		}
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip, ok := netip.AddrFromSlice(n.IP)
			if !ok {
				continue
			}
			bits, _ := n.Mask.Size()
			i.Addrs = append(i.Addrs, netip.PrefixFrom(ip.Unmap(), bits))
		}
		out = append(out, i)
	}
	return out, nil
}

func (b *nativeBackend) close() error {
	return errors.Join(b.conn.Close(), b.sys.Close())
}
