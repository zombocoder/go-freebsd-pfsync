package pfsync

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zombocoder/go-freebsd-pfsync/internal/abi"
)

// Client reads and changes pfsync(4) interfaces on the local system (its
// VNET). It is safe for concurrent use; changes made through one Client
// are serialized, but other processes may change the system at any time.
type Client struct {
	b    backend
	mu   sync.Mutex // serializes changes
	once sync.Once
	now  func() time.Time

	closeMu sync.RWMutex
	closed  bool
}

// New opens a socket for the interface ioctls and a sysctl client. It
// changes nothing and loads no module; it fails with ErrUnsupported off
// FreeBSD.
func New() (*Client, error) {
	b, err := newNative()
	if err != nil {
		return nil, opErr("open", "", err)
	}
	return newWithBackend(b), nil
}

func newWithBackend(b backend) *Client {
	return &Client{b: b, now: time.Now}
}

// Close releases the socket; it is safe to call more than once.
func (c *Client) Close() error {
	var err error
	c.once.Do(func() {
		c.closeMu.Lock()
		c.closed = true
		c.closeMu.Unlock()
		err = c.b.close()
	})
	return err
}

func (c *Client) use() (func(), error) {
	c.closeMu.RLock()
	if c.closed {
		c.closeMu.RUnlock()
		return nil, ErrClosed
	}
	return c.closeMu.RUnlock, nil
}

// Available reports whether pf(4) and pfsync(4) are loaded, which
// pfsync interfaces exist and which message versions the release
// accepts. It loads nothing and needs no privilege.
func (c *Client) Available(ctx context.Context) (Capabilities, error) {
	done, err := c.use()
	if err != nil {
		return Capabilities{}, err
	}
	defer done()
	return c.available(ctx)
}

func (c *Client) available(ctx context.Context) (Capabilities, error) {
	caps := Capabilities{MaxInterfaces: 1, Interfaces: []string{}, PeerFamilies: []string{"inet", "inet6"}}
	m, err := c.b.probe(ctx)
	if err != nil {
		return caps, opErr("probe", "", err)
	}
	caps.PF, caps.PFSync, caps.OSRelDate = m.PF, m.PFSync, m.OSRelDate
	vs, def := abi.SupportedVersions(m.OSRelDate)
	for _, v := range vs {
		caps.Versions = append(caps.Versions, Version(v))
	}
	caps.DefaultVersion = Version(def)
	switch {
	case vs == nil:
		caps.Reason = fmt.Sprintf("FreeBSD %d is not supported: the nvlist interface and message versions need 14.0 or later", m.OSRelDate)
	case !m.PF:
		caps.Reason = "pf(4) is not loaded (kldload pf, or pf_enable=\"YES\" in rc.conf)"
	case !m.PFSync:
		caps.Reason = "pfsync(4) is not loaded (kldload pfsync, or pfsync_load=\"YES\" in loader.conf)"
	}
	ifs, err := c.b.interfaces()
	if err != nil {
		return caps, opErr("probe", "interfaces", err)
	}
	for _, i := range ifs {
		if isPfsyncName(i.Name) {
			caps.Interfaces = append(caps.Interfaces, i.Name)
		}
	}
	return caps, nil
}

func (c *Client) ready(ctx context.Context) (Capabilities, error) {
	caps, err := c.available(ctx)
	if err != nil {
		return caps, err
	}
	if caps.Reason != "" {
		return caps, fmt.Errorf("%w: %s", ErrUnsupported, caps.Reason)
	}
	return caps, nil
}

// isPfsyncName reports whether name is pfsync<unit>.
func isPfsyncName(name string) bool {
	u, ok := strings.CutPrefix(name, "pfsync")
	if !ok || u == "" || len(name) >= abi.IFNAMSIZ {
		return false
	}
	_, err := strconv.ParseUint(u, 10, 16)
	return err == nil && (u == "0" || u[0] != '0')
}

// List returns every pfsync interface.
func (c *Client) List(ctx context.Context) ([]Status, error) {
	done, err := c.use()
	if err != nil {
		return nil, err
	}
	defer done()
	ifs, err := c.b.interfaces()
	if err != nil {
		return nil, opErr("list", "interfaces", err)
	}
	out := []Status{}
	for _, i := range ifs {
		if !isPfsyncName(i.Name) {
			continue
		}
		s, err := c.status(i, ifs)
		if errors.Is(mapCause(err), ErrNotFound) {
			continue // destroyed since the listing
		}
		if err != nil {
			return nil, opErr("list", i.Name, err)
		}
		out = append(out, s)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Interface < out[b].Interface })
	return out, nil
}

