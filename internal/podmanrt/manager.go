package podmanrt

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
)

// The manager is one record of kind manager. Only apply makes it
// (StartManager, or AdoptManager in the scion migration) and only apply
// writes its shape (Reshape), with the config in hand; every other caller
// resumes the record as stored. Its workspace is the whole tree, mounted
// read-write, with the manager.read_only plan bound over it and, under
// nested virtualization, /dev/kvm.

// ManagerOpts is the manager's container shape, built from the config.
type ManagerOpts struct {
	Name          string // app.Name
	Image         string
	Model         string
	Instructions  string
	APIKey        bool // llm_auth: api-key, else subscription
	SkipRmConfirm bool
	Resources     agentrt.Resources // Memory "8Gi", CPU "4" or "500m"
	TreeMounts    []TreeMount       // app.ManagerTreeMounts()
	Shared        []Mount           // shared_folders for the manager
	NestedVirt    bool
}

var (
	// ErrNotManager is a manager verb on a record of another kind.
	ErrNotManager = errors.New("podmanrt: the record is not the manager's")
	// ErrManagerRunning is a Reshape of a manager whose container runs.
	ErrManagerRunning = errors.New("podmanrt: the manager's container is running; its shape changes at the next start")
)

// managerShape is the record o describes, with a new id and start id,
// running with a continued next start, and every value checked as runArgv
// checks it, so a record that is saved can start.
func (r *Runtime) managerShape(o ManagerOpts) (Record, error) {
	fail := func(format string, a ...any) (Record, error) {
		return Record{}, fmt.Errorf("podmanrt: manager %q: "+format, append([]any{o.Name}, a...)...)
	}
	if err := CheckName(o.Name); err != nil {
		return Record{}, err
	}
	if o.Image == "" {
		return fail("no image")
	}
	if len(o.Instructions) > agentrt.MaxInstructionsBytes {
		return fail("instructions over %d bytes", agentrt.MaxInstructionsBytes)
	}
	llm := LLMAuthSubscription
	if o.APIKey {
		llm = LLMAuthAPIKey
	}
	skip := "0"
	if o.SkipRmConfirm {
		skip = "1"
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
	now := r.c.Now()
	rec := Record{
		Name: o.Name, ID: id, Kind: KindManager, Image: o.Image, Workspace: managerWorkspace,
		Mounts: append([]Mount{}, o.Shared...), Env: fixedEnv(llm, skip), LLMAuth: llm, Model: o.Model,
		MemoryBytes: mem, CPUs: o.Resources.CPU,
		TreeMounts: append([]TreeMount(nil), o.TreeMounts...), NestedVirt: o.NestedVirt,
		Desired: DesiredRunning, NextStart: NextContinue, StartID: sid,
		StartedAt: now, CreatedAt: now,
	}
	if len(rec.TreeMounts) == 0 {
		rec.TreeMounts = nil
	}
	if err := rec.check(); err != nil {
		return fail("%w", err)
	}
	if err := r.checkStartable(rec); err != nil {
		return Record{}, err
	}
	return rec, nil
}

// StartManager creates the manager's record and starts it in a fresh
// session with task. ErrExists when a record of that name exists; a second
// manager record of another name is refused when the file is saved.
func (r *Runtime) StartManager(ctx context.Context, o ManagerOpts, task string) error {
	rec, err := r.managerShape(o)
	if err != nil {
		return err
	}
	return r.create(ctx, rec, o.Instructions, task)
}

// Reshape replaces the container-shaping fields and the instructions of the
// manager's record with o's. It keeps the id, Desired, NextStart and
// CreatedAt. It refuses a record that is not the manager's, and a manager
// whose container is running.
func (r *Runtime) Reshape(ctx context.Context, o ManagerOpts) error {
	shape, err := r.managerShape(o)
	if err != nil {
		return err
	}
	unlock, err := r.lockAgent(ctx, o.Name)
	if err != nil {
		return err
	}
	defer unlock()
	old, ok, err := r.c.Store.Get(o.Name)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w for agent %q", ErrNoRecord, o.Name)
	}
	if old.Kind != KindManager {
		return fmt.Errorf("%w (agent %q)", ErrNotManager, o.Name)
	}
	row, err := r.containerByName(ctx, o.Name)
	if err != nil {
		return err
	}
	// Only no container, or one whose process has ended, may be reshaped;
	// every other state counts as running. A container Lever did not make
	// does not block here: launch refuses it (ErrNameTaken).
	if r.ours(row) && row.State != "exited" && row.State != "stopped" {
		return fmt.Errorf("%w (agent %q)", ErrManagerRunning, o.Name)
	}
	oldInstr, err := r.readInstructions(o.Name)
	if err != nil {
		return err
	}
	if err := r.writeInstructions(o.Name, o.Instructions); err != nil {
		return err
	}
	_, err = r.c.Store.Change(o.Name, func(rec *Record) error {
		if rec.ID != old.ID || rec.Kind != KindManager {
			return fmt.Errorf("podmanrt: the record of %q changed during a reshape", o.Name)
		}
		rec.Image, rec.Workspace, rec.Mounts, rec.Env = shape.Image, shape.Workspace, shape.Mounts, shape.Env
		rec.LLMAuth, rec.Model, rec.MemoryBytes, rec.CPUs = shape.LLMAuth, shape.Model, shape.MemoryBytes, shape.CPUs
		rec.TreeMounts, rec.NestedVirt = shape.TreeMounts, shape.NestedVirt
		return nil
	})
	if err != nil {
		return errors.Join(err, r.writeInstructions(o.Name, oldInstr))
	}
	return nil
}

