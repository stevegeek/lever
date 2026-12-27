package podmanrt

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/cmdrun"
	"github.com/stevegeek/lever/internal/convbackup"
	"github.com/stevegeek/lever/internal/jail"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/wire"
)

// Timeouts of the podman commands the verbs run, each under the guest's
// timeout(1) as well. podmanOutputLimit caps their output: nothing the
// verbs read is longer than a container id.
const (
	runTimeout        = 120 * time.Second
	stopCmdTimeout    = 45 * time.Second // podman stop --time 20, and room
	rmTimeout         = 30 * time.Second
	forceRmTimeout    = 40 * time.Second // podman rm --force --time 10, and room
	podmanOutputLimit = 64 << 10
)

// PodmanError is a podman command that failed. Error is fixed text with the
// exit status; Tail is podman's output, sanitized and bounded, for an
// operator's audit line only: it is never quoted in a wire answer.
type PodmanError struct {
	Verb, Agent string
	Code        int
	Tail        string
	Err         error
}

func (e *PodmanError) Error() string {
	return fmt.Sprintf("podmanrt: podman %s for %q failed: %v", e.Verb, e.Agent, e.Err)
}

func (e *PodmanError) Unwrap() error { return e.Err }

// podman runs one podman command in the guest, bounded in time (guest and
// host) and output.
func (r *Runtime) podman(ctx context.Context, timeout time.Duration, agent string, args ...string) (proc.Result, error) {
	ctx, cancel := context.WithTimeout(proc.WithOutputLimit(ctx, podmanOutputLimit), timeout)
	defer cancel()
	res, err := jail.RunGuestBounded(ctx, r.c.Runner, "podman", args...)
	if err != nil {
		return res, &PodmanError{Verb: args[0], Agent: agent, Code: res.Code, Tail: jail.PodmanErrTail(res.Stderr, res.Stdout), Err: err}
	}
	return res, nil
}

// cleanupCtx is for the steps that undo a failed verb: they must run even
// when the caller's context is already done.
func cleanupCtx(ctx context.Context) context.Context { return context.WithoutCancel(ctx) }

// nameArgv lists the containers with agent's container name, in every state
// and whoever made them, so a foreign one is seen. The filter is a regex;
// rowFor then matches the name exactly.
func nameArgv(name string) []string {
	return []string{"ps", "-a", "--no-trunc", "--filter", "name=^" + regexp.QuoteMeta(name) + "$", "--format", "json"}
}

// containerByName is the container with agent's name, or nil.
func (r *Runtime) containerByName(ctx context.Context, agent string) (*psRow, error) {
	ctx, cancel := context.WithTimeout(proc.WithOutputLimit(ctx, psOutputLimit), psTimeout)
	defer cancel()
	name := ContainerName(r.c.Project, agent)
	res, err := jail.RunGuestBounded(ctx, r.c.Runner, "podman", nameArgv(name)...)
	if err != nil {
		return nil, fmt.Errorf("podmanrt: podman ps for %q: %w", agent, err)
	}
	if len(res.Stdout) > psOutputLimit {
		return nil, fmt.Errorf("podmanrt: podman ps for %q: %w", agent, proc.ErrOutputLimit)
	}
	rows, err := parsePS(res.Stdout)
	if err != nil {
		return nil, err
	}
	return rowFor(rows, name), nil
}

// ours reports whether row is a container this instance of Lever made.
func (r *Runtime) ours(row *psRow) bool {
	return row != nil && row.Labels[LabelInstance] == r.c.InstanceID
}

func newHexID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("podmanrt: random id: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// checkGate refuses agent's lifecycle verbs while lever-upgrade-1x import
// has still to move it, so no start makes an empty home beside one still to be
// moved.
func (r *Runtime) checkGate(agent string) error {
	f, err := r.c.Store.Load()
	if err != nil {
		return err
	}
	return f.gate(agent)
}

// memoryRE is the memory notation the broker passes (config.Resources.Limits,
// or config's own spelling): mebibytes or gibibytes.
var memoryRE = regexp.MustCompile(`^([0-9]{1,9})(Mi|Gi|MiB|GiB)$`)

func memoryBytes(s string) (int64, error) {
	if s == "" {
		return 0, nil
	}
	m := memoryRE.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("podmanrt: invalid memory limit %q", s)
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("podmanrt: invalid memory limit %q", s)
	}
	if strings.HasPrefix(m[2], "G") {
		return n << 30, nil
	}
	return n << 20, nil
}

