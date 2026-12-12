package podmanrt

import (
	"context"
	"fmt"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/jail"
)

// Delete removes agent entirely: its container (if this instance made one),
// its home, its start directory and env file, then its record and
// instructions. The home's path is computed from the name and the config,
// never read from the record. The removal of the container is confirmed with
// podman ps; an unconfirmed one is agentrt.ErrDeleteUnconfirmed and keeps
// the record, as does any failed step, so a retry can finish.
//
// A container with the agent's name that this instance did not make is
// ErrNameTaken, and nothing is removed.
//
// An agent with no record is still cleaned up, so a delete that stopped
// halfway can be run again. Delete is not held by the migration gate.
func (r *Runtime) Delete(ctx context.Context, agent, _ string) error {
	unlock, err := r.lockAgent(ctx, agent)
	if err != nil {
		return err
	}
	defer unlock()
	row, err := r.containerByName(ctx, agent)
	if err != nil {
		return err
	}
	if row != nil && !r.ours(row) {
		// Lever never removes a container it did not make, and that one may
		// be using the home: nothing is removed.
		return fmt.Errorf("%w: %s", ErrNameTaken, ContainerName(r.c.Project, agent))
	}
	if r.ours(row) {
		if _, err := r.podman(ctx, forceRmTimeout, agent, "rm", "--force", "--time", "10", row.ID); err != nil && !noSuchContainer(err) {
			return err
		}
	}
	if err := jail.RemoveAgentHome(ctx, r.c.Runner, homesRoot(r.c), agent); err != nil {
		return fmt.Errorf("podmanrt: %w", err)
	}
	if err := jail.RemoveAgentStartDir(ctx, r.c.Runner, agent); err != nil {
		return fmt.Errorf("podmanrt: %w", err)
	}
	if err := jail.RemoveAgentEnv(ctx, r.c.Runner, agent); err != nil {
		return fmt.Errorf("podmanrt: %w", err)
	}
	again, err := r.containerByName(ctx, agent)
	if err != nil {
		return fmt.Errorf("%w: %w", agentrt.ErrDeleteUnconfirmed, err)
	}
	if r.ours(again) {
		return fmt.Errorf("%w: the container of %q is still there", agentrt.ErrDeleteUnconfirmed, agent)
	}
	if err := r.c.Store.Remove(agent); err != nil {
		return err
	}
	return r.removeInstructions(agent)
}
