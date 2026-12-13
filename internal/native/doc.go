// Package native issues the interface ioctls pfsync(4) is managed with,
// in pure Go: SIOCGETPFSYNCNV, SIOCSETPFSYNCNV, SIOCIFCREATE2,
// SIOCIFDESTROY, SIOCGIFFLAGS and SIOCSIFFLAGS. It is implemented on
// 64-bit FreeBSD.
package native

import "errors"

// ErrClosed: the socket was closed.
var ErrClosed = errors.New("pfsync native: closed")
