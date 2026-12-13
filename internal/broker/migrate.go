package broker

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/termsafe"
)

// PathOperatorMigrateAgents is apply's migrate-agents step on the operator
// socket: the one-time move of every worker and spawned agent off scion.
const PathOperatorMigrateAgents = "/operator/migrate-agents"

// LegacyAgents is the two scion verbs that take an agent off the hub. The
// hub's records are read with MigrationConfig.HubAgents, never with a scion
// list that resolves the project through the tree.
type LegacyAgents interface {
	Suspend(ctx context.Context, agent, project string) error
	Delete(ctx context.Context, agent, project string) error
}

// AgentAdoption is the runtime record the migration writes for one agent:
// the options its create would take, never running.
type AgentAdoption struct {
	Opts    agentrt.StartOpts
	Spawned bool // a spawned agent's record (kind spawned), else a worker's
	Stopped bool // desired stopped, else suspended
	Fresh   bool // the next start is fresh, else it continues the conversation
}

// MigrationConfig is what the migration needs beside the broker's own
// state. brokerctl wires it from scion's client, the podman runtime and the
// jail. Every field is required.
type MigrationConfig struct {
	Legacy LegacyAgents
	// HubAgents lists the hub's agent records of the hub project lever
	// recorded, by its id (brokerctl.RecordedHubAgents). It never resolves
	// the project through the tree's .scion, which the manager writes: a
	// list of another project would read "no record" and confirm a delete
	// or pass a move. No recorded id is an error.
	HubAgents func(ctx context.Context) ([]agentrt.Agent, error)
	// Backup saves agent's conversation from scion's home on the host
	// (reason scion-migration) and returns the backup's id; "" with no
	// error: there was nothing to save.
	Backup func(ctx context.Context, agent string) (string, error)
	// CheckAdopt checks the record a would write, and writes nothing.
	CheckAdopt func(a AgentAdoption) error
	// MoveHome moves agent's home from scion's path to its podman home and
	// removes the moved home's .scion (jail.AdoptScionHome). empty: there
	// was no home to move and an empty one was made.
	MoveHome func(ctx context.Context, agent string) (empty bool, err error)
	// Adopt writes agent's runtime record and its instructions.
	Adopt func(a AgentAdoption) error
	// Adopted reports whether agent has a runtime record, and its next
	// start mode ("continue" or "fresh").
	Adopted func(agent string) (next string, ok bool, err error)
	// Begin records the agents the hub holds: those without a record wait
	// (the gate is per agent) until Adopt takes them or the gate is done.
	Begin func(names []string) error
	// Release takes agent off the gate's list once its hub record's delete
	// is confirmed: the hub's delete revokes every credential it issued the
	// agent (and keeps the record when that fails), so only an agent with no
	// working hub credential is opened.
	Release func(agent string) error
	// SetDone writes the gate "done".
	SetDone func() error
	// DefaultImage is the image a spawned agent whose template is gone is
	// adopted with: the configured one a worker with no image of its own
	// runs. Never the hub record's, which an agent could have set. "": such
	// an agent cannot be adopted, and stays on the gate's list.
	DefaultImage string
}

func (m *MigrationConfig) complete() bool {
	return m != nil && m.Legacy != nil && m.HubAgents != nil && m.Backup != nil && m.CheckAdopt != nil && m.MoveHome != nil &&
		m.Adopt != nil && m.Adopted != nil && m.Begin != nil && m.Release != nil && m.SetDone != nil
}

// MigrateRequest is the optional body of PathOperatorMigrateAgents.
// MoveWithoutBackup names the agents to move without a backup of their
// conversation (`lever up --move-without-backup NAME`): the operator's way
// to finish an agent whose backup keeps failing.
type MigrateRequest struct {
	MoveWithoutBackup []string `json:"move_without_backup,omitempty"`
}

// maxMoveWithoutBackup bounds MigrateRequest.MoveWithoutBackup.
const maxMoveWithoutBackup = 256