// fixedEnv is the env every record holds: init's two start files, the auth
// mode and the skip-permissions switch.
func fixedEnv(llmAuth, skip string) map[string]string {
	return map[string]string{
		bootstrapEnv:               bootstrapPath,
		startEnv:                   startPath,
		llmAuthEnv:                 llmAuth,
		agentrt.SkipPermissionsEnv: skip,
	}
}

// newRecord maps a start's options to a new record. Harness, MessageMode
// and Project are not the podman runtime's (one harness, one project); Workspace is the manager's alone and refused. Every value is
// checked as runArgv checks it, so a record that is saved can start.
func (r *Runtime) newRecord(o agentrt.StartOpts, kind string) (Record, error) {
	fail := func(format string, a ...any) (Record, error) {
		return Record{}, fmt.Errorf("podmanrt: start %q: "+format, append([]any{o.Worker}, a...)...)
	}
	if err := CheckName(o.Worker); err != nil {
		return Record{}, err
	}
	if kind != KindWorker && kind != KindSpawned {
		return fail("invalid kind %q", kind)
	}
	if o.Workspace != "" {
		return fail("a workspace path is for the manager only; a podman agent takes a tree-relative workspace")
	}
	if o.Image == "" {
		return fail("no image")
	}
	ws := o.WorkspaceSubdir
	if ws == "" || ws == "." || !isLocalClean(ws) {
		return fail("the workspace must be a directory of its own below the tree")
	}
	if len(o.Instructions) > agentrt.MaxInstructionsBytes {
		return fail("instructions over %d bytes", agentrt.MaxInstructionsBytes)
	}
	llm := LLMAuthSubscription
	if o.APIKey {
		llm = LLMAuthAPIKey
	}
	skip := "0"
	for k, v := range o.Env {
		switch k {
		case agentrt.SkipPermissionsEnv:
			if v != "0" && v != "1" {
				return fail("env %s must be 0 or 1", k)
			}
			skip = v
		case bootstrapEnv:
			if v != bootstrapPath {
				return fail("env %s must be %s", k, bootstrapPath)
			}
		default:
			return fail("env %q is not one a podman agent may carry", k)
		}
	}
	mem, err := memoryBytes(o.Resources.Memory)
	if err != nil {
		return Record{}, err
	}
	id, err := newHexID()
	if err != nil {
		return Record{}, err
	}
	sid, err := newHexID()
	if err != nil {
		return Record{}, err
	}
	mounts := make([]Mount, 0, len(o.Volumes))
	for _, v := range o.Volumes {
		mounts = append(mounts, Mount{Source: v.Source, Target: v.Target, ReadOnly: v.ReadOnly})
	}
	now := r.c.Now()
	rec := Record{
		Name: o.Worker, ID: id, Kind: kind, Image: o.Image, Workspace: ws,
		Mounts: mounts, Env: fixedEnv(llm, skip), LLMAuth: llm, Model: o.Model,
		MemoryBytes: mem, CPUs: o.Resources.CPU,
		Desired: DesiredRunning, NextStart: NextContinue, StartID: sid,
		StartedAt: now, CreatedAt: now,
	}
	if err := r.checkStartable(rec); err != nil {
		return Record{}, err
	}
	return rec, nil
}

// checkStartable builds rec's argv against the workspace's unresolved path
// in the tree: every record value runArgv checks is checked before the
// record is saved.
func (r *Runtime) checkStartable(rec Record) error {
	if rec.StartID == "" {
		rec.StartID = strings.Repeat("0", 32)
	}
	if rec.Kind == KindCommand {
		_, err := commandArgv(r.c, rec, path.Join(r.c.Tree, rec.Workspace))
		return err
	}
	env := ""
	if rec.LLMAuth == LLMAuthSubscription {
		env = envFile(r.c, rec.Name)
	}
	// The model becomes claude's --model value in init, which checks it
	// with the same rule: a record that is saved never holds a model every
	// start would refuse.
	if rec.Model != "" && !wire.ValidModel(rec.Model) {
		return fmt.Errorf("podmanrt: start %q: invalid model", rec.Name)
	}
	if err := r.checkEgress(rec); err != nil {
		return err
	}
	_, err := runArgv(r.c, rec, path.Join(r.c.Tree, rec.Workspace), env)
	return err
}

