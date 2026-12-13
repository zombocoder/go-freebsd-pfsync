package abi

import (
	"encoding/binary"
	"fmt"

	"github.com/zombocoder/go-freebsd-pfsync/internal/nvlist"
)

// StatNames are the scalar counters of struct pfsyncstats, in order
// (sys/net/if_pfsync.h, identical in 14.5 and 15.1).
var StatNames = []string{
	"ipackets",  // total input packets, IPv4
	"ipackets6", // total input packets, IPv6
	"badif",     // not the right interface
	"badttl",    // TTL is not PFSYNC_DFLTTL
	"hdrops",    // packets shorter than the header
	"badver",    // bad (incl. unsupported) version
	"badact",    // bad action
	"badlen",    // data length does not match
	"badauth",   // bad authentication
	"stale",     // stale state
	"badval",    // bad values
	"badstate",  // insert/lookup failed
	"opackets",  // total output packets, IPv4
	"opackets6", // total output packets, IPv6
	"onomem",    // no memory for an mbuf
	"oerrors",   // ip output error
}

// ActionNames name pfsyncs_iacts/oacts by index (PFSYNC_ACT_*). 14.x has
// the first 15, 15.x all 17.
var ActionNames = []string{
	"clr", "ins_1301", "ins_ack", "upd_1301", "upd_c", "upd_req", "del", "del_c",
	"ins_f", "del_f", "bus", "tdb", "eof", "ins_1400", "upd_1400", "ins_1500", "upd_1500",
}

// Stats is net.pfsync.stats decoded.
type Stats struct {
	Counters []NamedCounter // scalars, then in.<action>, then out.<action>
	Actions  int            // PFSYNC_ACT_MAX of the running kernel
}

// NamedCounter is one counter.
type NamedCounter struct {
	Name  string
	Value uint64
}

// DecodeStats decodes struct pfsyncstats: 16 u64 counters, then two
// arrays of PFSYNC_ACT_MAX u64. The action count follows from the size,
// so a kernel with more actions decodes too (named act<N>).
func DecodeStats(b []byte) (Stats, error) {
	n := len(b) / 8
	if len(b)%8 != 0 || n < len(StatNames)+2 || (n-len(StatNames))%2 != 0 {
		return Stats{}, fmt.Errorf("%w: net.pfsync.stats is %d bytes", ErrMalformed, len(b))
	}
	acts := (n - len(StatNames)) / 2
	if acts > 64 {
		return Stats{}, fmt.Errorf("%w: %d actions", ErrMalformed, acts)
	}
	s := Stats{Actions: acts, Counters: make([]NamedCounter, 0, n)}
	v := func(i int) uint64 { return binary.NativeEndian.Uint64(b[8*i:]) }
	for i, name := range StatNames {
		s.Counters = append(s.Counters, NamedCounter{name, v(i)})
	}
	for dir, prefix := range []string{"in.", "out."} {
		for a := range acts {
			name := fmt.Sprintf("act%d", a)
			if a < len(ActionNames) {
				name = ActionNames[a]
			}
			s.Counters = append(s.Counters, NamedCounter{prefix + name, v(len(StatNames) + dir*acts + a)})
		}
	}
	return s, nil
}

// PFStatus is the part of DIOCGETSTATUSNV this package uses.
type PFStatus struct {
	Running  bool
	States   uint64
	HostID   uint64
	Checksum []byte // the ruleset's MD5 (pfctl -si -v "Checksum"); nil when absent
}

// DecodePFStatus reads pf_getstatus's list ("running", "states",
// "hostid"; the same keys in 14.5 and 15.1).
func DecodePFStatus(l *nvlist.List) (PFStatus, error) {
	var s PFStatus
	var ok bool
	if s.Running, ok = l.Bool("running"); !ok {
		return s, fmt.Errorf("%w: pf status without running", ErrMalformed)
	}
	if s.States, ok = l.Number("states"); !ok {
		return s, fmt.Errorf("%w: pf status without states", ErrMalformed)
	}
	s.HostID, _ = l.Number("hostid")
	if b, ok := l.Binary("chksum"); ok {
		if len(b) != 16 {
			return s, fmt.Errorf("%w: pf checksum of %d bytes", ErrMalformed, len(b))
		}
		s.Checksum = b
	}
	return s, nil
}
