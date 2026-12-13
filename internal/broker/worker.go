package broker

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/fsutil"
	"github.com/stevegeek/lever/internal/scion/layout"
	"github.com/stevegeek/lever/internal/wire"
)

// WorkerRuntime is what the broker drives agents through, host-side. In
// production it is Lever's podman runtime (brokerctl.BrokerRuntime), which
// holds every agent's record, the manager's included; the manager's own
// changes go through DispatchConfig.EnsureManager, never these verbs.
type WorkerRuntime interface {
	agentrt.Runtime
	agentrt.Messenger
}

// SpawnedStarter is a WorkerRuntime that records whether a new agent is a
// config worker or a spawned agent. A runtime without it creates every
// agent through Start.
type SpawnedStarter interface {
	StartSpawned(ctx context.Context, o agentrt.StartOpts) error
}

// TicketStager delivers a worker's enrolment envelope to the guest location
// only that worker's container mounts. It is the only way a worker ticket
// leaves the broker process.
type TicketStager interface {
	StageWorkerTicket(ctx context.Context, worker string, payload []byte) error
}

// Inside a worker's container its guest ticket dir is mounted read-only at
// workerTicketMount, and workerTicketEnv points lever-agent boot at it. The
// manager's container has no such mount.
const (
	workerTicketMount = "/run/lever"
	workerTicketPath  = workerTicketMount + "/bootstrap.json"
	workerTicketEnv   = "LEVER_BOOTSTRAP"
)

// WorkerSpec describes one worker. It comes from config only; the broker
// never accepts any of it from the manager.
type WorkerSpec struct {
	Name            string // cert CN == scion agent slug
	WorkspaceSubdir string // --workspace, relative to the project root; scion mounts it at /workspace
	HostWorkspace   string // host path of the same subdir; must exist before start (scion's guard)
	// TicketDir is the guest path of this worker's ticket dir, outside every
	// container's default view; only this worker's container mounts it.
	// Empty ⇒ the worker cannot be dispatched.
	TicketDir string
	Image     string
	Model     string // empty ⇒ no --model, scion decides
	// InstructionsPath is the host path of the standing instructions ("" =
	// none). The manager cannot choose it; its content is read at each fresh
	// start so an edit needs no broker restart.
	InstructionsPath string
	// TaskPath is the host path of the worker's task_file ("" = none): the
	// task of a fresh start by the operator that names none. Read at that
	// start, like InstructionsPath.
	TaskPath string
	APIKey   bool // true ⇒ api-key LLM mode for this worker
	// Recyclable lets the manager discard this worker's record and start it
	// fresh. The operator's recycle does not need it.
	Recyclable bool
	// Claude is staged in the worker's envelope before every start and
	// resume. nil = none.
	Claude *wire.Claude
	// Shared is mounted at create and checked on the host before every
	// start and resume.
	Shared []SharedMount
	// Resources is sent at a fresh start only; scion keeps it in the record
	// for resumes. Zero = scion's defaults.
	Resources agentrt.Resources
	// MemoryBytes is Resources' memory limit in bytes, what the agent
	// counts against the memory budget while it runs (0: no limit, counts
	// nothing).
	MemoryBytes int64
	// SkipRmConfirm sets agentrt.SkipPermissionsEnv at a fresh start; false
	// sends "0".
	SkipRmConfirm bool
	// MessageMode is scion's message mode for its create (agentrt.StartOpts);
	// empty: the hub's default.
	MessageMode string
	// spawned is set by the registry for an agent spawned from a template.
	spawned bool
}

// workerSpec returns the spec of a worker that may be driven: a config
// worker, or a spawned agent that is active with its template configured.
// A spawned agent that is spawning, being destroyed, destroyed or whose
// template is gone is no worker to any route but spawn and destroy, which
// read the registry themselves.
func (b *Broker) workerSpec(name string) (WorkerSpec, bool) {
	// The manager's record is in the same runtime as every worker's, so its
	// name is never a worker's: no worker verb reaches it.
	if name == b.manager || name == b.managerSlug || !b.workers.usable(name) {
		return WorkerSpec{}, false
	}
	return b.workers.get(name)
}

// identity resolves an agent name to its (cert CN, scion slug) pair. The
// manager answers to either; a worker's CN is its slug. A caller that needs a
// strict CN compares the returned cn with its input.
func (b *Broker) identity(name string) (cn, slug string, isManager, ok bool) {
	if name == b.manager || name == b.managerSlug {
		return b.manager, b.managerSlug, true, true
	}
	if spec, ok := b.workerSpec(name); ok {
		return spec.Name, spec.Name, false, true
	}
	return "", "", false, false
}

// runtimeReady writes a 502 when no scion runtime is wired. It MUST be called
// after authn/authz: it audits b.manager, and an unauthenticated caller must
// get 403, not 502.
func (b *Broker) runtimeReady(w http.ResponseWriter) bool {
	if b.runtime == nil {
		b.audit("worker", b.manager, "error", "runtime not wired")
		refuse(w, ReasonRuntimeUnavailable, "worker dispatch unavailable", http.StatusBadGateway)
		return false
	}
	return true
}

// requireManagerWorker authenticates the manager BEFORE decoding the body
// (an unauthenticated caller gets 403, never 400), then authorizes the named
// worker against config and checks the runtime. A revoked manager is refused:
// dispatch spawns a fully capable agent, so revoke must cut it.
func (b *Broker) requireManagerWorker(w http.ResponseWriter, r *http.Request, req any, worker func() string) (WorkerSpec, bool) {
	caller, ok := b.requireManager(w, r, "worker", "")
	if !ok {
		return WorkerSpec{}, false
	}
	if err := decodeBody(w, r, workerBodyLimit, req); err != nil {
		b.audit("worker", caller, "deny", "bad body")
		http.Error(w, "bad request", http.StatusBadRequest)
		return WorkerSpec{}, false
	}
	spec, ok := b.workerSpec(worker())
	if !ok {
		b.audit("worker", caller, "deny", "unknown worker: "+worker())
		http.Error(w, "forbidden", http.StatusForbidden)
		return WorkerSpec{}, false
	}
	// The manager drives only the spawned agents it spawned itself, from a
	// template that still lets it.
	if !b.managerMayReach(spec.Name) {
		b.audit("worker", caller, "deny", spec.Name+": a spawned agent the manager did not spawn")
		refuse(w, ReasonNotYours, "forbidden: "+spec.Name+" was not spawned by the manager", http.StatusForbidden)
		return WorkerSpec{}, false
	}
	if !b.runtimeReady(w) {
		return WorkerSpec{}, false
	}
	return spec, true
}

// workerBodyLimit bounds a worker verb's body, which may carry a task of up
// to agentrt.MaxTaskBytes; JSON may spend 6 bytes on one byte of it.
const workerBodyLimit = 6*agentrt.MaxTaskBytes + 4<<10

