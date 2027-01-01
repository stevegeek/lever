package broker

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/convbackup"
	"github.com/stevegeek/lever/v2/internal/wire"
	"github.com/stevegeek/lever/v2/internal/workersession"
)

// The operator socket's routes for the session verbs. `lever worker session
// list|export` read the store directly, so they work with the broker down;
// the list and export routes are for a host program (a service driving a
// worker) that talks to the socket only.
const (
	PathOperatorWorkerSessionSwitch = "/operator/worker/session/switch"
	PathOperatorWorkerSessionDelete = "/operator/worker/session/delete"
	PathOperatorWorkerSessionList   = "/operator/worker/session/list"
	PathOperatorWorkerSessionExport = "/operator/worker/session/export"
)

// Refusal reasons of the session verbs (see the list in reason.go).
const (
	ReasonSessionsOff       = "sessions-off"       // 409: the state directory is inside the tree, so lever keeps no sessions
	ReasonBadSession        = "bad-session"        // 400: the session name is not 1 to 64 lower-case letters, digits, '.', '_' or '-'
	ReasonNoSession         = "no-session"         // 404 (delete): the worker has no stored session of that name
	ReasonActiveSession     = "active-session"     // 409 (delete): the worker is on that session
	ReasonSessionLimit      = "session-limit"      // 409 (switch): the worker has max_sessions sessions; a new one is refused
	ReasonSessionTooLarge   = "session-too-large"  // 409 (switch): the session being left is past max_size; the worker stays on it
	ReasonSessionTotal      = "session-total"      // 409 (switch): saving the session being left would pass max_total
	ReasonMessagesQueued    = "messages-queued"    // 409 (switch): messages for the session being left still wait
	ReasonStopped           = "stopped"            // 409 (switch to a stored session): the worker is stopped; resume it first
	ReasonSessionStore      = "session-store"      // 500: the host's session store is unreadable or not private
	ReasonSessionUnsaveable = "session-unsaveable" // 409 (switch): the session being left cannot be saved (its .claude is a link); the worker is left suspended
)

// WorkerSessionRequest is the body of the session routes. Task is only for a
// switch to a new session: the task it starts on, as for new-session.
// WithQueued lets a switch go on while messages wait for the worker: the
// queue is one for all its sessions, so the next session gets them.
type WorkerSessionRequest struct {
	Worker  string `json:"worker"`
	Session string `json:"session"`
	Task    string `json:"task,omitempty"`

	WithQueued bool `json:"with_queued,omitempty"`
}

// WorkerSessionList answers a list: the worker's sessions, the most recently
// saved first, the active one marked (with no save before its first switch
// away).
type WorkerSessionList struct {
	Worker   string               `json:"worker"`
	Sessions []workersession.Info `json:"sessions"`
}

// WorkerSessionExportRequest is the body of the export route. Archive asks
// for the stored gzip tar instead of the transcript JSONL.
type WorkerSessionExportRequest struct {
	Worker  string `json:"worker"`
	Session string `json:"session"`
	Archive bool   `json:"archive,omitempty"`
}

// WorkerSessionDeleted answers a delete.
type WorkerSessionDeleted struct {
	Worker  string `json:"worker"`
	Session string `json:"session"`
}

// SessionHome moves a worker's transcripts in and out of its home in the
// jail (convbackup.Guest does it).
type SessionHome interface {
	// CaptureMax reads the home's transcripts, holding at most max bytes
	// of the compressed archive (convbackup.ErrTooLarge past it).
	CaptureMax(ctx context.Context, max int64) (archive string, found, changed bool, err error)
	Replace(ctx context.Context, archive io.Reader, stamp string) error
}

// WorkerSessionsConfig turns the session verbs on. A zero Home leaves them
// off: the state directory is inside the tree, where an agent could rewrite
// another conversation's record.
type WorkerSessionsConfig struct {
	Store workersession.Store
	// Home reaches agent's home in the jail.
	Home func(agent string) SessionHome
	// Limits is the worker's sessions block, defaults filled in.
	Limits func(worker string) workersession.Limits
	// Version is the lever version recorded with each save.
	Version string
}

// switchBudget bounds a switch from the suspend to the live worker.
const switchBudget = 15 * time.Minute

