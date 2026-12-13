//go:build !freebsd

package pfsync

import "fmt"

func newNative() (backend, error) {
	return nil, fmt.Errorf("%w: pfsync(4) needs FreeBSD", ErrUnsupported)
}
