package broker

import (
	"net/http"
	"strings"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
)

// The remote proxy's view of the agents, on the operator socket: their
// states from the broker's podman runtime. An agent's pane is read by the
// live stream (panewatch.go).
const PathOperatorAgentsState = "/operator/agents/state"

// AgentState is one agent as the remote proxy may show it. Phase and
// Activity are reduced to known words (agentrt.PhaseLabel, ActivityLabel):
// the record's values are the agent's to set.
type AgentState struct {
	Name     string `json:"name"`
	Phase    string `json:"phase"`
	Activity string `json:"activity,omitempty"`
	// ContainerDown: the record says running and its container is not live.
	ContainerDown bool `json:"container_down,omitempty"`
	// Question: a question waits for an answer in its terminal, and messages
	// to it are queued.
	Question bool `json:"question,omitempty"`
	// Refused: the model API refuses the instance's credential (the manager
	// only).
	Refused bool `json:"refused,omitempty"`
	// ContainerCreated: the record says running over a container that was
	// created and never started (a manager after a guest kill); the
	// proxy shows it down once it stays so.
	ContainerCreated bool      `json:"container_created,omitempty"`
	LastActivity     time.Time `json:"last_activity,omitzero"`
}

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
		s.Question = s.Phase == agentrt.PhaseRunning && b.questions.state(a.Slug) == questionOpen
		s.Refused = s.Phase == agentrt.PhaseRunning && b.showsRefusal(a.Slug)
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

// paneAgent reports the manager, a configured worker, or a spawned agent
// that is not destroyed.
func (b *Broker) paneAgent(name string) bool {
	if name == b.managerSlug {
		return true
	}
	if rec, spawned := b.workers.record(name); spawned {
		return rec.State != AgentDestroyed && !rec.IsCommand()
	}
	return b.workers.has(name)
}
