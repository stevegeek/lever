package broker

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/jail"
	"github.com/stevegeek/lever/internal/proc"
)

// The remote proxy's view of the agents, on the operator socket: their
// states from the broker's runtime (podman for the workers and spawned
// agents, scion for the manager), and a capture of one agent's pane. The
// proxy no longer reads the hub's agent list or runs the hub's exec route.
const (
	PathOperatorAgentsState = "/operator/agents/state"
	PathOperatorAgentsPane  = "/operator/agents/pane"
)

// ReasonPaneTooLarge (502, pane): the capture is over jail.PaneOutputLimit.
const ReasonPaneTooLarge = "pane-too-large"

// AgentState is one agent as the remote proxy may show it. Phase and
// Activity are reduced to known words (agentrt.PhaseLabel, ActivityLabel):
// the record's values are the agent's to set.
type AgentState struct {
	Name     string `json:"name"`
	Phase    string `json:"phase"`
	Activity string `json:"activity,omitempty"`
	// ContainerDown: the record says running and its container is not live.
	ContainerDown bool `json:"container_down,omitempty"`
	// ContainerCreated: the record says running over a container that was
	// created and never started (scion's manager after a guest kill); the
	// proxy shows it down once it stays so.
	ContainerCreated bool      `json:"container_created,omitempty"`
	LastActivity     time.Time `json:"last_activity,omitzero"`
	// HubID is the manager's hub agent id, for its hub terminal link; ""
	// for every other agent and when the hub cannot say.
	HubID string `json:"hub_id,omitempty"`
}

// AgentPaneRequest asks for one agent's pane.
type AgentPaneRequest struct {
	Agent string `json:"agent"`
}

// AgentPaneResponse is the captured pane, as the agent printed it: the
// caller cleans it before anyone reads it.
type AgentPaneResponse struct {
	Text string `json:"text"`
}

// paneRows is how far back into the pane's history a capture starts; the
// visible screen comes on top.
const paneRows = 200

// paneBudget bounds one capture, the exec's own deadline included.
const paneBudget = 20 * time.Second

// handleOperatorAgentsState answers every agent the runtime lists.
func (b *Broker) handleOperatorAgentsState(w http.ResponseWriter, r *http.Request) {
	if !b.runtimeReady(w) {
		return
	}
	agents, err := b.runtime.List(r.Context(), b.instanceProject)
	if err != nil {
		b.audit("agents", operatorActor, "error", "state: "+err.Error())
		refuse(w, ReasonRuntimeError, "runtime error: could not read the agent records", http.StatusBadGateway)
		return
	}
	out := make([]AgentState, 0, len(agents))
	for _, a := range agents {
		if !IsAgentName(a.Slug) {
			continue
		}
		s := agentStateOf(a)
		if a.Slug == b.managerSlug && b.resolveAgentID != nil {
			// Best effort: without it the manager only has no terminal link.
			if id, err := b.resolveAgentID(r.Context(), a.Slug); err == nil {
				s.HubID = id
			}
		}
		out = append(out, s)
	}
	writeJSON(w, out)
}

func agentStateOf(a agentrt.Agent) AgentState {
	phase := agentrt.PhaseLabel(a.Phase)
	s := AgentState{
		Name:          a.Slug,
		Phase:         phase,
		Activity:      agentrt.ActivityLabel(a.Activity),
		ContainerDown: agentrt.RunningContainerDown(phase, a.ContainerStatus),
		ContainerCreated: phase == agentrt.PhaseRunning &&
			strings.EqualFold(a.ContainerStatus, "created"),
	}
	if !a.LastActivityEvent.IsZero() {
		s.LastActivity = a.LastActivityEvent.UTC()
	}
	return s
}

// handleOperatorAgentPane captures the pane of the manager, a configured
// worker or a spawned agent that is not destroyed. The proxy decides who
// may read it and keeps the rate limits; this route checks the name, runs
// the one fixed capture and caps its output.
func (b *Broker) handleOperatorAgentPane(w http.ResponseWriter, r *http.Request) {
	var req AgentPaneRequest
	if err := decodeStrict(w, r, smallBodyLimit, &req); err != nil {
		refuse(w, ReasonBadRequest, "bad request", http.StatusBadRequest)
		return
	}
	name := req.Agent
	if !IsAgentName(name) || !b.paneAgent(name) {
		b.audit("agents", operatorActor, "deny", "pane: not an agent of this instance")
		refuse(w, ReasonNotAWorker, "not an agent of this instance", http.StatusForbidden)
		return
	}
	if b.capturePane == nil {
		b.audit("agents", operatorActor, "error", "pane "+name+": no capture is wired")
		refuse(w, ReasonRuntimeUnavailable, "pane capture unavailable", http.StatusBadGateway)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), paneBudget)
	defer cancel()
	text, err := b.capturePane(ctx, name, paneRows)
	switch {
	case errors.Is(err, jail.ErrNotRunning), errors.Is(err, jail.ErrNoContainer):
		refuse(w, ReasonNotRunning, name+" is not running", http.StatusConflict)
		return
	case errors.Is(err, proc.ErrOutputLimit):
		b.audit("agents", operatorActor, "deny", "pane "+name+": over the output limit")
		refuse(w, ReasonPaneTooLarge, "the pane is over the capture limit", http.StatusBadGateway)
		return
	case err != nil:
		// The class only: no text from the container.
		b.audit("agents", operatorActor, "error", "pane "+name+": "+jail.ProbeErrorClass(err))
		refuse(w, ReasonRuntimeError, "the pane cannot be read", http.StatusBadGateway)
		return
	}
	if len(text) > jail.PaneOutputLimit {
		refuse(w, ReasonPaneTooLarge, "the pane is over the capture limit", http.StatusBadGateway)
		return
	}
	b.audit("agents", operatorActor, "allow", "pane "+name)
	writeJSON(w, AgentPaneResponse{Text: text})
}

// paneAgent reports the manager, a configured worker, or a spawned agent
// that is not destroyed.
func (b *Broker) paneAgent(name string) bool {
	if name == b.managerSlug {
		return true
	}
	if rec, spawned := b.workers.record(name); spawned {
		return rec.State != AgentDestroyed
	}
	return b.workers.has(name)
}
