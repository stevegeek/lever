package brokerctl

import (
	"context"
	"errors"
	"fmt"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/hubapi"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/scion"
	"github.com/stevegeek/lever/internal/state"
)

// HubJailTransport is the Hub REST transport, run in the jail with the
// controller PAT: the hub binds the jail's loopback and the Lima template
// suppresses guest-to-host forwards, so a host-side call could not reach
// it. The PAT is read per call so a re-mint is picked up.
func HubJailTransport(jr proc.Runner, st state.State) *hubapi.JailCurl {
	return &hubapi.JailCurl{
		Runner:  jr,
		BaseURL: scion.DefaultHubEndpoint,
		Token:   func() string { t, _ := st.LoadControllerPAT(); return t },
	}
}

// ErrNoRecordedHubProject: no hub project id is recorded, so the hub's
// agents cannot be listed without resolving the project through the tree,
// which the manager can write.
var ErrNoRecordedHubProject = errors.New("no hub project id is recorded in the state directory (hub-identity.json), so lever cannot list the hub's agents of this instance without trusting the tree's .scion/project-id; run `lever up`, whose hub-identity step records it")

// RecordedHubAgents lists the hub's agent records of the hub project lever
// recorded (hub-identity.json), by that id, under the controller token. It
// never resolves the project through the tree's .scion/project-id (as
// `scion list -g` does), which the manager can write: a list of another
// project would read "no record" and release a hold, pass a move or
// confirm a delete. No recorded id fails.
func RecordedHubAgents(st state.State, hc *hubapi.Client) func(context.Context) ([]agentrt.Agent, error) {
	return func(ctx context.Context) ([]agentrt.Agent, error) {
		rec, found, err := st.LoadHubIdentity()
		if err != nil {
			return nil, fmt.Errorf("reading the recorded hub project: %w", err)
		}
		if !found || rec.ProjectID == "" {
			return nil, ErrNoRecordedHubProject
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
