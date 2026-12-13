//go:build freebsd

package native

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Request numbers. _IOW/_IOWR('i', n, struct ifreq) with sizeof(struct
// ifreq) == 32; checked against the C headers by the ABI probe.
const (
	SIOCSETPFSYNCNV = 0x802069f9 // _IOW('i', 249, struct ifreq)
	SIOCGETPFSYNCNV = 0xc02069fa // _IOWR('i', 250, struct ifreq)
	SIOCGIFFLAGS    = 0xc0206911 // _IOWR('i', 17, struct ifreq)
	SIOCSIFFLAGS    = 0x80206910 // _IOW('i', 16, struct ifreq)

	ifnamsiz  = 16
	maxNV     = 2 * 1024 * 1024 // IFR_CAP_NV_MAXBUFSIZE
	firstRead = 4096
)

// ifreqNV is struct ifreq with the ifr_cap_nv member (struct
// ifreq_nv_req: u_int buf_length, u_int length, void *buffer).
type ifreqNV struct {
	Name      [ifnamsiz]byte
	BufLength uint32
	Length    uint32
	Buffer    unsafe.Pointer // 64-bit platforms only: the struct is 32 bytes there
}

// ifreqFlags is struct ifreq with ifr_flags and ifr_flagshigh.
type ifreqFlags struct {
	Name  [ifnamsiz]byte
	Flags uint16
	High  uint16
	_     [32 - ifnamsiz - 4]byte
}

var _ = [1]struct{}{}[unsafe.Sizeof(ifreqNV{})-32]
var _ = [1]struct{}{}[unsafe.Sizeof(ifreqFlags{})-32]

// Conn is a datagram socket the interface ioctls are issued on.
type Conn struct {
	mu sync.RWMutex
	fd int
}

// Open opens the socket: AF_INET, or AF_INET6 or AF_LOCAL on kernels
// without IPv4.
func Open() (*Conn, error) {
	var err error
	for _, af := range []int{unix.AF_INET, unix.AF_INET6, unix.AF_LOCAL} {
		var fd int
		fd, err = unix.Socket(af, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
		if err == nil {
			return &Conn{fd: fd}, nil
		}
	}
	return nil, fmt.Errorf("socket: %w", err)
}

// Close closes the socket; it is safe to call more than once.
func (c *Conn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fd < 0 {
		return nil
	}
	err := unix.Close(c.fd)
	c.fd = -1
	return err
}

func (c *Conn) ioctl(req uintptr, arg unsafe.Pointer) error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.fd < 0 {
		return ErrClosed
	}
	_, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(c.fd), req, uintptr(arg))
	if e != 0 {
		return e
	}
	return nil
}

func name(dst *[ifnamsiz]byte, s string) error {
	if len(s) == 0 || len(s) >= ifnamsiz {
		return fmt.Errorf("interface name %q: %w", s, syscall.EINVAL)
	}
	copy(dst[:], s)
	return nil
}

// GetNV returns the packed list SIOCGETPFSYNCNV copies out.
func (c *Conn) GetNV(ifname string) ([]byte, error) {
	for size := firstRead; ; size *= 2 {
		var r ifreqNV
		if err := name(&r.Name, ifname); err != nil {
			return nil, err
		}
		buf := make([]byte, size)
		r.Buffer = unsafe.Pointer(&buf[0])
		r.BufLength = uint32(size)
		err := c.ioctl(SIOCGETPFSYNCNV, unsafe.Pointer(&r))
		runtime.KeepAlive(buf)
		if errors.Is(err, syscall.EFBIG) && size < maxNV {
			continue
		}
		if err != nil {
			return nil, err
		}
		if int(r.Length) > size {
			return nil, fmt.Errorf("SIOCGETPFSYNCNV: length %d exceeds the buffer (%d)", r.Length, size)
		}
		return buf[:r.Length], nil
	}
}

// SetNV passes a packed list to SIOCSETPFSYNCNV.
func (c *Conn) SetNV(ifname string, packed []byte) error {
	if len(packed) == 0 || len(packed) > maxNV {
		return fmt.Errorf("SIOCSETPFSYNCNV: %d bytes: %w", len(packed), syscall.EINVAL)
	}
	var r ifreqNV
	if err := name(&r.Name, ifname); err != nil {
		return err
	}
	buf := append([]byte(nil), packed...)
	r.Buffer = unsafe.Pointer(&buf[0])
	r.BufLength = uint32(len(buf))
	r.Length = uint32(len(buf))
	err := c.ioctl(SIOCSETPFSYNCNV, unsafe.Pointer(&r))
	runtime.KeepAlive(buf)
	return err
}

// Flags returns the interface flags (IFF_*).
func (c *Conn) Flags(ifname string) (uint32, error) {
	var r ifreqFlags
	if err := name(&r.Name, ifname); err != nil {
		return 0, err
	}
	if err := c.ioctl(SIOCGIFFLAGS, unsafe.Pointer(&r)); err != nil {
		return 0, err
	}
	return uint32(r.Flags) | uint32(r.High)<<16, nil
}

// SetFlags sets the interface flags; read them first and change only the
// bits meant to change.
func (c *Conn) SetFlags(ifname string, flags uint32) error {
	var r ifreqFlags
	if err := name(&r.Name, ifname); err != nil {
		return err
	}
	r.Flags, r.High = uint16(flags), uint16(flags>>16)
	return c.ioctl(SIOCSIFFLAGS, unsafe.Pointer(&r))
}

// DIOCGETSTATUSNV is _IOWR('D', 21, struct pfioc_nv), 24 bytes.
const DIOCGETSTATUSNV = 0xc0184415

// pfiocNV is struct pfioc_nv.
type pfiocNV struct {
	Data unsafe.Pointer
	Len  uint64 // size_t: the length of the packed list
	Size uint64 // size_t: the size of the buffer
}

var _ = [1]struct{}{}[unsafe.Sizeof(pfiocNV{})-24]

// PFStatus returns the packed list DIOCGETSTATUSNV returns, read from
// /dev/pf (which needs read access to the device, normally root).
func PFStatus() ([]byte, error) {
	fd, err := unix.Open("/dev/pf", unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	ioctl := func(nv *pfiocNV) error {
		_, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), DIOCGETSTATUSNV, uintptr(unsafe.Pointer(nv)))
		if e != 0 {
			return e
		}
		return nil
	}
	// The first call (size 0) reports the length; the list can grow
	// between the calls, so retry a few times on ENOSPC.
	for range 4 {
		var nv pfiocNV
		if err := ioctl(&nv); err != nil {
			return nil, err
		}
		if nv.Len == 0 || nv.Len > maxNV {
			return nil, fmt.Errorf("DIOCGETSTATUSNV: length %d", nv.Len)
		}
		buf := make([]byte, nv.Len+512)
		nv = pfiocNV{Data: unsafe.Pointer(&buf[0]), Size: uint64(len(buf))}
		err := ioctl(&nv)
		runtime.KeepAlive(buf)
		if errors.Is(err, syscall.ENOSPC) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if nv.Len > uint64(len(buf)) {
			return nil, fmt.Errorf("DIOCGETSTATUSNV: length %d exceeds the buffer", nv.Len)
		}
		return buf[:nv.Len], nil
	}
	return nil, fmt.Errorf("DIOCGETSTATUSNV: %w", syscall.ENOSPC)
}
