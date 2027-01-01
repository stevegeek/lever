package host

import (
	"context"
	"errors"
	"fmt"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/backend"
	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/brokerctl"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/podmanrt"
	"github.com/stevegeek/lever/v2/internal/state"
)

// hostRuntime is the agent runtime for a host command (brokerctl.HostRuntime),
// with its broker wrapping: one runtime for every agent, the manager
// included. It never writes the instance id. The run user must be resolved
// first. Before the first `lever start` pr is nil and rt refuses every verb.
func hostRuntime(b backend.Backend, app *config.App, st state.State) (broker.WorkerRuntime, *podmanrt.Runtime, error) {
	id, err := st.ReadInstanceID()
	if errors.Is(err, state.ErrNoInstanceID) {
		id, err = "", nil
	}
	if err != nil {
		return nil, nil, err
	}
	pr, err := brokerctl.HostRuntime(app, st, b.JailRunner(), b.RunUID(), id, b.HostAliasV4())
	if err != nil {
		return nil, nil, err
	}
	if pr == nil {
		return notUpRuntime{}, nil, nil
	}
	return brokerctl.BrokerRuntime(pr), pr, nil
}

// errNotUp answers every verb before the first `lever start`.
var errNotUp = errors.New("this instance has not been brought up yet; run `lever start`")

// notUpRuntime is the runtime before the first `lever start` (no instance id):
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
