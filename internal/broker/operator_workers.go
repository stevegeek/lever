package broker

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/wire"
)

// The operator's worker verbs below are on the 0600 operator socket only, as
// handleOperatorWorkerResume is: the socket's file permissions are the gate,
// and they grant no manager or worker anything. Each runs the manager's verb
// with the operator as the actor, so the worker's lock, the role, workspace
// and shared-folder checks, the running-worker cap and the recycle rate limit
// are the same for both callers.

// WorkerActivitySource marks WorkerListEntry.Activity as the worker's own
// word: scion's harness hooks inside the worker's container report it. Phase
// and Container are hub text the worker can set too.
const WorkerActivitySource = "worker-reported"

// PhaseNone is WorkerListEntry.Phase for a declared worker the hub has no
// record of.
const PhaseNone = "none"

// WorkerListEntry is one declared worker in `lever worker list`. Every string
// is a known label (agentrt.PhaseLabel and friends), never hub text: phase,
// activity and container status are agent-settable.
type WorkerListEntry struct {
	Name           string     `json:"name"`
	Phase          string     `json:"phase"`
	Activity       string     `json:"activity"`
	ActivitySource string     `json:"activity_source"`
	LastActivity   *time.Time `json:"last_activity"`
	Container      string     `json:"container"`
	// IdleAtPrompt is nil when the evidence does not settle it. It derives
	// from Activity, so it is worker-reported too.
	IdleAtPrompt *bool `json:"idle_at_prompt"`
	// QueuedMessages counts the messages the broker holds for it until it
	// runs again.
	QueuedMessages int `json:"queued_messages"`
}

// WorkerListResponse is the answer of GET PathOperatorWorkerList.
type WorkerListResponse struct {
	Workers []WorkerListEntry `json:"workers"`
	// Orphans are the project's hub records that are neither the manager
	// nor a declared worker, sorted by name. Nothing drives them, and a
	// running one counts against broker.max_running_workers.
	Orphans []OrphanEntry `json:"orphans,omitempty"`
	// UnnamedOrphans counts orphans whose name is not an agent name, so
	// is not shown.
	UnnamedOrphans int `json:"unnamed_orphans,omitempty"`
}

// OrphanEntry is one orphan record: its name and phase label.
type OrphanEntry struct {
	Name  string `json:"name"`
	Phase string `json:"phase"`
}

// orphansOf splits agents' records that are neither the manager nor a
// registered worker into named orphans (sorted) and a count of the rest.
// A record's slug is hub text, so only an agent-shaped name leaves here.
func (b *Broker) orphansOf(agents []agentrt.Agent) (named []OrphanEntry, unnamed int) {
	for _, a := range agents {
		if a.Slug == b.managerSlug || a.Slug == b.manager || b.workers.has(a.Slug) {
			continue
		}
		if !purgeNameRE.MatchString(a.Slug) {
			unnamed++
			continue
		}
		named = append(named, OrphanEntry{Name: a.Slug, Phase: agentrt.PhaseLabel(a.Phase)})
	}
	slices.SortFunc(named, func(x, y OrphanEntry) int { return strings.Compare(x.Name, y.Name) })
	return named, unnamed
}

func (b *Broker) handleOperatorWorkerList(w http.ResponseWriter, r *http.Request) {
	if !b.runtimeReady(w) {
		return
	}
	agents, err := b.runtime.List(r.Context(), b.instanceProject)
	if err != nil {
		b.audit("worker", operatorActor, "error", "list: "+err.Error())
		refuse(w, ReasonRuntimeError, "runtime error", http.StatusBadGateway)
		return
	}
	bySlug := make(map[string]agentrt.Agent, len(agents))
	for _, a := range agents {
		bySlug[a.Slug] = a
	}
	names := b.workers.names()
	out := WorkerListResponse{Workers: make([]WorkerListEntry, 0, len(names))}
	for _, name := range names {
		stranded := func() bool { return b.strandedCreated(r.Context(), name) }
		e := workerListEntry(name, bySlug[name], bySlug[name].Slug == name, stranded)
		e.QueuedMessages = b.queue.count(name)
		out.Workers = append(out.Workers, e)
	}
	out.Orphans, out.UnnamedOrphans = b.orphansOf(agents)
	writeJSON(w, out)
}

