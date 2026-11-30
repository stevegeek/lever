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

	"github.com/stevegeek/lever/internal/convbackup"
	"github.com/stevegeek/lever/internal/scion"
	"github.com/stevegeek/lever/internal/wire"
	"github.com/stevegeek/lever/internal/workersession"
)

// The operator socket's routes for `lever worker session switch|delete`.
// `list` and `export` read the store directly.
const (
	PathOperatorWorkerSessionSwitch = "/operator/worker/session/switch"
	PathOperatorWorkerSessionDelete = "/operator/worker/session/delete"
)

// Refusal reasons of the session verbs (see the list in reason.go).
const (
	ReasonSessionsOff     = "sessions-off"      // 409: the state directory is inside the tree, so lever keeps no sessions
	ReasonBadSession      = "bad-session"       // 400: the session name is not 1 to 64 letters, digits, '.', '_' or '-'
	ReasonNoSession       = "no-session"        // 404 (delete): the worker has no stored session of that name
	ReasonActiveSession   = "active-session"    // 409 (delete): the worker is on that session
	ReasonSessionLimit    = "session-limit"     // 409 (switch): the worker has max_sessions sessions; a new one is refused
	ReasonSessionTooLarge = "session-too-large" // 409 (switch): the session being left is past max_size; the worker stays on it
	ReasonStopped         = "stopped"           // 409 (switch to a stored session): the worker is stopped; resume it first
	ReasonSessionStore    = "session-store"     // 500: the host's session store is unreadable or not private
)

// WorkerSessionRequest is the body of the session routes. Task is only for a
// switch to a new session: the task it starts on, as for new-session.
type WorkerSessionRequest struct {
	Worker  string `json:"worker"`
	Session string `json:"session"`
	Task    string `json:"task,omitempty"`
}

// WorkerSessionDeleted answers a delete.
type WorkerSessionDeleted struct {
	Worker  string `json:"worker"`
	Session string `json:"session"`
}

