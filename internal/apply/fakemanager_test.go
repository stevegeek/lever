package apply

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/podmanrt"
)

// fakeManager is a ManagerRuntime that models the manager's record the way
// podmanrt does, and records every verb it is asked for (calls, in order).
//
// The zero value (only name set) holds no record. initPhase gives the first
// reading a record in that phase ("running", "suspended", "stopped",
// "error", "starting"); a start or resume makes it running over
// liveContainer ("Up 2 seconds" when unset). The *Err fields make a verb fail
// and leave the record as it was.
type fakeManager struct {
	mu   sync.Mutex
	name string

	initPhase, initContainerStatus string
	initNextFresh                  bool
	liveContainer                  string

	startErr, reshapeErr, resumeErr, suspendErr, stopErr, deleteErr, listErr error
	// deleteLeavesRecord: the delete reports success and the record stays.
	deleteLeavesRecord bool
	// leftover: a container of the record is listed but not exited, so
	// Reshape refuses (podmanrt.ErrManagerRunning) until a halt removes it.
	leftover bool
	// stopLands: a stop that fails with stopErr still wrote the record.
	stopLands bool
	// settleAfterLists, when > 0, moves a starting record to settlePhase
	// after this many lists.
	settleAfterLists int
	settlePhase      string
	// dieAfterLiveLists, when > 0, keeps a live record running for this many
	// lists, then reads it error over an exited container (exitCode).
	dieAfterLiveLists int
	liveLists         int
	exitCode          int
	exited            bool
	// containerGone: podman lists no container of the record (removed), so
	// LastExit reads nothing.
	containerGone bool
	// onList runs on every list, under the lock, before it answers.
	onList func(f *fakeManager)

	inited                 bool
	present                bool
	phase, containerStatus string
	activity               string
	nextFresh              bool

	calls     []string
	lists     int
	spec      ManagerSpec
	reshaped  ManagerSpec
	tasks     []string
	recordErr error
}

func newFakeManager(name, phase string) *fakeManager {
	return &fakeManager{name: name, initPhase: phase}
}

func (f *fakeManager) init() {
	if f.inited {
		return
	}
	f.inited = true
	if f.initPhase == "" {
		return
	}
	f.present = true
	f.phase = f.initPhase
	f.nextFresh = f.initNextFresh || f.initPhase == agentrt.PhaseStopped
	f.containerStatus = f.initContainerStatus
	if f.containerStatus == "" && f.phase == agentrt.PhaseRunning {
		f.containerStatus = f.live()
	}
	if f.phase == agentrt.PhaseError && !f.exited {
		f.exited = true
	}
}

func (f *fakeManager) live() string { return cmp.Or(f.liveContainer, "Up 2 seconds") }

func (f *fakeManager) note(format string, a ...any) {
	f.calls = append(f.calls, fmt.Sprintf(format, a...))
}

// called is the verbs called, joined by " ", lists left out.
func (f *fakeManager) called() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if c != "list" {
			out = append(out, c)
		}
	}
	return strings.Join(out, " ")
}

func (f *fakeManager) goLive() {
	f.phase, f.containerStatus = agentrt.PhaseRunning, f.live()
	f.nextFresh = false
	f.exited = false
	f.liveLists = 0
}

func (f *fakeManager) List(context.Context, string) ([]agentrt.Agent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	f.lists++
	f.calls = append(f.calls, "list")
	if f.onList != nil {
		f.onList(f)
	}
	if f.listErr != nil {
		return nil, f.listErr
	}
	if f.settleAfterLists > 0 && f.phase == podmanPhaseStarting && f.lists > f.settleAfterLists {
		f.phase = f.settlePhase
		if f.phase == agentrt.PhaseError {
			f.exited = true
		}
	}
	if f.dieAfterLiveLists > 0 && f.phase == agentrt.PhaseRunning {
		f.liveLists++
		if f.liveLists > f.dieAfterLiveLists {
			f.phase, f.containerStatus, f.exited = agentrt.PhaseError, fmt.Sprintf("Exited (%d) 1 second ago", f.exitCode), true
		}
	}
	if !f.present {
		return nil, nil
	}
	return []agentrt.Agent{{Slug: f.name, Phase: f.phase, ContainerStatus: f.containerStatus, Activity: f.activity}}, nil
}

// record is Deps.ManagerRecord over the fake.
func (f *fakeManager) record() (bool, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	if f.recordErr != nil {
		return false, false, f.recordErr
	}
	return f.present, f.nextFresh, nil
}

func (f *fakeManager) StartManager(_ context.Context, o ManagerSpec, task string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	f.note("start(%s)", task)
	f.spec = o
	f.name = o.Name
	if f.startErr != nil {
		return f.startErr
	}
	if f.present {
		return podmanrt.ErrExists
	}
	f.present = true
	f.goLive()
	return nil
}