// Get returns one pfsync interface; ErrNotFound when it does not exist.
func (c *Client) Get(ctx context.Context, name string) (Status, error) {
	done, err := c.use()
	if err != nil {
		return Status{}, err
	}
	defer done()
	if name == "" {
		name = DefaultInterface
	}
	ifs, err := c.b.interfaces()
	if err != nil {
		return Status{}, opErr("get", name, err)
	}
	i, ok := findIface(ifs, name)
	if !ok {
		return Status{}, opErr("get", name, ErrNotFound)
	}
	s, err := c.status(i, ifs)
	return s, opErr("get", name, err)
}

func findIface(ifs []iface, name string) (iface, bool) {
	for _, i := range ifs {
		if i.Name == name {
			return i, true
		}
	}
	return iface{}, false
}

func (c *Client) status(i iface, ifs []iface) (Status, error) {
	if !isPfsyncName(i.Name) {
		return Status{}, fmt.Errorf("%w: %s is not a pfsync interface", ErrInvalid, i.Name)
	}
	k, err := c.b.get(i.Name)
	if err != nil {
		return Status{}, err
	}
	f, err := c.b.flags(i.Name)
	if err != nil {
		return Status{}, err
	}
	peer := peerAddr(k.Peer, ifs)
	return Status{
		Interface:  i.Name,
		Index:      i.Index,
		Enabled:    f&iffUp != 0,
		SyncDevice: k.SyncDev,
		SyncPeer:   peer,
		Multicast:  !peer.IsValid() || peer.IsMulticast(),
		MaxUpdates: k.MaxUpdates,
		Defer:      k.Flags&abi.FlagDefer != 0,
		Version:    Version(k.Version),
		SyncOK:     k.Flags&abi.FlagOK != 0,
		MTU:        i.MTU,
		ObservedAt: c.now(),
	}, nil
}

// peerAddr turns the kernel's peer into an address, with the zone of a
// scoped IPv6 peer as an interface name (or number when unknown).
func peerAddr(p abi.Peer, ifs []iface) netip.Addr {
	a := p.Addr
	if !a.Is6() || p.ScopeID == 0 {
		return a
	}
	for _, i := range ifs {
		if i.Index == int(p.ScopeID) {
			return a.WithZone(i.Name)
		}
	}
	return a.WithZone(strconv.FormatUint(uint64(p.ScopeID), 10))
}

// Create creates a pfsync interface (only DefaultInterface is accepted
// by the kernel) and returns its name. It fails with ErrConflict when
// the interface exists.
func (c *Client) Create(ctx context.Context, name string) (string, error) {
	done, err := c.use()
	if err != nil {
		return "", err
	}
	defer done()
	c.mu.Lock()
	defer c.mu.Unlock()
	if name == "" {
		name = DefaultInterface
	}
	if !isPfsyncName(name) {
		return "", opErr("create", name, fmt.Errorf("%w: not a pfsync interface name", ErrInvalid))
	}
	if _, err := c.ready(ctx); err != nil {
		return "", opErr("create", name, err)
	}
	ifs, err := c.b.interfaces()
	if err != nil {
		return "", opErr("create", name, err)
	}
	if _, ok := findIface(ifs, name); ok {
		return "", opErr("create", name, fmt.Errorf("%w: %s exists", ErrConflict, name))
	}
	got, err := c.b.create(name)
	if err != nil {
		return "", opErr("create", name, err)
	}
	if got != name {
		// The kernel named it differently: leave nothing behind that
		// the caller did not ask for.
		derr := c.b.destroy(got)
		return "", opErr("create", name, errors.Join(fmt.Errorf("%w: the kernel created %q", ErrABI, got), derr))
	}
	return got, nil
}

// Destroy destroys a pfsync interface. It refuses one with a sync
// device unless opts.AllowConfigured: that stops replication. Destroying
// an interface whose bulk update is pending also withdraws its CARP
// demotion.
func (c *Client) Destroy(ctx context.Context, name string, opts DestroyOptions) error {
	done, err := c.use()
	if err != nil {
		return err
	}
	defer done()
	c.mu.Lock()
	defer c.mu.Unlock()
	if !isPfsyncName(name) {
		return opErr("destroy", name, fmt.Errorf("%w: not a pfsync interface name", ErrInvalid))
	}
	k, err := c.b.get(name)
	if err != nil {
		return opErr("destroy", name, err)
	}
	if k.SyncDev != "" && !opts.AllowConfigured {
		return opErr("destroy", name, fmt.Errorf("%w: %s replicates over %s; destroying it stops replication (AllowConfigured)", ErrConflict, name, k.SyncDev))
	}
	return opErr("destroy", name, c.b.destroy(name))
}
