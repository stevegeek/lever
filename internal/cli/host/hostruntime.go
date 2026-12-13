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
	"github.com/stevegeek/lever/internal/hubapi"
	"github.com/stevegeek/lever/internal/podmanrt"
	"github.com/stevegeek/lever/internal/state"
)

// hostRuntime is the agent runtime for a host command (brokerctl.HostRuntime),
// with its broker wrapping: one runtime for every agent, the manager
// included. It never writes the instance id. The run user must be resolved
// first. Before the first `lever up` pr is nil and rt refuses every verb.
func hostRuntime(b backend.Backend, app *config.App, st state.State) (broker.WorkerRuntime, *podmanrt.Runtime, error) {
	id, err := st.ReadInstanceID()
	if errors.Is(err, state.ErrNoInstanceID) {
		id, err = "", nil
	}
	if err != nil {
		return nil, nil, err
	}
	pr, err := brokerctl.HostRuntime(app, st, b.JailRunner(), b.RunUID(), id)
	if err != nil {
		return nil, nil, err
	}
	if pr == nil {
		return notUpRuntime{}, nil, nil
	}
	return brokerctl.BrokerRuntime(pr), pr, nil
}

// errNotUp answers every verb before the first `lever up`.
var errNotUp = errors.New("this instance has not been brought up yet; run `lever up`")

// notUpRuntime is the runtime before the first `lever up` (no instance id):
// no agent has run, so it lists none, and every verb refuses.
type notUpRuntime struct{}

func (notUpRuntime) List(context.Context, string) ([]agentrt.Agent, error) { return nil, nil }
func (notUpRuntime) Start(context.Context, agentrt.StartOpts) error        { return errNotUp }
func (notUpRuntime) Resume(context.Context, string, string) error          { return errNotUp }
func (notUpRuntime) ResumeTask(context.Context, string, string, string) error {
	return errNotUp
}
func (notUpRuntime) Stop(context.Context, string, string) error    { return errNotUp }
func (notUpRuntime) Suspend(context.Context, string, string) error { return errNotUp }
func (notUpRuntime) Message(context.Context, agentrt.MsgOpts) error {
	return fmt.Errorf("%w: %w", agentrt.ErrNotDelivered, errNotUp)
}

// failingLister lists nothing and answers err: a check that needs the agent
// list then reads "not checked".
func failingLister(err error) func(context.Context, string) ([]agentrt.Agent, error) {
	return func(context.Context, string) ([]agentrt.Agent, error) { return nil, err }
}

// errNoRecordedHubProject: no hub project id is recorded, so the hub's
// agents cannot be listed without resolving the project through the tree,
// which the manager can write.
var errNoRecordedHubProject = errors.New("no hub project id is recorded in the state directory (hub-identity.json), so lever cannot list the hub's agents of this instance without trusting the tree's .scion/project-id; run `lever up`, whose hub-identity step records it")

// recordedHubAgents lists the hub's agent records of the hub project lever
// recorded (hub-identity.json), by that id, under the controller token. It
// never resolves the project through the tree's .scion/project-id (as
// `scion list -g` does), which the manager can write: a list of another
// project would read "no record" and release the manager's hold or pass
// the move. No recorded id fails.
func recordedHubAgents(st state.State, hc *hubapi.Client) func(context.Context) ([]agentrt.Agent, error) {
	return func(ctx context.Context) ([]agentrt.Agent, error) {
		rec, found, err := st.LoadHubIdentity()
		if err != nil {
			return nil, fmt.Errorf("reading the recorded hub project: %w", err)
		}
		if !found || rec.ProjectID == "" {
			return nil, errNoRecordedHubProject
		}
		recs, err := hc.AgentsByProjectID(ctx, rec.ProjectID)
		if err != nil {
			return nil, err
		}
		out := make([]agentrt.Agent, 0, len(recs))
		for _, a := range recs {
			out = append(out, agentrt.Agent{Slug: a.Slug, Phase: a.Phase, Activity: a.Activity, ContainerStatus: a.ContainerStatus})
		}
		return out, nil
	}
}

// checkHubAgents fails while the hub holds any agent record, the
// manager's included, while its agents cannot be listed, or while the
// agents' move off scion is pending: every
// agent runs on podman, and until `lever up` moves an agent its verbs are
// refused. unmoved names the agents the move has still to finish; each is
// named first, since `lever up` warns about them and goes on.
func checkHubAgents(ctx context.Context, hubList func(context.Context) ([]agentrt.Agent, error), pending func() (bool, error), unmoved func() ([]string, error)) checkResult {
	const check = "the hub holds no agent"
	if unmoved != nil {
		names, err := unmoved()
		if err != nil {
			return checkResult{check, false, "the agent records cannot be read: " + firstLine(err.Error()), "check the state directory's runtime/agents.json"}
		}
		if len(names) > 0 {
			quoted := make([]string, 0, len(names))
			for _, n := range names {
				quoted = append(quoted, agentrt.BoundedQuote(n))
			}
			return checkResult{check, false, fmt.Sprintf("%d agent(s) not yet moved off scion, each refused until it is: %s", len(names), strings.Join(quoted, ", ")),
				"run `lever up`: it moves them and warns, naming why, about each it cannot; for one whose conversation backup keeps failing, `lever up --move-without-backup NAME` moves it without that backup"}
		}
	}
	// A list that cannot be read fails: the hub may still hold an agent and
	// the credential it was issued.
	if hubList == nil {
		return checkResult{check, false, "the hub's agents cannot be listed (no hub client)", "run `lever up`, then `lever doctor` again"}
	}
	agents, err := hubList(ctx)
	if err != nil {
		return checkResult{check, false, "the hub's agents cannot be listed: " + firstLine(err.Error()), "bring the instance up (`lever up`) so the hub answers, then run `lever doctor` again"}
	}
	if len(agents) > 0 {
		left := make([]string, 0, len(agents))
		for _, a := range agents {
			left = append(left, agentrt.BoundedQuote(a.Slug))
		}
		return checkResult{check, false, fmt.Sprintf("the hub holds %d agent record(s): %s", len(left), strings.Join(left, ", ")),
			"run `lever up`: it moves the manager, every worker and every spawned agent to Lever's own runtime, keeping each home and conversation; a record lever does not know is named there and left for `lever worker purge NAME --orphan --force`"}
	}
	if pending != nil {
		p, err := pending()
		if err != nil {
			return checkResult{check, false, "the agent records cannot be read: " + firstLine(err.Error()), "check the state directory's runtime/agents.json"}
		}
		if p {
			return checkResult{check, false, "the move off scion has not finished; every agent it has still to move is refused until it does", "run `lever up`"}
		}
	}
	return checkResult{check, true, "no agent record on the hub", ""}
}