// MigrateReport answers PathOperatorMigrateAgents.
type MigrateReport struct {
	Migrated []MigratedAgent `json:"migrated"`
	// Left are hub records lever does not know: neither the manager, a
	// configured worker nor a registered spawned agent. They are not
	// touched and do not hold the gate.
	Left   []string         `json:"left"`
	Failed []MigrateFailure `json:"failed"`
	// Done: the gate is "done" (now or already).
	Done bool `json:"done"`
}

// MigratedAgent is one agent moved off scion. Backup is its conversation
// backup's id ("" when there was nothing to save, or an earlier run took
// it); NextStart is "continue" or "fresh".
type MigratedAgent struct {
	Name      string `json:"name"`
	Backup    string `json:"backup,omitempty"`
	NextStart string `json:"next_start"`
	// BackupSkipped: moved without a backup, as the operator asked.
	BackupSkipped bool `json:"backup_skipped,omitempty"`
}

// MigrateFailure is an agent the run could not move. Step names where it
// stopped; Error is bounded and made terminal-safe.
type MigrateFailure struct {
	Name  string `json:"name"`
	Step  string `json:"step"`
	Error string `json:"error"`
}

// Migration steps, as MigrateFailure.Step names them.
const (
	migrateStepRead    = "read"
	migrateStepSuspend = "suspend"
	migrateStepBackup  = "backup"
	migrateStepMove    = "move-home"
	migrateStepAdopt   = "adopt"
	migrateStepDelete  = "delete-hub-record"
	migrateStepRelease = "release"
	migrateStepGate    = "gate"
)

// migrateStepError is a failed step of one agent.
type migrateStepError struct {
	step string
	err  error
}

func (e *migrateStepError) Error() string { return e.step + ": " + e.err.Error() }
func (e *migrateStepError) Unwrap() error { return e.err }

func stepErr(step string, err error) error { return &migrateStepError{step: step, err: err} }

// errUnknownAgent is a hub record the migration leaves alone.
var errUnknownAgent = errors.New("not a configured worker or a registered spawned agent")

// migrateStopWait is how long the migration waits for a suspended agent's
// container to go; migrateStopPoll how often it looks.
var (
	migrateStopWait = 60 * time.Second
	migrateStopPoll = time.Second
)

// maxMigrateError bounds a failure's text in the answer.
const maxMigrateError = 300

// handleOperatorMigrateAgents runs the migration once at a time. With the
// gate already "done" it is a no-op that costs one file read.
func (b *Broker) handleOperatorMigrateAgents(w http.ResponseWriter, r *http.Request) {
	if !b.migration.complete() {
		b.audit("migrate", operatorActor, "error", "migrate agents: the migration is not wired")
		refuse(w, ReasonRuntimeUnavailable, "the agents' migration is unavailable: workers and spawned agents are off on this broker", http.StatusBadGateway)
		return
	}
	if !b.migrateMu.TryLock() {
		refuse(w, ReasonBusy, "busy: another migration of the agents is under way", http.StatusServiceUnavailable)
		return
	}
	defer b.migrateMu.Unlock()
	pending := true
	if b.migrationPending != nil {
		p, err := b.migrationPending()
		if err != nil {
			b.audit("migrate", operatorActor, "error", "migrate agents: reading the gate: "+err.Error())
			refuse(w, ReasonRuntimeError, "cannot read the agent records; nothing was changed", http.StatusBadGateway)
			return
		}
		pending = p
	}
	var req MigrateRequest
	if r.ContentLength != 0 {
		if err := decodeStrict(w, r, jailBodyLimit, &req); err != nil {
			b.audit("migrate", operatorActor, "deny", "migrate agents: bad body")
			refuse(w, ReasonBadRequest, "bad request", http.StatusBadRequest)
			return
		}
	}
	skip := map[string]bool{}
	if len(req.MoveWithoutBackup) > maxMoveWithoutBackup {
		refuse(w, ReasonBadRequest, "bad request: too many agents to move without a backup", http.StatusBadRequest)
		return
	}
	for _, n := range req.MoveWithoutBackup {
		if !IsAgentName(n) {
			b.audit("migrate", operatorActor, "deny", "migrate agents: move without backup: not an agent name")
			refuse(w, ReasonBadRequest, "bad request: --move-without-backup takes an agent name", http.StatusBadRequest)
			return
		}
		skip[n] = true
	}
	if !pending {
		writeJSON(w, MigrateReport{Migrated: []MigratedAgent{}, Left: []string{}, Failed: []MigrateFailure{}, Done: true})
		return
	}
	rep, err := b.migrateAgents(r.Context(), skip)
	if err != nil {
		b.audit("migrate", operatorActor, "error", "migrate agents: "+err.Error())
		refuse(w, ReasonRuntimeError, "the agents' migration could not read the hub's records or record the agents to move; nothing was changed", http.StatusBadGateway)
		return
	}
	writeJSON(w, rep)
}

