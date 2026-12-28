package podmanrt

import (
	"context"
	"errors"
)

// An older lever could put the subscription token in an agent's container,
// where it stays, running or not, until the container is removed. The record
// says so (OldLLMAuth) until then.

const oldTokenMode = "subscription"

// OldTokenAgents names the agents whose container may still hold the token.
func (r *Runtime) OldTokenAgents() ([]string, error) {
	f, err := r.c.Store.Load()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, rec := range f.Agents {
		if rec.OldLLMAuth != "" {
			out = append(out, rec.Name)
		}
	}
	return out, nil
}

// SweepOldToken removes the containers that hold the token and do not run,
// and names the agents that still hold it: they lose it at their next start,
// suspend or stop.
func (r *Runtime) SweepOldToken(ctx context.Context) ([]string, error) {
	names, err := r.OldTokenAgents()
	if err != nil {
		return nil, err
	}
	var errs error
	for _, n := range names {
		errs = errors.Join(errs, r.sweepOldToken(ctx, n))
	}
	left, err := r.OldTokenAgents()
	return left, errors.Join(errs, err)
}

func (r *Runtime) sweepOldToken(ctx context.Context, agent string) error {
	unlock, err := r.lockAgent(ctx, agent)
	if err != nil {
		return err
	}
	defer unlock()
	row, err := r.containerByName(ctx, agent)
	if err != nil {
		return err
	}
	if r.ours(row) {
		if row.State != "exited" && row.State != "created" {
			return nil
		}
		if _, err := r.podman(ctx, rmTimeout, agent, "rm", row.ID); err != nil && !noSuchContainer(err) {
			return err
		}
	}
	return r.oldTokenGone(agent)
}

// oldTokenGone records that agent's old container is gone. The caller holds
// agent's lock.
func (r *Runtime) oldTokenGone(agent string) error {
	rec, ok, err := r.Record(agent)
	if err != nil || !ok || rec.OldLLMAuth == "" {
		return err
	}
	_, err = r.c.Store.Change(agent, func(rec *Record) error {
		rec.OldLLMAuth = ""
		return nil
	})
	return err
}
