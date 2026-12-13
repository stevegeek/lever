package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/rooms"
	"github.com/stevegeek/lever/internal/wire"
)

// The page's lifecycle buttons for workers and spawned agents (plan 4.5).
// The remote proxy calls the operator socket's worker routes with the login
// it verified in the body: {"worker", "login"} and nothing else. A body with
// a login is a page call (pageOr): the broker decides the login's tier
// itself from lever.yaml (rooms.Table.Tier) and only an operator passes; a
// contact, an unknown agent and the manager get the same 403. A body with
// no login is the host's own command, as before: the socket's 0600
// permissions are its gate.
//
// The page's verbs and the routes they come on:
//
//	start            /operator/worker/start           resume a suspended agent, start a config worker that never ran, or for a stopped one the new conversation
//	suspend          /operator/worker/suspend
//	stop             /operator/worker/stop
//	restart          /operator/worker/restart         suspend, wait for podman to show the container gone, resume: the same conversation
//	new-conversation /operator/worker/session/switch  a switch to a new session named web-<UTC time>: the old one is saved first, or nothing changes
//
// A page call that changed the agent writes a system line into its rooms,
// with the person's handle and never the login.

// PageVerbRequest is the body of a page call: the agent and the login the
// proxy verified. Any other field is refused: the page names no task, no
// session and no actor.
type PageVerbRequest struct {
	Worker string `json:"worker"`
	Login  string `json:"login"`
}

// The page's verbs.
const (
	PageStart           = "start"
	PageSuspend         = "suspend"
	PageStop            = "stop"
	PageRestart         = "restart"
	PageNewConversation = "new-conversation"
)

// restartBudget bounds a restart from the suspend to the live worker: it
// outlives a caller that goes away, so the worker is never left half way.
const restartBudget = 15 * time.Minute

// pageOr answers a page call (a body with "login") as the page's verb, and
// hands any other body to next unchanged.
func (b *Broker) pageOr(verb string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, workerBodyLimit))
		if err != nil {
			b.audit("worker", operatorActor, "deny", verb+": bad body")
			refuse(w, ReasonBadRequest, "bad request", http.StatusBadRequest)
			return
		}
		// One JSON object and nothing after it: a body the probe cannot read
		// is refused, never handed on, so a page call cannot pass as the
		// host's by being malformed. encoding/json matches field names
		// without case, so the probe does too.
		var fields map[string]json.RawMessage
		dec := json.NewDecoder(bytes.NewReader(raw))
		if err := dec.Decode(&fields); err != nil || dec.Decode(&struct{}{}) != io.EOF {
			b.audit("worker", operatorActor, "deny", verb+": bad body")
			refuse(w, ReasonBadRequest, "bad request", http.StatusBadRequest)
			return
		}
		for k := range fields {
			if strings.EqualFold(k, "login") {
				b.pageVerb(w, r, verb, raw)
				return
			}
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		next(w, r)
	}
}

// pageVerb runs one page call: the tier, the agent, the verb, then the
// system line when the verb answered 200.
func (b *Broker) pageVerb(w http.ResponseWriter, r *http.Request, verb string, raw []byte) {
	var req PageVerbRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.Decode(&struct{}{}) != io.EOF {
		b.audit("worker", operatorActor, "deny", "page "+verb+": bad body")
		refuse(w, ReasonBadRequest, "bad request", http.StatusBadRequest)
		return
	}
	actor := "remote:" + boundedLogin(req.Login)
	// One answer for a login that is no operator, an unknown agent and the
	// manager (workerSpec never answers for it), so none is told apart.
	if req.Login == "" || b.rooms.Tier(req.Login) != rooms.TierOperator {
		b.audit("worker", actor, "deny", "page "+verb+": the login is not an operator in lever.yaml")
		refuse(w, ReasonNotAWorker, "not a worker", http.StatusForbidden)
		return
	}
	spec, ok := b.workerSpec(req.Worker)
	if !ok {
		b.audit("worker", actor, "deny", "page "+verb+": not a worker")
		refuse(w, ReasonNotAWorker, "not a worker", http.StatusForbidden)
		return
	}
	if !b.runtimeReady(w) {
		return
	}
	rec := &statusRecorder{ResponseWriter: w}
	ctx := r.Context()
	switch verb {
	case PageStart:
		b.pageStart(rec, r, spec, actor)
	case PageSuspend:
		b.haltWorker(rec, ctx, spec, "suspend", actor, func(ctx context.Context, name string) error {
			return b.runtime.Suspend(ctx, name, b.instanceProject)
		})
	case PageStop:
		b.haltWorker(rec, ctx, spec, "stop", actor, func(ctx context.Context, name string) error {
			return b.runtime.Stop(ctx, name, b.instanceProject)
		})
	case PageRestart:
		b.restartWorker(rec, ctx, spec, actor)
	case PageNewConversation:
		b.pageNewConversation(rec, r, spec, actor)
	default:
		refuse(rec, ReasonBadRequest, "bad request", http.StatusBadRequest)
	}
	if rec.status() == http.StatusOK {
		b.audit("worker", actor, "allow", "page "+verb+" "+spec.Name)
		b.lifecycleLine(spec.Name, rec.verb(verb), req.Login)
	}
}

