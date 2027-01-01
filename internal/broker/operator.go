package broker

import (
	"cmp"
	"errors"
	"net/http"
	"strings"
	"unicode"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/rooms"
	"github.com/stevegeek/lever/v2/internal/sentledger"
	"github.com/stevegeek/lever/v2/internal/wire"
)

// handleOperatorNote sends a `lever msg send` note, recorded in the sent
// ledger so the recipient can verify it. Its authority is the host user's
// (the 0600 socket), never a signed directive's.
func (b *Broker) handleOperatorNote(w http.ResponseWriter, r *http.Request) {
	var req wire.OperatorNoteRequest
	if err := decodeBody(w, r, jailBodyLimit, &req); err != nil {
		b.audit("msg", "operator", "deny", "note: bad body")
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	name := req.To
	if name == "manager" {
		name = b.manager
	}
	cn, slug, toManager, ok := b.identity(name)
	if !ok && b.refuseCommandRun(w, operatorActor, "note", name) {
		return
	}
	if !ok || req.To == "" {
		b.audit("msg", "operator", "deny", "note->"+req.To+": unknown agent")
		http.Error(w, "unknown agent", http.StatusBadRequest)
		return
	}
	if b.runtime == nil {
		b.audit("msg", "operator", "error", "note: runtime not wired")
		http.Error(w, "messaging unavailable", http.StatusBadGateway)
		return
	}
	refusal, reason, phase := b.notRunningCheck(r.Context(), operatorActor, slug, toManager)
	ref := ""
	if refusal == "" {
		var err error
		ref, err = b.sendRecorded(r.Context(), cn, slug, sentledger.KindOperatorNote,
			func(ref string) string { return markedBody(operatorNoteMarker, ref, req.Body) },
			agentrt.MsgOpts{To: "agent:" + slug, Interrupt: req.Interrupt, Project: b.instanceProject})
		switch {
		case errors.Is(err, errNotRecorded):
			http.Error(w, "note not sent: "+err.Error(), http.StatusBadGateway)
			return
		case errors.Is(err, agentrt.ErrQuestion):
			// Nothing was pasted: it waits as for an agent that does not run.
			refusal, reason, phase = notRunningText(operatorActor, slug, toManager, phaseQuestion)
		case err != nil:
			b.audit("msg", "operator", "error", "note->"+cn+" "+ref+": "+err.Error())
			http.Error(w, "runtime error", http.StatusBadGateway)
			return
		}
	}
	if refusal != "" {
		status, audited := http.StatusConflict, refusal
		if reason == ReasonNotRunning && b.queue != nil {
			ans, err := b.enqueue(r.Context(), queuedSend{caller: operatorActor, to: req.To, recipientCN: cn, slug: slug,
				kind: sentledger.KindOperatorNote, phase: phase, body: req.Body, interrupt: req.Interrupt, wake: req.Wake})
			if err == nil {
				writeJSON(w, wire.OperatorNoteResponse{Queued: true, Waiting: ans.waiting, Phase: phaseToken(phase), Waking: ans.waking, Note: ans.note})
				return
			}
			refusal, audited = b.queueRefusal(operatorActor, refusal, err)
			reason = ReasonQueueFull
			if !errors.As(err, new(*queueFullError)) {
				reason, status = ReasonRuntimeError, http.StatusInternalServerError
			}
		}
		b.audit("msg", "operator", "deny", "note->"+cn+": "+audited)
		refusePhase(w, reason, phase, refusal, status)
		return
	}
	b.audit("msg", "operator", "allow", "note->"+cn, "ref", ref)
	writeJSON(w, wire.OperatorNoteResponse{ID: ref})
}

// ResumeFor is the remote chat page's resume of Worker for a chat login.
// The broker derives the login's tier from lever.yaml (rooms.Policy.Tier),
// never from the request: a login with no tier is refused, only an operator
// may resume a stopped worker or a spawned agent, and a contact only a
// worker in its agents: list (its room of two).
type ResumeFor struct {
	Worker string `json:"worker"`
	Login  string `json:"login"`
}

// WorkerResumeRequest is the body of POST PathOperatorWorkerResume: Worker
// for the operator's own resume, or For alone for the chat page's narrower
// one. The chat page names its worker inside For, so a broker that does not
// know For finds no worker and refuses, rather than running the operator's
// wider resume for a contact.
type WorkerResumeRequest struct {
	Worker string     `json:"worker,omitempty"`
	For    *ResumeFor `json:"for,omitempty"`
}

// handleOperatorWorkerResume is `lever worker resume NAME`: the manager's
// resume verb (resumeWorker: the worker's lock, the role check, every resume
// check, the wait until live) with the host operator as the actor. It is on
// the 0600 operator socket only, so it grants no manager or worker anything:
// the socket's file permissions are the gate, as for notes.
//
// It resumes any record that is not running, as the manager's verb does:
// suspended, stopped, completed, or error (with a forced resume). A worker
// with no record is refused (start it instead), as is the manager: `lever
// start` owns it. A request For a chat login is wakeFor.
func (b *Broker) handleOperatorWorkerResume(w http.ResponseWriter, r *http.Request) {
	var req WorkerResumeRequest
	if err := decodeBody(w, r, jailBodyLimit, &req); err != nil {
		b.audit("worker", operatorActor, "deny", "resume: bad body")
		refuse(w, ReasonBadRequest, "bad request", http.StatusBadRequest)
		return
	}
	if req.For != nil {
		if req.Worker != "" {
			b.audit("worker", operatorActor, "deny", "resume: both a worker and a resume for a chat login")
			refuse(w, ReasonBadRequest, "bad request", http.StatusBadRequest)
			return
		}
		b.wakeFor(w, r, *req.For)
		return
	}
	spec, ok := b.workerSpec(req.Worker)
	if !ok && b.refuseCommandRun(w, operatorActor, "resume", req.Worker) {
		return
	}
	if !ok {
		b.audit("worker", operatorActor, "deny", "resume: not a declared worker")
		refuse(w, ReasonNotAWorker, "not a declared worker (the manager is resumed with `lever start`)", http.StatusForbidden)
		return
	}
	if b.isRevoked(spec.Name) {
		// A resume would stage a revoked identity a fresh ticket.
		b.audit("worker", operatorActor, "deny", "resume "+spec.Name+": revoked")
		refuse(w, ReasonRevoked, "worker "+spec.Name+" is revoked", http.StatusForbidden)
		return
	}
	if !b.runtimeReady(w) {
		return
	}
	b.resumeWorker(r.Context(), w, spec, operatorActor)
}

// wakeFor resumes a worker for the remote chat page, with the same checks as
// the manager's resume verb but narrower: never the manager, only a
// suspended or stopped record, and a stopped one only for the operator's own
// login. Its answers are short words: the proxy shows none of them.
func (b *Broker) wakeFor(w http.ResponseWriter, r *http.Request, who ResumeFor) {
	actor := "remote:" + boundedLogin(who.Login)
	tier := b.roomq().Tier(who.Login)
	if tier != rooms.TierOperator && tier != rooms.TierContact {
		b.audit("worker", actor, "deny", "wake: the login has no tier in lever.yaml")
		refuse(w, ReasonNotAWorker, "not a worker", http.StatusForbidden)
		return
	}
	// A spawned agent (any state) is on the operator's logins' pages only:
	// a contact's wake of one, or of a worker outside its list, gets the
	// answer of a name that is no worker.
	spec, ok := b.workerSpec(who.Worker)
	if ok && tier == rooms.TierContact {
		// A contact's agents: list decides wake, as it decides its rooms of
		// two: the room of two exists only for a listed agent.
		ok = !b.workers.spawned(who.Worker) && b.roomq().May(rooms.User(who.Login), rooms.Post, rooms.DirectKey(who.Worker, who.Login))
	}
	if !ok {
		b.audit("worker", actor, "deny", "wake: not a declared worker")
		refuse(w, ReasonNotAWorker, "not a worker", http.StatusForbidden)
		return
	}
	if b.isRevoked(spec.Name) {
		// A wake would stage a revoked identity a fresh ticket.
		b.audit("worker", actor, "deny", "wake "+spec.Name+": revoked")
		refuse(w, ReasonRevoked, "revoked", http.StatusForbidden)
		return
	}
	if !b.runtimeReady(w) {
		return
	}
	ctx := r.Context()
	unlock, ok := b.lockWorkerOrRefuse(w, ctx, actor, "wake", spec.Name)
	if !ok {
		return
	}
	defer unlock()
	if b.isRevoked(spec.Name) {
		b.audit("worker", actor, "deny", "wake "+spec.Name+": revoked")
		refuse(w, ReasonRevoked, "revoked", http.StatusForbidden)
		return
	}
	// A known label from phaseOf, so safe to audit.
	phase, err := b.phaseOf(ctx, spec)
	if err != nil {
		b.audit("worker", actor, "error", "wake "+spec.Name+": phase: "+err.Error())
		refuse(w, ReasonRuntimeError, "runtime error", http.StatusBadGateway)
		return
	}
	if phase == agentrt.PhaseRunning {
		if b.unsealedRunning(ctx, spec) {
			b.resumeRecord(ctx, w, spec, phase, actor)
			return
		}
		b.audit("worker", actor, "allow", "wake "+spec.Name+": already running")
		writeJSON(w, wire.WorkerResponse{Worker: spec.Name, Phase: agentrt.PhaseRunning})
		return
	}
	if phase == agentrt.PhaseStopped && tier != rooms.TierOperator {
		// Stopped is the operator's decision; a contact may not undo it.
		b.audit("worker", actor, "deny", "wake "+spec.Name+": stopped, and the login is not the operator's")
		refusePhase(w, ReasonStoppedByOperator, phase, "stopped by the operator", http.StatusConflict)
		return
	}
	if phase != agentrt.PhaseSuspended && phase != agentrt.PhaseStopped {
		b.audit("worker", actor, "deny", "wake "+spec.Name+": not asleep (phase "+cmp.Or(phase, "none")+")")
		reason := ReasonNotAsleep
		if phase == "" {
			reason = ReasonNoRecord
		}
		refusePhase(w, reason, phase, "not asleep", http.StatusConflict)
		return
	}
	b.resumeRecord(ctx, w, spec, phase, actor)
}

// boundedLogin keeps a caller-supplied login to one short, safe token for an
// audit line or an envelope: no space, control character or character that
// draws as nothing.
func boundedLogin(s string) string {
	s = strings.ToValidUTF8(s, "_")
	if len(s) > 120 {
		s = strings.ToValidUTF8(s[:120], "_")
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.IsSpace(r) || invisibleRune(r) {
			return '_'
		}
		return r
	}, s)
}
