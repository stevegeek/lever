package broker

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/backend/guest"
	"github.com/stevegeek/lever/v2/internal/fsutil"
	"github.com/stevegeek/lever/v2/internal/wire"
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

// SpawnShape is what a spawned agent's record holds beyond StartOpts (which
// the in-jail binaries share). The zero value is a plain StartSpawned.
type SpawnShape struct {
	// EgressClosed gives the agent's container its own rules: the broker's
	// jail port and loopback, nothing else.
	EgressClosed bool
	// Input: the workspace's InputDir is mounted read-only.
	Input bool
	// NestedVirt gives the agent /dev/kvm.
	NestedVirt bool
	// Conversation, when set, is a gzip tar for the agent's
	// .claude/projects, which its first start continues.
	Conversation io.Reader
}

// OOMRuntime is a runtime that knows which agents' containers the memory
// limit killed, from its last List: each one's name with its limit in bytes.
type OOMRuntime interface {
	OOMEnded() map[string]int64
}

// ShapedRuntime is a WorkerRuntime that can start an agent with a SpawnShape
// and keep one closed. A start that needs a shape is refused on a runtime
// without it.
type ShapedRuntime interface {
	StartSpawnedShaped(ctx context.Context, o agentrt.StartOpts, sh SpawnShape) error
	// StartWorkerClosed creates a config worker whose record is closed.
	StartWorkerClosed(ctx context.Context, o agentrt.StartOpts) error
	// CloseEgress closes agent's record for its next start on. No verb
	// opens one.
	CloseEgress(agent string) error
	// SetNestedVirt has the spawned agent's next start give it /dev/kvm, or
	// not.
	SetNestedVirt(agent string, on bool) error
	// EgressState: whether agent's record is closed, and whether containerID
	// (its running container, as List gives it) was proven to be.
	EgressState(agent, containerID string) (closed, sealed bool, err error)
}

var errNoShapedRuntime = errors.New("the agent runtime cannot start a closed agent, or one with an input, a conversation or nested_virt")

// startAgent starts a new worker or spawned agent with spec's shape. A
// closed one is refused by a runtime that cannot close it, never started
// open.
func (b *Broker) startAgent(ctx context.Context, spec WorkerSpec, o agentrt.StartOpts) error {
	sh := SpawnShape{EgressClosed: spec.EgressClosed, Input: spec.Input, NestedVirt: spec.NestedVirt}
	if spec.conversation != nil {
		rc, err := spec.conversation()
		if err != nil {
			return fmt.Errorf("opening the conversation to continue: %w", err)
		}
		defer rc.Close()
		sh.Conversation = rc
	}
	if sh != (SpawnShape{}) {
		sr, ok := b.runtime.(ShapedRuntime)
		switch {
		case !ok:
			return errNoShapedRuntime
		case spec.spawned:
			return sr.StartSpawnedShaped(ctx, o, sh)
		}
		return sr.StartWorkerClosed(ctx, o)
	}
	if ss, ok := b.runtime.(SpawnedStarter); ok && spec.spawned {
		return ss.StartSpawned(ctx, o)
	}
	return b.runtime.Start(ctx, o)
}

// JailRulesChecker is a runtime that can say, before anything is changed,
// whether it would refuse a start for the jail's network rules. Each start
// checks them again itself.
type JailRulesChecker interface {
	CheckJailRules(ctx context.Context) error
}

// jailRulesMissing is the error of a start that the jail's network rules
// forbid now, nil when nothing does or the runtime cannot tell.
func (b *Broker) jailRulesMissing(ctx context.Context) error {
	if c, ok := b.runtime.(JailRulesChecker); ok {
		return c.CheckJailRules(ctx)
	}
	return nil
}