func isLocalClean(p string) bool {
	return p != "" && !path.IsAbs(p) && path.Clean(p) == p && p != ".." && !strings.HasPrefix(p, "../") &&
		!strings.ContainsFunc(p, func(c rune) bool { return c < 0x20 || c == 0x7f })
}

// Start creates agent o.Worker as a worker and starts it in a fresh session
// with o.Task.
func (r *Runtime) Start(ctx context.Context, o agentrt.StartOpts) error {
	return r.StartKind(ctx, o, KindWorker)
}

// StartKind is Start for a record of kind (KindWorker or KindSpawned).
//
// The record is saved before podman runs (refused if one exists). On any
// failure the started container, if any, is removed and the record and the
// instructions file are deleted again.
func (r *Runtime) StartKind(ctx context.Context, o agentrt.StartOpts, kind string) error {
	return r.StartShaped(ctx, o, kind, Shape{})
}

// Shape is what a spawned agent's record holds beyond agentrt.StartOpts,
// which the in-jail binaries share.
type Shape struct {
	// EgressClosed: Record.Egress is EgressClosed.
	EgressClosed bool
	// Input: Record.Input is set. InputDir is already in the workspace.
	Input bool
	// Conversation, when set, is a gzip tar for the agent's
	// .claude/projects: its first start continues it.
	Conversation io.Reader
}

// StartShaped is StartKind with sh.
func (r *Runtime) StartShaped(ctx context.Context, o agentrt.StartOpts, kind string, sh Shape) error {
	rec, err := r.newRecord(o, kind)
	if err != nil {
		return err
	}
	if sh.EgressClosed {
		rec.Egress = EgressClosed
	}
	rec.Input = sh.Input
	if err := r.checkStartable(rec); err != nil {
		return err
	}
	if sh.Conversation == nil {
		return r.createAgent(ctx, rec, o.Instructions, o.Task)
	}
	return r.createContinued(ctx, rec, o.Instructions, o.Task, sh.Conversation)
}

// createContinued is createAgent for an agent whose first start continues
// conversation, put into its new home before anything runs there. On a
// failure that leaves no record the home is removed again.
func (r *Runtime) createContinued(ctx context.Context, rec Record, instructions, task string, conversation io.Reader) error {
	made := false
	err := r.create(ctx, rec, func() error {
		if err := r.writeInstructions(rec.Name, instructions); err != nil {
			return err
		}
		made = true
		home, err := jail.EnsureAgentHome(ctx, r.c.Runner, homesRoot(r.c), rec.Name)
		if err != nil {
			return fmt.Errorf("podmanrt: %w", err)
		}
		if home != homeDir(r.c, rec.Name) {
			return fmt.Errorf("podmanrt: the home of %q is not at the expected path", rec.Name)
		}
		g := convbackup.Guest{R: r.c.Runner, Agent: rec.Name, Home: home}
		if err := g.Replace(ctx, conversation, rec.StartID); err != nil {
			return fmt.Errorf("podmanrt: the conversation of %q: %w", rec.Name, err)
		}
		return r.launch(ctx, rec, ModeContinue, task)
	})
	if err != nil && made {
		if _, ok, gerr := r.Record(rec.Name); gerr == nil && !ok {
			err = errors.Join(err, jail.RemoveAgentHome(cleanupCtx(ctx), r.c.Runner, homesRoot(r.c), rec.Name))
		}
	}
	return err
}

// createAgent is create for an agent: its instructions, then a fresh
// session with task.
func (r *Runtime) createAgent(ctx context.Context, rec Record, instructions, task string) error {
	return r.create(ctx, rec, func() error {
		if err := r.writeInstructions(rec.Name, instructions); err != nil {
			return err
		}
		return r.launch(ctx, rec, ModeFresh, task)
	})
}