// handleOperatorWorkerSessionSwitch is `lever worker session switch NAME
// SESSION`: it saves the session the worker is on to the host's store and
// puts it on SESSION. A stored SESSION is installed alone in the worker's
// home and the suspended record resumed, which continues it (claude
// --continue takes the newest transcript, the only one there); a new one
// starts from an empty home, as new-session does. Every check that can
// refuse runs before the suspend, and a failure before the home is changed
// resumes the worker on the session it was on.
//
// The home is read and written only once podman, which no agent can fake,
// shows the container down: the phase is hub text the worker can set, and a
// claude still running would write one session's turns into another's.
func (b *Broker) handleOperatorWorkerSessionSwitch(w http.ResponseWriter, r *http.Request) {
	var req WorkerSessionRequest
	spec, ok := b.operatorWorker(w, r, "session switch", &req, func() string { return req.Worker })
	if !ok {
		return
	}
	b.switchSession(w, r.Context(), spec, req, operatorActor, nil)
}

// switchSession is the switch once the worker is known: actor is the
// operator, or a page login the operator socket speaks for. onlyIf, when
// set, is the page's guard (pageStart): a phase read under the worker's lock
// that it refuses answers 409 phase-changed with nothing changed.
func (b *Broker) switchSession(w http.ResponseWriter, ctx context.Context, spec WorkerSpec, req WorkerSessionRequest, actor string, onlyIf func(string) bool) {
	verb := "session switch " + spec.Name
	if !b.sessionsReady(w, actor, verb, req.Session) {
		return
	}
	verb += " " + req.Session
	if b.isRevoked(spec.Name) {
		b.audit("worker", actor, "deny", verb+": revoked")
		refuse(w, ReasonRevoked, "worker "+spec.Name+" is revoked", http.StatusForbidden)
		return
	}
	if !b.runtimeReady(w) {
		return
	}
	if !b.taskOK(w, actor, verb, req.Task, "") {
		return
	}
	unlock, ok := b.lockWorkerOrRefuse(w, ctx, actor, "session switch", spec.Name)
	if !ok {
		return
	}
	defer unlock()
	if b.isRevoked(spec.Name) {
		b.audit("worker", actor, "deny", verb+": revoked")
		refuse(w, ReasonRevoked, "worker "+spec.Name+" is revoked", http.StatusForbidden)
		return
	}
	phase, err := b.phaseOf(ctx, spec)
	if err != nil {
		b.audit("worker", actor, "error", verb+": phase: "+err.Error())
		refuse(w, ReasonRuntimeError, "runtime error", http.StatusBadGateway)
		return
	}
	if !b.phaseStill(w, actor, verb, phase, onlyIf) {
		return
	}
	if phase == "" {
		b.audit("worker", actor, "deny", verb+": no record")
		refuse(w, ReasonNoRecord, "worker "+spec.Name+" has no record (never started, purged, or a new jail); start it instead: `lever worker start "+spec.Name+"`", http.StatusNotFound)
		return
	}
	store := b.sessions.Store
	lim := b.sessions.Limits(spec.Name)
	maxSessions, maxSize, expiry := lim.MaxSessions, lim.MaxSize, lim.Expiry
	cur, switching, err := store.State(spec.Name)
	if err != nil {
		b.sessionStoreError(w, actor, verb, err)
		return
	}
	stopped := phase == agentrt.PhaseStopped
	if req.Session == cur && switching == "" {
		// Already on it: running stays as it is; suspended is continued,
		// which is what a switch to it would do.
		switch {
		case phase == agentrt.PhaseSuspended:
			b.audit("worker", actor, "allow", verb+": already on it; resuming it")
			b.resumeRecordAs(ctx, w, spec, phase, actor, nil)
		case stopped:
			b.audit("worker", actor, "deny", verb+": already on it, stopped")
			refusePhase(w, ReasonStopped, phase, "worker "+spec.Name+" is on session "+cur+" but stopped, and a stopped worker resumes in a new session; `lever worker resume "+spec.Name+"` starts one", http.StatusConflict)
		default:
			b.audit("worker", actor, "allow", verb+": already on it (phase "+phase+")")
			writeJSON(w, wire.WorkerResponse{Worker: spec.Name, Phase: phase})
		}
		return
	}
	// What waits was sent to the conversation being left. A stopped worker's
	// ended with the stop, and a switch that did not finish must be run again
	// first of all.
	if n := b.queue.count(spec.Name); n > 0 && !stopped && switching == "" {
		if !req.WithQueued {
			b.audit("worker", actor, "deny", fmt.Sprintf("%s: %d messages queued", verb, n))
			refusePhase(w, ReasonMessagesQueued, phase, fmt.Sprintf("%d message(s) wait for worker %s and would reach session %s, not %s, which they were sent to. Let %s take them first (`lever worker resume %s` when it is suspended), or switch with --with-queued to hand them to %s. Nothing was changed", n, spec.Name, req.Session, cur, cur, spec.Name, req.Session), http.StatusConflict)
			return
		}
		b.audit("worker", actor, "allow", fmt.Sprintf("%s: %d messages queued go to it", verb, n))
	}
	stored, err := store.Has(spec.Name, req.Session)
	if err != nil {
		b.sessionStoreError(w, actor, verb, err)
		return
	}
	if !stored {
		list, err := store.List(spec.Name)
		if err != nil {
			b.sessionStoreError(w, actor, verb, err)
			return
		}
		live := 0
		for _, i := range list {
			// Sessions expire at this switch don't count against it.
			if i.Active || i.Name == req.Session || !i.Saved.Before(time.Now().Add(-expiry)) {
				live++
			}
		}
		if live+1 > maxSessions {
			b.audit("worker", actor, "deny", fmt.Sprintf("%s: %d sessions stored, max_sessions %d", verb, live, maxSessions))
			refuse(w, ReasonSessionLimit, fmt.Sprintf("worker %s has %d sessions, its max_sessions; delete one (`lever worker session delete %s SESSION`) or raise workers[].sessions.max_sessions. Nothing was changed", spec.Name, live, spec.Name), http.StatusConflict)
			return
		}
	}
	if stored && stopped {
		// A stopped record resumes in a new session, never the one lever
		// installs.
		b.audit("worker", actor, "deny", verb+": the worker is stopped")
		refusePhase(w, ReasonStopped, phase, "worker "+spec.Name+" is stopped, and a stopped worker resumes in a new session, not a stored one; resume it first (`lever worker resume "+spec.Name+"`), then switch. Nothing was changed", http.StatusConflict)
		return
	}
	task := ""
	if !stored {
		if task = req.Task; strings.TrimSpace(task) == "" {
			if task, err = readWorkerTask(spec); err != nil {
				b.audit("worker", actor, "error", verb+": "+err.Error())
				refuse(w, ReasonConfigFile, "task_file error: "+err.Error()+"; nothing was changed", http.StatusInternalServerError)
				return
			}
		}
	}
	if !b.recordImageOK(ctx, w, spec, actor, "session switch") {
		return
	}
	release, ok := b.admitOrRefuse(ctx, w, actor, "session switch", spec.Name)
	if !ok {
		return
	}
	defer release()
	if !b.resumeChecks(ctx, w, spec, actor) {
		return
	}

	// From here on, a caller that goes away must not leave the worker half
	// switched: the rest runs to its end on its own bound.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), switchBudget)
	defer cancel()
	now := time.Now()
	if gone, err := store.Expire(spec.Name, now, expiry, cur, req.Session); err != nil {
		b.audit("worker", actor, "error", verb+": expire: "+err.Error())
	} else if len(gone) > 0 {
		b.audit("worker", actor, "allow", fmt.Sprintf("%s: expired %d sessions not saved for %v: %s", verb, len(gone), expiry, strings.Join(gone, ", ")))
	}
	// After a switch that did not finish, the home may hold the session it
	// was installing, or part of one: saved under its own name, it can never
	// overwrite a stored session.
	saveAs := cur
	if switching != "" {
		saveAs = "recovered-" + workersession.Stamp(now)
	}
	if err := store.Sweep(spec.Name); err != nil {
		b.audit("worker", actor, "error", verb+": sweep: "+err.Error())
	}
	kept, err := store.UsageOnSave(spec.Name, saveAs)
	if err != nil {
		b.sessionStoreError(w, actor, verb, err)
		return
	}
	const makeRoom = "delete sessions (`lever worker session delete %s SESSION`) or raise workers[].sessions.max_total"
	if kept >= lim.MaxTotal {
		b.audit("worker", actor, "deny", fmt.Sprintf("%s: %d bytes stored, max_total %d", verb, kept, lim.MaxTotal))
		refuse(w, ReasonSessionTotal, fmt.Sprintf("worker %s has %d MiB of sessions stored, its max_total is %d MiB, so session %s could not be saved; "+makeRoom+". The worker was not touched", spec.Name, kept>>20, lim.MaxTotal>>20, cur, spec.Name), http.StatusConflict)
		return
	}
	suspended := false
	switch {
	case stopped:
		err = b.waitWorkerStopped(ctx, spec)
	case phase == agentrt.PhaseSuspended:
		err = b.waitWorkerPhase(ctx, spec, agentrt.PhaseSuspended)
	default:
		markChanged(w)
		if err = b.runtime.Suspend(ctx, spec.Name, b.instanceProject); err == nil {
			suspended = true
			err = b.waitWorkerPhase(ctx, spec, agentrt.PhaseSuspended)
		}
	}
	if err != nil {
		b.audit("worker", actor, "error", verb+": down (phase "+phase+"): "+err.Error())
		refusePhase(w, ReasonRuntimeError, phase, "runtime error: worker "+spec.Name+" did not read "+map[bool]string{true: "stopped", false: "suspended"}[stopped]+" with its container down in time, so it was not switched and its home not touched; it may be suspended: `lever worker resume "+spec.Name+"` continues the session it was on", http.StatusBadGateway)
		return
	}
	// back names where a failure that left the home unchanged leaves the
	// worker. It fails closed: a switch is asked for because the next
	// message belongs to another conversation, so the worker is never put
	// back to run on the session it was on, where that message would land
	// (and a hostile session could make itself unsaveable to keep it).
	back := func(why string) string {
		if !suspended {
			return why + "; the worker is as it was (" + phase + ") on session " + cur
		}
		return why + "; the worker is left suspended on session " + cur + " (not switched): `lever worker resume " + spec.Name + "` continues it, so send nothing meant for another session"
	}
	home := b.sessions.Home(spec.Name)
	raw, found, changed, err := home.CaptureMax(ctx, maxSize)
	switch {
	case errors.Is(err, convbackup.ErrTooLarge):
		b.audit("worker", actor, "deny", verb+": capture "+cur+": "+err.Error())
		refuse(w, ReasonSessionTooLarge, back(fmt.Sprintf("session %s is past its max_size of %d MiB compressed (or lever's limits), so it was not saved and the worker not switched; start a new session with `lever worker new-session %s` (the old one is then lost), or raise workers[].sessions.max_size", cur, maxSize>>20, spec.Name)), http.StatusConflict)
		return
	case errors.Is(err, convbackup.ErrNotPlainDir):
		b.audit("worker", actor, "deny", verb+": capture "+cur+": "+err.Error())
		refuse(w, ReasonSessionUnsaveable, back("session "+cur+" cannot be saved: "+err.Error()), http.StatusConflict)
		return
	case err != nil && !errors.Is(err, convbackup.ErrNoHome):
		b.audit("worker", actor, "error", verb+": capture "+cur+": "+err.Error())
		refuse(w, ReasonRuntimeError, back("saving session "+cur+" failed: "+err.Error()), http.StatusBadGateway)
		return
	}
	if found {
		if int64(len(raw)) > maxSize {
			b.audit("worker", actor, "deny", fmt.Sprintf("%s: session %s is %d bytes compressed, max_size %d", verb, cur, len(raw), maxSize))
			refuse(w, ReasonSessionTooLarge, back(fmt.Sprintf("session %s is %d MiB compressed, past its max_size of %d MiB, so it was not saved and the worker not switched (start a new session with `lever worker new-session %s`, or raise workers[].sessions.max_size)", cur, len(raw)>>20, maxSize>>20, spec.Name)), http.StatusConflict)
			return
		}
		if kept+int64(len(raw)) > lim.MaxTotal {
			b.audit("worker", actor, "deny", fmt.Sprintf("%s: session %s is %d bytes compressed, with %d stored, max_total %d", verb, cur, len(raw), kept, lim.MaxTotal))
			refuse(w, ReasonSessionTotal, back(fmt.Sprintf("saving session %s (%d MiB) would take worker %s past its max_total of %d MiB (%d MiB stored), so it was not saved and the worker not switched; "+makeRoom, cur, len(raw)>>20, spec.Name, lim.MaxTotal>>20, kept>>20, spec.Name)), http.StatusConflict)
			return
		}
		m, err := store.Save(spec.Name, saveAs, strings.NewReader(raw), convbackup.Meta{Created: now.UTC(), Reason: "switch to " + req.Session, Version: b.sessions.Version})
		if err != nil {
			b.audit("worker", actor, "error", verb+": save "+saveAs+": "+err.Error())
			refuse(w, ReasonSessionStore, back("saving session "+saveAs+" to the host failed: "+err.Error()), http.StatusInternalServerError)
			return
		}
		note := ""
		if changed {
			note = " (a transcript changed while it was read)"
		}
		if switching != "" {
			note += "; an earlier switch from " + cur + " to " + switching + " did not finish, so the home was saved as " + saveAs
		}
		b.audit("worker", actor, "allow", fmt.Sprintf("%s: saved %s (%d files, %d bytes)%s", verb, saveAs, m.Files, m.Bytes, note))
	}
	var archive io.Reader
	if stored {
		rc, _, err := store.Open(spec.Name, req.Session)
		if err != nil {
			b.audit("worker", actor, "error", verb+": open: "+err.Error())
			refuse(w, ReasonSessionStore, back("reading session "+req.Session+" from the host failed: "+err.Error()), http.StatusInternalServerError)
			return
		}
		defer rc.Close()
		archive = rc
	}
	// Recorded before the home changes: should the rest fail, the next
	// switch knows the home may not hold cur.
	markChanged(w)
	if err := store.BeginSwitch(spec.Name, cur, req.Session, now); err != nil {
		b.audit("worker", actor, "error", verb+": begin: "+err.Error())
		refuse(w, ReasonSessionStore, back("recording the switch failed: "+err.Error()), http.StatusInternalServerError)
		return
	}
	left := phase
	if suspended {
		left = agentrt.PhaseSuspended
	}
	switch err := home.Replace(ctx, archive, workersession.Stamp(now)); {
	case errors.Is(err, convbackup.ErrNotSwapped):
		b.audit("worker", actor, "error", verb+": replace: "+err.Error())
		if serr := store.SetActive(spec.Name, cur, now); serr != nil {
			b.audit("worker", actor, "error", verb+": restoring the record: "+serr.Error())
		}
		refuse(w, ReasonRuntimeError, back("installing session "+req.Session+" failed, nothing in the home was changed: "+err.Error()), http.StatusBadGateway)
		return
	case errors.Is(err, convbackup.ErrLeftover):
		// The transcripts are swapped, but files of the session left are
		// still there: the worker stays down rather than run beside them.
		b.audit("worker", actor, "error", verb+": "+err.Error())
		if serr := store.SetActive(spec.Name, req.Session, now); serr != nil {
			b.audit("worker", actor, "error", verb+": set active: "+serr.Error())
		}
		refuse(w, ReasonRuntimeError, "runtime error: session "+req.Session+" is installed, but the worker's home still holds files of session "+cur+" that lever could not delete; the worker is left "+left+". `lever worker resume "+spec.Name+"` runs it as it is", http.StatusBadGateway)
		return
	case err != nil:
		// The swap may or may not have happened: the worker stays where it
		// is, and the next switch saves its home under a name of its own.
		b.audit("worker", actor, "error", verb+": replace: "+err.Error())
		refuse(w, ReasonRuntimeError, "runtime error: installing session "+req.Session+" may have changed the worker's home part way; session "+cur+" is saved on the host and the worker is left "+left+". Run the switch again", http.StatusBadGateway)
		return
	}
	if err := store.SetActive(spec.Name, req.Session, now); err != nil {
		b.audit("worker", actor, "error", verb+": set active: "+err.Error())
		refuse(w, ReasonSessionStore, "recording that the worker is on "+req.Session+" failed: "+err.Error()+"; its home holds "+req.Session+" and the worker is left "+left+". Run the switch again", http.StatusInternalServerError)
		return
	}
	if b.isRevoked(spec.Name) {
		b.audit("worker", actor, "deny", verb+": revoked during the switch; the worker is left "+left)
		refuse(w, ReasonRevoked, "worker "+spec.Name+" was revoked during the switch; it is left "+left+" on "+req.Session, http.StatusForbidden)
		return
	}
	if stored {
		b.audit("worker", actor, "allow", verb+": installed (was "+cur+"); continuing it")
		b.resumeRecordAs(ctx, w, spec, agentrt.PhaseSuspended, actor, nil)
		return
	}
	// A new session: the record must read stopped for the hub to start one.
	if !stopped {
		if err := b.runtime.Stop(ctx, spec.Name, b.instanceProject); err != nil {
			b.audit("worker", actor, "error", verb+": stop: "+err.Error())
			refuse(w, ReasonRuntimeError, "runtime error: worker "+spec.Name+" did not stop for its new session "+req.Session+"; its home is empty and session "+cur+" is saved. `lever worker new-session "+spec.Name+"` starts the new session", http.StatusBadGateway)
			return
		}
		if err := b.waitWorkerStopped(ctx, spec); err != nil {
			b.audit("worker", actor, "error", verb+": "+err.Error())
			refuse(w, ReasonRuntimeError, "runtime error: worker "+spec.Name+" did not read stopped in time; its home is empty and session "+cur+" is saved. `lever worker new-session "+spec.Name+"` starts the new session", http.StatusBadGateway)
			return
		}
	}
	b.audit("worker", actor, "allow", verb+": new session (was "+cur+"); "+taskAudit(task))
	b.resumeRecordAs(ctx, w, spec, agentrt.PhaseStopped, actor, &newSession{task: task})
}

