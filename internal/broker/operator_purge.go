package broker

import (
	"context"
	"errors"
	"net/http"
	"regexp"

	"github.com/stevegeek/lever/internal/agentrt"
)

// PathOperatorWorkerPurge is `lever worker purge`'s route on the 0600
// operator socket.
const PathOperatorWorkerPurge = "/operator/worker/purge"

// ReasonNotOrphan refuses an orphan purge of a name that is a declared
// worker (403): purge it as a worker.
const ReasonNotOrphan = "not-orphan"

// WorkerPurgeRequest is the body of PathOperatorWorkerPurge. Orphan names a
// record of the instance's project that is neither the manager nor a
// declared worker.
type WorkerPurgeRequest struct {
	Worker string `json:"worker"`
	Orphan bool   `json:"orphan,omitempty"`
}

// WorkerPurgeResponse answers a purge that deleted the record, or found none
// for a declared worker. Was is the record's phase label before ("none": no
// record). CutoffUnsaved: the certificate cutoff holds until the broker
// restarts but was not saved.
type WorkerPurgeResponse struct {
	Worker        string `json:"worker"`
	Was           string `json:"was"`
	CutoffUnsaved bool   `json:"cutoff_unsaved,omitempty"`
}

// purgeNameRE mirrors config.nameRE. An orphan's name is hub text, so it is
// checked before it reaches the audit log or the scion argv.
var purgeNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// IsAgentName reports whether s has the shape of an agent name.
func IsAgentName(s string) bool { return purgeNameRE.MatchString(s) }

// handleOperatorWorkerPurge deletes a worker's record and staged ticket
// (never its workspace), under the worker's lock, then supersedes the
// certificates issued to it. Like the purge it replaces, it does not wait for
// the worker to stop: the operator's --force is the confirmation. A declared
// worker with no record is only superseded. An orphan must have a record.
func (b *Broker) handleOperatorWorkerPurge(w http.ResponseWriter, r *http.Request) {
	var req WorkerPurgeRequest
	if err := decodeBody(w, r, jailBodyLimit, &req); err != nil {
		b.audit("worker", operatorActor, "deny", "purge: bad body")
		refuse(w, ReasonBadRequest, "bad request", http.StatusBadRequest)
		return
	}
	name := req.Worker
	if !purgeNameRE.MatchString(name) {
		b.audit("worker", operatorActor, "deny", "purge: not an agent name")
		refuse(w, ReasonBadRequest, "bad request: not an agent name", http.StatusBadRequest)
		return
	}
	verb := "purge " + name
	if req.Orphan {
		verb = "purge orphan " + name
	}
	if name == b.manager || name == b.managerSlug {
		b.audit("worker", operatorActor, "deny", verb+": the manager is never purged")
		refuse(w, ReasonNotAWorker, "the manager is never purged (it is run with `lever up`)", http.StatusForbidden)
		return
	}
	// A spawned agent is destroyed, which also revokes its name for good.
	// A destroyed one whose record is somehow back is an orphan.
	if rec, spawned := b.workers.record(name); spawned && (rec.State != AgentDestroyed || !req.Orphan) {
		b.audit("worker", operatorActor, "deny", verb+": a spawned agent")
		refuse(w, ReasonSpawned, name+" was spawned from a template: destroy it with `lever agent destroy "+name+"`", http.StatusForbidden)
		return
	}
	declared := b.workers.has(name)
	switch {
	case req.Orphan && declared:
		b.audit("worker", operatorActor, "deny", verb+": a declared worker")
		refuse(w, ReasonNotOrphan, name+" is a worker of the running broker, not an orphan: purge it without --orphan (or, if you removed it from lever.yaml, run `lever reload` first)", http.StatusForbidden)
		return
	case !req.Orphan && !declared:
		b.audit("worker", operatorActor, "deny", verb+": not a declared worker")
		refuse(w, ReasonNotAWorker, "not a worker of the running broker (a record that is neither the manager nor a declared worker is purged with --orphan; a worker added to lever.yaml needs `lever reload` first)", http.StatusForbidden)
		return
	}
	if !b.runtimeReady(w) {
		return
	}
	if b.purger == nil {
		b.audit("worker", operatorActor, "error", verb+": no purge channel is wired (DispatchConfig.Purge)")
		refuse(w, ReasonRuntimeUnavailable, "worker purge unavailable", http.StatusBadGateway)
		return
	}
	if req.Orphan && b.purgeHubOrphan(w, r.Context(), name, verb) {
		return
	}
	if !b.migrationReady(w, operatorActor, verb, name) {
		return
	}
	// Never queued: a purge that waited would delete a record the start it
	// waited for had just made.
	unlock, ok := b.tryLockWorker(name)
	if !ok {
		b.audit("worker", operatorActor, "deny", verb+": busy (another lifecycle operation holds the worker)")
		refuse(w, ReasonBusy, "busy: another start, resume, stop or heal of "+name+" is under way; nothing was deleted. Try again shortly.", http.StatusServiceUnavailable)
		return
	}
	defer unlock()
	ctx := r.Context()
	agents, err := b.runtime.List(ctx, b.instanceProject)
	if err != nil {
		b.audit("worker", operatorActor, "error", verb+": list: "+err.Error())
		refuse(w, ReasonRuntimeError, "runtime error; nothing was deleted", http.StatusBadGateway)
		return
	}
	resp := WorkerPurgeResponse{Worker: name, Was: PhaseNone}
	if rec := agentrt.FindAgent(agents, name); rec != nil {
		resp.Was = agentrt.PhaseLabel(rec.Phase)
		err := b.purgeRecord(ctx, name, "purged by the operator")
		if err == nil {
			b.sessionsHomeReset(name)
		}
		if err != nil {
			b.audit("worker", operatorActor, "error", verb+": (phase "+resp.Was+"): "+err.Error())
			refuse(w, ReasonRuntimeError, "runtime error: the record of "+name+" was not deleted, or its delete was not confirmed; its certificates were left alone. "+
				"Check `lever worker list`, then purge again.", http.StatusBadGateway)
			return
		}
	} else if req.Orphan {
		b.audit("worker", operatorActor, "deny", verb+": no record")
		refuse(w, ReasonNoRecord, "there is no record named "+name+"; there is nothing to purge", http.StatusNotFound)
		return
	}
	if err := b.Supersede(name); err != nil {
		resp.CutoffUnsaved = true
		b.audit("worker", operatorActor, "error", verb+": saving the certificate cutoff: "+err.Error())
	}
	b.audit("worker", operatorActor, "allow", verb+": record deleted (was "+resp.Was+"), certificates superseded, workspace kept")
	writeJSON(w, resp)
}