// migrateAgents moves every agent the hub holds but the manager. First it
// records the ones it is to move (Begin): from then on only an agent still
// to move waits, so one agent that keeps failing holds up no other. The
// gate becomes "done" only when no agent failed. skip names the agents to
// move without a conversation backup.
func (b *Broker) migrateAgents(ctx context.Context, skip map[string]bool) (MigrateReport, error) {
	rep := MigrateReport{Migrated: []MigratedAgent{}, Left: []string{}, Failed: []MigrateFailure{}}
	hub, err := b.migration.HubAgents(ctx)
	if err != nil {
		return rep, err
	}
	var names []string
	for _, a := range hub {
		if a.Slug != b.managerSlug && a.Slug != b.manager && IsAgentName(a.Slug) && b.migratable(a.Slug) {
			names = append(names, a.Slug)
		}
	}
	if err := b.migration.Begin(names); err != nil {
		return rep, fmt.Errorf("recording the agents to move: %w", err)
	}
	slices.SortFunc(hub, func(a, c agentrt.Agent) int {
		switch {
		case a.Slug < c.Slug:
			return -1
		case a.Slug > c.Slug:
			return 1
		}
		return 0
	})
	for _, a := range hub {
		name := a.Slug
		if name == b.managerSlug || name == b.manager {
			continue
		}
		if !IsAgentName(name) {
			// Hub text: never echoed, never passed to scion.
			rep.Left = append(rep.Left, "(a record whose name is not an agent name)")
			b.audit("migrate", operatorActor, "deny", "migrate agents: left a hub record whose name is not an agent name")
			continue
		}
		mig, err := b.migrateAgent(ctx, name, a, skip[name])
		if errors.Is(err, errUnknownAgent) {
			rep.Left = append(rep.Left, name)
			b.audit("migrate", operatorActor, "deny", "migrate "+name+": left alone: "+err.Error())
			continue
		}
		if err != nil {
			step := migrateStepRead
			var se *migrateStepError
			if errors.As(err, &se) {
				step = se.step
			}
			b.audit("migrate", operatorActor, "error", "migrate "+name+": "+err.Error())
			rep.Failed = append(rep.Failed, MigrateFailure{Name: name, Step: step, Error: boundedMigrateError(err)})
			continue
		}
		backup := orNone(mig.Backup)
		if mig.BackupSkipped {
			backup = "skipped, as the operator asked"
		}
		b.audit("migrate", operatorActor, "allow", "migrate "+name+": moved off scion (backup "+backup+", next start "+mig.NextStart+")")
		rep.Migrated = append(rep.Migrated, mig)
	}
	if len(rep.Failed) > 0 {
		return rep, nil
	}
	if err := b.migration.SetDone(); err != nil {
		b.audit("migrate", operatorActor, "error", "migrate agents: writing the gate: "+err.Error())
		rep.Failed = append(rep.Failed, MigrateFailure{Step: migrateStepGate, Error: boundedMigrateError(err)})
		return rep, nil
	}
	b.audit("migrate", operatorActor, "allow", "migrate agents: done")
	rep.Done = true
	return rep, nil
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func boundedMigrateError(err error) string {
	s := termsafe.Sanitize(err.Error())
	if len(s) > maxMigrateError {
		s = s[:maxMigrateError] + "…"
	}
	return s
}

// migratable reports whether the migration moves name: a configured
// worker or a registered spawned agent that is not destroyed. Any other hub
// record is left alone (errUnknownAgent) and never gated.
func (b *Broker) migratable(name string) bool {
	if rec, spawned := b.workers.record(name); spawned && rec.State == AgentDestroyed {
		return false
	}
	return b.workers.has(name)
}

// adoptionFor is the record name gets: from its spec, as its create would
// build it. A spawned agent whose template is gone (or whose workspace is
// no longer where the template puts it) gets a bare record, stopped, that
// only destroy uses; its image is the configured default
// (MigrationConfig.DefaultImage), never the hub record's, and a stopped
// record is never started by Lever on its own. errUnknownAgent: neither a
// configured worker nor a registered spawned agent that is not destroyed.
func (b *Broker) adoptionFor(name string) (AgentAdoption, error) {
	if !b.migratable(name) {
		return AgentAdoption{}, errUnknownAgent
	}
	_, spawned := b.workers.record(name)
	spec, _ := b.workers.get(name)
	usable := b.workers.usable(name)
	a := AgentAdoption{Spawned: spawned, Stopped: !usable}
	image := spec.Image
	if image == "" {
		image = b.migration.DefaultImage
	}
	var instructions string
	vols := []agentrt.VolumeMount{}
	env := agentrt.SkipPermissions(spec.SkipRmConfirm)
	env[workerTicketEnv] = workerTicketPath
	if usable {
		var err error
		if instructions, err = readWorkerInstructions(spec); err != nil {
			return AgentAdoption{}, err
		}
		if spec.TicketDir != "" {
			vols, env = workerTicketVolumes(spec)
		}
	}
	a.Opts = agentrt.StartOpts{
		Worker: name, Harness: "claude", Project: b.instanceProject,
		WorkspaceSubdir: spec.WorkspaceSubdir, Image: image, Model: spec.Model, APIKey: spec.APIKey,
		Instructions: instructions, Volumes: vols, Env: env,
		Resources: spec.Resources, MessageMode: spec.MessageMode,
	}
	return a, nil
}

// migrateAgent moves one agent off scion, under its lifecycle lock. Each
// step tests its own result first, so a run that stopped anywhere is
// finished by the next:
//
//  1. An agent with a runtime record was adopted by an earlier run: only
//     its hub record is left to delete (step 6).
//  2. The record it will get is checked now, before anything changes.
//  3. A running agent (by podman's own state) is suspended, and its
//     container must go within migrateStopWait. The next start is fresh
//     only for a hub phase of stopped.
//  4. Its conversation is backed up from scion's home, unless the operator
//     asked to move it without one (skipBackup). A failure stops this agent
//     before its home moves; it stays suspended on scion and gated, and the
//     next run (or `lever up --move-without-backup NAME`) finishes it.
//  5. Its home is moved (jail.AdoptScionHome), then its runtime record is
//     written, suspended or stopped. No home to move makes the next start
//     fresh.
//  6. Its hub record is deleted, and the delete confirmed by a fresh list.
//     An unconfirmed delete leaves it adopted, for the next run to finish.
//  7. Only then is it taken off the gate's list (Release). The hub's delete
//     revokes every credential the hub issued the agent and keeps the
//     record when that fails, so a confirmed delete is a confirmed
//     revocation; the move already removed the token file from its home.
//
// The record is written before the hub delete, so an agent whose home has
// moved and whose hub delete failed is still Lever's (adopted), never an
// agent with no record at all. Until Release no verb can start it.
func (b *Broker) migrateAgent(ctx context.Context, name string, hub agentrt.Agent, skipBackup bool) (MigratedAgent, error) {
	m := b.migration
	a, err := b.adoptionFor(name)
	if err != nil {
		if errors.Is(err, errUnknownAgent) {
			return MigratedAgent{}, err
		}
		return MigratedAgent{}, stepErr(migrateStepRead, err)
	}
	unlock, err := b.lockWorker(ctx, name)
	if err != nil {
		return MigratedAgent{}, stepErr(migrateStepRead, fmt.Errorf("waiting for its lifecycle lock: %w", err))
	}
	defer unlock()
	out := MigratedAgent{Name: name}
	// 1.
	next, adopted, err := m.Adopted(name)
	if err != nil {
		return out, stepErr(migrateStepRead, err)
	}
	if !adopted {
		phase := agentrt.PhaseLabel(hub.Phase)
		a.Fresh = phase == agentrt.PhaseStopped
		if phase == agentrt.PhaseStopped {
			a.Stopped = true
		}
		// 2.
		if err := m.CheckAdopt(a); err != nil {
			return out, stepErr(migrateStepAdopt, err)
		}
		// 3.
		if err := b.migrateSuspend(ctx, name, phase); err != nil {
			return out, stepErr(migrateStepSuspend, err)
		}
		// 4.
		if skipBackup {
			out.BackupSkipped = true
			b.audit("migrate", operatorActor, "allow", "migrate "+name+": its conversation is not backed up (--move-without-backup)")
		} else if out.Backup, err = m.Backup(ctx, name); err != nil {
			return out, stepErr(migrateStepBackup, err)
		}
		// 5. A start between the suspend and the move would run on the
		// home being moved: look once more.
		if err := b.migrateConfirmDown(ctx, name); err != nil {
			return out, stepErr(migrateStepMove, err)
		}
		empty, err := m.MoveHome(ctx, name)
		if err != nil {
			return out, stepErr(migrateStepMove, err)
		}
		if empty {
			a.Fresh = true
		}
		if err := m.Adopt(a); err != nil {
			return out, stepErr(migrateStepAdopt, err)
		}
		next = migrateNext(a.Fresh)
	}
	out.NextStart = next
	// 6.
	if err := m.Legacy.Delete(ctx, name, b.instanceProject); err != nil {
		return out, stepErr(migrateStepDelete, err)
	}
	agents, err := m.HubAgents(ctx)
	if err != nil {
		return out, stepErr(migrateStepDelete, fmt.Errorf("confirming the delete: %w", err))
	}
	if agentrt.FindAgent(agents, name) != nil {
		return out, stepErr(migrateStepDelete, errors.New("the hub still holds its record after the delete"))
	}
	// 7.
	if err := m.Release(name); err != nil {
		return out, stepErr(migrateStepRelease, err)
	}
	return out, nil
}

func migrateNext(fresh bool) string {
	if fresh {
		return "fresh"
	}
	return "continue"
}

// hubMayRun reports a hub phase whose container may be running.
func hubMayRun(phase string) bool {
	return phase == agentrt.PhaseRunning || comingUp(phase) || phase == "stopping" || phase == agentrt.LabelUnrecognised
}

// migrateSuspend suspends name through scion when it may be running, then
// waits for its container to go. Podman's own state decides when it is
// wired: the hub's phase is the agent's to set, and a phase that claims a
// run must not make the migration call scion for an agent that is down.
// Without it (tests), the hub's phase decides.
func (b *Broker) migrateSuspend(ctx context.Context, name, phase string) error {
	down, err := b.migrateDown(ctx, name)
	if err != nil {
		return err
	}
	if b.containerRunning == nil {
		down = !hubMayRun(phase)
	}
	if down {
		return nil
	}
	if err := b.migration.Legacy.Suspend(ctx, name, b.instanceProject); err != nil {
		return err
	}
	deadline := time.Now().Add(migrateStopWait)
	for {
		down, err := b.migrateDown(ctx, name)
		if err != nil {
			return err
		}
		if down {
			return nil
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("its container is still running %s after the suspend", migrateStopWait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(migrateStopPoll):
		}
	}
}

// migrateDown reports whether name's container is gone: podman's own state
// when it is wired, else the hub's phase.
func (b *Broker) migrateDown(ctx context.Context, name string) (bool, error) {
	if b.containerRunning != nil {
		up, err := b.containerRunning(ctx, name)
		if err != nil {
			return false, fmt.Errorf("reading its container's state: %w", err)
		}
		return !up, nil
	}
	agents, err := b.migration.HubAgents(ctx)
	if err != nil {
		return false, err
	}
	rec := agentrt.FindAgent(agents, name)
	return rec == nil || !hubMayRun(agentrt.PhaseLabel(rec.Phase)), nil
}

func (b *Broker) migrateConfirmDown(ctx context.Context, name string) error {
	down, err := b.migrateDown(ctx, name)
	if err != nil {
		return err
	}
	if !down {
		return errors.New("it is running again (something resumed it after the suspend); nothing was moved")
	}
	return nil
}
