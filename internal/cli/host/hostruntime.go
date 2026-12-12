package host

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/backend"
	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/brokerctl"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/podmanrt"
	"github.com/stevegeek/lever/internal/scion"
	"github.com/stevegeek/lever/internal/state"
)

// hostRuntime is the split runtime for a host command (brokerctl.HostRuntime):
// the manager on scion, workers and spawned agents on podman. It never writes
// the instance id: before the first `lever up` there is no podman side. The
// run user must be resolved first.
func hostRuntime(b backend.Backend, app *config.App, st state.State, sc *scion.Client) (broker.WorkerRuntime, *podmanrt.Runtime, error) {
	id, err := st.ReadInstanceID()
	if errors.Is(err, state.ErrNoInstanceID) {
		id, err = "", nil
	}
	if err != nil {
		return nil, nil, err
	}
	return brokerctl.HostRuntime(app, st, b.JailRunner(), b.RunUID(), sc, id)
}

// failingLister lists nothing and answers err: a check that needs the agent
// list then reads "not checked".
func failingLister(err error) func(context.Context, string) ([]agentrt.Agent, error) {
	return func(context.Context, string) ([]agentrt.Agent, error) { return nil, err }
}

// checkLegacyAgents fails while the hub still holds a record of anything but
// the manager, or while the agents' move off scion is pending: workers and
// spawned agents run on podman, and until `lever up` moves them every worker
// verb is refused.
func checkLegacyAgents(ctx context.Context, project, manager string, hubList func(context.Context, string) ([]agentrt.Agent, error), pending func() (bool, error)) checkResult {
	const check = "agents moved off scion"
	if hubList == nil {
		return checkResult{check, true, "not checked", ""}
	}
	agents, err := hubList(ctx, project)
	if err != nil {
		return checkResult{check, true, "not checked (could not list the hub's agents): " + firstLine(err.Error()), ""}
	}
	var left []string
	for _, a := range agents {
		if a.Slug != manager {
			left = append(left, agentrt.BoundedQuote(a.Slug))
		}
	}
	if len(left) > 0 {
		return checkResult{check, false, fmt.Sprintf("the hub still holds %d record(s) besides the manager: %s", len(left), strings.Join(left, ", ")),
			"run `lever up`: it moves every worker and spawned agent to Lever's own runtime, keeping its home and conversation; a record lever does not know is named there and left for `lever worker purge --orphan`"}
	}
	if pending != nil {
		p, err := pending()
		if err != nil {
			return checkResult{check, false, "the agent records cannot be read: " + firstLine(err.Error()), "check the state directory's runtime/agents.json"}
		}
		if p {
			return checkResult{check, false, "the move off scion has not finished; every worker and spawned agent verb is refused until it does", "run `lever up`"}
		}
	}
	return checkResult{check, true, "only the manager is on scion", ""}
}
