package pfsync

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Ensure brings a pfsync interface to cfg: it creates it when missing
// (with opts.Create), writes the configuration once when it differs,
// reads it back, and brings the interface up or down. Fields cfg leaves
// nil are kept. Nothing is written when nothing differs.
//
// A configuration write while a sync device is or will be set makes the
// kernel request a full state table from the peer and, until it arrives
// or the kernel gives up (about a minute), add
// net.pfsync.carp_demotion_factor to the CARP demotion; on a CARP master
// that can cause a failover. Such plans, and disabling a configured
// interface, need opts.AllowDisruption; Result.Disruptive says whether a
// plan is one.
//
// On failure, an interface Ensure created is destroyed; a configuration
// already written is left in place (writing the old one back would
// start another bulk update) and its step says how to recover.
func (c *Client) Ensure(ctx context.Context, cfg Config, opts EnsureOptions) (Result, error) {
	done, err := c.use()
	if err != nil {
		return Result{}, err
	}
	defer done()
	c.mu.Lock()
	defer c.mu.Unlock()
	p, err := c.plan(ctx, cfg, opts.Create)
	res := Result{Interface: p.name, DryRun: opts.DryRun, Steps: []Step{}, Warnings: p.warnings}
	if err != nil {
		return res, opErr("ensure", p.name, err)
	}
	if !p.exists {
		res.Steps = append(res.Steps, Step{Op: OpCreate, Status: StepPlanned})
	}
	if p.configure() {
		res.Steps = append(res.Steps, Step{Op: OpConfigure, Changes: p.changes, Status: StepPlanned})
	}
	switch {
	case p.enable():
		res.Steps = append(res.Steps, Step{Op: OpEnable, Status: StepPlanned})
	case p.disable():
		res.Steps = append(res.Steps, Step{Op: OpDisable, Status: StepPlanned})
	}
	res.Disruptive = p.disruptive()
	if opts.DryRun || len(res.Steps) == 0 {
		return res, nil
	}
	if res.Disruptive && !opts.AllowDisruption {
		return res, opErr("ensure", p.name, fmt.Errorf("%w: the change interrupts replication (a bulk update, which demotes CARP until it ends, or stopping pfsync); it needs AllowDisruption", ErrConflict))
	}
	return c.run(ctx, &res, &p)
}

func (c *Client) run(ctx context.Context, res *Result, p *plan) (Result, error) {
	var failure error
	created := false
	fail := func(i int, st StepStatus, err error) {
		res.Steps[i].Status = st
		res.Steps[i].Error = err.Error()
		failure = err
		for j := i + 1; j < len(res.Steps); j++ {
			res.Steps[j].Status = StepSkipped
		}
	}
	for i := range res.Steps {
		if err := ctx.Err(); err != nil {
			fail(i, StepSkipped, err)
			break
		}
		s := &res.Steps[i]
		switch s.Op {
		case OpCreate:
			got, err := c.b.create(p.name)
			if err != nil {
				fail(i, StepFailed, err)
				break
			}
			res.Changed = true
			if got != p.name {
				derr := c.b.destroy(got)
				st := StepRolledBack
				if derr != nil {
					st = StepRollbackFailed
				}
				fail(i, st, errors.Join(fmt.Errorf("%w: the kernel created %q", ErrABI, got), derr))
				break
			}
			created = true
			s.Status = StepApplied
		case OpConfigure:
			st, err := c.configure(p)
			s.Status = st
			if st != StepApplied {
				res.Changed = res.Changed || st == StepPartial || st == StepIndeterminate
				if st == StepPartial {
					s.Recovery = "the kernel applied part of the configuration; read it with Get and run Ensure again"
				}
				fail(i, st, err)
				break
			}
			res.Changed = true
		case OpEnable, OpDisable:
			if err := c.setUp(p.name, s.Op == OpEnable); err != nil {
				fail(i, StepFailed, err)
				break
			}
			res.Changed = true
			s.Status = StepApplied
		}
		if failure != nil {
			break
		}
	}
	if failure == nil {
		return *res, nil
	}
	// Compensate: destroy what this call created; leave a written
	// configuration in place.
	for i := range res.Steps {
		s := &res.Steps[i]
		if s.Op == OpConfigure && s.Status == StepApplied {
			s.Status = StepNotRolledBack
			if !created {
				s.Recovery = "the configuration stays written: restoring it would start another bulk update"
			}
		}
	}
	if created {
		for i := range res.Steps {
			s := &res.Steps[i]
			if s.Op != OpCreate {
				continue
			}
			if err := c.b.destroy(p.name); err != nil {
				s.Status = StepRollbackFailed
				s.Error = err.Error()
				s.Recovery = fmt.Sprintf("destroy %s by hand (ifconfig %s destroy)", p.name, p.name)
			} else {
				// Everything done since went with the interface.
				for j := range res.Steps {
					switch res.Steps[j].Status {
					case StepApplied, StepNotRolledBack, StepPartial, StepIndeterminate:
						res.Steps[j].Status = StepRolledBack
						res.Steps[j].Recovery = ""
					}
				}
				s.Status = StepRolledBack
			}
		}
	}
	err := failure
	if res.Changed && !allRolledBack(res.Steps) {
		err = errors.Join(ErrPartialApply, failure)
	}
	return *res, opErr("ensure", p.name, err)
}

func allRolledBack(steps []Step) bool {
	for _, s := range steps {
		switch s.Status {
		case StepApplied, StepNotRolledBack, StepRollbackFailed, StepPartial, StepIndeterminate:
			return false
		}
	}
	return true
}

// configure writes p.want and reads it back.
func (c *Client) configure(p *plan) (StepStatus, error) {
	werr := c.b.set(p.name, p.want)
	got, rerr := c.b.get(p.name)
	switch {
	case werr != nil && rerr != nil:
		return StepIndeterminate, errors.Join(werr, fmt.Errorf("%w: read back: %v", ErrIndeterminate, rerr))
	case werr != nil:
		// pfsync_kstatus_to_softc can fail after changing some fields
		// (multicast setup); the read-back says whether it did.
		if len(diff(p.cur, got)) == 0 {
			return StepFailed, werr
		}
		return StepPartial, werr
	case rerr != nil:
		return StepIndeterminate, fmt.Errorf("%w: written, but the read-back failed: %v", ErrIndeterminate, rerr)
	}
	if d := diff(got, p.want); len(d) > 0 {
		// The kernel ignores parts it cannot convert (an IPv6 peer whose
		// scope it rejects) and applies the rest.
		st := StepPartial
		if len(diff(p.cur, got)) == 0 {
			st = StepFailed
		}
		return st, fmt.Errorf("%w: the kernel did not apply (holds -> wanted): %s", ErrInvalid, strings.Join(d, ", "))
	}
	return StepApplied, nil
}

func (c *Client) setUp(name string, up bool) error {
	f, err := c.b.flags(name)
	if err != nil {
		return err
	}
	if up {
		f |= iffUp
	} else {
		f &^= iffUp
	}
	if err := c.b.setFlags(name, f); err != nil {
		return err
	}
	got, err := c.b.flags(name)
	if err != nil {
		return fmt.Errorf("%w: read back: %v", ErrIndeterminate, err)
	}
	if (got&iffUp != 0) != up {
		return fmt.Errorf("%w: the interface flags did not change", ErrIndeterminate)
	}
	return nil
}
