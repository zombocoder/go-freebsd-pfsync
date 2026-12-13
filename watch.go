package pfsync

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"
)

// EventKind is the kind of an Event.
type EventKind string

// Event kinds.
const (
	// EventSnapshot: the full current state, first and after an error
	// (polling is not a lossless history: anything between is lost).
	EventSnapshot EventKind = "snapshot"
	// EventConfig: the interface's configuration or up/down changed.
	EventConfig EventKind = "config"
	// EventLink: the sync device went up or down, or lost or got a link.
	EventLink EventKind = "link"
	// EventBulk: a bulk update started or ended.
	EventBulk EventKind = "bulk"
	// EventProblem: error counters grew (badver: a version mismatch).
	EventProblem EventKind = "problem"
	// EventReset: the counters restarted; rates start a new baseline.
	EventReset EventKind = "reset"
	// EventError: reading failed; the next success sends a snapshot.
	EventError EventKind = "error"
)

// Event is one change seen by a Watcher.
type Event struct {
	Kind      EventKind `json:"kind"`
	Interface string    `json:"interface"`
	// Status is the interface after the change (snapshot, config, link,
	// bulk).
	Status *Status `json:"status,omitempty"`
	// Changes describes a config change ("maxupd 128 -> 64", ...).
	Changes []string `json:"changes,omitempty"`
	// Link is the sync device's state for EventLink: "up", "no-link",
	// "down", "missing", "none".
	Link string `json:"link,omitempty"`
	// Bulk is the new bulk state for EventBulk.
	Bulk BulkState `json:"bulk,omitempty"`
	// Delta is the counter change behind EventProblem and EventReset.
	Delta    *Delta    `json:"delta,omitempty"`
	Problems []Problem `json:"problems,omitempty"`
	Error    string    `json:"error,omitempty"`
	At       time.Time `json:"at"`
}

// WatchOptions configure Watch.
type WatchOptions struct {
	// Interface defaults to DefaultInterface.
	Interface string
	// PollInterval defaults to 2s; at least 100ms.
	PollInterval time.Duration
	// Buffer is the event channel's capacity (default 16). A slow reader
	// delays polling; nothing is dropped.
	Buffer int
}

// Watcher delivers events until Close or the context ends.
type Watcher struct {
	events chan Event
	cancel context.CancelFunc
	done   chan struct{}
}

// Events returns the channel of events; it is closed when the watcher
// stops.
func (w *Watcher) Events() <-chan Event { return w.events }

// Close stops the watcher and waits for it.
func (w *Watcher) Close() {
	w.cancel()
	<-w.done
}

// Watch polls a pfsync interface and its counters and reports changes.
// pfsync has no change notification, so polling it is.
func (c *Client) Watch(ctx context.Context, opts WatchOptions) (*Watcher, error) {
	if opts.Interface == "" {
		opts.Interface = DefaultInterface
	}
	if opts.PollInterval == 0 {
		opts.PollInterval = 2 * time.Second
	}
	if opts.PollInterval < 100*time.Millisecond {
		return nil, opErr("watch", opts.Interface, errors.Join(ErrInvalid, errors.New("poll interval below 100ms")))
	}
	if opts.Buffer <= 0 {
		opts.Buffer = 16
	}
	first, err := c.sample(ctx, opts.Interface)
	if err != nil {
		return nil, opErr("watch", opts.Interface, err)
	}
	ctx, cancel := context.WithCancel(ctx)
	w := &Watcher{events: make(chan Event, opts.Buffer), cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(w.done)
		defer close(w.events)
		defer cancel()
		c.watchLoop(ctx, w, opts, first)
	}()
	return w, nil
}

// sample is one poll: the interface, its sync device's link, counters.
type sample struct {
	st    Status
	link  string
	stats Statistics
}

func (c *Client) sample(ctx context.Context, name string) (sample, error) {
	done, err := c.use()
	if err != nil {
		return sample{}, err
	}
	defer done()
	if _, err := c.ready(ctx); err != nil {
		return sample{}, err
	}
	ifs, err := c.b.interfaces()
	if err != nil {
		return sample{}, err
	}
	i, ok := findIface(ifs, name)
	if !ok {
		return sample{}, fmt.Errorf("%w: no interface %s", ErrNotFound, name)
	}
	st, err := c.status(i, ifs)
	if err != nil {
		return sample{}, err
	}
	stats, err := c.statistics(ctx)
	if err != nil {
		return sample{}, err
	}
	return sample{st: st, link: linkState(ifs, st.SyncDevice), stats: stats}, nil
}

func linkState(ifs []iface, dev string) string {
	if dev == "" {
		return "none"
	}
	i, ok := findIface(ifs, dev)
	switch {
	case !ok:
		return "missing"
	case i.Flags&net.FlagUp == 0:
		return "down"
	case i.Flags&net.FlagRunning == 0:
		return "no-link"
	}
	return "up"
}

func (c *Client) watchLoop(ctx context.Context, w *Watcher, opts WatchOptions, prev sample) {
	send := func(e Event) bool {
		e.Interface = opts.Interface
		e.At = c.now()
		select {
		case w.events <- e:
			return true
		case <-ctx.Done():
			return false
		}
	}
	snap := func(s sample) bool {
		st := s.st
		return send(Event{Kind: EventSnapshot, Status: &st, Link: s.link, Bulk: bulkOf(st)})
	}
	if !snap(prev) {
		return
	}
	tick := time.NewTicker(opts.PollInterval)
	defer tick.Stop()
	failed := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		cur, err := c.sample(ctx, opts.Interface)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			failed = true
			if !send(Event{Kind: EventError, Error: err.Error()}) {
				return
			}
			continue
		}
		if failed {
			failed = false
			prev = cur
			if !snap(cur) {
				return
			}
			continue
		}
		for _, e := range changes(prev, cur) {
			if !send(e) {
				return
			}
		}
		prev = cur
	}
}

func bulkOf(s Status) BulkState {
	switch {
	case s.SyncDevice == "":
		return BulkUnknown
	case s.SyncOK:
		return BulkIdle
	}
	return BulkPending
}

// changes turns two samples into events.
func changes(prev, cur sample) []Event {
	var out []Event
	st := cur.st
	var ch []string
	add := func(name string, a, b any) {
		if fmt.Sprint(a) != fmt.Sprint(b) {
			ch = append(ch, fmt.Sprintf("%s %v -> %v", name, a, b))
		}
	}
	p := prev.st
	add("enabled", p.Enabled, st.Enabled)
	add("syncdev", quoteEmpty(p.SyncDevice), quoteEmpty(st.SyncDevice))
	add("syncpeer", p.SyncPeer, st.SyncPeer)
	add("maxupd", p.MaxUpdates, st.MaxUpdates)
	add("defer", p.Defer, st.Defer)
	add("version", p.Version, st.Version)
	if len(ch) > 0 {
		out = append(out, Event{Kind: EventConfig, Status: &st, Changes: ch})
	}
	if prev.link != cur.link {
		out = append(out, Event{Kind: EventLink, Status: &st, Link: cur.link})
	}
	if b := bulkOf(st); b != bulkOf(p) {
		out = append(out, Event{Kind: EventBulk, Status: &st, Bulk: b})
	}
	d := Diff(prev.stats, cur.stats)
	switch {
	case d.Reset:
		out = append(out, Event{Kind: EventReset, Delta: &d})
	case len(d.Problems()) > 0:
		out = append(out, Event{Kind: EventProblem, Delta: &d, Problems: d.Problems()})
	}
	return out
}

func quoteEmpty(s string) string {
	if s == "" {
		return `""`
	}
	return s
}
