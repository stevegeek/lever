package broker

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/rooms"
	"github.com/stevegeek/lever/v2/internal/wire"
)

// The page's lifecycle buttons for workers and spawned agents (plan 4.5).
// The remote proxy calls the operator socket's worker routes with the login
// it verified in the body: {"worker", "login"} and nothing else. A body with
// a login is a page call (pageOr): the broker decides the login's tier
// itself from lever.yaml (rooms.Policy.Tier) and only an operator passes; a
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
// session and no actor. NewConversation, for Start only, is the path the
// proxy chose from the state it read (true: the agent read stopped, so the
// start is a new conversation); the broker refuses phase-changed when its
// own read disagrees, so a start is never silently another verb.
type PageVerbRequest struct {
	Worker          string `json:"worker"`
	Login           string `json:"login"`
	NewConversation bool   `json:"new_conversation,omitempty"`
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
	if req.Login == "" || b.roomq().Tier(req.Login) != rooms.TierOperator {
		b.audit("worker", actor, "deny", "page "+verb+": the login is not an operator in lever.yaml")
		refuse(w, ReasonNotAWorker, "not a worker", http.StatusForbidden)
		return
	}
	if req.NewConversation && verb != PageStart {
		b.audit("worker", actor, "deny", "page "+verb+": new_conversation on a verb other than start")
		refuse(w, ReasonBadRequest, "bad request", http.StatusBadRequest)
		return
	}
	spec, ok := b.workerSpec(req.Worker)
	if !ok && b.refuseCommandRun(w, actor, verb, req.Worker) {
		return
	}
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
		b.pageStart(rec, r, spec, actor, req.NewConversation)
	case PageSuspend:
		// Already halted (suspended or stopped): nothing to suspend.
		halted := func(p string) bool { return p == agentrt.PhaseSuspended || p == agentrt.PhaseStopped }
		b.haltWorker(rec, ctx, spec, "suspend", actor, halted, func(ctx context.Context, name string) error {
			return b.runtime.Suspend(ctx, name, b.instanceProject)
		})
	case PageStop:
		// A suspended agent can still be stopped (that ends its
		// conversation); a stopped one has nothing to stop.
		halted := func(p string) bool { return p == agentrt.PhaseStopped }
		b.haltWorker(rec, ctx, spec, "stop", actor, halted, func(ctx context.Context, name string) error {
			return b.runtime.Stop(ctx, name, b.instanceProject)
		})
	case PageRestart:
		b.restartWorker(rec, ctx, spec, actor)
	case PageNewConversation:
		b.pageNewConversation(rec, r, spec, actor, nil)
	default:
		refuse(rec, ReasonBadRequest, "bad request", http.StatusBadRequest)
	}
	// One closing line for each call, with the login, the agent, the verb
	// and the result word (plan 4.5); the lines above it, from the verb
	// itself, carry the same actor.
	switch code := rec.status(); {
	case code == http.StatusOK:
		b.audit("worker", actor, "allow", "page "+verb+" "+spec.Name)
		b.lifecycleLine(rooms.Agent(spec.Name), rec.verb(verb), req.Login)
	default:
		decision := "deny"
		if code >= 500 {
			decision = "error"
		}
		b.audit("worker", actor, decision, "page "+verb+" "+spec.Name+": "+cmp.Or(rec.Header().Get(ReasonHeader), http.StatusText(code)))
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
// again under the lock, and refuses phase-changed when the phase it reads
// there is no longer one this choice was made for.
//
// newConv is the proxy's choice (PageVerbRequest.NewConversation): a
// stopped agent's start is a new conversation, any other is not. When the
// broker's read disagrees (the agent moved between the proxy's read and
// this one) it answers phase-changed and changes nothing, so the page is
// never told one verb ran when another did.
func (b *Broker) pageStart(w *statusRecorder, r *http.Request, spec WorkerSpec, actor string, newConv bool) {
	phase, err := b.phaseOf(r.Context(), spec)
	if err != nil {
		b.audit("worker", actor, "error", "page start "+spec.Name+": phase: "+err.Error())
		refuse(w, ReasonRuntimeError, "runtime error", http.StatusBadGateway)
		return
	}
	if newConv != (phase == agentrt.PhaseStopped) {
		b.audit("worker", actor, "deny", "page start "+spec.Name+": the page's choice does not match the phase "+cmp.Or(phase, "none"))
		refusePhase(w, ReasonPhaseChanged, phase, "the agent's phase changed since the page read it; nothing was changed", http.StatusConflict)
		return
	}
	switch {
	case phase == agentrt.PhaseStopped && b.sessions != nil && b.sessions.Home != nil:
		w.as = PageNewConversation
		b.pageNewConversation(w, r, spec, actor, func(p string) bool { return p == agentrt.PhaseStopped })
	case phase == agentrt.PhaseRunning:
		b.audit("worker", actor, "deny", "page start "+spec.Name+": already running")
		refusePhase(w, ReasonAlreadyRunning, phase, "already running", http.StatusConflict)
	case b.sessions != nil && b.sessions.Home != nil:
		// A stopped agent must take the path above: one that read
		// otherwise here and stopped meanwhile is refused.
		b.startWorker(r.Context(), w, spec, "", true, actor, func(p string) bool { return p != agentrt.PhaseStopped })
	default:
		// Sessions off: a stopped agent is resumed too, as the host's start
		// does; only a running one is told apart.
		b.startWorker(r.Context(), w, spec, "", true, actor, func(string) bool { return true })
	}
}

// pageNewConversation is the page's New conversation: the session switch to
// a new session with a generated name (webSessionName). The switch saves the
// session the agent is on first, or refuses and changes nothing. onlyIf is
// the switch's guard (nil from the button itself).
//
// The name is picked outside the worker's lock, so two calls in the same
// second could pick the same one; the proxy allows one lifecycle call for
// each agent every 5 seconds and runs one at a time, and a switch to a name
// that meanwhile became the active session answers "already on it" without
// a change.
func (b *Broker) pageNewConversation(w http.ResponseWriter, r *http.Request, spec WorkerSpec, actor string, onlyIf func(string) bool) {
	name, err := b.webSessionName(spec.Name)
	if err != nil {
		b.audit("worker", actor, "error", "page new-conversation "+spec.Name+": "+err.Error())
		refuse(w, ReasonSessionStore, "the host's session store is unreadable; nothing was changed", http.StatusInternalServerError)
		return
	}
	// The page said how many messages wait and go to it, before the person
	// confirmed.
	b.switchSession(w, r.Context(), spec, WorkerSessionRequest{Worker: spec.Name, Session: name, WithQueued: true}, actor, onlyIf)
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
	// refusal leaves the worker running. Admission is asked here too and
	// held to the end, as the session switch does: the worker's own slot
	// is not counted against it, and no other start can take that slot
	// while the container is down.
	if !b.recordImageOK(ctx, w, spec, actor, "restart") {
		return
	}
	release, ok := b.admitOrRefuse(ctx, w, actor, "restart", spec.Name)
	if !ok {
		return
	}
	defer release()
	if !b.resumeChecks(ctx, w, spec, actor) {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), restartBudget)
	defer cancel()
	markChanged(w)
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
// agent is a member of, in the background so a
// slow chat server never holds the verb's answer; each room has its own
// timeout, as roomSystem's. A failure is only audited: the verb is done.
func (b *Broker) lifecycleLine(agent rooms.Party, verb, login string) {
	text := lifecycleText(agent.Name, verb, b.roomq().Handle(rooms.User(login)))
	if text == "" || b.chatOn() != nil {
		return
	}
	keys := b.roomq().Rooms(agent)
	if len(keys) == 0 {
		return
	}
	b.webQueue.jobs.Add(1)
	go func() {
		defer b.webQueue.jobs.Done()
		for _, room := range keys {
			b.roomSystem(context.Background(), room, text)
		}
	}()
}

// ManagerLineRequest is the body of PathOperatorManagerLine: the login the
// proxy verified and the manager verb a detached run just finished.
type ManagerLineRequest struct {
	Login string `json:"login"`
	Verb  string `json:"verb"`
}

// handleOperatorManagerLine writes the system line of a manager button
// (start, suspend, restart, new conversation): the proxy calls it after the
// detached host run succeeded. The login's tier is decided here, from
// lever.yaml: only an operator's call writes a line.
func (b *Broker) handleOperatorManagerLine(w http.ResponseWriter, r *http.Request) {
	var req ManagerLineRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, workerBodyLimit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.Decode(&struct{}{}) != io.EOF {
		b.audit("rooms", operatorActor, "deny", "manager line: bad body")
		refuse(w, ReasonBadRequest, "bad request", http.StatusBadRequest)
		return
	}
	actor := chatActor(req.Login)
	if req.Login == "" || b.roomq().Tier(req.Login) != rooms.TierOperator {
		b.audit("rooms", actor, "deny", "manager line: the login is not an operator in lever.yaml")
		refuse(w, ReasonRoomNotAllowed, "not allowed", http.StatusForbidden)
		return
	}
	switch req.Verb {
	case PageStart, PageSuspend, PageRestart, PageNewConversation:
	default:
		b.audit("rooms", actor, "deny", "manager line: bad verb")
		refuse(w, ReasonBadRequest, "bad request", http.StatusBadRequest)
		return
	}
	b.audit("rooms", actor, "allow", "manager line: "+req.Verb)
	b.lifecycleLine(rooms.Agent(b.managerSlug), req.Verb, req.Login)
	w.WriteHeader(http.StatusOK)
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