// pageStart is the page's Start. A stopped agent's next start is a fresh
// session whatever is pressed, so it takes the new conversation's path,
// which saves what the stop left in the home and records the start. A
// running one is refused (nothing to start). Any other reading is the
// operator's start: a resume of an existing record, or a config worker's
// first start on its task_file. With sessions off (the state directory is
// inside the tree) a stopped agent is resumed as the host's start does:
// there is no store to save to, and no session record is kept there.
// The phase is read outside the worker's lock; the verb it picks reads it
// again under the lock.
func (b *Broker) pageStart(w *statusRecorder, r *http.Request, spec WorkerSpec, actor string) {
	phase, err := b.phaseOf(r.Context(), spec)
	if err != nil {
		b.audit("worker", actor, "error", "page start "+spec.Name+": phase: "+err.Error())
		refuse(w, ReasonRuntimeError, "runtime error", http.StatusBadGateway)
		return
	}
	switch {
	case phase == agentrt.PhaseStopped && b.sessions != nil && b.sessions.Home != nil:
		w.as = PageNewConversation
		b.pageNewConversation(w, r, spec, actor)
	case phase == agentrt.PhaseRunning:
		b.audit("worker", actor, "deny", "page start "+spec.Name+": already running")
		refusePhase(w, ReasonNotAsleep, phase, "already running", http.StatusConflict)
	default:
		b.startWorker(r.Context(), w, spec, "", true, actor)
	}
}

// pageNewConversation is the page's New conversation: the session switch to
// a new session with a generated name (webSessionName). The switch saves the
// session the agent is on first, or refuses and changes nothing.
func (b *Broker) pageNewConversation(w http.ResponseWriter, r *http.Request, spec WorkerSpec, actor string) {
	name, err := b.webSessionName(spec.Name)
	if err != nil {
		b.audit("worker", actor, "error", "page new-conversation "+spec.Name+": "+err.Error())
		refuse(w, ReasonSessionStore, "the host's session store is unreadable; nothing was changed", http.StatusInternalServerError)
		return
	}
	body, _ := json.Marshal(WorkerSessionRequest{Worker: spec.Name, Session: name})
	r2 := r.Clone(r.Context())
	r2.Body = io.NopCloser(bytes.NewReader(body))
	r2.ContentLength = int64(len(body))
	b.audit("worker", actor, "allow", "page new-conversation "+spec.Name+": session "+name)
	b.handleOperatorWorkerSessionSwitch(w, r2)
}

// handleOperatorWorkerRestart is the restart verb for the host's own
// caller; the page's restart comes through pageOr.
func (b *Broker) handleOperatorWorkerRestart(w http.ResponseWriter, r *http.Request) {
	var req wire.WorkerRequest
	spec, ok := b.operatorWorker(w, r, "restart", &req, func() string { return req.Worker })
	if !ok {
		return
	}
	if !b.runtimeReady(w) {
		return
	}
	b.restartWorker(w, r.Context(), spec, operatorActor)
}