// sessionsHomeReset records that a purge or recycle replaced the worker's
// home (workersession.Store.HomeReset). A failure is only logged: the next
// switch still saves under the recorded name.
func (b *Broker) sessionsHomeReset(name string) {
	if b.sessions == nil {
		return
	}
	if err := b.sessions.Store.HomeReset(name, time.Now()); err != nil {
		b.audit("worker", operatorActor, "error", "session reset "+name+": "+err.Error())
	}
}

// handleOperatorWorkerSessionDelete is `lever worker session delete NAME
// SESSION`. It takes the worker's lock, so it never races a switch.
func (b *Broker) handleOperatorWorkerSessionDelete(w http.ResponseWriter, r *http.Request) {
	var req WorkerSessionRequest
	spec, ok := b.operatorWorker(w, r, "session delete", &req, func() string { return req.Worker })
	if !ok {
		return
	}
	verb := "session delete " + spec.Name
	if !b.sessionsReady(w, operatorActor, verb, req.Session) {
		return
	}
	verb += " " + req.Session
	unlock, ok := b.lockWorkerOrRefuse(w, r.Context(), operatorActor, "session delete", spec.Name)
	if !ok {
		return
	}
	defer unlock()
	store := b.sessions.Store
	cur, err := store.Active(spec.Name)
	if err != nil {
		b.sessionStoreError(w, operatorActor, verb, err)
		return
	}
	if cur == req.Session {
		b.audit("worker", operatorActor, "deny", verb+": the active session")
		refuse(w, ReasonActiveSession, "worker "+spec.Name+" is on session "+req.Session+"; switch it to another first", http.StatusConflict)
		return
	}
	switch err := store.Delete(spec.Name, req.Session); {
	case errors.Is(err, workersession.ErrNotFound):
		refuse(w, ReasonNoSession, "worker "+spec.Name+" has no stored session "+req.Session, http.StatusNotFound)
		return
	case err != nil:
		b.sessionStoreError(w, operatorActor, verb, err)
		return
	}
	b.audit("worker", operatorActor, "allow", verb)
	writeJSON(w, WorkerSessionDeleted{Worker: spec.Name, Session: req.Session})
}

