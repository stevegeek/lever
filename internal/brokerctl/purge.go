package brokerctl

import (
	"context"
	"fmt"
)

// AgentDeleter is the one teardown of a podman agent (*podmanrt.Runtime):
// its container, home, start directory (the staged ticket), env file,
// record and instructions.
type AgentDeleter interface {
	Delete(ctx context.Context, agent, project string) error
}

// PurgeWorker is the teardown of a worker record (`lever worker purge` and
// the broker's recycle and destroy). It never touches the worker's
// workspace: that is its work product. The ticket directory goes with the
// record, so there is no separate ticket error.
func PurgeWorker(ctx context.Context, rt AgentDeleter, worker, project string) (ticketErr, err error) {
	if err := rt.Delete(ctx, worker, project); err != nil {
		return nil, fmt.Errorf("deleting worker %q: %w", worker, err)
	}
	return nil, nil
}

type jailWorkerPurger struct {
	rt      AgentDeleter
	project string
}

func (p jailWorkerPurger) PurgeWorker(ctx context.Context, worker string) (ticketErr, err error) {
	return PurgeWorker(ctx, p.rt, worker, p.project)
}