// purgeHubOrphan purges an orphan that is a hub record only: no runtime
// record of that name, but a record on scion's hub, which the runtime never
// lists. No agent runs on scion any more, so such a record is one the
// migration left (MigrateReport.Left: a name lever does not know), and
// apply and doctor fail while the hub holds any. This is the operator's way
// to clear one, through the migration's own scion client
// (MigrationConfig.Legacy), and the only scion delete outside the migration
// route. It deletes the record with `scion delete` and confirms the delete
// by a fresh list of the recorded hub project (MigrationConfig.HubAgents).
// It reports whether it answered; false leaves the request to the runtime
// path (a runtime record, or no record anywhere).
func (b *Broker) purgeHubOrphan(w http.ResponseWriter, ctx context.Context, name, verb string) bool {
	if b.migration == nil || b.migration.Legacy == nil || b.migration.HubAgents == nil {
		return false
	}
	unlock, ok := b.tryLockWorker(name)
	if !ok {
		b.audit("worker", operatorActor, "deny", verb+": busy (another lifecycle operation holds the worker)")
		refuse(w, ReasonBusy, "busy: another start, resume, stop or heal of "+name+" is under way; nothing was deleted. Try again shortly.", http.StatusServiceUnavailable)
		return true
	}
	defer unlock()
	agents, err := b.runtime.List(ctx, b.instanceProject)
	if err != nil {
		b.audit("worker", operatorActor, "error", verb+": list: "+err.Error())
		refuse(w, ReasonRuntimeError, "runtime error; nothing was deleted", http.StatusBadGateway)
		return true
	}
	if agentrt.FindAgent(agents, name) != nil {
		return false
	}
	hub, err := b.migration.HubAgents(ctx)
	if err != nil {
		b.audit("worker", operatorActor, "error", verb+": hub list: "+err.Error())
		refuse(w, ReasonRuntimeError, "runtime error: the hub's records could not be read; nothing was deleted", http.StatusBadGateway)
		return true
	}
	rec := agentrt.FindAgent(hub, name)
	if rec == nil {
		return false
	}
	was := agentrt.PhaseLabel(rec.Phase)
	if err := b.migration.Legacy.Delete(ctx, name, b.instanceProject); err != nil && !errors.Is(err, agentrt.ErrDeleteUnconfirmed) {
		b.audit("worker", operatorActor, "error", verb+": hub delete (phase "+was+"): "+err.Error())
		refuse(w, ReasonRuntimeError, "runtime error: the hub record of "+name+" was not deleted; check `lever doctor`, then purge again.", http.StatusBadGateway)
		return true
	}
	after, err := b.migration.HubAgents(ctx)
	if err != nil || agentrt.FindAgent(after, name) != nil {
		b.audit("worker", operatorActor, "error", verb+": the hub delete is not confirmed (phase "+was+")")
		refuse(w, ReasonRuntimeError, "runtime error: the delete of the hub record of "+name+" was not confirmed; check `lever doctor`, then purge again.", http.StatusBadGateway)
		return true
	}
	resp := WorkerPurgeResponse{Worker: name, Was: was}
	if err := b.Supersede(name); err != nil {
		resp.CutoffUnsaved = true
		b.audit("worker", operatorActor, "error", verb+": saving the certificate cutoff: "+err.Error())
	}
	b.audit("worker", operatorActor, "allow", verb+": hub record deleted (was "+was+"), certificates superseded")
	writeJSON(w, resp)
	return true
}
