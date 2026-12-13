package pfsync

import (
	"context"
	"errors"
	"fmt"
	"net"
	"syscall"
	"time"
)

// Health is a readiness verdict.
type Health string

// Health values, from best to worst: a verdict is the worst of its
// evidence, and Unknown only when nothing worse than Ready was seen.
const (
	HealthReady       Health = "ready"
	HealthUnknown     Health = "unknown"
	HealthDegraded    Health = "degraded"
	HealthUnavailable Health = "unavailable"
)

func (h Health) rank() int {
	switch h {
	case HealthReady:
		return 0
	case HealthUnknown:
		return 1
	case HealthDegraded:
		return 2
	default:
		return 3
	}
}

// BulkState is what is known of the bulk update (the full state table a
// node requests from its peer after a configuration with a sync device).
type BulkState string

// Bulk update states. The kernel sets the same flag when a bulk update
// completes and when it gives up after 12 tries (about a minute), so
// BulkIdle does not mean the table arrived.
const (
	BulkUnknown BulkState = "unknown"
	BulkPending BulkState = "pending" // requested, CARP demoted meanwhile
	BulkIdle    BulkState = "idle"    // none pending: completed or given up
)

// Evidence is one observation behind a verdict.
type Evidence struct {
	// Source is what was read: "pf", "pfsync", "interface",
	// "sync-device", "bulk", "peer".
	Source string `json:"source"`
	// Condition is what was checked; Observation what was seen.
	Condition   string `json:"condition"`
	Observation string `json:"observation"`
	Health      Health `json:"health"`
	// Confidence: "observed" (read from the kernel) or "none" (not
	// observable from this node).
	Confidence string    `json:"confidence"`
	At         time.Time `json:"at"`
}

// Readiness is the local readiness of a pfsync interface, with the
// evidence for it.
type Readiness struct {
	Status Status `json:"status"`
	// Local is this node's readiness to replicate: pf running, the
	// interface up with a sync device that is up and has a link, no bulk
	// update pending.
	Local Health `json:"local"`
	// Peer is always HealthUnknown: an idle link proves nothing and sent
	// packets do not prove they arrived. Only the peer's own report, or
	// a test through both nodes, can establish it.
	Peer Health `json:"peer"`
	// LinkUp: the sync device is up and running; nil without one.
	LinkUp *bool `json:"link_up,omitempty"`
	// PFEnabled: pf is running; nil when pf's status was not readable
	// (it needs read access to /dev/pf).
	PFEnabled  *bool      `json:"pf_enabled,omitempty"`
	Bulk       BulkState  `json:"bulk"`
	Evidence   []Evidence `json:"evidence"`
	ObservedAt time.Time  `json:"observed_at"`
}

// Readiness evaluates the local readiness of a pfsync interface ("" is
// DefaultInterface). Without read access to /dev/pf, pf's state is
// unknown and so is the verdict at best. Counter-based problems need two
// samples: see Watch and Diff.
func (c *Client) Readiness(ctx context.Context, name string) (Readiness, error) {
	if name == "" {
		name = DefaultInterface
	}
	done, err := c.use()
	if err != nil {
		return Readiness{}, opErr("readiness", name, err)
	}
	defer done()
	r, err := c.readiness(ctx, name)
	if err != nil {
		return Readiness{}, opErr("readiness", name, err)
	}
	return r, nil
}

func (c *Client) readiness(ctx context.Context, name string) (Readiness, error) {
	if _, err := c.ready(ctx); err != nil {
		return Readiness{}, err
	}
	ifs, err := c.b.interfaces()
	if err != nil {
		return Readiness{}, err
	}
	i, ok := findIface(ifs, name)
	if !ok {
		return Readiness{}, fmt.Errorf("%w: no interface %s", ErrNotFound, name)
	}
	st, err := c.status(i, ifs)
	if err != nil {
		return Readiness{}, err
	}
	now := c.now()
	r := Readiness{Status: st, Peer: HealthUnknown, Bulk: BulkUnknown, ObservedAt: now}
	add := func(src, cond, obs string, h Health) {
		conf := "observed"
		if h == HealthUnknown {
			conf = "none"
		}
		r.Evidence = append(r.Evidence, Evidence{Source: src, Condition: cond, Observation: obs, Health: h, Confidence: conf, At: now})
	}

	pf, err := c.b.pfStatus()
	switch {
	case err == nil:
		r.PFEnabled = &pf.Running
		if pf.Running {
			add("pf", "pf is running", fmt.Sprintf("running, %d states", pf.States), HealthReady)
		} else {
			add("pf", "pf is running", "pf is disabled: no states are created to replicate", HealthUnavailable)
		}
	case errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM):
		add("pf", "pf is running", "not readable: pf's status needs read access to /dev/pf", HealthUnknown)
	default:
		add("pf", "pf is running", "not readable: "+err.Error(), HealthUnknown)
	}

	if st.Enabled {
		add("interface", name+" is up", "up", HealthReady)
	} else {
		add("interface", name+" is up", "down: pfsync neither sends nor processes updates", HealthUnavailable)
	}

	switch dev, found := findIface(ifs, st.SyncDevice); {
	case st.SyncDevice == "":
		add("sync-device", "a sync device is set", "none: nothing is sent or received", HealthUnavailable)
	case !found:
		add("sync-device", st.SyncDevice+" exists", "missing", HealthUnavailable)
	case dev.Flags&net.FlagUp == 0:
		down := false
		r.LinkUp = &down
		add("sync-device", st.SyncDevice+" is up", "administratively down", HealthUnavailable)
	case dev.Flags&net.FlagRunning == 0:
		down := false
		r.LinkUp = &down
		add("sync-device", st.SyncDevice+" has a link", "up but not running (no link)", HealthDegraded)
	default:
		up := true
		r.LinkUp = &up
		add("sync-device", st.SyncDevice+" is up with a link", "up, running", HealthReady)
	}

	if st.SyncDevice != "" {
		if st.SyncOK {
			r.Bulk = BulkIdle
			add("bulk", "no bulk update pending", "none pending (completed or given up; the kernel does not say which)", HealthReady)
		} else {
			r.Bulk = BulkPending
			add("bulk", "no bulk update pending", "pending: the CARP demotion is raised until it completes or the kernel gives up", HealthDegraded)
		}
	}

	add("peer", "the peer is replicating", "not observable from this node", HealthUnknown)

	r.Local = HealthReady
	for _, e := range r.Evidence {
		if e.Source != "peer" && e.Health.rank() > r.Local.rank() {
			r.Local = e.Health
		}
	}
	return r, nil
}