// restartWorker suspends a running worker, waits until podman shows its
// container gone, and resumes it: a new container on the same conversation.
// One hold of the worker's lock. It never stops, so it can never end a
// conversation, and a worker that is not running is refused (start it).
func (b *Broker) restartWorker(w http.ResponseWriter, ctx context.Context, spec WorkerSpec, actor string) {
	unlock, ok := b.lockWorkerOrRefuse(w, ctx, actor, "restart", spec.Name)
	if !ok {
		return
	}
	defer unlock()
	if b.isRevoked(spec.Name) {
		b.audit("worker", actor, "deny", "restart "+spec.Name+": revoked")
		refuse(w, ReasonRevoked, "worker "+spec.Name+" is revoked", http.StatusForbidden)
		return
	}
	phase, err := b.phaseOf(ctx, spec)
	if err != nil {
		b.audit("worker", actor, "error", "restart "+spec.Name+": phase: "+err.Error())
		refuse(w, ReasonRuntimeError, "runtime error", http.StatusBadGateway)
		return
	}
	switch phase {
	case "":
		b.audit("worker", actor, "deny", "restart "+spec.Name+": no record")
		refuse(w, ReasonNoRecord, "worker "+spec.Name+" has no record; there is nothing to restart", http.StatusNotFound)
		return
	case agentrt.PhaseRunning:
	default:
		b.audit("worker", actor, "deny", "restart "+spec.Name+": not running (phase "+phase+")")
		refusePhase(w, ReasonNotRunning, phase, "worker "+spec.Name+" is not running (phase "+phase+"); start it instead", http.StatusConflict)
		return
	}
	// What would refuse the resume is checked before the suspend, so a
	// refusal leaves the worker running. (Admission is asked after the
	// suspend, which frees the worker's own slot.)
	if !b.recordImageOK(ctx, w, spec, actor, "restart") {
		return
	}
	if err := b.checkScionConfig(ctx); err != nil {
		b.refuseScionConfig(w, spec, actor, "restart", err)
		return
	}
	if !b.resumeChecks(ctx, w, spec, actor) {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), restartBudget)
	defer cancel()
	if err := b.runtime.Suspend(ctx, spec.Name, b.instanceProject); err != nil {
		b.audit("worker", actor, "error", "restart "+spec.Name+": suspend: "+err.Error())
		refuse(w, ReasonRuntimeError, "runtime error: worker "+spec.Name+" did not suspend; see the broker log", http.StatusBadGateway)
		return
	}
	if err := b.waitWorkerPhase(ctx, spec, agentrt.PhaseSuspended); err != nil {
		b.audit("worker", actor, "error", "restart "+spec.Name+": "+err.Error())
		refuse(w, ReasonRuntimeError, "runtime error: worker "+spec.Name+" did not read suspended with its container down in time, so it was not resumed; `lever worker resume "+spec.Name+"` continues its conversation", http.StatusBadGateway)
		return
	}
	b.audit("worker", actor, "allow", "restart "+spec.Name+": suspended; resuming it on its conversation")
	b.resumeRecordAs(ctx, w, spec, agentrt.PhaseSuspended, actor, nil)
}

// lifecycleText is the system line for a page verb: a fixed sentence with
// the agent's name and the person's handle (or "an operator" when the
// login has none). Never the login.
func lifecycleText(agent, verb, handle string) string {
	who := handle
	if who == "" {
		who = "an operator"
	}
	switch verb {
	case PageStart:
		return agent + " was started by " + who
	case PageSuspend:
		return agent + " was suspended by " + who
	case PageStop:
		return agent + " was stopped by " + who
	case PageRestart:
		return agent + " was restarted by " + who
	case PageNewConversation:
		return agent + " started a new conversation (" + who + ")"
	}
	return ""
}

// lifecycleLine writes the system line of a page verb into every room the
// agent is a member of. A failure is only audited: the verb is done.
func (b *Broker) lifecycleLine(agent, verb, login string) {
	text := lifecycleText(agent, verb, b.rooms.Handle(rooms.User(login)))
	if text == "" || b.chatOn() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), chatCallTimeout)
	defer cancel()
	for _, room := range b.rooms.Rooms(rooms.Agent(agent)) {
		if err := b.postSystem(ctx, room, text); err != nil {
			b.audit("chat", operatorActor, "error", "system line in "+roomName(room)+": "+err.Error())
		}
	}
}

// statusRecorder keeps the status a verb answered with. as, when set, names
// the verb that ran in the place of the one asked (Start on a stopped agent
// is a new conversation).
type statusRecorder struct {
	http.ResponseWriter
	code int
	as   string
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.code == 0 {
		s.code = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(p []byte) (int, error) {
	if s.code == 0 {
		s.code = http.StatusOK
	}
	return s.ResponseWriter.Write(p)
}

func (s *statusRecorder) status() int { return s.code }

func (s *statusRecorder) verb(asked string) string {
	if s.as != "" {
		return s.as
	}
	return asked
}