// refuseJailRules answers a start the runtime refused because the jail's
// network rules are not in place (guest.ErrNoEgressRules), and reports
// whether err was one.
func refuseJailRules(w http.ResponseWriter, err error) bool {
	if !errors.Is(err, guest.ErrNoEgressRules) {
		return false
	}
	refuse(w, ReasonJailRules, "not started: "+guest.ErrNoEgressRules.Error(), http.StatusServiceUnavailable)
	return true
}

// unsealedRunning reports whether spec's agent, which reads running, is to be
// closed but not known to be: its record or its config is closed, and the
// container it runs in was never proven sealed. Such an agent is not
// "already running": a resume has the runtime prove the container or start
// it again.
func (b *Broker) unsealedRunning(ctx context.Context, spec WorkerSpec) bool {
	sr, ok := b.runtime.(ShapedRuntime)
	if !ok {
		// The resume refuses a closed one here.
		return spec.EgressClosed
	}
	closed, _, err := sr.EgressState(spec.Name, "")
	if err == nil && !closed && !spec.EgressClosed {
		return false
	}
	agents, lerr := b.runtime.List(ctx, b.instanceProject)
	if err != nil || lerr != nil {
		return true
	}
	a := agentrt.FindAgent(agents, spec.Name)
	if a == nil {
		return true
	}
	_, sealed, err := sr.EgressState(spec.Name, a.ContainerID)
	return err != nil || !sealed
}

// resumeAgent is the one way the broker resumes an agent's record. An agent
// whose config (a worker's own, or its template) is closed now has its record
// closed first, so it starts closed however it was created; one whose config
// is no longer closed keeps its record, and stays closed. A spawned agent's
// nested_virt is its template's now, on or off.
func (b *Broker) resumeAgent(ctx context.Context, name, task string) error {
	if spec, ok := b.workers.get(name); ok {
		sr, shaped := b.runtime.(ShapedRuntime)
		if !shaped && (spec.EgressClosed || spec.NestedVirt) {
			return errNoShapedRuntime
		}
		if spec.EgressClosed {
			if err := sr.CloseEgress(name); err != nil {
				return fmt.Errorf("closing its egress, as its config says now: %w", err)
			}
		}
		if shaped && spec.spawned {
			if err := sr.SetNestedVirt(name, spec.NestedVirt); err != nil {
				return fmt.Errorf("setting its nested virtualization, as its template says now: %w", err)
			}
		}
	}
	if task != "" {
		return b.runtime.ResumeTask(ctx, name, b.instanceProject, task)
	}
	return b.runtime.Resume(ctx, name, b.instanceProject)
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
	Name            string // cert CN == agent name
	WorkspaceSubdir string // relative to the project root; mounted at /workspace
	HostWorkspace   string // host path of the same subdir; must exist before start
	// TicketDir is the guest path of this worker's ticket dir, outside every
	// container's default view; only this worker's container mounts it.
	// Empty ⇒ the worker cannot be dispatched.
	TicketDir string
	Image     string
	Model     string // resolved by config (WorkerModel); never empty from config
	// InstructionsPath is the host path of the standing instructions ("" =
	// none). The manager cannot choose it; its content is read at each fresh
	// start so an edit needs no broker restart.
	InstructionsPath string
	// TaskPath is the host path of the worker's task_file ("" = none): the
	// task of a fresh start by the operator that names none. Read at that
	// start, like InstructionsPath.
	TaskPath string
	// Recyclable lets the manager discard this worker's record and start it
	// fresh. The operator's recycle does not need it.
	Recyclable bool
	// Claude is staged in the worker's envelope before every start and
	// resume. nil = none.
	Claude *wire.Claude
	// Shared is mounted at create and checked on the host before every
	// start and resume.
	Shared []SharedMount
	// Cache is a spawned agent's or run's template caches, each read-only,
	// mounted and checked like Shared (verifyCacheSources).
	Cache []SharedMount
	// Resources is sent at a fresh start only; the record keeps it for
	// resumes. Zero = the defaults.
	Resources agentrt.Resources
	// MemoryBytes is Resources' memory limit in bytes, what the agent
	// counts against the memory budget while it runs (0: no limit, counts
	// nothing).
	MemoryBytes int64
	// SkipRmConfirm sets agentrt.SkipPermissionsEnv at a fresh start; false
	// sends "0".
	SkipRmConfirm bool
	// MessageMode is the record's message mode at create (agentrt.StartOpts);
	// empty: the default.
	MessageMode string
	// EgressClosed is the worker's or the template's egress: closed as
	// configured now.
	EgressClosed bool
	// NestedVirt is the template's nested_virt (spawnedSpec); never set for a
	// config worker.
	NestedVirt bool
	// Input: the agent was spawned with one (AgentRecord.Input).
	Input bool
	// spawned is set by the registry for an agent spawned from a template.
	spawned bool
	// conversation is spawnExtras.conversation, for the first start only.
	conversation func() (io.ReadCloser, error)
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

// identity resolves an agent name to its (cert CN, agent name) pair. The
// manager answers to either; a worker's CN is its slug. A caller that needs a
// strict CN compares the returned cn with its input.
func (b *Broker) identity(name string) (cn, slug string, isManager, ok bool) {
	// An empty name is never an agent, also on a broker with no manager (a
	// hub, hubserve.go).
	if name == "" {
		return "", "", false, false
	}
	if name == b.manager || name == b.managerSlug {
		return b.manager, b.managerSlug, true, true
	}
	if spec, ok := b.workerSpec(name); ok {
		return spec.Name, spec.Name, false, true
	}
	return "", "", false, false
}

// runtimeReady writes a 502 when no agent runtime is wired. It MUST be called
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

// lockWorkerOrRefuse takes name's lifecycle lock for a lifecycle verb, or
// answers w that it is busy.
func (b *Broker) lockWorkerOrRefuse(w http.ResponseWriter, ctx context.Context, actor, verb, name string) (func(), bool) {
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
				// A record reads "running" while its container is gone
				// until the record catches up; in that window a resume is a
				// no-op and a message goes nowhere. A blank or "created"
				// status stays running...
				return phaseRunningContainerDown, a.ContainerStatus, nil
			}
			return phase, a.ContainerStatus, nil
		}
	}
	return "", "", nil
}

