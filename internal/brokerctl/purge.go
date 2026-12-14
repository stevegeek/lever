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
// record.
func PurgeWorker(ctx context.Context, rt AgentDeleter, worker, project string) error {
	if err := rt.Delete(ctx, worker, project); err != nil {
		return fmt.Errorf("deleting worker %q: %w", worker, err)
	}
	return nil
}

type jailWorkerPurger struct {
	rt      AgentDeleter
	project string
}

func (p jailWorkerPurger) PurgeWorker(ctx context.Context, worker string) error {
	return PurgeWorker(ctx, p.rt, worker, p.project)
}