// workerListEntry reads a running record over a created container as down
// when stranded (nil = not asked) says podman created it in an earlier guest
// boot (T0314, T0320): a guest kill between create and start leaves one, and only a
// resume recovers it. stranded runs only for that shape of record.
func workerListEntry(name string, a agentrt.Agent, found bool, stranded func() bool) WorkerListEntry {
	e := WorkerListEntry{Name: name, Phase: PhaseNone, ActivitySource: WorkerActivitySource}
	if !found {
		e.IdleAtPrompt = new(bool)
		return e
	}
	e.Phase = agentrt.PhaseLabel(a.Phase)
	if agentrt.RunningContainerDown(e.Phase, a.ContainerStatus) ||
		(e.Phase == agentrt.PhaseRunning && strings.EqualFold(a.ContainerStatus, "created") && stranded != nil && stranded()) {
		e.Phase = PhaseRunningContainerDownToken
	}
	e.Activity = agentrt.ActivityLabel(a.Activity)
	e.Container = agentrt.ContainerLabel(a.ContainerStatus)
	if !a.LastActivityEvent.IsZero() {
		t := a.LastActivityEvent.UTC()
		e.LastActivity = &t
	}
	e.IdleAtPrompt = idleAtPrompt(e.Phase, e.Activity)
	return e
}

// idleAtPrompt settles only what the record shows plainly. A worker that is
// not running has no prompt. stalled is set by the hub's sweeper both for a
// harness idle at its prompt and for one that cannot reach the model, so it
// and every other activity stay unknown. A failed turn (harness_error,
// quota_exhausted, degenerate_output) counts as idle: the harness waits at its
// prompt for the next message, which retries the turn.
func idleAtPrompt(phase, activity string) *bool {
	v := func(b bool) *bool { return &b }
	if phase != agentrt.PhaseRunning {
		return v(false)
	}
	switch activity {
	case agentrt.ActivityWaitingForInput, agentrt.ActivityCompleted, agentrt.ActivityIdle:
		return v(true)
	case agentrt.ActivityWorking, "thinking", "executing":
		return v(false)
	}
	if agentrt.ActivityTurnFailed(activity) {
		return v(true)
	}
	return nil
}

// operatorWorker decodes an operator worker request into req and resolves
// its worker. The manager is not a worker here: `lever up` owns it.
func (b *Broker) operatorWorker(w http.ResponseWriter, r *http.Request, verb string, req any, name func() string) (WorkerSpec, bool) {
	if err := decodeBody(w, r, jailBodyLimit, req); err != nil {
		b.audit("worker", operatorActor, "deny", verb+": bad body")
		refuse(w, ReasonBadRequest, "bad request", http.StatusBadRequest)
		return WorkerSpec{}, false
	}
	spec, ok := b.workerSpec(name())
	if !ok {
		b.audit("worker", operatorActor, "deny", verb+": not a declared worker")
		refuse(w, ReasonNotAWorker, "not a declared worker (the manager is started with `lever up`)", http.StatusForbidden)
		return WorkerSpec{}, false
	}
	return spec, true
}

// handleOperatorWorkerStart is `lever worker start NAME`: the manager's start
// verb. With no task in the request, a fresh start takes the worker's
// task_file.
func (b *Broker) handleOperatorWorkerStart(w http.ResponseWriter, r *http.Request) {
	var req wire.WorkerStartRequest
	spec, ok := b.operatorWorker(w, r, "start", &req, func() string { return req.Worker })
	if !ok {
		return
	}
	if b.isRevoked(spec.Name) {
		b.audit("worker", operatorActor, "deny", "start "+spec.Name+": revoked")
		refuse(w, ReasonRevoked, "worker "+spec.Name+" is revoked", http.StatusForbidden)
		return
	}
	if !b.runtimeReady(w) {
		return
	}
	b.startWorker(r.Context(), w, spec, req.Task, true, operatorActor)
}