func (f *fakeManager) Reshape(_ context.Context, o ManagerSpec) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	f.note("reshape")
	if f.reshapeErr != nil {
		return f.reshapeErr
	}
	if !f.present {
		return podmanrt.ErrNoRecord
	}
	if f.phase == agentrt.PhaseRunning || f.leftover {
		return podmanrt.ErrManagerRunning
	}
	f.reshaped = o
	return nil
}

func (f *fakeManager) resume(task string, withTask bool) error {
	f.init()
	if withTask {
		f.note("resume-task(%s)", task)
	} else {
		f.note("resume")
	}
	f.tasks = append(f.tasks, task)
	if f.resumeErr != nil {
		return f.resumeErr
	}
	if !f.present {
		return podmanrt.ErrNoRecord
	}
	f.goLive()
	return nil
}

func (f *fakeManager) Resume(context.Context, string, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.resume("", false)
}

func (f *fakeManager) ResumeTask(_ context.Context, _, _, task string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.resume(task, true)
}

func (f *fakeManager) Stop(context.Context, string, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	f.note("stop")
	if f.stopErr != nil {
		if f.stopLands {
			f.phase, f.containerStatus, f.nextFresh = agentrt.PhaseStopped, "", true
		}
		return f.stopErr
	}
	f.phase, f.containerStatus, f.nextFresh, f.leftover = agentrt.PhaseStopped, "", true, false
	return nil
}

func (f *fakeManager) Suspend(context.Context, string, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	f.note("suspend")
	if f.suspendErr != nil {
		return f.suspendErr
	}
	if !f.present {
		return podmanrt.ErrNoRecord
	}
	f.phase, f.containerStatus, f.nextFresh, f.leftover = agentrt.PhaseSuspended, "", false, false
	return nil
}

func (f *fakeManager) Delete(context.Context, string, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	f.note("delete")
	if f.deleteErr != nil {
		return f.deleteErr
	}
	if !f.deleteLeavesRecord {
		f.present, f.phase, f.containerStatus = false, "", ""
	}
	return nil
}

func (f *fakeManager) LastExit(context.Context, string) (int, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	return f.exitCode, f.exited && !f.containerGone && f.phase != agentrt.PhaseRunning, nil
}

var _ ManagerRuntime = (*fakeManager)(nil)

// noLegacyHub is a hub that lists no agent.
type noLegacyHub struct{}

func (noLegacyHub) List(context.Context, string) ([]agentrt.Agent, error) { return nil, nil }
func (noLegacyHub) Suspend(context.Context, string, string) error         { return errors.New("no hub record") }
func (noLegacyHub) Delete(context.Context, string, string) error          { return errors.New("no hub record") }

// noMigration is a manager move with nothing to move: the hub holds no
// record of the manager.
func noMigration() *ManagerMigration {
	return &ManagerMigration{
		Legacy:      noLegacyHub{},
		HubAgents:   func(context.Context) ([]agentrt.Agent, error) { return nil, nil },
		Backup:      func(context.Context) (string, error) { return "", nil },
		MoveHome:    func(context.Context) (bool, error) { return false, errors.New("nothing to move") },
		Adopt:       func(ManagerSpec, string, string) error { return errors.New("nothing to adopt") },
		Release:     func() error { return nil },
		Adopted:     func() (bool, error) { return false, nil },
		Down:        func(context.Context) (bool, error) { return true, nil },
		ClearTicket: func() error { return nil },
	}
}

// managerDeps wires fm, an inert ticket stager and a held lock into d.
func managerDeps(d Deps, fm *fakeManager) Deps {
	d.ManagerVerbs = fm
	d.ManagerRecord = fm.record
	if d.ManagerMigration == nil {
		d.ManagerMigration = noMigration()
	}
	if d.StageManagerTicket == nil {
		d.StageManagerTicket = func(context.Context, BootstrapMaterial) error { return nil }
	}
	if d.FenceUnattendedSession == nil {
		d.FenceUnattendedSession = func(string) error { return nil }
	}
	if d.MintManagerBootstrap == nil {
		d.MintManagerBootstrap = func(context.Context) (BootstrapMaterial, error) {
			return BootstrapMaterial{Ticket: "minted-this-run"}, nil
		}
	}
	if d.RearmBootstrap == nil {
		d.RearmBootstrap = func(context.Context) error { return nil }
	}
	if d.ManagerLock == nil {
		d.ManagerLock = HeldManagerLock
	}
	if d.Log == nil {
		d.Log = func(string, ...any) {}
	}
	if d.ManagerLiveRetry == (RetryBudget{}) {
		d.ManagerLiveRetry = RetryBudget{Attempts: 15, Interval: time.Millisecond}
	}
	if d.StartingWait == (RetryBudget{}) {
		d.StartingWait = RetryBudget{Attempts: 5, Interval: time.Millisecond}
	}
	return d
}