// AdoptManager writes the record the scion migration builds: desired is
// DesiredSuspended or DesiredStopped, next NextContinue or NextFresh. It
// refuses an existing record. The record is held (HubDeletePending): no
// start is made until ReleaseManagerHold, which the migration calls once
// the hub's delete of the manager's record is confirmed.
func (r *Runtime) AdoptManager(o ManagerOpts, desired, next string) error {
	if next != NextContinue && next != NextFresh {
		return fmt.Errorf("podmanrt: adopt manager %q: next start must be %s or %s", o.Name, NextContinue, NextFresh)
	}
	rec, err := r.managerShape(o)
	if err != nil {
		return err
	}
	rec.Desired, rec.NextStart = desired, next
	rec.StartID, rec.StartedAt = "", time.Time{}
	rec.HubDeletePending = true
	rec, err = r.prepareAdopt(rec)
	if err != nil {
		return err
	}
	return r.adopt(rec, o.Instructions)
}

// ReleaseManagerHold clears the hold AdoptManager put on the manager's
// record. The migration calls it only once the hub's delete of the
// manager's record is confirmed: that delete voids every credential the hub
// issued it. No record, or one not held, is left as it is.
func (r *Runtime) ReleaseManagerHold(name string) error {
	if err := CheckName(name); err != nil {
		return err
	}
	// Every bring-up calls it: a record not held is not written.
	if rec, ok, err := r.c.Store.Get(name); err != nil || !ok || !rec.HubDeletePending {
		return err
	}
	return r.c.Store.Update(func(f *File) error {
		if i := f.index(name); i >= 0 && f.Agents[i].Kind == KindManager {
			f.Agents[i].HubDeletePending = false
		}
		return nil
	})
}

// LastExit reports the exit code of agent's container when podman lists it
// exited; exited is false when it runs or there is none. Only a container
// this instance made counts. The code is a hint: the agent can forge its
// harness exit status.
func (r *Runtime) LastExit(ctx context.Context, agent string) (code int, exited bool, err error) {
	if err := CheckName(agent); err != nil {
		return 0, false, err
	}
	row, err := r.containerByName(ctx, agent)
	if err != nil {
		return 0, false, err
	}
	// libpod reads "stopped" for a container whose process ended but whose
	// cleanup has not run yet; its exit code is already set.
	if !r.ours(row) || (row.State != "exited" && row.State != "stopped") {
		return 0, false, nil
	}
	return row.ExitCode, true, nil
}
