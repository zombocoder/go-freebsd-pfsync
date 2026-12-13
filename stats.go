package pfsync

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zombocoder/go-freebsd-pfsync/internal/abi"
)

// ScopeVNET is the scope of pfsync's counters: net.pfsync.stats counts
// every pfsync packet of the calling process's VNET; the kernel keeps no
// per-interface counters.
const ScopeVNET = "vnet"

// Statistics are pfsync's counters (net.pfsync.stats) exactly as the
// kernel exposes them.
type Statistics struct {
	// Scope is ScopeVNET.
	Scope string `json:"scope"`
	// Counters by name: the scalars of struct pfsyncstats (ipackets,
	// badver, opackets, ...), then the packets per message action as
	// "in.<action>" and "out.<action>" (in.ins_1400, out.upd_c, ...).
	// A counter the running kernel lacks is absent, not zero.
	Counters map[string]uint64 `json:"counters"`
	// Names lists the counters in the kernel's order.
	Names []string `json:"names"`
	// Actions is the kernel's PFSYNC_ACT_MAX (15 on 14.x, 17 on 15.x).
	Actions int `json:"actions"`
	// Epoch identifies the counters' life: the counters started from
	// zero then (the VNET's creation or boot), unless reset since.
	Epoch string `json:"epoch"`
	// CollectedAt carries a monotonic clock reading while in memory.
	CollectedAt time.Time `json:"collected_at"`
}

// Settings are pfsync's VNET-wide tunables; the library reads but never
// changes them.
type Settings struct {
	// CarpDemotionFactor is added to the CARP demotion while a bulk
	// update is pending (net.pfsync.carp_demotion_factor).
	CarpDemotionFactor int64 `json:"carp_demotion_factor"`
	// DeferDelay is how long a deferred packet waits for the peer's
	// acknowledgement (net.pfsync.defer_delay).
	DeferDelay time.Duration `json:"defer_delay"`
	// Buckets is the boot-time number of hash buckets
	// (net.pfsync.pfsync_buckets).
	Buckets uint64 `json:"buckets"`
}

// Statistics reads pfsync's counters. It needs no privilege.
func (c *Client) Statistics(ctx context.Context) (Statistics, error) {
	done, err := c.use()
	if err != nil {
		return Statistics{}, opErr("statistics", "", err)
	}
	defer done()
	st, err := c.statistics(ctx)
	if err != nil {
		return Statistics{}, opErr("statistics", "", err)
	}
	return st, nil
}

func (c *Client) statistics(ctx context.Context) (Statistics, error) {
	if _, err := c.ready(ctx); err != nil {
		return Statistics{}, err
	}
	raw, err := c.b.stats(ctx)
	if err != nil {
		return Statistics{}, err
	}
	set, err := c.b.settings(ctx)
	if err != nil {
		return Statistics{}, err
	}
	d, err := abi.DecodeStats(raw)
	if err != nil {
		return Statistics{}, fmt.Errorf("%w: %v", ErrABI, err)
	}
	st := Statistics{
		Scope:       ScopeVNET,
		Counters:    make(map[string]uint64, len(d.Counters)),
		Names:       make([]string, 0, len(d.Counters)),
		Actions:     d.Actions,
		Epoch:       "boot " + set.BootTime.Format(time.RFC3339Nano),
		CollectedAt: c.now(),
	}
	for _, n := range d.Counters {
		st.Counters[n.Name] = n.Value
		st.Names = append(st.Names, n.Name)
	}
	return st, nil
}

// Settings reads pfsync's tunables. It needs no privilege.
func (c *Client) Settings(ctx context.Context) (Settings, error) {
	done, err := c.use()
	if err != nil {
		return Settings{}, opErr("settings", "", err)
	}
	defer done()
	if _, err := c.ready(ctx); err != nil {
		return Settings{}, opErr("settings", "", err)
	}
	s, err := c.b.settings(ctx)
	if err != nil {
		return Settings{}, opErr("settings", "", err)
	}
	return Settings{
		CarpDemotionFactor: s.CarpDemotionFactor,
		DeferDelay:         time.Duration(s.DeferDelayMS) * time.Millisecond,
		Buckets:            s.Buckets,
	}, nil
}

// Delta is the change of the counters between two samples.
type Delta struct {
	// Interval between the samples (monotonic when both are in memory).
	Interval time.Duration `json:"interval"`
	// Reset: the counters restarted (another epoch, a different layout,
	// or a counter went down, as `netstat -s -p pfsync -z` does). The
	// baseline is cur and Increase is empty.
	Reset  bool   `json:"reset"`
	Reason string `json:"reason,omitempty"`
	// Increase by counter, only counters that grew.
	Increase map[string]uint64 `json:"increase,omitempty"`
}

// Diff compares two samples of the same VNET, prev taken first.
func Diff(prev, cur Statistics) Delta {
	d := Delta{Interval: cur.CollectedAt.Sub(prev.CollectedAt)}
	reset := func(why string) Delta {
		d.Reset, d.Reason, d.Increase = true, why, nil
		return d
	}
	switch {
	case prev.Epoch != cur.Epoch:
		return reset(fmt.Sprintf("epoch changed (%s -> %s)", prev.Epoch, cur.Epoch))
	case prev.Actions != cur.Actions:
		return reset(fmt.Sprintf("layout changed (%d -> %d actions)", prev.Actions, cur.Actions))
	case d.Interval < 0:
		return reset("samples out of order")
	}
	for _, n := range cur.Names {
		p, ok := prev.Counters[n]
		v := cur.Counters[n]
		switch {
		case !ok:
		case v < p:
			return reset(fmt.Sprintf("%s went down (%d -> %d): counters reset", n, p, v))
		case v > p:
			if d.Increase == nil {
				d.Increase = map[string]uint64{}
			}
			d.Increase[n] = v - p
		}
	}
	return d
}

// Problem is an error counter that grew.
type Problem struct {
	Counter  string `json:"counter"`
	Increase uint64 `json:"increase"`
	Meaning  string `json:"meaning"`
}

// problemCounters are the counters that only grow on errors, with what
// they mean (sys/netpfil/pf/if_pfsync.c, pfsync_input and output).
// "stale" is left out: concurrent updates from both nodes produce it in
// normal operation.
var problemCounters = map[string]string{
	"badif":    "a pfsync packet arrived on an interface other than the sync device",
	"badttl":   "a pfsync packet with a TTL other than 255: it crossed a router",
	"hdrops":   "a pfsync packet too short for its header",
	"badver":   "a pfsync packet with another protocol header version (not the message version)",
	"badact":   "a pfsync message this kernel cannot decode: the peer sends a newer message version",
	"badlen":   "a pfsync packet or message of the wrong length",
	"badauth":  "a pfsync packet failed authentication",
	"badval":   "a pfsync message with invalid values",
	"badstate": "a replicated state could not be inserted or found",
	"onomem":   "no memory for an outgoing pfsync packet",
	"oerrors":  "sending a pfsync packet failed",
}

// Problems lists the error counters that grew, by counter name.
func (d Delta) Problems() []Problem {
	var out []Problem
	for n, inc := range d.Increase {
		if m, ok := problemCounters[n]; ok {
			out = append(out, Problem{Counter: n, Increase: inc, Meaning: m})
		}
	}
	slices.SortFunc(out, func(a, b Problem) int { return strings.Compare(a.Counter, b.Counter) })
	return out
}
