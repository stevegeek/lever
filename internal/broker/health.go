package broker

import (
	"net/http"

	"github.com/stevegeek/lever/v2/internal/agentrt"
)

// Health: what the broker can say of the instance without a name in it, for
// a program that asks whether things are up (remote-verb `health`). The
// host's `lever health` says more (the VM, the image, the network); this
// is what the broker itself sees.

// PathOperatorHealth is remote-verb `health` on the operator socket (GET).
const PathOperatorHealth = "/operator/health"

// HealthResponse answers PathOperatorHealth. OK is that the manager runs
// and that the model API does not refuse the credential.
type HealthResponse struct {
	OK      bool   `json:"ok"`
	Manager string `json:"manager"` // its phase: running, suspended, stopped, ...
	Agents  struct {
		Running   int `json:"running"`
		Suspended int `json:"suspended"`
		Other     int `json:"other"`
	} `json:"agents"`
	// ModelRefused is set while the model API refuses the instance's
	// credential: no agent gets an answer.
	ModelRefused *ModelRefusal `json:"model_refused,omitempty"`
	// Memory is the budget for running agents and its use; absent with no
	// budget.
	Memory *MemoryTotals `json:"memory,omitempty"`
}

func (b *Broker) handleOperatorHealth(w http.ResponseWriter, r *http.Request) {
	if !b.runtimeReady(w) {
		return
	}
	agents, err := b.runtime.List(r.Context(), b.instanceProject)
	if err != nil {
		b.audit("health", operatorActor, "error", "list: "+err.Error())
		refuse(w, ReasonRuntimeError, "runtime error: could not read the agent records", http.StatusBadGateway)
		return
	}
	var out HealthResponse
	out.Manager = "none"
	for _, a := range agents {
		phase := agentrt.PhaseLabel(a.Phase)
		up := phase == agentrt.PhaseRunning && !agentrt.RunningContainerDown(phase, a.ContainerStatus)
		if a.Slug == b.managerSlug {
			out.Manager, out.OK = phase, up
			if !up && phase == agentrt.PhaseRunning {
				out.Manager = phaseRunningContainerDown
			}
			continue
		}
		switch {
		case up:
			out.Agents.Running++
		case phase == agentrt.PhaseSuspended:
			out.Agents.Suspended++
		default:
			out.Agents.Other++
		}
	}
	out.Memory = b.memoryTotals(agents)
	if out.ModelRefused = b.modelRefusal(); out.ModelRefused != nil {
		out.OK = false
	}
	writeJSON(w, out)
}