// lockWorker takes name's lifecycle lock, waiting as long as ctx allows. The
// holder reads the phase and acts on it with no other lifecycle action of
// that worker in between.
func (b *Broker) lockWorker(ctx context.Context, name string) (func(), error) {
	sem := b.workerSem(name)
	select {
	case sem <- struct{}{}:
		return func() { <-sem }, nil
	default:
	}
	if b.onWorkerLockWait != nil {
		b.onWorkerLockWait(name)
	}
	select {
	case sem <- struct{}{}:
		return func() { <-sem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (b *Broker) tryLockWorker(name string) (func(), bool) {
	sem := b.workerSem(name)
	select {
	case sem <- struct{}{}:
		return func() { <-sem }, true
	default:
		return nil, false
	}
}

func (b *Broker) workerSem(name string) chan struct{} {
	b.workerLocksMu.Lock()
	defer b.workerLocksMu.Unlock()
	if b.workerLocks == nil {
		b.workerLocks = map[string]chan struct{}{}
	}
	sem := b.workerLocks[name]
	if sem == nil {
		sem = make(chan struct{}, 1)
		b.workerLocks[name] = sem
	}
	return sem
}

// lockWorkerOrRefuse takes name's lifecycle lock for a lifecycle verb, and
// refuses while the agents' move off scion is pending (migrationReady).
func (b *Broker) lockWorkerOrRefuse(w http.ResponseWriter, ctx context.Context, actor, verb, name string) (func(), bool) {
	if !b.migrationReady(w, actor, verb, name) {
		return nil, false
	}
	unlock, err := b.lockWorker(ctx, name)
	if err != nil {
		b.audit("worker", actor, "error", verb+" "+name+": gave up waiting for another start/resume of it: "+err.Error())
		refuse(w, ReasonBusy, "busy: another start or resume of "+name+" is under way", http.StatusServiceUnavailable)
		return nil, false
	}
	return unlock, true
}

func (b *Broker) phaseOf(ctx context.Context, spec WorkerSpec) (string, error) {
	phase, _, err := b.recordOf(ctx, spec)
	return phase, err
}

// recordOf also returns the raw container status. It is agent-settable hub
// text: callers may test it but never echo or audit it.
func (b *Broker) recordOf(ctx context.Context, spec WorkerSpec) (phase, containerStatus string, err error) {
	agents, err := b.runtime.List(ctx, b.instanceProject)
	if err != nil {
		return "", "", err
	}
	for _, a := range agents {
		if a.Slug == spec.Name {
			// The hub's phase is agent-settable text: only a known label
			// leaves this function, so no caller echoes the agent's words.
			phase := agentrt.PhaseLabel(a.Phase)
			if agentrt.RunningContainerDown(phase, a.ContainerStatus) {
				// The hub keeps a record "running" for minutes after its
				// container died; in that window a resume is a no-op and a
				// message goes nowhere. A blank or "created" status stays
				// running (scion briefly reports "created" for a running
				// record)...
				return phaseRunningContainerDown, a.ContainerStatus, nil
			}
			return phase, a.ContainerStatus, nil
		}
	}
	return "", "", nil
}

// phaseRunningContainerDown is not a scion phase: it fails every comparison
// with agentrt.PhaseRunning, so a message is refused, and resume treats it like
// the error phase it is about to become.
const phaseRunningContainerDown = "running, container down"

// bootstrapFor mints a one-use enrolment ticket for cn and wraps it in the
// envelope lever-agent boot consumes. It is the only place the broker builds a
// Bootstrap.
func (b *Broker) bootstrapFor(cn string, claude *wire.Claude) (wire.Bootstrap, error) {
	ticket, err := b.tickets.Issue(cn, b.ticketTTL)
	if err != nil {
		return wire.Bootstrap{}, fmt.Errorf("ticket: %w", err)
	}
	return wire.Bootstrap{Ticket: ticket, BrokerCA: b.brokerCAPEM, BrokerURL: b.brokerURL, AgentCN: cn, Claude: claude}, nil
}

// stageManagerTicket stages a fresh manager envelope in the GUEST, in the
// manager's own start directory, never in the instance tree: every agent
// that mounts the tree could read a ticket there. Only the manager's
// container mounts that directory. It is EnsureManager's StageTicket; the
// order around the suspend is the lifecycle's.
func (b *Broker) stageManagerTicket(ctx context.Context, cn string) error {
	if b.ticketStager == nil {
		return fmt.Errorf("stage: no ticket channel is wired (DispatchConfig.Tickets)")
	}
	bs, err := b.bootstrapFor(cn, b.managerClaude)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(bs)
	if err != nil {
		return fmt.Errorf("stage: marshal: %w", err)
	}
	if err := b.ticketStager.StageWorkerTicket(ctx, b.managerSlug, raw); err != nil {
		return fmt.Errorf("stage: %w", err)
	}
	return nil
}

// stageWorkerTicket stages a fresh worker envelope in the GUEST at
// spec.TicketDir, never in the instance tree: the manager mounts the whole
// tree, and a manager that redeemed a worker's ticket first would hold that
// worker's identity (its grants, inbox and directives). Only the worker's own
// container mounts its ticket dir.
func (b *Broker) stageWorkerTicket(ctx context.Context, spec WorkerSpec) error {
	if b.ticketStager == nil {
		return fmt.Errorf("stage: no worker ticket channel is wired (DispatchConfig.Tickets)")
	}
	if spec.TicketDir == "" {
		return fmt.Errorf("stage: worker %q has no ticket directory", spec.Name)
	}
	bs, err := b.bootstrapFor(spec.Name, spec.Claude)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(bs)
	if err != nil {
		return fmt.Errorf("stage: marshal: %w", err)
	}
	if err := b.ticketStager.StageWorkerTicket(ctx, spec.Name, raw); err != nil {
		return fmt.Errorf("stage: %w", err)
	}
	return nil
}

// workerTicketVolumes is create-time material: scion keeps a record's
// volumes and env across resumes.
func workerTicketVolumes(spec WorkerSpec) ([]agentrt.VolumeMount, map[string]string) {
	vols := []agentrt.VolumeMount{{Source: spec.TicketDir, Target: workerTicketMount, ReadOnly: true}}
	for _, m := range spec.Shared {
		vols = append(vols, m.Volume)
	}
	env := agentrt.SkipPermissions(spec.SkipRmConfirm)
	env[workerTicketEnv] = workerTicketPath
	return vols, env
}

// treePath splits dir into the confinement anchor for host-side writes and
// the path below it. The anchor is the instance tree: it is the mount point,
// so an agent cannot replace it, while everything under it is agent-writable.
//
// With no tree wired (tests) it falls back to the parent, which still refuses
// a symlink at `.lever` itself but not at an ancestor. Production always sets
// Tree, which closes the ancestor case.
func (b *Broker) treePath(dir string) (root, rel string, err error) {
	if b.tree == "" {
		return filepath.Dir(dir), filepath.Base(dir), nil
	}
	rel, err = filepath.Rel(b.tree, dir)
	if err != nil {
		return "", "", fmt.Errorf("dir %q is not under the instance tree %q: %w", dir, b.tree, err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("dir %q escapes the instance tree %q", dir, b.tree)
	}
	return b.tree, rel, nil
}

// ensureWorkspaceDir creates spec.HostWorkspace confined to the instance
// tree. The path is agent-writable and the broker runs as the operator, so a
// plain MkdirAll would follow a symlink the manager planted to a host path.
// The walk names the refusal; the mkdir goes through an os.Root, which
// re-checks every component at the syscall so a swap after the walk is
// refused. An in-tree symlink is followed unless strict.
func (b *Broker) ensureWorkspaceDir(spec WorkerSpec) error {
	root, rel, err := b.treePath(spec.HostWorkspace)
	if err != nil {
		return err
	}
	if b.tree == "" {
		// No tree wired (tests): the parent may not exist yet either.
		root, rel, err = existingAnchor(spec.HostWorkspace)
		if err != nil {
			return err
		}
	}
	strict := len(b.readOnlyDirs) > 0
	if strict && b.tree != "" {
		if err := b.refuseReadOnlyOverlap(spec.Name, rel); err != nil {
			return err
		}
	}
	if err := refuseEscapingDir(root, rel, strict); err != nil {
		return err
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer r.Close()
	if err := r.MkdirAll(rel, 0o755); err != nil {
		return err
	}
	if err := b.refuseScionConfigWorkspace(spec); err != nil {
		return err
	}
	if !strict || b.tree == "" {
		return nil
	}
	if b.afterWorkspaceMkdir != nil {
		b.afterWorkspaceMkdir()
	}
	// Strict: walk again now the directory exists, so a swap between the
	// first walk and the mkdir is caught, then check the real path.
	return b.verifyStrictWorkspace(spec)
}

// verifyStrictWorkspace is the manager.read_only check of an existing worker
// workspace: no symlink on its path below the tree, and its real path does
// not overlap a read_only entry. The bind source is re-resolved on every
// container start, so this must run on every resume too. No-op when
// read_only is unset or no tree is wired.
func (b *Broker) verifyStrictWorkspace(spec WorkerSpec) error {
	// A spawned agent's workspace must be the directory spawn created,
	// whatever manager.read_only says: the manager can swap it for a link
	// to another agent's dir, which the resume would mount.
	if rec, spawned := b.workers.record(spec.Name); spawned && rec.DirID != "" {
		parent, dir, err := b.openAgentDir(rec)
		if errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err != nil {
			return fmt.Errorf("%s: %w: %w", spec.HostWorkspace, fsutil.ErrEscapesTree, err)
		}
		dir.Close()
		parent.Close()
	}
	if err := b.refuseScionConfigWorkspace(spec); err != nil {
		return err
	}
	if len(b.readOnlyDirs) == 0 || b.tree == "" {
		return nil
	}
	root, rel, err := b.treePath(spec.HostWorkspace)
	if err != nil {
		return err
	}
	if err := refuseEscapingDir(root, rel, true); err != nil {
		return err
	}
	realTree, err := filepath.EvalSymlinks(b.tree)
	if err != nil {
		return err
	}
	realWs, err := filepath.EvalSymlinks(spec.HostWorkspace)
	if err != nil {
		return err
	}
	realRel, err := filepath.Rel(realTree, realWs)
	if err != nil || !filepath.IsLocal(realRel) {
		return fmt.Errorf("%s resolves to %s, outside the tree: %w", spec.HostWorkspace, realWs, fsutil.ErrEscapesTree)
	}
	if err := b.refuseReadOnlyOverlap(spec.Name, realRel); err != nil {
		return err
	}
	return b.verifySharedSources(spec)
}

// ErrReadOnlyOverlap refuses a worker workspace that is, contains or lies
// inside a protected directory, which the worker would mount read-write.
// This is the broker's on-disk check, on top of config validation.
var ErrReadOnlyOverlap = errors.New("worker workspace overlaps a protected directory (manager.read_only, a shared folder or scion's project configuration)")

// refuseReadOnlyOverlap compares case-folded: the host filesystem is usually
// case-insensitive.
func (b *Broker) refuseReadOnlyOverlap(worker, rel string) error {
	for _, ro := range b.readOnlyDirs {
		if fsutil.RelOverlapFold(rel, ro) {
			return fmt.Errorf("worker %q workspace %q and protected directory %q: %w", worker, rel, ro, ErrReadOnlyOverlap)
		}
	}
	return nil
}

// refuseScionConfigWorkspace refuses a workspace whose real path is, or lies
// inside, the tree's .scion, whatever manager.read_only says. scion's broker
// reads templates and settings from there at every agent start, and scion
// mounts it read-only only over the manager's /workspace: a worker dir the
// manager swapped for a link to it would mount it read-write in that worker.
// The bind source is resolved again at every container start, so this runs
// on every start and resume. Without worker pins (manager.read_only, shared
// folders or templates unset) a swap between this check and the guest's
// mount is caught only once the worker runs (stopIfScionConfigMounted).
func (b *Broker) refuseScionConfigWorkspace(spec WorkerSpec) error {
	if b.tree == "" {
		return nil
	}
	realTree, err := filepath.EvalSymlinks(b.tree)
	if err != nil {
		return err
	}
	realWs, err := filepath.EvalSymlinks(spec.HostWorkspace)
	if err != nil {
		return err
	}
	realRel, err := filepath.Rel(realTree, realWs)
	if err != nil || !filepath.IsLocal(realRel) {
		return fmt.Errorf("%s resolves to %s, outside the tree: %w", spec.HostWorkspace, realWs, fsutil.ErrEscapesTree)
	}
	for _, part := range strings.Split(filepath.ToSlash(realRel), "/") {
		if strings.EqualFold(part, scionConfigDir) {
			return fmt.Errorf("worker %q workspace %s resolves to %q, inside scion's project configuration: %w", spec.Name, spec.HostWorkspace, filepath.ToSlash(realRel), ErrReadOnlyOverlap)
		}
	}
	return nil
}

// ErrContainerDown: the worker's container has no process to check.
var ErrContainerDown = errors.New("the worker's container is not running")

// errScionConfigMounted marks a worker stopped for mounting the tree's .scion.
var errScionConfigMounted = errors.New("mounts scion's project configuration")

// stopIfScionConfigMounted is the check after a start or resume, from the
// guest's kernel. The checks before it resolve the workspace seconds before
// scion's mount, and with no worker pins (manager.read_only, shared folders
// and templates unset) nothing stops the manager swapping the worker dir for
// a link to .scion in between, which would give the worker .scion
// read-write. A worker the check names is stopped at once, and so is one the
// check cannot read. A container that is down when downOK (the caller's
// liveness wait failed too) has nothing to read, but its record is stopped
// all the same: a container that came up later would never be checked. note
// then says so, for the caller's not-live refusal. The record is kept either
// way.
func (b *Broker) stopIfScionConfigMounted(ctx context.Context, spec WorkerSpec, downOK bool) (note string, err error) {
	if b.scionConfigMounts == nil {
		return "", nil
	}
	hits, err := b.scionConfigMounts(ctx, spec.Name)
	if err == nil && len(hits) == 0 {
		return "", nil
	}
	if downOK && errors.Is(err, ErrContainerDown) {
		if serr := b.stopUnchecked(ctx, spec); serr != nil {
			b.audit("worker", "lever", "error", "stop "+spec.Name+" (not live, its mounts unchecked): "+serr.Error())
			return "lever could not stop its record, so it may still come up without lever checking its mounts: the operator should run `lever worker stop " + spec.Name + "`. ", nil
		}
		b.audit("worker", "lever", "allow", "stop "+spec.Name+": not live, so its mounts could not be checked")
		return "lever stopped its record, so it cannot come up later without lever checking its mounts; start it again. ", nil
	}
	return "", b.stopForScionConfigMounts(ctx, spec, hits, err)
}

// stopForScionConfigMounts stops spec, whose mount check found hits or
// failed with err, and returns why. Hits latch the broker too.
func (b *Broker) stopForScionConfigMounts(ctx context.Context, spec WorkerSpec, hits []string, err error) error {
	why := fmt.Errorf("worker %q: lever could not read its running container's mounts to confirm scion's project configuration is not among them: %w", spec.Name, err)
	if err == nil {
		why = fmt.Errorf("worker %q %w (%s) at %q in its running container", spec.Name, errScionConfigMounted, scionConfigDir, hits)
		b.latchScionConfigBreach(spec.Name, hits)
	}
	if serr := b.stopUnchecked(ctx, spec); serr != nil {
		return fmt.Errorf("%w; stopping it failed: %v", why, serr)
	}
	return fmt.Errorf("%w; it was stopped", why)
}

func (b *Broker) mountWatchEnabled() bool {
	return b.runtime != nil && b.liveContainers != nil && b.scionConfigMounts != nil
}

// watchWorkerMounts checks every worker container that came up since the
// last pass, however it came up: the hub starts and resumes agents without
// the broker (a wake from a contact's message, the web UI, a schedule), and
// none of those passes the broker's checks before the start or after it.
// Each container is checked once, by podman's identity of it, so the cost is
// one podman listing a pass and one mount read a start; a start the broker
// made is read once more here. A worker whose start or resume the broker
// holds is left to the next pass.
//
// A worker that comes up while the broker would refuse its start (a latch,
// the tree's .scion unsound, or a check that cannot tell) is stopped, as is one that mounts .scion or whose
// mounts cannot be read, with the latch on a mount. A container gone before
// its read is left for the next start to be seen.
func (b *Broker) watchWorkerMounts(ctx context.Context) {
	if !b.mountWatchEnabled() {
		return
	}
	lctx, cancel := context.WithTimeout(ctx, agentLoopListTimeout)
	live, err := b.liveContainers(lctx)
	cancel()
	if err != nil {
		// Audited once a streak: every pass would flood the log.
		if !b.mountWatchFailing {
			b.audit("worker", "lever", "error", "listing the jail's live containers, so worker containers the hub started are not checked until it works again: "+err.Error())
		}
		b.mountWatchFailing = true
		return
	}
	b.mountWatchFailing = false
	for name := range b.mountsSeen {
		if _, ok := live[name]; !ok {
			delete(b.mountsSeen, name)
		}
	}
	var guard error
	guarded := false
	for name, key := range live {
		if name == b.managerSlug || b.mountsSeen[name] == key {
			continue
		}
		spec, ok := b.workerSpec(name)
		if !ok {
			continue
		}
		unlock, ok := b.tryLockWorker(name)
		if !ok {
			continue
		}
		if !guarded {
			guard, guarded = b.checkScionConfig(ctx), true
		}
		if guard != nil {
			b.stopCameUp(ctx, spec, "it came up outside the broker while lever starts no worker: "+guard.Error())
			unlock()
			continue
		}
		hits, err := b.scionConfigMounts(ctx, name)
		switch {
		case errors.Is(err, ErrContainerDown):
		case err == nil && len(hits) == 0:
			b.mountsSeen[name] = key
		default:
			err = b.stopForScionConfigMounts(ctx, spec, hits, err)
			b.audit("worker", "lever", "deny", "came up outside the broker: "+err.Error())
		}
		unlock()
	}
}

// stopCameUp stops spec, which came up where lever would have refused it.
func (b *Broker) stopCameUp(ctx context.Context, spec WorkerSpec, why string) {
	if err := b.stopUnchecked(ctx, spec); err != nil {
		b.audit("worker", "lever", "error", "stop "+spec.Name+": "+why+"; stopping it failed: "+err.Error())
		return
	}
	b.audit("worker", "lever", "deny", "stopped "+spec.Name+": "+why)
}

// ErrScionConfigLatched: a worker's container mounted the tree's .scion,
// and no worker starts until the operator has checked it.
var ErrScionConfigLatched = errors.New("a worker's container mounted scion's project configuration, and no worker starts until the operator checks it")

// ErrScionConfigUnsafe: the tree's .scion holds scion project configuration
// lever did not put there, or its project-id does not name lever's project.
var ErrScionConfigUnsafe = errors.New("the tree's scion project configuration is not as lever left it")

// latchScionConfigBreach records that worker mounted the tree's .scion. That
// worker had it read-write from its container's start until the check, and
// what it planted there is read at every later agent start, so the latch
// refuses every worker start, resume and re-enrol (checkScionConfig) until
// the operator clears it. A record that cannot be written latches this
// broker in memory.
func (b *Broker) latchScionConfigBreach(worker string, mounts []string) {
	if b.latchScionConfig != nil {
		err := b.latchScionConfig(worker, mounts)
		if err == nil {
			b.audit("worker", "lever", "deny", "latched: no worker starts until the operator checks the tree's "+scionConfigDir+" and runs `lever apply` ("+worker+" mounted it)")
			return
		}
		b.audit("worker", "lever", "error", "recording that "+worker+" mounted the tree's "+scionConfigDir+": "+err.Error()+"; this broker refuses every worker start until it restarts")
	}
	b.scionConfigLatched.Store(true)
}

// checkScionConfig is the check before every worker start, resume and
// re-enrol bounce (DispatchConfig.ScionConfigCheck), with this broker's own
// latch.
func (b *Broker) checkScionConfig(ctx context.Context) error {
	if b.scionConfigLatched.Load() {
		return fmt.Errorf("%w: this broker could not record it, so it refuses until it restarts (`lever reload`, once the tree's %s is checked)", ErrScionConfigLatched, scionConfigDir)
	}
	if b.scionConfigCheck == nil {
		return nil
	}
	return b.scionConfigCheck(ctx)
}

// refuseScionConfig answers a checkScionConfig refusal. The detail, which
// names what the tree holds, stays in the audit log.
func (b *Broker) refuseScionConfig(w http.ResponseWriter, spec WorkerSpec, actor, verb string, err error) {
	switch {
	case errors.Is(err, ErrScionConfigLatched):
		b.audit("worker", actor, "deny", verb+" "+spec.Name+": "+err.Error())
		refuse(w, ReasonWorkspaceUnsafe, "forbidden: lever stopped a worker whose container mounted scion's project configuration (the tree's "+scionConfigDir+"), and starts or resumes no worker until the operator has checked it and run `lever apply`; nothing was changed", http.StatusForbidden)
	case errors.Is(err, ErrScionConfigUnsafe):
		b.audit("worker", actor, "deny", verb+" "+spec.Name+": "+err.Error())
		refuse(w, ReasonWorkspaceUnsafe, "forbidden: the tree's "+scionConfigDir+" holds scion project configuration lever did not put there, or its project-id no longer names lever's project, and scion would read it at this start; nothing was changed. The operator should run `lever doctor`", http.StatusForbidden)
	default:
		b.audit("worker", actor, "error", verb+" "+spec.Name+": checking the tree's "+scionConfigDir+": "+err.Error())
		refuse(w, ReasonRuntimeError, "runtime error: lever could not check the tree's "+scionConfigDir+" before this start, so nothing was changed. Try again; if it persists, the operator should run `lever doctor`", http.StatusBadGateway)
	}
}

// stopUnchecked stops spec's record under its own bound: the stop must
// outlive a caller that went away. scion's stop of a record already down
// only marks it stopped.
func (b *Broker) stopUnchecked(ctx context.Context, spec WorkerSpec) error {
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), scionConfigStopTimeout)
	defer cancel()
	return b.runtime.Stop(sctx, spec.Name, b.instanceProject)
}

// scionConfigStopTimeout bounds that stop, which must outlive a caller that
// went away.
const scionConfigStopTimeout = 2 * time.Minute

// refuseScionConfigMounted answers a stopIfScionConfigMounted refusal.
func (b *Broker) refuseScionConfigMounted(w http.ResponseWriter, spec WorkerSpec, actor, verb string, err error) {
	stopped := "lever stopped it"
	if strings.Contains(err.Error(), "stopping it failed") {
		stopped = "lever could not stop it, so the operator must (`lever worker stop " + spec.Name + "`)"
	}
	if errors.Is(err, errScionConfigMounted) {
		b.audit("worker", actor, "deny", verb+" "+spec.Name+": "+err.Error())
		refuse(w, ReasonWorkspaceUnsafe, "forbidden: worker "+spec.Name+"'s running container mounted scion's project configuration ("+scionConfigDir+"), most likely because its workspace directory was replaced by a symbolic link after lever checked it; "+stopped+" and kept the record. "+
			"The operator should check the tree's "+scionConfigDir+" for anything lever did not write and the worker's directory "+spec.WorkspaceSubdir+" before starting it again", http.StatusForbidden)
		return
	}
	b.audit("worker", actor, "error", verb+" "+spec.Name+": "+err.Error())
	refuse(w, ReasonRuntimeError, "runtime error: lever could not confirm that worker "+spec.Name+"'s running container does not mount scion's project configuration, so "+stopped+" and kept the record. Try again; if it persists, the operator should run `lever doctor`", http.StatusBadGateway)
}

// scionConfigDir is scion's in-tree project configuration directory.
const scionConfigDir = layout.ProjectMarker

// existingAnchor splits dir at its nearest existing proper ancestor.
func existingAnchor(dir string) (root, rel string, err error) {
	root = filepath.Dir(dir)
	for {
		if _, err := os.Stat(root); err == nil {
			break
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", "", err
		}
		parent := filepath.Dir(root)
		if parent == root {
			return "", "", fmt.Errorf("no existing ancestor for %q", dir)
		}
		root = parent
	}
	if rel, err = filepath.Rel(root, dir); err != nil {
		return "", "", err
	}
	return root, rel, nil
}

// refuseEscapingDir walks rel below root: a symlink component must resolve
// inside the real root (a dangling one fails too) or the walk fails with
// fsutil.ErrEscapesTree. An absent component ends the walk. noLinks refuses
// every symlink: an in-tree link to a protected directory would hand a worker
// that directory read-write.
func refuseEscapingDir(root, rel string, noLinks bool) error {
	if rel == "" || rel == "." || !filepath.IsLocal(rel) {
		return fmt.Errorf("%q: %w", rel, fsutil.ErrEscapesTree)
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	cur := root
	for _, p := range strings.Split(filepath.ToSlash(rel), "/") {
		cur = filepath.Join(cur, p)
		fi, err := os.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if fi.Mode()&fs.ModeSymlink != 0 && noLinks {
			return fmt.Errorf("%s: symbolic link refused (manager.read_only or a shared folder is configured, so this path must be reached through real directories only): %w", cur, fsutil.ErrEscapesTree)
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			resolved, err := filepath.EvalSymlinks(cur)
			if errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("%s: dangling symbolic link: %w", cur, fsutil.ErrEscapesTree)
			}
			if err != nil {
				return err
			}
			if resolved != realRoot && !strings.HasPrefix(resolved, realRoot+string(filepath.Separator)) {
				return fmt.Errorf("%s: symbolic link to %s: %w", cur, resolved, fsutil.ErrEscapesTree)
			}
			if fi, err = os.Stat(cur); err != nil {
				return err
			}
		}
		if !fi.IsDir() {
			return fmt.Errorf("%s: not a directory", cur)
		}
	}
	return nil
}

func (b *Broker) handleWorkerStart(w http.ResponseWriter, r *http.Request) {
	var req wire.WorkerStartRequest
	spec, ok := b.requireManagerWorker(w, r, &req, func() string { return req.Worker })
	if !ok {
		return
	}
	b.startWorker(r.Context(), w, spec, req.Task, false, b.manager, nil)
}

// startWorker is the start verb after its caller is authorized: the manager's
// /worker/start and the operator's `lever worker start` share it. A running
// worker is a no-op, an existing record is resumed, and a worker with no
// record is started fresh with task. configTask lets a fresh start with no
// task take the worker's task_file; only the operator's verbs set it.
//
// onlyIf, when set, is the page's guard (pageStart): the phase the page read
// outside the lock picked this verb, and a phase read under the lock that
// onlyIf refuses answers 409 phase-changed with nothing changed. A guarded
// start also answers a running worker 409 already-running instead of the
// no-op, so the page writes no system line for a start that did nothing.
func (b *Broker) startWorker(ctx context.Context, w http.ResponseWriter, spec WorkerSpec, task string, configTask bool, actor string, onlyIf func(phase string) bool) {
	// scion inlines the task into a tmux command capped at 16 KiB, so a
	// longer one fails the container with a generic error: refuse it by name,
	// whatever the phase. A flag-shaped task is refused too (the start argv
	// keeps it behind `--` regardless).
	if !b.taskOK(w, actor, "start "+spec.Name, task, "") {
		return
	}
	unlock, ok := b.lockWorkerOrRefuse(w, ctx, actor, "start", spec.Name)
	if !ok {
		return
	}
	defer unlock()
	if b.isRevoked(spec.Name) {
		// Under the lock: a revoke that landed while this start waited must
		// not get the worker a fresh ticket.
		b.audit("worker", actor, "deny", "start "+spec.Name+": revoked")
		refuse(w, ReasonRevoked, "worker "+spec.Name+" is revoked", http.StatusForbidden)
		return
	}
	phase, err := b.phaseOf(ctx, spec)
	if err != nil {
		b.audit("worker", actor, "error", "phase: "+err.Error())
		refuse(w, ReasonRuntimeError, "runtime error", http.StatusBadGateway)
		return
	}
	if !b.phaseStill(w, actor, "start "+spec.Name, phase, onlyIf) {
		return
	}
	switch {
	case phase == agentrt.PhaseRunning && onlyIf != nil:
		b.audit("worker", actor, "deny", "start "+spec.Name+": already running")
		refusePhase(w, ReasonAlreadyRunning, phase, "worker "+spec.Name+" is already running; nothing was changed", http.StatusConflict)
	case phase == agentrt.PhaseRunning:
		// Already running: a no-op. A new task is ignored; a running worker's
		// task is fixed too.
		writeJSON(w, wire.WorkerResponse{Worker: spec.Name, Phase: agentrt.PhaseRunning})
	case phase != "":
		b.resumeExistingWorker(ctx, w, spec, phase, task, actor)
	case b.workers.spawned(spec.Name):
		// Only spawn creates a spawned agent's record: a fresh start would
		// skip its workspace and skill checks.
		b.audit("worker", actor, "deny", "start "+spec.Name+": a spawned agent with no record")
		refuse(w, ReasonNoRecord, "agent "+spec.Name+" was spawned from a template and has no record on the hub; it cannot be started fresh. Destroy it (`lever agent destroy "+spec.Name+"`) and spawn a new one", http.StatusConflict)
	default:
		b.startFreshWorker(ctx, w, spec, task, configTask, actor)
	}
}

// phaseStill applies a page's guard (onlyIf) to the phase read under the
// worker's lock: false, with a 409 phase-changed written, when it refuses.
func (b *Broker) phaseStill(w http.ResponseWriter, actor, verb, phase string, onlyIf func(string) bool) bool {
	if onlyIf == nil || onlyIf(phase) {
		return true
	}
	b.audit("worker", actor, "deny", verb+": the phase changed to "+cmp.Or(phase, "none")+" before the lock")
	refusePhase(w, ReasonPhaseChanged, phase, "the agent's phase changed meanwhile; nothing was changed. Look again and retry", http.StatusConflict)
	return false
}

// taskOK refuses a task no worker may start with (agentrt.CheckTask).
// suffix is appended to the refusal text.
func (b *Broker) taskOK(w http.ResponseWriter, actor, verb, task, suffix string) bool {
	err := agentrt.CheckTask(task)
	if err == nil {
		return true
	}
	b.audit("worker", actor, "deny", verb+": "+err.Error())
	reason, status := ReasonBadTask, http.StatusBadRequest
	var tooLong *agentrt.TaskTooLongError
	if errors.As(err, &tooLong) {
		reason, status = ReasonTaskTooLong, http.StatusRequestEntityTooLarge
	}
	refuse(w, reason, err.Error()+suffix, status)
	return false
}

func (b *Broker) resumeExistingWorker(ctx context.Context, w http.ResponseWriter, spec WorkerSpec, phase, task, actor string) {
	// scion pins the task at creation and Resume takes none, so a re-dispatch
	// with a new task must not silently resume the old one.
	if strings.TrimSpace(task) != "" {
		b.audit("worker", actor, "deny", "start "+spec.Name+": task given but worker exists (phase "+phase+")")
		fresh := "Run `lever worker purge " + spec.Name + "` to start it fresh with a new task"
		if spec.Recyclable {
			fresh = "Run `lever-manager agent recycle " + spec.Name + " --task \"…\"` to start it fresh with a new task (its old conversation is discarded)"
		}
		again := ", or dispatch with no task to resume."
		if actor == operatorActor {
			fresh = "Run `lever worker recycle " + spec.Name + " --task-file F` to start it fresh with a new task (its old conversation is discarded)"
			again = ", or start it with no --task-file to resume it."
		}
		if b.workers.spawned(spec.Name) {
			fresh = "A spawned agent's task is fixed for its life: spawn a new agent for a new task, or message this one"
			again = ", or resume it with no task."
		}
		refusePhase(w, ReasonTaskFixed, phase, "worker "+spec.Name+" already exists (phase "+phase+"); its task is fixed at creation. "+fresh+again, http.StatusConflict)
		return
	}
	b.resumeRecord(ctx, w, spec, phase, actor)
}

// resumeRecord brings a non-running worker record back up and answers only
// once the worker is live. It never deletes a record: a purge is the
// operator's decision. actor names the caller in the audit lines.
func (b *Broker) resumeRecord(ctx context.Context, w http.ResponseWriter, spec WorkerSpec, phase, actor string) {
	b.resumeRecordAs(ctx, w, spec, phase, actor, nil)
}

// newSession is a resume of a stopped record in a new session: task (when
// set) is the session's task, and the start is recorded like a fresh one.
type newSession struct {
	task string
}

func (b *Broker) resumeRecordAs(ctx context.Context, w http.ResponseWriter, spec WorkerSpec, phase, actor string, fresh *newSession) {
	if !b.recordImageOK(ctx, w, spec, actor, "resume") {
		return
	}
	// scion reads the tree's .scion at every start, and a record already
	// coming up is answered by this check too.
	if err := b.checkScionConfig(ctx); err != nil {
		b.refuseScionConfig(w, spec, actor, "resume", err)
		return
	}
	if comingUp(phase) {
		// Already coming up: a fresh ticket would replace the one the booting
		// worker is about to spend. Only wait.
		err := b.waitWorkerLive(ctx, spec)
		note, merr := b.stopIfScionConfigMounted(ctx, spec, err != nil)
		if merr != nil {
			b.refuseScionConfigMounted(w, spec, actor, "resume", merr)
			return
		}
		if err != nil {
			b.audit("worker", actor, "error", "resume "+spec.Name+" (already "+phase+"): "+err.Error())
			refuse(w, ReasonNotLive, err.Error()+". "+note+b.purgeHint(spec.Name), http.StatusBadGateway)
			return
		}
		b.audit("worker", actor, "allow", "resume "+spec.Name+" (already "+phase+")")
		b.afterResume(spec.Name)
		writeJSON(w, wire.WorkerResponse{Worker: spec.Name, Phase: agentrt.PhaseRunning})
		return
	}
	// Before anything is staged, so a refusal changes nothing.
	release, ok := b.admitOrRefuse(ctx, w, actor, "resume", spec.Name)
	if !ok {
		return
	}
	defer release()
	if !b.resumeChecks(ctx, w, spec, actor) {
		return
	}
	if b.isRevoked(spec.Name) {
		// Revoke takes no worker lock: one that landed during the checks
		// above must not get the worker a fresh ticket.
		b.audit("worker", actor, "deny", "resume "+spec.Name+": revoked")
		refuse(w, ReasonRevoked, "worker "+spec.Name+" is revoked", http.StatusForbidden)
		return
	}
	// Stage a fresh ticket BEFORE resuming: a worker past its leaf lifetime
	// re-enrols on boot and the old ticket is spent, and the ticket dir is
	// tmpfs, so after a jail restart podman refuses the missing mount source.
	// Harmless when the leaf is still valid: the ticket ages out unspent.
	if err := b.stageWorkerTicket(ctx, spec); err != nil {
		b.audit("worker", actor, "error", "resume "+err.Error())
		refuse(w, ReasonRuntimeError, "stage error", http.StatusInternalServerError)
		return
	}
	// A podman agent in phase error, or whose container died, starts again
	// on a plain resume.
	resume := b.runtime.Resume
	var commit func() error
	if fresh != nil {
		// The hub continues a record that reads suspended, task and all, and
		// a worker can still post its own phase: read it once more, as late
		// as lever can.
		if now, cs, err := b.recordOf(ctx, spec); err != nil || now != agentrt.PhaseStopped || agentrt.ContainerLive(cs) {
			b.audit("worker", actor, "deny", "resume "+spec.Name+": no longer reads stopped before the new session")
			refuse(w, ReasonRuntimeError, "runtime error: worker "+spec.Name+" no longer reads stopped, so no new session was started; check `lever worker list` and try again", http.StatusBadGateway)
			return
		}
		if fresh.task != "" {
			resume = func(ctx context.Context, worker, project string) error {
				return b.runtime.ResumeTask(ctx, worker, project, fresh.task)
			}
		}
		if b.beginSession != nil {
			commit = b.beginSession(spec.Name)
		}
	}
	markChanged(w)
	err := resume(ctx, spec.Name, b.instanceProject)
	if err != nil {
		b.audit("worker", actor, "error", "resume "+spec.Name+" (phase "+phase+"): "+err.Error())
		// Generic wire bodies: a runtime error's text stays in the audit
		// log.
		if b.refuseMigrationErr(w, actor, "resume", spec.Name, err) {
			return
		}
		if errors.Is(err, agentrt.ErrTaskNotApplied) {
			// Something else started the worker after the last read: it runs
			// its old session, and the new one never began.
			refusePhase(w, ReasonHubRefused, phase, "worker "+spec.Name+" was started by something else meanwhile and is running its earlier session, so the new session with its task did not begin; its record was kept, nothing was deleted. Send the task as a message, or stop the worker and resume it again", http.StatusConflict)
			return
		}
		if errors.Is(err, agentrt.ErrAgentBusy) {
			// Another host process (lever stop, apply) holds the agent's
			// lifecycle lock.
			refusePhase(w, ReasonBusy, phase, "another lifecycle operation holds worker "+spec.Name+"; its record was kept, nothing was deleted. Resume it again shortly", http.StatusServiceUnavailable)
			return
		}
		refusePhase(w, ReasonRuntimeError, phase, "runtime error: worker "+spec.Name+" (phase "+phase+") did not resume. "+b.purgeHint(spec.Name), http.StatusBadGateway)
		return
	}
	// A failed session record only keeps contacts out.
	if commit != nil {
		if err := commit(); err != nil {
			b.audit("worker", actor, "error", "resume "+spec.Name+": session record: "+err.Error())
		}
	}
	err = b.waitWorkerLive(ctx, spec)
	note, merr := b.stopIfScionConfigMounted(ctx, spec, err != nil)
	if merr != nil {
		b.refuseScionConfigMounted(w, spec, actor, "resume", merr)
		return
	}
	if err != nil {
		b.audit("worker", actor, "error", "resume "+spec.Name+": "+err.Error())
		refuse(w, ReasonNotLive, err.Error()+". "+note+b.purgeHint(spec.Name), http.StatusBadGateway)
		return
	}
	b.resetReenrolTries(spec.Name)
	b.audit("worker", actor, "allow", "resume "+spec.Name)
	// The queued messages go out once the caller lets go of the worker.
	b.afterResume(spec.Name)
	writeJSON(w, wire.WorkerResponse{Worker: spec.Name, Phase: agentrt.PhaseRunning})
}

// recordImageOK refuses, changing nothing, to bring up a worker whose
// record is gone: a resume has nothing to start. An unreadable list refuses
// too. (A podman record keeps the image it was created with, and podman
// runs it with --pull=never: no registry can rewrite it.)
func (b *Broker) recordImageOK(ctx context.Context, w http.ResponseWriter, spec WorkerSpec, actor, verb string) bool {
	agents, err := b.runtime.List(ctx, b.instanceProject)
	if err != nil {
		b.audit("worker", actor, "error", verb+" "+spec.Name+": list: "+err.Error())
		refuse(w, ReasonRuntimeError, "runtime error", http.StatusBadGateway)
		return false
	}
	if agentrt.FindAgent(agents, spec.Name) == nil {
		b.audit("worker", actor, "deny", verb+" "+spec.Name+": its record is gone")
		refuse(w, ReasonNoRecord, "worker "+spec.Name+" no longer has a record; nothing was changed. Start it instead: `lever worker start "+spec.Name+"`", http.StatusNotFound)
		return false
	}
	return true
}

// resumeChecks refuses a resume the workspace, shared-folder or record checks
// forbid, changing nothing.
func (b *Broker) resumeChecks(ctx context.Context, w http.ResponseWriter, spec WorkerSpec, actor string) bool {
	// A resume re-resolves the workspace bind source, so a worker dir the
	// manager swapped for a link would hand the worker whatever it names.
	if err := b.verifyStrictWorkspace(spec); err != nil {
		if errors.Is(err, ErrSharedFolder) {
			b.audit("worker", actor, "deny", "resume "+spec.Name+": "+err.Error())
			refuse(w, ReasonWorkspaceUnsafe, "forbidden: a shared folder of worker "+spec.Name+" is missing on the host or reached through a symbolic link; the record was kept", http.StatusForbidden)
			return false
		}
		if errors.Is(err, fsutil.ErrEscapesTree) || errors.Is(err, ErrReadOnlyOverlap) {
			b.audit("worker", actor, "deny", "resume "+spec.Name+": workspace dir: "+err.Error())
			refuse(w, ReasonWorkspaceUnsafe, "forbidden: worker workspace is reached through a symbolic link or overlaps a protected directory (manager.read_only, a shared folder or scion's project configuration); the record was kept", http.StatusForbidden)
			return false
		}
		b.audit("worker", actor, "error", "resume "+spec.Name+": workspace dir: "+err.Error())
		if errors.Is(err, fs.ErrNotExist) {
			fix := "Ask the operator to restore the directory, or to run `lever worker purge " + spec.Name + " --force` and dispatch it again"
			if actor == operatorActor {
				fix = "Restore the directory, or run `lever worker purge " + spec.Name + " --force` and have the manager start it again"
			}
			if b.workers.spawned(spec.Name) {
				fix = "It cannot come back without its workspace: destroy it (`lever agent destroy " + spec.Name + " --force`)"
			}
			refuse(w, ReasonWorkspaceMissing, "worker "+spec.Name+"'s workspace directory "+spec.WorkspaceSubdir+" no longer exists on the host (the operator removed or moved it); the record was kept. "+fix, http.StatusConflict)
			return false
		}
		refuse(w, ReasonRuntimeError, "workspace error", http.StatusInternalServerError)
		return false
	}
	// A resume recreates the container from the record's volumes, so a
	// record holding access the config has withdrawn would get it back.
	if err := b.checkSharedAccess(ctx, spec, true); err != nil {
		b.audit("worker", actor, "deny", "resume "+spec.Name+": "+err.Error())
		refuse(w, ReasonSharedAccess, "forbidden: "+sharedAccessHint(spec.Name, err)+"; the record was kept", http.StatusForbidden)
		return false
	}
	return true
}

// comingUp reports scion's interim phases on the way to running; "resumed"
// is reported by the CLI but absent from the hub's enum.
func comingUp(phase string) bool {
	switch phase {
	case "created", "provisioning", "cloning", "starting", "resumed":
		return true
	}
	return false
}

// workerPurgeHint only names the recovery: deleting a record is never
// automatic.
func (b *Broker) purgeHint(worker string) string {
	if b.workers.spawned(worker) {
		return "If it does not recover, destroy it (`lever agent destroy " + worker + " --force`) and spawn a new one."
	}
	return workerPurgeHint(worker)
}

func workerPurgeHint(worker string) string {
	return "If it does not recover, the operator can run `lever worker purge " + worker + "` on the host, then start the worker fresh."
}

func (b *Broker) startFreshWorker(ctx context.Context, w http.ResponseWriter, spec WorkerSpec, task string, configTask bool, actor string) {
	// Only apply creates the manager's record (podmanrt.StartManager).
	if spec.Name == b.manager || spec.Name == b.managerSlug {
		b.audit("worker", actor, "deny", "start "+spec.Name+": the manager's name")
		refuse(w, ReasonNotAWorker, spec.Name+" is the manager, which is never created as a worker (it is run with `lever up`)", http.StatusForbidden)
		return
	}
	if spec.Image == "" {
		// Nothing to run.
		b.audit("worker", actor, "deny", "start "+spec.Name+": no image is configured")
		refuse(w, ReasonImageUnqualified, "worker "+spec.Name+" has no image configured (manager.image, workers[].image or templates[].image in lever.yaml), so it has nothing to run; nothing was changed", http.StatusConflict)
		return
	}
	// Before any side effect.
	if err := b.checkScionConfig(ctx); err != nil {
		b.refuseScionConfig(w, spec, actor, "start", err)
		return
	}
	release, ok := b.admitOrRefuse(ctx, w, actor, "start", spec.Name)
	if !ok {
		return
	}
	defer release()
	// Before any side effect: an unreadable file must fail with nothing
	// staged.
	instructions, err := readWorkerInstructions(spec)
	if err != nil {
		b.audit("worker", actor, "error", "start "+spec.Name+": "+err.Error())
		refuse(w, ReasonConfigFile, "instructions error", http.StatusInternalServerError)
		return
	}
	if configTask && strings.TrimSpace(task) == "" {
		if task, err = readWorkerTask(spec); err != nil {
			b.audit("worker", actor, "error", "start "+spec.Name+": "+err.Error())
			refuse(w, ReasonConfigFile, "task_file error: "+err.Error(), http.StatusInternalServerError)
			return
		}
	}
	// Before the ticket: a refused workspace must not spend one.
	if err := b.ensureWorkspaceDir(spec); err != nil {
		if errors.Is(err, ErrSharedFolder) {
			b.audit("worker", actor, "deny", "start "+spec.Name+": "+err.Error())
			refuse(w, ReasonWorkspaceUnsafe, "forbidden: a shared folder of worker "+spec.Name+" is missing on the host or reached through a symbolic link", http.StatusForbidden)
			return
		}
		if errors.Is(err, fsutil.ErrEscapesTree) {
			b.audit("worker", actor, "deny", "start "+spec.Name+": workspace dir: "+err.Error())
			refuse(w, ReasonWorkspaceUnsafe, "forbidden: worker workspace escapes the instance tree", http.StatusForbidden)
			return
		}
		if errors.Is(err, ErrReadOnlyOverlap) {
			b.audit("worker", actor, "deny", "start "+spec.Name+": workspace dir: "+err.Error())
			refuse(w, ReasonWorkspaceUnsafe, "forbidden: worker workspace overlaps a protected directory (manager.read_only, a shared folder or scion's project configuration)", http.StatusForbidden)
			return
		}
		b.audit("worker", actor, "error", "start "+spec.Name+": workspace dir: "+err.Error())
		refuse(w, ReasonRuntimeError, "workspace error", http.StatusInternalServerError)
		return
	}
	if err := b.checkSharedAccess(ctx, spec, false); err != nil {
		b.audit("worker", actor, "deny", "start "+spec.Name+": "+err.Error())
		refuse(w, ReasonSharedAccess, "forbidden: "+sharedAccessHint(spec.Name, err), http.StatusForbidden)
		return
	}
	if err := b.stageWorkerTicket(ctx, spec); err != nil {
		b.audit("worker", actor, "error", "start "+err.Error())
		refuse(w, ReasonRuntimeError, "stage error", http.StatusInternalServerError)
		return
	}
	volumes, env := workerTicketVolumes(spec)
	var commit func() error
	if b.beginSession != nil {
		commit = b.beginSession(spec.Name)
	}
	// The LLM auth mode rides on APIKey: the runtime sets LEVER_LLM_AUTH on
	// the container itself.
	opts := agentrt.StartOpts{
		Worker: spec.Name, Task: task, Harness: "claude",
		Project: b.instanceProject, WorkspaceSubdir: spec.WorkspaceSubdir,
		Image: spec.Image, Model: spec.Model, APIKey: spec.APIKey,
		Instructions: instructions, Volumes: volumes, Env: env,
		Resources: spec.Resources, MessageMode: spec.MessageMode,
	}
	start := b.runtime.Start
	if ss, ok := b.runtime.(SpawnedStarter); ok && spec.spawned {
		start = ss.StartSpawned
	}
	if err := start(ctx, opts); err != nil {
		b.audit("worker", actor, "error", "start "+spec.Name+": "+err.Error())
		if b.refuseMigrationErr(w, actor, "start", spec.Name, err) {
			return
		}
		refuse(w, ReasonRuntimeError, "runtime error", http.StatusBadGateway)
		return
	}
	// A failed session record only keeps contacts out.
	if commit != nil {
		if err := commit(); err != nil {
			b.audit("worker", actor, "error", "start "+spec.Name+": session record: "+err.Error())
		}
	}
	err = b.waitWorkerLive(ctx, spec)
	note, merr := b.stopIfScionConfigMounted(ctx, spec, err != nil)
	if merr != nil {
		b.refuseScionConfigMounted(w, spec, actor, "start", merr)
		return
	}
	if err != nil {
		b.audit("worker", actor, "error", "start "+spec.Name+": "+err.Error())
		refuse(w, ReasonNotLive, strings.TrimSpace(err.Error()+". "+note), http.StatusBadGateway)
		return
	}
	b.resetReenrolTries(spec.Name)
	b.audit("worker", actor, "allow", "start "+spec.Name)
	b.afterResume(spec.Name)
	writeJSON(w, wire.WorkerResponse{Worker: spec.Name, Phase: agentrt.PhaseRunning})
}

// readWorkerInstructions reads the file host-side; scion gets the content on
// stdin as inline agent config.
func readWorkerInstructions(spec WorkerSpec) (string, error) {
	if spec.InstructionsPath == "" {
		return "", nil
	}
	b, err := os.ReadFile(spec.InstructionsPath)
	if err != nil {
		return "", fmt.Errorf("reading instructions %s: %w", spec.InstructionsPath, err)
	}
	if err := agentrt.CheckInstructions(string(b)); err != nil {
		return "", fmt.Errorf("instructions %s: %w", spec.InstructionsPath, err)
	}
	return string(b), nil
}

// MaxTaskFileBytes bounds what is read of a task file (task_file, and the
// CLI's --task-file): a worker's whole task cap (agentrt.MaxTaskBytes).
const MaxTaskFileBytes = agentrt.MaxTaskBytes

// readWorkerTask reads the worker's task_file host-side, trimmed. Config load
// has placed it outside the mounted tree; it must still be a regular file, so
// a FIFO cannot hang the start.
func readWorkerTask(spec WorkerSpec) (string, error) {
	if spec.TaskPath == "" {
		return "", nil
	}
	raw, err := fsutil.ReadRegularFile(spec.TaskPath, MaxTaskFileBytes)
	if err != nil {
		return "", fmt.Errorf("reading task_file %s: %w", spec.TaskPath, err)
	}
	task := strings.TrimSpace(string(raw))
	if err := agentrt.CheckTask(task); err != nil {
		return "", fmt.Errorf("task_file %s: %w", spec.TaskPath, err)
	}
	return task, nil
}

const (
	defaultLiveAttempts = 20
	defaultLiveInterval = 500 * time.Millisecond
)

// waitWorkerLive waits for phase running with a live container. scion's own
// start/resume success can lie (it reports "resumed" for a harness that dies
// moments later), so the observed record decides, and a crash-looping worker
// surfaces as an error.
func (b *Broker) waitWorkerLive(ctx context.Context, spec WorkerSpec) error {
	err := agentrt.WaitAgentLive(ctx, func(c context.Context) ([]agentrt.Agent, error) {
		return b.runtime.List(c, b.instanceProject)
	}, spec.Name, agentrt.LiveBudget{Attempts: b.liveAttempts, Interval: b.liveInterval, Settle: b.liveSettle, Runtime: agentrt.RuntimePodman})
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return fmt.Errorf("worker %q %w", spec.Name, err)
}

func (b *Broker) workerVerb(w http.ResponseWriter, r *http.Request, do func(ctx context.Context, spec WorkerSpec) error) {
	var req wire.WorkerRequest
	spec, ok := b.requireManagerWorker(w, r, &req, func() string { return req.Worker })
	if !ok {
		return
	}
	unlock, ok := b.lockWorkerOrRefuse(w, r.Context(), b.manager, r.URL.Path, spec.Name)
	if !ok {
		return
	}
	defer unlock()
	if err := do(r.Context(), spec); err != nil {
		b.audit("worker", b.manager, "error", r.URL.Path+" "+spec.Name+": "+err.Error())
		http.Error(w, "runtime error", http.StatusBadGateway)
		return
	}
	phase, perr := b.phaseOf(r.Context(), spec)
	if perr != nil {
		phase = "unknown"
	}
	b.audit("worker", b.manager, "allow", r.URL.Path+" "+spec.Name)
	writeJSON(w, wire.WorkerResponse{Worker: spec.Name, Phase: phase})
}

func (b *Broker) handleWorkerStop(w http.ResponseWriter, r *http.Request) {
	b.workerVerb(w, r, func(ctx context.Context, s WorkerSpec) error { return b.runtime.Stop(ctx, s.Name, b.instanceProject) })
}
func (b *Broker) handleWorkerSuspend(w http.ResponseWriter, r *http.Request) {
	b.workerVerb(w, r, func(ctx context.Context, s WorkerSpec) error {
		return b.runtime.Suspend(ctx, s.Name, b.instanceProject)
	})
}
func (b *Broker) handleWorkerResume(w http.ResponseWriter, r *http.Request) {
	// Not workerVerb: this verb has refusals that are not runtime errors, and
	// it answers only once the worker is live.
	var req wire.WorkerRequest
	spec, ok := b.requireManagerWorker(w, r, &req, func() string { return req.Worker })
	if !ok {
		return
	}
	b.resumeWorker(r.Context(), w, spec, b.manager)
}

// resumeWorker is the resume verb after its caller is authorized: the
// manager's /worker/resume and the operator's `lever worker resume` share it,
// so both take the worker's lock and the same checks. actor names the caller
// in the audit lines and picks the no-record hint.
func (b *Broker) resumeWorker(ctx context.Context, w http.ResponseWriter, spec WorkerSpec, actor string) {
	unlock, ok := b.lockWorkerOrRefuse(w, ctx, actor, "resume", spec.Name)
	if !ok {
		return
	}
	defer unlock()
	if b.isRevoked(spec.Name) {
		// Under the lock, for every caller: a revoke that landed while this
		// resume waited for another must not get the worker a fresh ticket.
		b.audit("worker", actor, "deny", "resume "+spec.Name+": revoked")
		refuse(w, ReasonRevoked, "worker "+spec.Name+" is revoked", http.StatusForbidden)
		return
	}
	// scion's resume of a missing record CREATES the agent from the project
	// template and scion's default harness, not the worker's configured
	// harness, image, model or role. Refuse it and name start instead.
	phase, err := b.phaseOf(ctx, spec)
	if err != nil {
		b.audit("worker", actor, "error", "resume "+spec.Name+": phase: "+err.Error())
		refuse(w, ReasonRuntimeError, "runtime error", http.StatusBadGateway)
		return
	}
	if phase == "" {
		b.audit("worker", actor, "deny", "resume "+spec.Name+": no record")
		hint := "start it instead: `lever-manager agent start " + spec.Name + " --task \"…\"`"
		if actor == operatorActor {
			hint = "start it instead: `lever worker start " + spec.Name + "`"
		}
		if b.workers.spawned(spec.Name) {
			hint = "a spawned agent is never started fresh: destroy it and spawn a new one"
		}
		refuse(w, ReasonNoRecord, "worker "+spec.Name+" has no record on the hub (never started, purged, or a new jail); "+hint, http.StatusNotFound)
		return
	}
	if phase == agentrt.PhaseRunning {
		b.audit("worker", actor, "allow", "resume "+spec.Name+": already running")
		// What waits for it goes out now, not on the queue loop's next pass.
		b.afterResume(spec.Name)
		writeJSON(w, wire.WorkerResponse{Worker: spec.Name, Phase: agentrt.PhaseRunning})
		return
	}
	b.resumeRecord(ctx, w, spec, phase, actor)
}

func (b *Broker) handleWorkerList(w http.ResponseWriter, r *http.Request) {
	// A revoked manager cannot enumerate the fleet either.
	if _, ok := b.requireManager(w, r, "worker", "list: "); !ok {
		return
	}
	if !b.runtimeReady(w) {
		return
	}
	agents, err := b.runtime.List(r.Context(), b.instanceProject)
	if err != nil {
		b.audit("worker", b.manager, "error", "list: "+err.Error())
		http.Error(w, "runtime error", http.StatusBadGateway)
		return
	}
	// Phase, activity and container status are agent-settable text and the
	// manager reads this list: only known labels go out, so a worker cannot
	// write to the manager through its own status. A spawned agent the
	// manager may not reach is left out, as it is from every other answer.
	out := agents[:0]
	for _, a := range agents {
		if !b.managerMayReach(a.Slug) {
			continue
		}
		a.Phase = agentrt.PhaseLabel(a.Phase)
		a.Activity = agentrt.ActivityLabel(a.Activity)
		a.ContainerStatus = agentrt.ContainerLabel(a.ContainerStatus)
		out = append(out, a)
	}
	writeJSON(w, wire.WorkerListResponse[agentrt.Agent]{Agents: out})
}