// create saves the new record rec (refused if one exists) and runs start,
// its first start. On any failure the started container, if any, is
// removed and the record and the instructions file are deleted again.
func (r *Runtime) create(ctx context.Context, rec Record, start func() error) error {
	unlock, err := r.lockAgent(ctx, rec.Name)
	if err != nil {
		return err
	}
	defer unlock()
	err = r.c.Store.Update(func(f *File) error {
		if err := f.gate(rec.Name); err != nil {
			return err
		}
		if f.index(rec.Name) >= 0 {
			return fmt.Errorf("%w: %q", ErrExists, rec.Name)
		}
		f.Agents = append(f.Agents, rec)
		return nil
	})
	if err != nil {
		return err
	}
	undo := func(cause error) error {
		// A container of this record that the cleanup could not remove (or
		// whose removal cannot be confirmed) keeps the record, stopped, so
		// List, the caps and Stop or Delete still see it.
		row, err := r.containerByName(cleanupCtx(ctx), rec.Name)
		if err != nil || (r.ours(row) && row.Labels[LabelRecord] == rec.ID) {
			_, cerr := r.c.Store.Change(rec.Name, func(rec *Record) error {
				rec.Desired, rec.NextStart = DesiredStopped, NextFresh
				return nil
			})
			return errors.Join(cause, err, cerr)
		}
		return errors.Join(cause, r.c.Store.Remove(rec.Name), r.removeInstructions(rec.Name))
	}
	if err := start(); err != nil {
		return undo(err)
	}
	return nil
}

// Resume starts agent's record again, in the mode its NextStart says.
func (r *Runtime) Resume(ctx context.Context, agent, _ string) error {
	return r.resume(ctx, agent, "", false)
}

// ResumeTask is Resume with task: after a stop it is the task of a fresh
// session, after a suspend or a crash it is added to the continued one. On
// an agent already running it is ErrTaskNotApplied.
func (r *Runtime) ResumeTask(ctx context.Context, agent, _, task string) error {
	return r.resume(ctx, agent, task, true)
}

func (r *Runtime) resume(ctx context.Context, agent, task string, withTask bool) error {
	unlock, err := r.lockAgent(ctx, agent)
	if err != nil {
		return err
	}
	defer unlock()
	if err := r.checkGate(agent); err != nil {
		return err
	}
	old, ok, err := r.c.Store.Get(agent)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w for agent %q", ErrNoRecord, agent)
	}
	if old.Kind == KindCommand {
		return fmt.Errorf("%w (agent %q)", ErrRunsOnce, agent)
	}
	if old.HubDeletePending {
		// The hub still holds the manager's record and a credential that
		// works: nothing starts it until the migration confirms the delete.
		return fmt.Errorf("%w (agent %q: the hub's delete of its record is not confirmed yet)", ErrMigrationPending, agent)
	}
	row, err := r.containerByName(ctx, agent)
	if err != nil {
		return err
	}
	running := r.ours(row) && row.State == "running" && row.Labels[LabelRecord] == old.ID
	if running && old.Egress == EgressClosed {
		if running, err = r.keepSealed(ctx, old, row.ID); err != nil {
			return err
		}
	}
	if running {
		// Already running: a resume asks for what is there. A stop that did
		// not finish is running again by the record's account too.
		if _, err := r.c.Store.Change(agent, func(rec *Record) error {
			rec.Desired, rec.NextStart = DesiredRunning, NextContinue
			return nil
		}); err != nil {
			return err
		}
		if withTask {
			return fmt.Errorf("%w (agent %q)", agentrt.ErrTaskNotApplied, agent)
		}
		return nil
	}
	sid, err := newHexID()
	if err != nil {
		return err
	}
	mode := old.NextStart
	// A new start clears the last run's reported activity: an old
	// "completed" must not show until the new session's first hook.
	rec, err := r.c.Store.Change(agent, func(rec *Record) error {
		rec.Desired, rec.NextStart = DesiredRunning, NextContinue
		rec.StartID, rec.StartedAt = sid, r.c.Now()
		rec.Activity, rec.ActivityAt = "", time.Time{}
		return nil
	})
	if err != nil {
		return err
	}
	if err := r.launch(ctx, rec, mode, task); err != nil {
		_, rerr := r.c.Store.Change(agent, func(rec *Record) error {
			rec.Desired, rec.NextStart = old.Desired, old.NextStart
			rec.StartID, rec.StartedAt = old.StartID, old.StartedAt
			rec.Activity, rec.ActivityAt = old.Activity, old.ActivityAt
			return nil
		})
		return errors.Join(err, rerr)
	}
	return nil
}