// SessionHome moves a worker's transcripts in and out of its home in the
// jail (convbackup.Guest does it).
type SessionHome interface {
	Capture(ctx context.Context) (archive string, found, changed bool, err error)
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
	Limits func(worker string) (maxSessions int, maxSize int64, expiry time.Duration)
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
func (b *Broker) handleOperatorWorkerSessionSwitch(w http.ResponseWriter, r *http.Request) {
	var req WorkerSessionRequest
	spec, ok := b.operatorWorker(w, r, "session switch", &req, func() string { return req.Worker })
	if !ok {
		return
	}
	verb := "session switch " + spec.Name
	if !b.sessionsReady(w, verb, req.Session) {
		return
	}
	verb += " " + req.Session
	if b.isRevoked(spec.Name) {
		b.audit("worker", operatorActor, "deny", verb+": revoked")
		refuse(w, ReasonRevoked, "worker "+spec.Name+" is revoked", http.StatusForbidden)
		return
	}
	if !b.runtimeReady(w) {
		return
	}
	if !b.taskOK(w, operatorActor, verb, req.Task, "") {
		return
	}
	ctx := r.Context()
	unlock, ok := b.lockWorkerOrRefuse(w, ctx, operatorActor, "session switch", spec.Name)
	if !ok {
		return
	}
	defer unlock()
	if b.isRevoked(spec.Name) {
		b.audit("worker", operatorActor, "deny", verb+": revoked")
		refuse(w, ReasonRevoked, "worker "+spec.Name+" is revoked", http.StatusForbidden)
		return
	}
	phase, err := b.phaseOf(ctx, spec)
	if err != nil {
		b.audit("worker", operatorActor, "error", verb+": phase: "+err.Error())
		refuse(w, ReasonRuntimeError, "runtime error", http.StatusBadGateway)
		return
	}
	if phase == "" {
		b.audit("worker", operatorActor, "deny", verb+": no record")
		refuse(w, ReasonNoRecord, "worker "+spec.Name+" has no record on the hub (never started, purged, or a new jail); start it instead: `lever worker start "+spec.Name+"`", http.StatusNotFound)
		return
	}
	store := b.sessions.Store
	maxSessions, maxSize, expiry := b.sessions.Limits(spec.Name)
	cur, err := store.Active(spec.Name)
	if err != nil {
		b.sessionStoreError(w, verb, err)
		return
	}
	if req.Session == cur {
		b.audit("worker", operatorActor, "allow", verb+": already on it (phase "+phase+")")
		writeJSON(w, wire.WorkerResponse{Worker: spec.Name, Phase: phase})
		return
	}
	now := time.Now()
	if gone, err := store.Expire(spec.Name, now, expiry, cur, req.Session); err != nil {
		b.sessionStoreError(w, verb, err)
		return
	} else if len(gone) > 0 {
		b.audit("worker", operatorActor, "allow", fmt.Sprintf("%s: expired %d sessions not saved for %v: %s", verb, len(gone), expiry, strings.Join(gone, ", ")))
	}
	stored, err := store.Has(spec.Name, req.Session)
	if err != nil {
		b.sessionStoreError(w, verb, err)
		return
	}
	if !stored {
		list, err := store.List(spec.Name)
		if err != nil {
			b.sessionStoreError(w, verb, err)
			return
		}
		if len(list)+1 > maxSessions {
			b.audit("worker", operatorActor, "deny", fmt.Sprintf("%s: %d sessions stored, max_sessions %d", verb, len(list), maxSessions))
			refuse(w, ReasonSessionLimit, fmt.Sprintf("worker %s has %d sessions, its max_sessions; delete one (`lever worker session delete %s SESSION`) or raise workers[].sessions.max_sessions. Nothing was changed", spec.Name, len(list), spec.Name), http.StatusConflict)
			return
		}
	}
	stopped := phase == scion.PhaseStopped
	if stored && stopped {
		// A stopped record resumes in a new session, never the one lever
		// installs.
		b.audit("worker", operatorActor, "deny", verb+": the worker is stopped")
		refusePhase(w, ReasonStopped, phase, "worker "+spec.Name+" is stopped, and a stopped worker resumes in a new session, not a stored one; resume it first (`lever worker resume "+spec.Name+"`), then switch. Nothing was changed", http.StatusConflict)
		return
	}
	task := ""
	if !stored {
		if task = req.Task; strings.TrimSpace(task) == "" {
			if task, err = readWorkerTask(spec); err != nil {
				b.audit("worker", operatorActor, "error", verb+": "+err.Error())
				refuse(w, ReasonConfigFile, "task_file error: "+err.Error()+"; nothing was changed", http.StatusInternalServerError)
				return
			}
		}
	}
	if err := b.checkAgentRole(ctx, spec.Name); err != nil {
		b.audit("worker", operatorActor, "deny", verb+": "+err.Error())
		refuse(w, ReasonRoleMismatch, err.Error(), http.StatusConflict)
		return
	}
	if !b.recordImageOK(ctx, w, spec, operatorActor, "session switch") {
		return
	}
	release, ok := b.admitOrRefuse(ctx, w, operatorActor, "session switch", spec.Name)
	if !ok {
		return
	}
	defer release()
	if !b.resumeChecks(ctx, w, spec, operatorActor) {
		return
	}

	// From the suspend on, a caller that goes away must not leave the worker
	// half switched: the rest runs to its end on its own bound.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), switchBudget)
	defer cancel()
	suspended := false
	if phase != scion.PhaseSuspended && !stopped {
		if err := b.runtime.Suspend(ctx, spec.Name, b.instanceProject); err != nil {
			b.audit("worker", operatorActor, "error", verb+": suspend (phase "+phase+"): "+err.Error())
			refusePhase(w, ReasonRuntimeError, phase, "runtime error: worker "+spec.Name+" did not suspend, so it was not switched; check `lever worker list` and try again", http.StatusBadGateway)
			return
		}
		if err := b.waitWorkerPhase(ctx, spec, scion.PhaseSuspended); err != nil {
			b.audit("worker", operatorActor, "error", verb+": "+err.Error())
			refuse(w, ReasonRuntimeError, "runtime error: worker "+spec.Name+" did not read suspended with its container down in time, so it was not switched; it may be suspended: `lever worker resume "+spec.Name+"` continues the session it was on", http.StatusBadGateway)
			return
		}
		suspended = true
	}
	// back puts the worker back on the session it was on, for a failure
	// that left its home unchanged.
	back := func(why string) string {
		if !suspended {
			return why + "; the worker is as it was (" + phase + ") on session " + cur
		}
		if err := b.runtime.Resume(ctx, spec.Name, b.instanceProject); err != nil {
			b.audit("worker", operatorActor, "error", verb+": resuming it back: "+err.Error())
			return why + "; resuming the worker on session " + cur + " failed too: `lever worker resume " + spec.Name + "`"
		}
		return why + "; the worker was resumed on session " + cur
	}
	home := b.sessions.Home(spec.Name)
	raw, found, changed, err := home.Capture(ctx)
	if err != nil && !errors.Is(err, convbackup.ErrNoHome) {
		b.audit("worker", operatorActor, "error", verb+": capture "+cur+": "+err.Error())
		refuse(w, ReasonRuntimeError, back("saving session "+cur+" failed: "+err.Error()), http.StatusBadGateway)
		return
	}
	if found {
		if int64(len(raw)) > maxSize {
			b.audit("worker", operatorActor, "deny", fmt.Sprintf("%s: session %s is %d bytes compressed, max_size %d", verb, cur, len(raw), maxSize))
			refuse(w, ReasonSessionTooLarge, back(fmt.Sprintf("session %s is %d MiB compressed, past its max_size of %d MiB, so it was not saved and the worker not switched (start a new session with `lever worker new-session %s`, or raise workers[].sessions.max_size)", cur, len(raw)>>20, maxSize>>20, spec.Name)), http.StatusConflict)
			return
		}
		m, err := store.Save(spec.Name, cur, strings.NewReader(raw), convbackup.Meta{Created: now.UTC(), Reason: "switch to " + req.Session, Version: b.sessions.Version})
		if err != nil {
			b.audit("worker", operatorActor, "error", verb+": save "+cur+": "+err.Error())
			refuse(w, ReasonSessionStore, back("saving session "+cur+" to the host failed: "+err.Error()), http.StatusInternalServerError)
			return
		}
		note := ""
		if changed {
			note = " (a transcript changed while it was read)"
		}
		b.audit("worker", operatorActor, "allow", fmt.Sprintf("%s: saved %s (%d files, %d bytes)%s", verb, cur, m.Files, m.Bytes, note))
	}
	var archive io.Reader
	if stored {
		rc, _, err := store.Open(spec.Name, req.Session)
		if err != nil {
			b.audit("worker", operatorActor, "error", verb+": open: "+err.Error())
			refuse(w, ReasonSessionStore, back("reading session "+req.Session+" from the host failed: "+err.Error()), http.StatusInternalServerError)
			return
		}
		defer rc.Close()
		archive = rc
	}
	stamp := now.UTC().Format("20060102T150405Z")
	switch err := home.Replace(ctx, archive, stamp); {
	case errors.Is(err, convbackup.ErrNotSwapped):
		b.audit("worker", operatorActor, "error", verb+": replace: "+err.Error())
		refuse(w, ReasonRuntimeError, back("installing session "+req.Session+" failed, nothing in the home was changed: "+err.Error()), http.StatusBadGateway)
		return
	case errors.Is(err, convbackup.ErrLeftover):
		// The transcripts are swapped; only some of the per-session state
		// of the session left could not be deleted.
		b.audit("worker", operatorActor, "error", verb+": "+err.Error())
	case err != nil:
		// The swap may or may not have happened: leave the worker where it
		// is, the session it left is saved.
		b.audit("worker", operatorActor, "error", verb+": replace: "+err.Error())
		left := phase
		if suspended {
			left = scion.PhaseSuspended
		}
		refuse(w, ReasonRuntimeError, "runtime error: installing session "+req.Session+" may have changed the worker's home part way; session "+cur+" is saved on the host and the worker is left "+left+". Run the switch again", http.StatusBadGateway)
		return
	}
	if err := store.SetActive(spec.Name, req.Session, now); err != nil {
		b.audit("worker", operatorActor, "error", verb+": set active: "+err.Error())
		refuse(w, ReasonSessionStore, "recording that the worker is on "+req.Session+" failed: "+err.Error()+"; the worker's home holds "+req.Session+" and the worker is left suspended. Run the switch again", http.StatusInternalServerError)
		return
	}
	if b.isRevoked(spec.Name) {
		b.audit("worker", operatorActor, "deny", verb+": revoked during the switch; the worker is left suspended")
		refuse(w, ReasonRevoked, "worker "+spec.Name+" was revoked during the switch; it is left suspended on "+req.Session, http.StatusForbidden)
		return
	}
	if stored {
		b.audit("worker", operatorActor, "allow", verb+": installed (was "+cur+"); continuing it")
		b.resumeRecordAs(ctx, w, spec, scion.PhaseSuspended, operatorActor, nil)
		return
	}
	// A new session: the record must read stopped for the hub to start one.
	if !stopped {
		if err := b.runtime.Stop(ctx, spec.Name, b.instanceProject); err != nil {
			b.audit("worker", operatorActor, "error", verb+": stop: "+err.Error())
			refuse(w, ReasonRuntimeError, "runtime error: worker "+spec.Name+" did not stop for its new session "+req.Session+"; its home is empty and session "+cur+" is saved. `lever worker new-session "+spec.Name+"` starts the new session", http.StatusBadGateway)
			return
		}
		if err := b.waitWorkerStopped(ctx, spec); err != nil {
			b.audit("worker", operatorActor, "error", verb+": "+err.Error())
			refuse(w, ReasonRuntimeError, "runtime error: worker "+spec.Name+" did not read stopped in time; its home is empty and session "+cur+" is saved. `lever worker new-session "+spec.Name+"` starts the new session", http.StatusBadGateway)
			return
		}
	}
	b.audit("worker", operatorActor, "allow", verb+": new session (was "+cur+"); "+taskAudit(task))
	b.resumeRecordAs(ctx, w, spec, scion.PhaseStopped, operatorActor, &newSession{task: task})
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
	if !b.sessionsReady(w, verb, req.Session) {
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
		b.sessionStoreError(w, verb, err)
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
		b.sessionStoreError(w, verb, err)
		return
	}
	b.audit("worker", operatorActor, "allow", verb)
	writeJSON(w, WorkerSessionDeleted{Worker: spec.Name, Session: req.Session})
}

// sessionsReady refuses when lever keeps no sessions or name is no session
// name.
func (b *Broker) sessionsReady(w http.ResponseWriter, verb, name string) bool {
	if b.sessions == nil || b.sessions.Home == nil {
		b.audit("worker", operatorActor, "deny", verb+": sessions off")
		refuse(w, ReasonSessionsOff, "lever keeps no worker sessions while the state directory is inside the tree the agents mount", http.StatusConflict)
		return false
	}
	if !workersession.ValidName(name) {
		b.audit("worker", operatorActor, "deny", verb+": bad session name")
		refuse(w, ReasonBadSession, "a session name is 1 to 64 letters, digits, '.', '_' or '-', starting with a letter or digit", http.StatusBadRequest)
		return false
	}
	return true
}

func (b *Broker) sessionStoreError(w http.ResponseWriter, verb string, err error) {
	b.audit("worker", operatorActor, "error", verb+": store: "+err.Error())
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
		case phase == want && !scion.ContainerLive(cs):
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