// phaseRunningContainerDown is not a record phase: it fails every comparison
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

// workerTicketVolumes is create-time material: the record keeps its volumes
// and env across resumes.
func workerTicketVolumes(spec WorkerSpec) ([]agentrt.VolumeMount, map[string]string) {
	vols := []agentrt.VolumeMount{{Source: spec.TicketDir, Target: workerTicketMount, ReadOnly: true}}
	for _, m := range spec.Shared {
		vols = append(vols, m.Volume)
	}
	for _, m := range spec.Cache {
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
	if !strict || b.tree == "" {
		return b.verifyCacheSources(spec)
	}
	if b.afterWorkspaceMkdir != nil {
		b.afterWorkspaceMkdir()
	}
	// Strict: walk again now the directory exists, so a swap between the
	// first walk and the mkdir is caught, then check the real path.
	return b.verifyStrictWorkspace(spec)
}

// dirFilesystemChangedText is the refusal for errDirFilesystemChanged.
func dirFilesystemChangedText(name string) string {
	return "agent " + name + "'s workspace has the inode spawn recorded, but its filesystem's id changed; the record was kept. " +
		"If the directory is the agent's own (a real directory whose birth time matches the agent's creation), the operator runs `lever agent rebind " + name + " --force`"
}

// verifyStrictWorkspace is the manager.read_only check of an existing worker
// workspace: no symlink on its path below the tree, and its real path does
// not overlap a read_only entry. The bind source is re-resolved on every
// container start, so this must run on every resume too. When read_only is
// unset or no tree is wired only the template caches are checked.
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
	if len(b.readOnlyDirs) == 0 || b.tree == "" {
		return b.verifyCacheSources(spec)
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
	return b.verifySharedFolders(spec)
}

// ErrReadOnlyOverlap refuses a worker workspace that is, contains or lies
// inside a protected directory, which the worker would mount read-write.
// This is the broker's on-disk check, on top of config validation.
var ErrReadOnlyOverlap = errors.New("worker workspace overlaps a protected directory (manager.read_only, a shared folder or a template cache)")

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
			return fmt.Errorf("%s: symbolic link refused (a protected directory is configured: manager.read_only, a shared folder or a template cache, so this path must be reached through real directories only): %w", cur, fsutil.ErrEscapesTree)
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
	// The task rides into a tmux command capped at 16 KiB, so a longer one
	// fails the container with a generic error: refuse it by name, whatever
	// the phase. A flag-shaped task is refused too (the start argv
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
	case phase == agentrt.PhaseRunning && !b.unsealedRunning(ctx, spec):
		// Already running: a no-op. A new task is ignored; a running worker's
		// task is fixed too.
		writeJSON(w, wire.WorkerResponse{Worker: spec.Name, Phase: agentrt.PhaseRunning})
	case phase != "":
		b.resumeExistingWorker(ctx, w, spec, phase, task, actor)
	case b.workers.spawned(spec.Name):
		// Only spawn creates a spawned agent's record: a fresh start would
		// skip its workspace and skill checks.
		b.audit("worker", actor, "deny", "start "+spec.Name+": a spawned agent with no record")
		refuse(w, ReasonNoRecord, "agent "+spec.Name+" was spawned from a template and has no record; it cannot be started fresh. Destroy it (`lever agent destroy "+spec.Name+"`) and spawn a new one", http.StatusConflict)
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
	// The record pins the task at creation and Resume takes none, so a re-dispatch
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
	if comingUp(phase) {
		// Already coming up: a fresh ticket would replace the one the booting
		// worker is about to spend. Only wait.
		if err := b.waitWorkerLive(ctx, spec); err != nil {
			b.audit("worker", actor, "error", "resume "+spec.Name+" (already "+phase+"): "+err.Error())
			refuse(w, ReasonNotLive, err.Error()+". "+b.purgeHint(spec.Name), http.StatusBadGateway)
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
	if !b.moveImage(ctx, w, spec, actor) {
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
	task := ""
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
		task = fresh.task
		if b.beginSession != nil {
			commit = b.beginSession(spec.Name)
		}
	}
	markChanged(w)
	err := b.resumeAgent(ctx, spec.Name, task)
	if err != nil {
		b.audit("worker", actor, "error", "resume "+spec.Name+" (phase "+phase+"): "+err.Error())
		// Generic wire bodies: a runtime error's text stays in the audit
		// log.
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
		if refuseJailRules(w, err) {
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
	if err := b.waitWorkerLive(ctx, spec); err != nil {
		b.audit("worker", actor, "error", "resume "+spec.Name+": "+err.Error())
		refuse(w, ReasonNotLive, err.Error()+". "+b.purgeHint(spec.Name), http.StatusBadGateway)
		return
	}
	b.resetReenrolTries(spec.Name)
	b.audit("worker", actor, "allow", "resume "+spec.Name)
	if b.queue != nil {
		b.queue.takes(spec.Name)
	}
	// The queued messages go out once the caller lets go of the worker.
	b.afterResume(spec.Name)
	writeJSON(w, wire.WorkerResponse{Worker: spec.Name, Phase: agentrt.PhaseRunning})
}

// recordImageOK refuses, changing nothing, to bring up a worker whose
// record is gone: a resume has nothing to start. An unreadable list refuses
// too, and so does an image no start can use (imageMove). (A podman record keeps the image it was created with, and podman
// runs it with --pull=never: no registry can rewrite it.)
func (b *Broker) recordImageOK(ctx context.Context, w http.ResponseWriter, spec WorkerSpec, actor, verb string) bool {
	agents, err := b.runtime.List(ctx, b.instanceProject)
	if err != nil {
		b.audit("worker", actor, "error", verb+" "+spec.Name+": list: "+err.Error())
		refuse(w, ReasonRuntimeError, "runtime error", http.StatusBadGateway)
		return false
	}
	a := agentrt.FindAgent(agents, spec.Name)
	if a == nil {
		b.audit("worker", actor, "deny", verb+" "+spec.Name+": its record is gone")
		refuse(w, ReasonNoRecord, "worker "+spec.Name+" no longer has a record; nothing was changed. Start it instead: `lever worker start "+spec.Name+"`", http.StatusNotFound)
		return false
	}
	if comingUp(a.Phase) || verb == "resume" && agentrt.PhaseLabel(a.Phase) == agentrt.PhaseRunning {
		return true // it is not started on its image again (moveImage)
	}
	if _, no := b.imageMove(ctx, spec, a.Image); no != nil {
		b.refuseImage(w, spec, actor, verb, no)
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
		if errors.Is(err, ErrCacheDir) {
			b.audit("worker", actor, "deny", "resume "+spec.Name+": "+err.Error())
			refuse(w, ReasonWorkspaceUnsafe, cacheDirText(spec.Name, err)+"; the record was kept", http.StatusForbidden)
			return false
		}
		if errors.Is(err, errDirFilesystemChanged) {
			b.audit("worker", actor, "deny", "resume "+spec.Name+": workspace dir: "+err.Error())
			refuse(w, ReasonWorkspaceUnsafe, dirFilesystemChangedText(spec.Name), http.StatusConflict)
			return false
		}
		if errors.Is(err, fsutil.ErrEscapesTree) || errors.Is(err, ErrReadOnlyOverlap) {
			b.audit("worker", actor, "deny", "resume "+spec.Name+": workspace dir: "+err.Error())
			refuse(w, ReasonWorkspaceUnsafe, "forbidden: worker workspace is reached through a symbolic link or overlaps a protected directory (manager.read_only, a shared folder or a template cache); the record was kept", http.StatusForbidden)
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
	// Asked here too, so a verb that stops the worker first leaves it alone.
	if err := b.jailRulesMissing(ctx); err != nil {
		b.audit("worker", actor, "deny", "resume "+spec.Name+": "+err.Error())
		refuse(w, ReasonJailRules, "not started: "+guest.ErrNoEgressRules.Error()+"; nothing was changed", http.StatusServiceUnavailable)
		return false
	}
	return true
}

// comingUp reports the interim phases on the way to running.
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
		refuse(w, ReasonNotAWorker, spec.Name+" is the manager, which is never created as a worker (it is run with `lever start`)", http.StatusForbidden)
		return
	}
	if spec.Image == "" {
		// Nothing to run.
		b.audit("worker", actor, "deny", "start "+spec.Name+": no image is configured")
		refuse(w, ReasonImageUnqualified, "worker "+spec.Name+" has no image configured (manager.image, workers[].image or templates[].image in lever.yaml), so it has nothing to run; nothing was changed", http.StatusConflict)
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
	// The manager's pins first: the host checks below (the workspace, the
	// shared folders, the caches) hold only while it cannot swap a
	// directory for a link.
	if err := b.checkSharedAccess(ctx, spec, false); err != nil {
		b.audit("worker", actor, "deny", "start "+spec.Name+": "+err.Error())
		refuse(w, ReasonSharedAccess, "forbidden: "+sharedAccessHint(spec.Name, err), http.StatusForbidden)
		return
	}
	// Before the ticket: a refused workspace must not spend one.
	if err := b.ensureWorkspaceDir(spec); err != nil {
		if errors.Is(err, ErrSharedFolder) {
			b.audit("worker", actor, "deny", "start "+spec.Name+": "+err.Error())
			refuse(w, ReasonWorkspaceUnsafe, "forbidden: a shared folder of worker "+spec.Name+" is missing on the host or reached through a symbolic link", http.StatusForbidden)
			return
		}
		if errors.Is(err, ErrCacheDir) {
			b.audit("worker", actor, "deny", "start "+spec.Name+": "+err.Error())
			refuse(w, ReasonWorkspaceUnsafe, cacheDirText(spec.Name, err), http.StatusForbidden)
			return
		}
		if errors.Is(err, errDirFilesystemChanged) {
			b.audit("worker", actor, "deny", "start "+spec.Name+": workspace dir: "+err.Error())
			refuse(w, ReasonWorkspaceUnsafe, dirFilesystemChangedText(spec.Name), http.StatusConflict)
			return
		}
		if errors.Is(err, fsutil.ErrEscapesTree) {
			b.audit("worker", actor, "deny", "start "+spec.Name+": workspace dir: "+err.Error())
			refuse(w, ReasonWorkspaceUnsafe, "forbidden: worker workspace escapes the instance tree", http.StatusForbidden)
			return
		}
		if errors.Is(err, ErrReadOnlyOverlap) {
			b.audit("worker", actor, "deny", "start "+spec.Name+": workspace dir: "+err.Error())
			refuse(w, ReasonWorkspaceUnsafe, "forbidden: worker workspace overlaps a protected directory (manager.read_only, a shared folder or a template cache)", http.StatusForbidden)
			return
		}
		b.audit("worker", actor, "error", "start "+spec.Name+": workspace dir: "+err.Error())
		refuse(w, ReasonRuntimeError, "workspace error", http.StatusInternalServerError)
		return
	}
	if err := b.stageWorkerTicket(ctx, spec); err != nil {
		b.audit("worker", actor, "error", "start "+err.Error())
		refuse(w, ReasonRuntimeError, "stage error", http.StatusInternalServerError)
		return
	}
	volumes, env := workerTicketVolumes(spec)
	// A continued conversation may have loaded an older skill, so it is not
	// recorded as begun on the one on disk: no record keeps contacts out.
	var commit func() error
	if b.beginSession != nil && spec.conversation == nil {
		commit = b.beginSession(spec.Name)
	}
	opts := agentrt.StartOpts{
		Worker: spec.Name, Task: task, Harness: "claude",
		Project: b.instanceProject, WorkspaceSubdir: spec.WorkspaceSubdir,
		Image: spec.Image, Model: spec.Model,
		Instructions: instructions, Volumes: volumes, Env: env,
		Resources: spec.Resources, MessageMode: spec.MessageMode,
	}
	if err := b.startAgent(ctx, spec, opts); err != nil {
		b.audit("worker", actor, "error", "start "+spec.Name+": "+err.Error())
		if refuseJailRules(w, err) {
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
	if err := b.waitWorkerLive(ctx, spec); err != nil {
		b.audit("worker", actor, "error", "start "+spec.Name+": "+err.Error())
		refuse(w, ReasonNotLive, err.Error(), http.StatusBadGateway)
		return
	}
	b.resetReenrolTries(spec.Name)
	b.audit("worker", actor, "allow", "start "+spec.Name)
	b.afterResume(spec.Name)
	writeJSON(w, wire.WorkerResponse{Worker: spec.Name, Phase: agentrt.PhaseRunning})
}

// readWorkerInstructions reads the file host-side; the runtime gets the
// content as the agent's instructions.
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

// waitWorkerLive waits for phase running with a live container. A start or
// resume that succeeds can still leave a harness that dies moments later, so the observed record decides, and a crash-looping worker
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
	// A missing record has nothing to resume, and a resume must not make one
	// that bypasses the start's checks. Refuse it and name start instead.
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
		refuse(w, ReasonNoRecord, "worker "+spec.Name+" has no record (never started, purged, or a new jail); "+hint, http.StatusNotFound)
		return
	}
	if phase == agentrt.PhaseRunning && !b.unsealedRunning(ctx, spec) {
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