// launch is one start of rec, whose record already holds this start's id:
// the leftover rule, the guest-side workspace and home checks, the staging,
// then podman create, the env file's removal, podman init, the mount check,
// a closed agent's network rules and podman start. Every start of every
// agent's container goes through here. The check reads the mounts of the initialized
// container, whose first process exists but has run nothing of the image,
// so a container whose mounts are not the planned ones is removed before
// any program of the agent's runs. On failure no container of this start
// is left.
func (r *Runtime) launch(ctx context.Context, rec Record, mode, task string) error {
	if err := r.checkEgress(rec); err != nil {
		return err
	}
	if err := r.clearLeftover(ctx, rec); err != nil {
		return err
	}
	ws, err := jail.ResolveInTree(ctx, r.c.Runner, r.c.Tree, rec.Workspace)
	if err != nil {
		return fmt.Errorf("podmanrt: workspace of %q: %w", rec.Name, err)
	}
	if err := r.checkManagerPaths(ctx, rec, ws); err != nil {
		return err
	}
	home, err := jail.EnsureAgentHome(ctx, r.c.Runner, homesRoot(r.c), rec.Name)
	if err != nil {
		return fmt.Errorf("podmanrt: %w", err)
	}
	if home != homeDir(r.c, rec.Name) {
		return fmt.Errorf("podmanrt: the home of %q is not at the expected path", rec.Name)
	}
	envPath := ""
	if rec.LLMAuth == LLMAuthSubscription {
		envPath = envFile(r.c, rec.Name)
	}
	// The argv is built (and so checked) before anything secret is staged.
	argv, err := runArgv(r.c, rec, ws, envPath)
	if err != nil {
		return err
	}
	want, err := plannedMounts(r.c, rec, ws)
	if err != nil {
		return err
	}
	if err := r.stageStart(ctx, rec, mode, task); err != nil {
		return err
	}
	if envPath != "" {
		if _, err := r.stageEnv(ctx, rec.Name); err != nil {
			return err
		}
	}
	// podman create reads the env file; nothing later does.
	res, createErr := r.podman(ctx, runTimeout, rec.Name, argv...)
	var envErr error
	if envPath != "" {
		envErr = jail.RemoveAgentEnv(cleanupCtx(ctx), r.c.Runner, rec.Name)
	}
	if createErr != nil {
		return errors.Join(createErr, envErr, r.removeThisStart(cleanupCtx(ctx), rec))
	}
	if envErr != nil {
		return errors.Join(fmt.Errorf("podmanrt: the env file of %q could not be removed after the create; the container was removed: %w", rec.Name, envErr),
			r.removeThisStart(cleanupCtx(ctx), rec))
	}
	id := lastLine(res.Stdout)
	if !containerIDRE.MatchString(id) {
		row, err := r.containerByName(ctx, rec.Name)
		if err != nil || !r.ours(row) || row.Labels[LabelStart] != rec.StartID {
			return errors.Join(fmt.Errorf("podmanrt: podman create for %q printed no container id", rec.Name), r.removeThisStart(cleanupCtx(ctx), rec))
		}
		id = row.ID
	}
	removeID := func(cause error) error {
		_, rmErr := r.podman(cleanupCtx(ctx), forceRmTimeout, rec.Name, "rm", "--force", "--time", "10", id)
		return errors.Join(cause, rmErr)
	}
	// init makes the namespaces and the mounts, and leaves the container's
	// first process waiting before it runs the entrypoint.
	if _, err := r.podman(ctx, runTimeout, rec.Name, "init", id); err != nil {
		return removeID(err)
	}
	if err := r.checkLiveMounts(ctx, id, want); err != nil {
		return removeID(err)
	}
	closed, pid := rec.Egress == EgressClosed, 0
	if closed {
		if pid, err = r.sealEgress(ctx, rec.Name, id); err != nil {
			return removeID(err)
		}
	}
	if _, err := r.podman(ctx, runTimeout, rec.Name, "start", id); err != nil {
		return removeID(err)
	}
	if closed {
		if err := r.checkSealed(ctx, id, pid); err != nil {
			return removeID(err)
		}
		if err := r.recordSealed(rec.Name, id); err != nil {
			return removeID(err)
		}
	}
	return nil
}