// handleOperatorWorkerSessionList is the socket's `session list NAME`.
func (b *Broker) handleOperatorWorkerSessionList(w http.ResponseWriter, r *http.Request) {
	var req WorkerSessionRequest
	spec, ok := b.operatorWorker(w, r, "session list", &req, func() string { return req.Worker })
	if !ok {
		return
	}
	verb := "session list " + spec.Name
	if !b.sessionsReady(w, operatorActor, verb, workersession.DefaultSession) {
		return
	}
	list, err := b.sessions.Store.List(spec.Name)
	if err != nil {
		b.sessionStoreError(w, operatorActor, verb, err)
		return
	}
	writeJSON(w, WorkerSessionList{Worker: spec.Name, Sessions: list})
}

// handleOperatorWorkerSessionExport is the socket's `session export NAME
// SESSION`: the newest save's transcript JSONL (application/x-ndjson), or
// with archive its stored gzip tar (application/gzip). The answer streams;
// one save is read however often it is opened, so a switch that saves
// meanwhile does not mix two.
func (b *Broker) handleOperatorWorkerSessionExport(w http.ResponseWriter, r *http.Request) {
	var req WorkerSessionExportRequest
	spec, ok := b.operatorWorker(w, r, "session export", &req, func() string { return req.Worker })
	if !ok {
		return
	}
	verb := "session export " + spec.Name
	if !b.sessionsReady(w, operatorActor, verb, req.Session) {
		return
	}
	verb += " " + req.Session
	open, err := b.sessions.Store.Opener(spec.Name, req.Session)
	if errors.Is(err, workersession.ErrNotFound) {
		refuse(w, ReasonNoSession, "worker "+spec.Name+" has no stored session "+req.Session, http.StatusNotFound)
		return
	}
	if err != nil {
		b.sessionStoreError(w, operatorActor, verb, err)
		return
	}
	// Check the save opens before the 200 goes out.
	rc, err := open()
	if err != nil {
		b.sessionStoreError(w, operatorActor, verb, err)
		return
	}
	b.audit("worker", operatorActor, "allow", verb)
	if req.Archive {
		defer rc.Close()
		w.Header().Set("Content-Type", "application/gzip")
		if _, err := io.Copy(w, rc); err != nil {
			b.audit("worker", operatorActor, "error", verb+": "+err.Error())
		}
		return
	}
	rc.Close()
	w.Header().Set("Content-Type", "application/x-ndjson")
	if _, err := workersession.Export(r.Context(), w, open); err != nil {
		// Past the first byte the status is sent: the cut answer is all
		// the caller gets, and the audit says why.
		b.audit("worker", operatorActor, "error", verb+": "+err.Error())
	}
}

