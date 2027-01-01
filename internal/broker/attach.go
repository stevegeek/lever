package broker

import (
	"fmt"
	"net/http"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
)

// Attach over ssh: the host-side part. `lever agent remote-verb` runs the
// attach itself (the same tmux attach `lever attach` runs, on the ssh
// terminal), and calls the broker twice: to open, which checks the agent is
// one the key spawned, runs, and is no command run, and audits it; and to
// close, which audits the end. The broker never sees what is typed.

// PathOperatorAgentAttach is remote-verb `attach`, on the operator socket.
const PathOperatorAgentAttach = "/operator/agent/attach"

// Events of an AttachRequest.
const (
	AttachOpen  = "open"
	AttachClose = "close"
)

// attachOpensPerMinute bounds how fast one key may open attaches.
const attachOpensPerMinute = 20

// AttachRequest is the body of PathOperatorAgentAttach.
type AttachRequest struct {
	Name  string `json:"name"`
	By    string `json:"by"`
	Event string `json:"event"`
	// DetachOthers records that the attach detached the other terminals.
	DetachOthers bool `json:"detach_others,omitempty"`
}

func (b *Broker) attachCheckRate() *rateWindow {
	b.attachRateOnce.Do(func() { b.attachRate = newRateWindow(attachOpensPerMinute) })
	return b.attachRate
}

func (b *Broker) handleOperatorAgentAttach(w http.ResponseWriter, r *http.Request) {
	var req AttachRequest
	if err := decodeStrict(w, r, smallBodyLimit, &req); err != nil {
		b.audit("agent", operatorActor, "deny", "attach: bad body")
		refuse(w, ReasonBadRequest, "bad request: "+firstLineOf(err.Error()), http.StatusBadRequest)
		return
	}
	if !ValidRemoteCaller(req.By) || (req.Event != AttachOpen && req.Event != AttachClose) {
		b.audit("agent", operatorActor, "deny", "attach: bad caller or event")
		refuse(w, ReasonBadRequest, "bad request", http.StatusBadRequest)
		return
	}
	verb := "attach " + boundedLogin(req.Name)
	rec, ok := b.workers.record(req.Name)
	if !ok || rec.State != AgentActive || rec.CreatedBy != req.By {
		b.audit("agent", req.By, "deny", verb+": not an active agent it spawned")
		refuse(w, ReasonNotSpawned, "no agent "+boundedLogin(req.Name)+" of yours", http.StatusNotFound)
		return
	}
	if b.refuseCommandRun(w, req.By, "attach", req.Name) {
		return
	}
	if req.Event == AttachClose {
		b.audit("agent", req.By, "allow", verb+": closed")
		writeJSON(w, map[string]bool{"ok": true})
		return
	}
	if ok, _ := b.attachCheckRate().take(req.By, time.Now()); !ok {
		b.audit("agent", req.By, "deny", verb+": rate limited")
		refuse(w, ReasonRateLimited, "rate limited: try again shortly", http.StatusTooManyRequests)
		return
	}
	if !b.runtimeReady(w) {
		return
	}
	agents, err := b.runtime.List(r.Context(), b.instanceProject)
	if err != nil {
		b.audit("agent", req.By, "error", verb+": list: "+err.Error())
		refuse(w, ReasonRuntimeError, "runtime error", http.StatusBadGateway)
		return
	}
	a := agentrt.FindAgent(agents, req.Name)
	if a == nil || !countsAsRunning(a.Phase, a.ContainerStatus) || agentrt.PhaseLabel(a.Phase) != agentrt.PhaseRunning {
		b.audit("agent", req.By, "deny", verb+": not running")
		refuse(w, ReasonNotRunning, "the agent is not running: resume it first; attach does not resume", http.StatusConflict)
		return
	}
	b.audit("agent", req.By, "allow", fmt.Sprintf("%s: opened (detach_others=%v)", verb, req.DetachOthers))
	writeJSON(w, map[string]bool{"ok": true})
}