// ErrTreeMountMoved is a manager start refused because the tree's mount
// point, or a directory of the manager's tree mounts, does not resolve to
// itself in the guest: a symbolic link replaced it or a parent, so the bind
// would land on another directory.
var ErrTreeMountMoved = errors.New("podmanrt: a tree mount of the manager resolves elsewhere in the guest (a symbolic link on the way); the start was refused")

// checkManagerPaths is the guest-side half of the manager's mount checks,
// before podman binds anything: its workspace must resolve to the tree's
// mount point itself, each tree mount to exactly
// <tree>/<rel>, so each is a real directory reached through no link, and under
// nested virtualization /dev/kvm must be a character device reached
// through no link. A worker's record has none of these (Record.check).
func (r *Runtime) checkManagerPaths(ctx context.Context, rec Record, ws string) error {
	if rec.Kind != KindManager {
		return nil
	}
	if ws != r.c.Tree {
		return fmt.Errorf("%w: the workspace", ErrTreeMountMoved)
	}
	for _, t := range managerTreeMounts(rec) {
		got, err := jail.ResolveInTree(ctx, r.c.Runner, r.c.Tree, t.Rel)
		if err != nil {
			return fmt.Errorf("podmanrt: tree mount %q of %q: %w", t.Rel, rec.Name, err)
		}
		if got != path.Join(r.c.Tree, t.Rel) {
			return fmt.Errorf("%w: %q", ErrTreeMountMoved, t.Rel)
		}
	}
	if rec.NestedVirt {
		if err := jail.CheckCharDevice(ctx, r.c.Runner, KVMDevice); err != nil {
			return fmt.Errorf("podmanrt: nested virtualization for %q: %w", rec.Name, err)
		}
	}
	return nil
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// clearLeftover applies the leftover rule before a podman run: no
// container with the name goes on; a stopped one of this instance is
// removed without --force; a running one is refused (the caller handled
// this record's own running container); one without this instance's label
// is ErrNameTaken, since Lever never removes a container it did not make.
func (r *Runtime) clearLeftover(ctx context.Context, rec Record) error {
	row, err := r.containerByName(ctx, rec.Name)
	if err != nil || row == nil {
		return err
	}
	if !r.ours(row) {
		return fmt.Errorf("%w: %s", ErrNameTaken, ContainerName(r.c.Project, rec.Name))
	}
	if row.State == "running" || row.State == "paused" || row.State == "stopping" {
		return fmt.Errorf("podmanrt: an earlier container of %q is still %s; stop or delete the agent first", rec.Name, row.State)
	}
	_, err = r.podman(ctx, rmTimeout, rec.Name, "rm", row.ID)
	return err
}

// removeThisStart removes the container this start made, if any: one with
// the agent's name and this start's id label. The label proves it is the
// one just made, so it is removed with --force (a run that timed out may
// have left it running).
func (r *Runtime) removeThisStart(ctx context.Context, rec Record) error {
	row, err := r.containerByName(ctx, rec.Name)
	if err != nil {
		return err
	}
	if !r.ours(row) || row.Labels[LabelStart] != rec.StartID || row.Labels[LabelRecord] != rec.ID {
		return nil
	}
	_, err = r.podman(ctx, forceRmTimeout, rec.Name, "rm", "--force", "--time", "10", row.ID)
	return err
}

// Suspend stops agent's container and keeps its conversation for the next
// start.
func (r *Runtime) Suspend(ctx context.Context, agent, _ string) error {
	return r.halt(ctx, agent, DesiredSuspended, NextContinue)
}

// Stop stops agent's container; its next start is a fresh session. A
// command run is ended for good (StopCommand).
func (r *Runtime) Stop(ctx context.Context, agent, _ string) error {
	if rec, ok, err := r.Record(agent); err == nil && ok && rec.Kind == KindCommand {
		_, err := r.StopCommand(ctx, agent, cmdrun.EndedStopped)
		return err
	}
	return r.halt(ctx, agent, DesiredStopped, NextFresh)
}

// halt writes the record first, so a failure leaves it saying what was
// asked, then stops and removes the container and confirms it is gone.
func (r *Runtime) halt(ctx context.Context, agent, desired, next string) error {
	unlock, err := r.lockAgent(ctx, agent)
	if err != nil {
		return err
	}
	defer unlock()
	if err := r.checkGate(agent); err != nil {
		return err
	}
	if _, err := r.c.Store.Change(agent, func(rec *Record) error {
		if rec.Kind == KindCommand {
			return fmt.Errorf("%w (agent %q)", ErrRunsOnce, agent)
		}
		rec.Desired, rec.NextStart = desired, next
		return nil
	}); err != nil {
		return err
	}
	return r.stopContainer(ctx, agent)
}

// stopContainer stops and removes agent's container, if this instance made
// one, and confirms with podman ps that it is gone. A container Lever did
// not make is left alone.
func (r *Runtime) stopContainer(ctx context.Context, agent string) error {
	row, err := r.containerByName(ctx, agent)
	if err != nil {
		return err
	}
	if !r.ours(row) {
		return nil
	}
	if _, err := r.podman(ctx, stopCmdTimeout, agent, "stop", "--time", stopTimeout, row.ID); err != nil && !noSuchContainer(err) {
		return err
	}
	if _, err := r.podman(ctx, rmTimeout, agent, "rm", row.ID); err != nil && !noSuchContainer(err) {
		return err
	}
	again, err := r.containerByName(ctx, agent)
	if err != nil {
		return err
	}
	if r.ours(again) {
		return fmt.Errorf("podmanrt: the container of %q is still there after it was stopped and removed", agent)
	}
	return nil
}

// noSuchContainer is a podman error for a container already gone. It reads
// podman's own output, which nothing in the container writes.
func noSuchContainer(err error) bool {
	var pe *PodmanError
	if !errors.As(err, &pe) {
		return false
	}
	t := strings.ToLower(pe.Tail)
	return strings.Contains(t, "no such container") || strings.Contains(t, "no container with name or id")
}

// Volumes is agent's extra mounts from its record; no record is none.
func (r *Runtime) Volumes(_ context.Context, agent string) ([]agentrt.VolumeMount, error) {
	rec, ok, err := r.c.Store.Get(agent)
	if err != nil || !ok {
		return nil, err
	}
	out := make([]agentrt.VolumeMount, 0, len(rec.Mounts))
	for _, m := range rec.Mounts {
		out = append(out, agentrt.VolumeMount{Source: m.Source, Target: m.Target, ReadOnly: m.ReadOnly})
	}
	return out, nil
}

// Record is agent's record.
func (r *Runtime) Record(agent string) (Record, bool, error) {
	if err := CheckName(agent); err != nil {
		return Record{}, false, err
	}
	return r.c.Store.Get(agent)
}

// Adopt writes a record lever-upgrade-1x import built, with its instructions.
// It refuses an existing record and a record that would start running: an
// adopted agent is suspended or stopped until someone resumes it. It is not
// held by the gate; it is the import's own write. The agent stays on the
// gate's unmoved list: only ReleaseMigrated, once the 1.x install's record
// of it is gone, takes it off, so an agent whose 1.x record (and with it its
// credentials) is still there never starts.
func (r *Runtime) Adopt(rec Record, instructions string) error {
	if rec.Kind == KindManager {
		return fmt.Errorf("podmanrt: adopt %q: the manager is adopted with AdoptManager", rec.Name)
	}
	rec, err := r.prepareAdopt(rec)
	if err != nil {
		return err
	}
	return r.adopt(rec, instructions)
}

// adopt writes the prepared record rec and its instructions, then takes the
// agent off the gate's unmoved list.
func (r *Runtime) adopt(rec Record, instructions string) error {
	if len(instructions) > agentrt.MaxInstructionsBytes {
		return fmt.Errorf("podmanrt: adopt %q: instructions over %d bytes", rec.Name, agentrt.MaxInstructionsBytes)
	}
	unlock, err := r.lockAgent(context.Background(), rec.Name)
	if err != nil {
		return err
	}
	defer unlock()
	if err := r.c.Store.Update(func(f *File) error {
		if f.index(rec.Name) >= 0 {
			return fmt.Errorf("%w: %q", ErrExists, rec.Name)
		}
		f.Agents = append(f.Agents, rec)
		return nil
	}); err != nil {
		return err
	}
	if err := r.writeInstructions(rec.Name, instructions); err != nil {
		return errors.Join(err, r.c.Store.Remove(rec.Name))
	}
	return nil
}

// prepareAdopt fills rec's defaults and checks it as Adopt writes it: a
// record that would start running is refused, and every value a start
// would check is checked now.
func (r *Runtime) prepareAdopt(rec Record) (Record, error) {
	if err := CheckName(rec.Name); err != nil {
		return Record{}, err
	}
	if rec.Kind == KindCommand {
		return Record{}, fmt.Errorf("podmanrt: adopt %q: a command run is never adopted", rec.Name)
	}
	if rec.Desired != DesiredSuspended && rec.Desired != DesiredStopped {
		return Record{}, fmt.Errorf("podmanrt: adopt %q: desired must be %s or %s", rec.Name, DesiredSuspended, DesiredStopped)
	}
	if rec.ID == "" {
		id, err := newHexID()
		if err != nil {
			return Record{}, err
		}
		rec.ID = id
	}
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = r.c.Now()
	}
	if rec.Env == nil {
		rec.Env = fixedEnv(rec.LLMAuth, "0")
	}
	if err := rec.check(); err != nil {
		return Record{}, fmt.Errorf("podmanrt: adopt: %w", err)
	}
	if err := r.checkStartable(rec); err != nil {
		return Record{}, err
	}
	return rec, nil
}