// sessionsReady refuses when lever keeps no sessions or name is no session
// name.
func (b *Broker) sessionsReady(w http.ResponseWriter, actor, verb, name string) bool {
	if b.sessions == nil || b.sessions.Home == nil {
		b.audit("worker", actor, "deny", verb+": sessions off")
		refuse(w, ReasonSessionsOff, "lever keeps no worker sessions while the state directory is inside the tree the agents mount", http.StatusConflict)
		return false
	}
	if !workersession.ValidName(name) {
		b.audit("worker", actor, "deny", verb+": bad session name")
		refuse(w, ReasonBadSession, "a session name is 1 to 64 lower-case letters, digits, '.', '_' or '-', starting with a letter or digit", http.StatusBadRequest)
		return false
	}
	return true
}

func (b *Broker) sessionStoreError(w http.ResponseWriter, actor, verb string, err error) {
	b.audit("worker", actor, "error", verb+": store: "+err.Error())
	refuse(w, ReasonSessionStore, "the host's session store: "+err.Error()+"; nothing was changed", http.StatusInternalServerError)
}

// waitWorkerPhase waits until the record reads phase and its container is
// down, on the hub and, when wired, in podman.
func (b *Broker) waitWorkerPhase(ctx context.Context, spec WorkerSpec, want string) error {
	last := "none"
	for range stopWaitAttempts {
		phase, cs, err := b.recordOf(ctx, spec)
		switch {
		case err != nil:
			last = "unreadable"
		case phase == want && !agentrt.ContainerLive(cs):
			if b.containerRunning == nil {
				return nil
			}
			live, err := b.containerRunning(ctx, spec.Name)
			if err == nil && !live {
				return nil
			}
			last = want + ", container running"
		default:
			last = cmp.Or(phase, "none")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(b.liveInterval):
		}
	}
	return fmt.Errorf("the %s was not confirmed (last seen: %s)", want, last)
}

// webSessionName is the name of a session the page's New conversation
// starts: web-<UTC date and time>, with a suffix when a stored session
// already has the name (a switch to a stored name would install it instead
// of starting a new one). With sessions off it is only the name: the switch
// refuses before it is used.
func (b *Broker) webSessionName(worker string) (string, error) {
	base := "web-" + b.now().UTC().Format("20060102-150405")
	if b.sessions == nil || b.sessions.Home == nil {
		return base, nil
	}
	// The session the worker is on is not stored until it is left: a name
	// equal to it would answer "already on it" and start nothing.
	cur, err := b.sessions.Store.Active(worker)
	if err != nil {
		return "", err
	}
	name := base
	for i := 2; ; i++ {
		has, err := b.sessions.Store.Has(worker, name)
		if err != nil {
			return "", err
		}
		if !has && name != cur {
			return name, nil
		}
		if i > 99 {
			return "", fmt.Errorf("every session name %s-N is taken", base)
		}
		name = fmt.Sprintf("%s-%d", base, i)
	}
}
