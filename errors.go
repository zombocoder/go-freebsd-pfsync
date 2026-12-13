package pfsync

import (
	"errors"
	"syscall"

	"github.com/zombocoder/go-freebsd-pfsync/internal/abi"
	"github.com/zombocoder/go-freebsd-pfsync/internal/native"
	"github.com/zombocoder/go-freebsd-pfsync/internal/nvlist"
)

// Sentinel errors. Errors from this package match them with errors.Is;
// errors the kernel produced also match their syscall.Errno.
var (
	// ErrUnsupported: the platform or kernel lacks the feature (pf(4)
	// or pfsync(4) not loaded, an unsupported message version).
	ErrUnsupported = errors.New("pfsync: unsupported")
	// ErrNotFound: no such interface.
	ErrNotFound = errors.New("pfsync: not found")
	// ErrPermission: the caller lacks the privilege (PRIV_NETINET_PF,
	// PRIV_NET_IFCREATE).
	ErrPermission = errors.New("pfsync: permission denied")
	// ErrInvalid: the input was rejected before or by the kernel.
	ErrInvalid = errors.New("pfsync: invalid argument")
	// ErrConflict: the request conflicts with the system's state (the
	// interface exists, a change needs AllowDisruption).
	ErrConflict = errors.New("pfsync: conflict")
	// ErrBusy: a transient kernel condition.
	ErrBusy = errors.New("pfsync: busy")
	// ErrABI: a kernel reply did not have the expected shape.
	ErrABI = errors.New("pfsync: unexpected kernel ABI")
	// ErrPartialApply: a change stopped after changing something; the
	// result says what.
	ErrPartialApply = errors.New("pfsync: partially applied")
	// ErrIndeterminate: a change's outcome is unknown; read the state
	// before trying again.
	ErrIndeterminate = errors.New("pfsync: outcome indeterminate")
	// ErrClosed: the client was closed.
	ErrClosed = errors.New("pfsync: client closed")
)

// OpError describes a failed operation.
type OpError struct {
	Op       string // "get", "configure", "create", ...
	Resource string // interface
	Err      error
}

// Error formats the operation, resource and cause.
func (e *OpError) Error() string {
	s := "pfsync: " + e.Op
	if e.Resource != "" {
		s += " " + e.Resource
	}
	return s + ": " + e.Err.Error()
}

// Unwrap returns the sentinel for the cause and the cause itself.
func (e *OpError) Unwrap() []error {
	if s := sentinelOf(e.Err); s != nil {
		return []error{s, e.Err}
	}
	return []error{e.Err}
}

func opErr(op, resource string, err error) error {
	if err == nil {
		return nil
	}
	return &OpError{Op: op, Resource: resource, Err: err}
}

// sentinelOf maps a lower-level cause to a sentinel; nil when there is
// none or err already matches it.
func sentinelOf(err error) error {
	s := mapCause(err)
	if s == nil || errors.Is(err, s) {
		return nil
	}
	return s
}

func mapCause(err error) error {
	var errno syscall.Errno
	switch {
	case errors.Is(err, nvlist.ErrMalformed), errors.Is(err, abi.ErrMalformed):
		return ErrABI
	case errors.Is(err, native.ErrClosed):
		return ErrClosed
	case errors.As(err, &errno):
		switch errno {
		case syscall.EPERM, syscall.EACCES:
			return ErrPermission
		case syscall.ENXIO, syscall.ENOENT, syscall.ESRCH:
			return ErrNotFound
		case syscall.EINVAL, syscall.ERANGE, syscall.ENAMETOOLONG:
			return ErrInvalid
		case syscall.EEXIST:
			return ErrConflict
		case syscall.EBUSY, syscall.EAGAIN, syscall.ENOBUFS, syscall.ENOMEM:
			return ErrBusy
		case syscall.ENOTTY, syscall.EOPNOTSUPP, syscall.EAFNOSUPPORT:
			return ErrUnsupported
		}
	}
	return nil
}