// AdoptRecord is the record lever-upgrade-1x import adopts an agent with: the
// one a create from o would make (kind KindWorker or KindSpawned, every
// value checked as a start checks it), but desired (DesiredSuspended or
// DesiredStopped) with next (NextContinue or NextFresh) and no start. It
// writes nothing, so the migration checks an agent's record before it moves
// anything.
func (r *Runtime) AdoptRecord(o agentrt.StartOpts, kind, desired, next string) (Record, error) {
	rec, err := r.newRecord(o, kind)
	if err != nil {
		return Record{}, err
	}
	rec.Desired, rec.NextStart = desired, next
	rec.StartID, rec.StartedAt = "", time.Time{}
	return r.prepareAdopt(rec)
}

// reportableActivities are the activities an agent may report.
var reportableActivities = []string{agentrt.ActivityIdle, agentrt.ActivityWorking,
	agentrt.ActivityWaitingForInput, agentrt.ActivityBlocked, agentrt.ActivityCompleted}

// ReportActivity records agent's reported activity at at. It counts as
// hearing from the agent, and writes the record only when the activity
// changes. A value outside the fixed list is refused.
func (r *Runtime) ReportActivity(agent, activity string, at time.Time) error {
	if err := CheckName(agent); err != nil {
		return err
	}
	if !slices.Contains(reportableActivities, activity) {
		return fmt.Errorf("podmanrt: %q is not an activity an agent may report", activity)
	}
	r.Touch(agent, at)
	rec, ok, err := r.c.Store.Get(agent)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w for agent %q", ErrNoRecord, agent)
	}
	if rec.Activity == activity {
		return nil
	}
	_, err = r.c.Store.Change(agent, func(rec *Record) error {
		rec.Activity, rec.ActivityAt = activity, at
		return nil
	})
	return err
}