// handleOperatorWorkerRecycle is `lever worker recycle NAME`: the manager's
// recycle verb, for any declared worker (recyclable gates only the manager).
// With no task in the request, the fresh start takes the worker's task_file.
func (b *Broker) handleOperatorWorkerRecycle(w http.ResponseWriter, r *http.Request) {
	var req wire.WorkerStartRequest
	spec, ok := b.operatorWorker(w, r, "recycle", &req, func() string { return req.Worker })
	if !ok {
		return
	}
	if b.isRevoked(spec.Name) {
		b.audit("worker", operatorActor, "deny", "recycle "+spec.Name+": revoked")
		refuse(w, ReasonRevoked, "worker "+spec.Name+" is revoked; nothing was deleted", http.StatusForbidden)
		return
	}
	if !b.runtimeReady(w) {
		return
	}
	b.recycleWorker(r.Context(), w, spec, req.Task, true, operatorActor)
}

func (b *Broker) handleOperatorWorkerSuspend(w http.ResponseWriter, r *http.Request) {
	b.operatorWorkerHalt(w, r, "suspend", func(ctx context.Context, name string) error {
		return b.runtime.Suspend(ctx, name, b.instanceProject)
	})
}

func (b *Broker) handleOperatorWorkerStop(w http.ResponseWriter, r *http.Request) {
	b.operatorWorkerHalt(w, r, "stop", func(ctx context.Context, name string) error {
		return b.runtime.Stop(ctx, name, b.instanceProject)
	})
}

// operatorWorkerHalt is the manager's stop or suspend verb (workerVerb) for
// the operator, under the worker's lock: scion is always asked, since the
// phase is hub text a worker can set and a worker that claims to be stopped
// must not escape a stop. A worker with no record is refused, since scion
// has nothing to act on. Neither verb checks revocation: both take authority
// away.
func (b *Broker) operatorWorkerHalt(w http.ResponseWriter, r *http.Request, verb string, do func(context.Context, string) error) {
	var req wire.WorkerRequest
	spec, ok := b.operatorWorker(w, r, verb, &req, func() string { return req.Worker })
	if !ok {
		return
	}
	if !b.runtimeReady(w) {
		return
	}
	b.haltWorker(w, r.Context(), spec, verb, operatorActor, do)
}

// haltWorker is operatorWorkerHalt once the worker is known: actor is the
// operator, or a remote caller the operator socket speaks for.
func (b *Broker) haltWorker(w http.ResponseWriter, ctx context.Context, spec WorkerSpec, verb, actor string, do func(context.Context, string) error) {
	unlock, ok := b.lockWorkerOrRefuse(w, ctx, actor, verb, spec.Name)
	if !ok {
		return
	}
	defer unlock()
	agents, err := b.runtime.List(ctx, b.instanceProject)
	if err != nil {
		b.audit("worker", actor, "error", verb+" "+spec.Name+": list: "+err.Error())
		refuse(w, ReasonRuntimeError, "runtime error", http.StatusBadGateway)
		return
	}
	if !slices.ContainsFunc(agents, func(a agentrt.Agent) bool { return a.Slug == spec.Name }) {
		b.audit("worker", actor, "deny", verb+" "+spec.Name+": no record")
		refuse(w, ReasonNoRecord, "worker "+spec.Name+" has no record on the hub (never started, purged, or a new jail); there is nothing to "+verb, http.StatusNotFound)
		return
	}
	if err := do(ctx, spec.Name); err != nil {
		// The detail stays in the audit log: scion's text can echo the
		// container env.
		b.audit("worker", actor, "error", verb+" "+spec.Name+": "+err.Error())
		refuse(w, ReasonRuntimeError, "runtime error: worker "+spec.Name+" did not "+verb+"; see the broker log", http.StatusBadGateway)
		return
	}
	after, err := b.phaseOf(ctx, spec)
	if err != nil || after == "" {
		after = "unknown"
	}
	b.audit("worker", actor, "allow", verb+" "+spec.Name)
	writeJSON(w, wire.WorkerResponse{Worker: spec.Name, Phase: after})
}
