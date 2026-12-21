package apply

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/podmanrt"
)

func describePlan(p managerPlan, err error) string {
	if err != nil {
		return "error"
	}
	var parts []string
	if p.waitStarting {
		parts = append(parts, "wait")
	}
	if p.suspend {
		parts = append(parts, "suspend")
	}
	if p.stop {
		parts = append(parts, "stop")
	}
	if p.reshape {
		parts = append(parts, "reshape")
	}
	if v := p.verb.String(); v != "" {
		parts = append(parts, v)
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, "+")
}

// Every intent against every reading of the record. No plan holds a force
// verb, and only Keep reshapes.
func TestPlanManagerTable(t *testing.T) {
	obs := []struct {
		name string
		o    managerObservation
	}{
		{"absent", managerObservation{}},
		{"starting", managerObservation{present: true, phase: "starting"}},
		{"running", managerObservation{present: true, phase: agentrt.PhaseRunning}},
		{"suspended", managerObservation{present: true, phase: agentrt.PhaseSuspended}},
		{"stopped", managerObservation{present: true, phase: agentrt.PhaseStopped, nextFresh: true}},
		{"error", managerObservation{present: true, phase: agentrt.PhaseError}},
		{"unknown", managerObservation{present: true, phase: "halted"}},
	}
	want := map[ManagerIntent][]string{
		//                absent    starting   running                         suspended                     stopped                                    error                      unknown
		ManagerKeep:       {"create", "wait", "none", "reshape+resume", "reshape+resume (new session)", "reshape+resume", "error"},
		ManagerFresh:      {"create", "delete+create", "delete+create", "delete+create", "delete+create", "delete+create", "delete+create"},
		ManagerRestore:    {"error", "error", "suspend+resume", "resume", "error", "error", "error"},
		ManagerNewSession: {"error", "error", "suspend+stop+resume (new session)", "stop+resume (new session)", "error", "error", "error"},
		ManagerPark:       {"none", "suspend", "suspend", "suspend", "none", "suspend", "suspend"},
		ManagerReenrol:    {"error", "error", "suspend+resume", "error", "error", "suspend+resume", "error"},
	}
	for intent, row := range want {
		for i, c := range obs {
			got := describePlan(planManager(ManagerRequest{Intent: intent}, "hello", c.o))
			if got != row[i] {
				t.Errorf("%s over %s: plan %q, want %q", intent, c.name, got, row[i])
			}
		}
	}
}

func TestPlanManagerNewSessionRefusals(t *testing.T) {
	busy := managerObservation{present: true, phase: agentrt.PhaseRunning, activity: agentrt.ActivityWorking}
	if _, err := planManager(ManagerRequest{Intent: ManagerNewSession}, "hello", busy); !errors.Is(err, ErrManagerBusy) {
		t.Fatalf("busy manager: %v, want ErrManagerBusy", err)
	}
	if _, err := planManager(ManagerRequest{Intent: ManagerNewSession, Force: true}, "hello", busy); err != nil {
		t.Fatalf("--force over a busy manager: %v", err)
	}
	susp := managerObservation{present: true, phase: agentrt.PhaseSuspended}
	if _, err := planManager(ManagerRequest{Intent: ManagerNewSession, RunningOnly: true}, "hello", susp); !errors.Is(err, ErrManagerNotRunning) {
		t.Fatalf("RunningOnly over a suspended manager: %v", err)
	}
}

func TestManagerBusyReadsWorkingOnly(t *testing.T) {
	for _, a := range []string{"", agentrt.ActivityIdle, "thinking", "executing", "completed"} {
		if ManagerBusy(a) {
			t.Errorf("ManagerBusy(%q) = true", a)
		}
	}
	if !ManagerBusy(agentrt.ActivityWorking) {
		t.Fatal("ManagerBusy(working) = false")
	}
}

// upApp is a manager config with a boot prompt.
func upApp(t *testing.T) *config.App {
	t.Helper()
	tree := t.TempDir()
	if err := os.WriteFile(filepath.Join(tree, "prompt.md"), []byte("boot prompt\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	app := helloApp(tree)
	app.Manager.Image = "lever.local/img"
	app.Manager.PromptFile = filepath.Join(tree, "prompt.md")
	return app
}

type upRun struct {
	fm     *fakeManager
	staged []string
	events []string
	log    logSink
	res    ManagerResult
	err    error
}

// ensure runs EnsureManager with intent over fm, recording ticket stages,
// re-arms and backups in events beside fm's verbs.
func ensure(t *testing.T, app *config.App, fm *fakeManager, q ManagerRequest, tweak func(*Deps)) *upRun {
	t.Helper()
	u := &upRun{fm: fm}
	d := Deps{
		StageManagerTicket: func(_ context.Context, m BootstrapMaterial) error {
			u.staged = append(u.staged, m.Ticket)
			fm.mu.Lock()
			fm.note("stage")
			fm.mu.Unlock()
			return nil
		},
		RearmBootstrap: func(context.Context) error {
			fm.mu.Lock()
			fm.note("rearm")
			fm.mu.Unlock()
			return nil
		},
		Log: u.log.logf,
	}
	if tweak != nil {
		tweak(&d)
	}
	u.res, u.err = EnsureManager(context.Background(), app, managerDeps(d, fm), q)
	return u
}

func TestEnsureUpCreatesWithThePromptAfterTheTicket(t *testing.T) {
	app := upApp(t)
	fm := newFakeManager("hello", "")
	var begun, committed bool
	u := ensure(t, app, fm, ManagerRequest{Intent: ManagerKeep}, func(d *Deps) {
		d.BeginSession = func(string) func() error {
			begun = true
			return func() error { committed = true; return nil }
		}
	})
	if u.err != nil {
		t.Fatal(u.err)
	}
	if got := fm.called(); got != "rearm start(boot prompt)" {
		t.Fatalf("verbs %q, want the ticket re-armed, then the create with the prompt", got)
	}
	if !u.res.Created || !begun || !committed {
		t.Fatalf("created %v, session begun %v, committed %v", u.res.Created, begun, committed)
	}
	if fm.spec.Name != "hello" || fm.spec.Image != app.ManagerAgentImage() {
		t.Fatalf("spec %+v", fm.spec)
	}
}

func TestEnsureUpStagedTicketIsNotRearmed(t *testing.T) {
	fm := newFakeManager("hello", "")
	u := ensure(t, upApp(t), fm, ManagerRequest{Intent: ManagerKeep, TicketStaged: true}, nil)
	if u.err != nil {
		t.Fatal(u.err)
	}
	if got := fm.called(); got != "start(boot prompt)" {
		t.Fatalf("verbs %q", got)
	}
}

func TestEnsureUpResumesByPhase(t *testing.T) {
	for _, c := range []struct {
		phase, want string
	}{
		{agentrt.PhaseSuspended, "reshape rearm resume"},
		{agentrt.PhaseStopped, "reshape rearm resume-task(boot prompt)"},
		{agentrt.PhaseError, "reshape rearm resume"},
		{agentrt.PhaseRunning, ""},
	} {
		t.Run(c.phase, func(t *testing.T) {
			fm := newFakeManager("hello", c.phase)
			u := ensure(t, upApp(t), fm, ManagerRequest{Intent: ManagerKeep}, nil)
			if u.err != nil {
				t.Fatal(u.err)
			}
			if got := fm.called(); got != c.want {
				t.Fatalf("verbs %q, want %q", got, c.want)
			}
			if u.res.Created {
				t.Fatal("a resume reported a create")
			}
		})
	}
}

// The reshape carries the config: a read_only entry added since the last
// start is in the record before the resume.
func TestEnsureUpReshapesFromTheConfig(t *testing.T) {
	app := upApp(t)
	if err := os.MkdirAll(filepath.Join(app.Tree, "protected"), 0o755); err != nil {
		t.Fatal(err)
	}
	app.Manager.ReadOnly = []string{"protected"}
	app.NestedVirt = true
	app.Manager.Resources = config.Resources{Memory: "4GiB", CPU: "3"}
	fm := newFakeManager("hello", agentrt.PhaseSuspended)
	u := ensure(t, app, fm, ManagerRequest{Intent: ManagerKeep}, nil)
	if u.err != nil {
		t.Fatal(u.err)
	}
	got := fm.reshaped
	if !got.NestedVirt || got.Resources.Memory != "4Gi" || got.Resources.CPU != "3" {
		t.Fatalf("reshaped spec %+v", got)
	}
	found := false
	for _, m := range got.TreeMounts {
		if m.Rel == "protected" && m.ReadOnly {
			found = true
		}
	}
	if !found {
		t.Fatalf("tree mounts %+v lack the read-only entry", got.TreeMounts)
	}
}

func TestEnsureUpFailedReshapeResumesNothing(t *testing.T) {
	fm := newFakeManager("hello", agentrt.PhaseSuspended)
	fm.reshapeErr = errors.New("record locked")
	u := ensure(t, upApp(t), fm, ManagerRequest{Intent: ManagerKeep}, nil)
	if u.err == nil || !strings.Contains(u.err.Error(), "not resumed") {
		t.Fatalf("err %v", u.err)
	}
	if got := fm.called(); got != "reshape" {
		t.Fatalf("verbs %q, want the reshape alone", got)
	}
}

// An error record over a container that did not finish its start: the
// reshape is refused while podman lists it, so the suspend clears it first.
func TestEnsureUpErrorOverALeftoverContainerSuspendsFirst(t *testing.T) {
	fm := newFakeManager("hello", agentrt.PhaseError)
	fm.leftover = true
	u := ensure(t, upApp(t), fm, ManagerRequest{Intent: ManagerKeep, TicketStaged: true}, nil)
	if u.err != nil {
		t.Fatal(u.err)
	}
	// The ticket staged before the clearing suspend is not trusted.
	if got := fm.called(); got != "reshape suspend reshape rearm resume" {
		t.Fatalf("verbs %q", got)
	}
}

// --fresh never trusts a ticket staged before the delete: it mints after it.
func TestFreshIgnoresAPreStagedTicket(t *testing.T) {
	fm := newFakeManager("hello", agentrt.PhaseSuspended)
	u := ensure(t, upApp(t), fm, ManagerRequest{Intent: ManagerFresh, TicketStaged: true}, nil)
	if u.err != nil {
		t.Fatal(u.err)
	}
	if got := fm.called(); got != "delete stage start(boot prompt)" {
		t.Fatalf("verbs %q", got)
	}
}

// A start whose post-start mount check failed is a refusal; the record is
// as it was, and lever up keeps the conversation.
func TestEnsureUpMountMismatchIsRefused(t *testing.T) {
	fm := newFakeManager("hello", agentrt.PhaseSuspended)
	fm.resumeErr = fmt.Errorf("launch: %w", podmanrt.ErrMountMismatch)
	u := ensure(t, upApp(t), fm, ManagerRequest{Intent: ManagerKeep}, nil)
	if !errors.Is(u.err, ErrManagerRefused) || !errors.Is(u.err, podmanrt.ErrMountMismatch) {
		t.Fatalf("err %v, want a refusal wrapping ErrMountMismatch", u.err)
	}
}

func TestEnsureUpResumeFailureKeepsTheRecord(t *testing.T) {
	fm := newFakeManager("hello", agentrt.PhaseSuspended)
	fm.resumeErr = errors.New("podman run: boom")
	u := ensure(t, upApp(t), fm, ManagerRequest{Intent: ManagerKeep}, nil)
	if u.err == nil || !strings.Contains(u.err.Error(), "did NOT delete the manager") {
		t.Fatalf("err %v", u.err)
	}
	if strings.Contains(fm.called(), "delete") {
		t.Fatal("a failed resume deleted the manager")
	}
}

func TestEnsureUpRefusesAnEmptyImage(t *testing.T) {
	app := upApp(t)
	app.Manager.Image = ""
	fm := newFakeManager("hello", agentrt.PhaseSuspended)
	u := ensure(t, app, fm, ManagerRequest{Intent: ManagerFresh}, nil)
	if u.err == nil || !strings.Contains(u.err.Error(), "manager.image is not set") {
		t.Fatalf("err %v", u.err)
	}
	if fm.called() != "" {
		t.Fatalf("verbs %q, want none", fm.called())
	}
}

func TestEnsureUpSymlinkedReadOnlyPathRefusesBeforeAnything(t *testing.T) {
	app := upApp(t)
	if err := os.Symlink(t.TempDir(), filepath.Join(app.Tree, "protected")); err != nil {
		t.Fatal(err)
	}
	app.Manager.ReadOnly = []string{"protected"}
	fm := newFakeManager("hello", agentrt.PhaseRunning)
	u := ensure(t, app, fm, ManagerRequest{Intent: ManagerFresh}, nil)
	if u.err == nil {
		t.Fatal("a symlinked read_only path passed")
	}
	if fm.called() != "" {
		t.Fatalf("verbs %q, want none", fm.called())
	}
}

func TestEnsureUpWaitsOutAStartingRecord(t *testing.T) {
	fm := newFakeManager("hello", "starting")
	fm.settleAfterLists, fm.settlePhase = 2, agentrt.PhaseError
	u := ensure(t, upApp(t), fm, ManagerRequest{Intent: ManagerKeep}, nil)
	if u.err != nil {
		t.Fatal(u.err)
	}
	if got := fm.called(); got != "reshape rearm resume" {
		t.Fatalf("verbs %q", got)
	}
}

func TestEnsureUpStartingThatNeverSettlesChangesNothing(t *testing.T) {
	fm := newFakeManager("hello", "starting")
	u := ensure(t, upApp(t), fm, ManagerRequest{Intent: ManagerKeep}, nil)
	if u.err == nil || !strings.Contains(u.err.Error(), "stayed in phase starting") {
		t.Fatalf("err %v", u.err)
	}
	if fm.called() != "" {
		t.Fatalf("verbs %q", fm.called())
	}
}

func TestEnsureUpRefusesWithoutTheRuntime(t *testing.T) {
	app := upApp(t)
	d := Deps{ManagerLock: HeldManagerLock, Log: func(string, ...any) {}}
	if _, err := EnsureManager(context.Background(), app, d, ManagerRequest{Intent: ManagerKeep}); err == nil || !strings.Contains(err.Error(), "not wired") {
		t.Fatalf("err %v", err)
	}
	fm := newFakeManager("hello", "")
	d = managerDeps(Deps{}, fm)
	d.ManagerRecord = nil
	if _, err := EnsureManager(context.Background(), app, d, ManagerRequest{Intent: ManagerKeep}); err == nil || !strings.Contains(err.Error(), "not wired") {
		t.Fatalf("no ManagerRecord: err %v", err)
	}
	if fm.called() != "" {
		t.Fatalf("verbs %q", fm.called())
	}
}

func TestEnsureManagerTakesTheLock(t *testing.T) {
	fm := newFakeManager("hello", agentrt.PhaseRunning)
	held := errors.New("lever stop holds the lifecycle lock")
	u := ensure(t, upApp(t), fm, ManagerRequest{Intent: ManagerKeep}, func(d *Deps) {
		d.ManagerLock = func(string) (func(), error) { return nil, held }
	})
	if !errors.Is(u.err, held) || fm.lists != 0 {
		t.Fatalf("err %v, lists %d", u.err, fm.lists)
	}
}

func freshBackup(fm *fakeManager, err error) func(*Deps) {
	return func(d *Deps) {
		d.BackupManagerConversation = func(context.Context, *agentrt.Agent) error {
			fm.mu.Lock()
			fm.note("backup")
			fm.mu.Unlock()
			return err
		}
	}
}

// --fresh: the backup (of a suspended conversation), the delete, the
// ticket, the create, in that order.
func TestFreshBacksUpDeletesStagesCreates(t *testing.T) {
	fm := newFakeManager("hello", agentrt.PhaseRunning)
	u := ensure(t, upApp(t), fm, ManagerRequest{Intent: ManagerFresh, TicketDeferred: true}, freshBackup(fm, nil))
	if u.err != nil {
		t.Fatal(u.err)
	}
	if got := fm.called(); got != "suspend backup delete stage start(boot prompt)" {
		t.Fatalf("verbs %q", got)
	}
	if !u.res.Created {
		t.Fatal("not reported created")
	}
}

func TestFreshFailedBackupDeletesNothing(t *testing.T) {
	fm := newFakeManager("hello", agentrt.PhaseRunning)
	u := ensure(t, upApp(t), fm, ManagerRequest{Intent: ManagerFresh, TicketDeferred: true}, freshBackup(fm, errors.New("disk full")))
	if u.err == nil || !strings.Contains(u.err.Error(), "NOT deleted") {
		t.Fatalf("err %v", u.err)
	}
	if got := fm.called(); got != "suspend backup resume" {
		t.Fatalf("verbs %q: the manager it suspended must be resumed, nothing deleted", got)
	}
}

func TestFreshUnconfirmedDeleteCreatesNothing(t *testing.T) {
	fm := newFakeManager("hello", agentrt.PhaseSuspended)
	fm.deleteErr = fmt.Errorf("%w: the container is still there", agentrt.ErrDeleteUnconfirmed)
	u := ensure(t, upApp(t), fm, ManagerRequest{Intent: ManagerFresh, TicketDeferred: true}, freshBackup(fm, nil))
	if u.err == nil {
		t.Fatal("an unconfirmed delete passed")
	}
	if got := fm.called(); got != "backup delete" {
		t.Fatalf("verbs %q: no ticket and no create after an unconfirmed delete", got)
	}
}

func TestFreshDeleteThatLeavesTheRecordCreatesNothing(t *testing.T) {
	fm := newFakeManager("hello", agentrt.PhaseSuspended)
	fm.deleteLeavesRecord = true
	u := ensure(t, upApp(t), fm, ManagerRequest{Intent: ManagerFresh, TicketDeferred: true}, nil)
	if u.err == nil || !strings.Contains(u.err.Error(), "could not confirm") {
		t.Fatalf("err %v", u.err)
	}
	if got := fm.called(); got != "delete" {
		t.Fatalf("verbs %q", got)
	}
}

func TestFreshWithNoBackupSkipsIt(t *testing.T) {
	fm := newFakeManager("hello", agentrt.PhaseSuspended)
	u := ensure(t, upApp(t), fm, ManagerRequest{Intent: ManagerFresh, TicketDeferred: true}, nil)
	if u.err != nil {
		t.Fatal(u.err)
	}
	if got := fm.called(); got != "delete stage start(boot prompt)" {
		t.Fatalf("verbs %q", got)
	}
}

// A deferred mint on a spent latch re-arms the broker, after the delete.
func TestFreshSpentLatchRearmsAfterTheDelete(t *testing.T) {
	fm := newFakeManager("hello", agentrt.PhaseSuspended)
	u := ensure(t, upApp(t), fm, ManagerRequest{Intent: ManagerFresh, TicketDeferred: true}, func(d *Deps) {
		d.MintManagerBootstrap = func(context.Context) (BootstrapMaterial, error) { return BootstrapMaterial{}, ErrBootstrapLatched }
	})
	if u.err != nil {
		t.Fatal(u.err)
	}
	if got := fm.called(); got != "delete rearm start(boot prompt)" {
		t.Fatalf("verbs %q", got)
	}
}

func reenrolRequest(fm *fakeManager) ManagerRequest {
	return ManagerRequest{Intent: ManagerReenrol, Subject: "broker", StageTicket: func(context.Context) error {
		fm.mu.Lock()
		fm.note("stage")
		fm.mu.Unlock()
		return nil
	}}
}

// The ticket is staged only once podman confirmed the old container gone:
// after the halt of every record (a stop for one whose next start is fresh,
// so it stays fresh).
func TestReenrolHaltsBeforeTheTicket(t *testing.T) {
	for _, c := range []struct{ phase, want string }{
		{agentrt.PhaseRunning, "suspend stage resume"},
		{agentrt.PhaseError, "suspend stage resume"},
	} {
		t.Run(c.phase, func(t *testing.T) {
			fm := newFakeManager("hello", c.phase)
			u := ensure(t, upApp(t), fm, reenrolRequest(fm), nil)
			if u.err != nil {
				t.Fatal(u.err)
			}
			if got := fm.called(); got != c.want {
				t.Fatalf("verbs %q, want %q", got, c.want)
			}
		})
	}
}

// A running manager whose next start is fresh (a stop that did not finish)
// is stopped, not suspended: the new session stays new.
func TestReenrolKeepsAFreshNextStart(t *testing.T) {
	fm := newFakeManager("hello", agentrt.PhaseRunning)
	fm.initNextFresh = true
	u := ensure(t, upApp(t), fm, reenrolRequest(fm), nil)
	if u.err != nil {
		t.Fatal(u.err)
	}
	if got := fm.called(); got != "stop stage resume-task(boot prompt)" {
		t.Fatalf("verbs %q", got)
	}
}

// A ticket that cannot be staged after the suspend of a running manager
// resumes it on its own conversation.
func TestReenrolFailedStageResumes(t *testing.T) {
	fm := newFakeManager("hello", agentrt.PhaseRunning)
	q := reenrolRequest(fm)
	q.StageTicket = func(context.Context) error { return errors.New("tmpfs full") }
	u := ensure(t, upApp(t), fm, q, nil)
	if u.err == nil || !strings.Contains(u.err.Error(), "on its own conversation") {
		t.Fatalf("err %v", u.err)
	}
	if got := fm.called(); got != "suspend resume" {
		t.Fatalf("verbs %q", got)
	}
}

// The host check runs again once the old container is gone, before the
// resume: a path swapped while the manager ran is refused.
func TestReenrolRechecksTheHostAfterTheHalt(t *testing.T) {
	app := upApp(t)
	prot := filepath.Join(app.Tree, "protected")
	if err := os.MkdirAll(prot, 0o755); err != nil {
		t.Fatal(err)
	}
	app.Manager.ReadOnly = []string{"protected"}
	fm := newFakeManager("hello", agentrt.PhaseRunning)
	q := reenrolRequest(fm)
	q.StageTicket = func(context.Context) error {
		_ = os.Remove(prot)
		return os.Symlink(t.TempDir(), prot)
	}
	u := ensure(t, app, fm, q, nil)
	if !errors.Is(u.err, ErrManagerRefused) {
		t.Fatalf("err %v, want a refusal", u.err)
	}
	if got := fm.called(); got != "suspend" {
		t.Fatalf("verbs %q: nothing resumed over a swapped path", got)
	}
}

func TestReenrolMountMismatchIsRefused(t *testing.T) {
	fm := newFakeManager("hello", agentrt.PhaseRunning)
	fm.resumeErr = podmanrt.ErrMountMismatch
	u := ensure(t, upApp(t), fm, reenrolRequest(fm), nil)
	if !errors.Is(u.err, ErrManagerRefused) {
		t.Fatalf("err %v, want ErrManagerRefused", u.err)
	}
}

func TestReenrolNeverCreatesOrReshapes(t *testing.T) {
	fm := newFakeManager("hello", "")
	u := ensure(t, upApp(t), fm, reenrolRequest(fm), nil)
	if u.err == nil || fm.called() != "" {
		t.Fatalf("err %v, verbs %q", u.err, fm.called())
	}
	fm = newFakeManager("hello", agentrt.PhaseError)
	if u := ensure(t, upApp(t), fm, reenrolRequest(fm), nil); u.err != nil || strings.Contains(fm.called(), "reshape") || strings.Contains(fm.called(), "start") {
		t.Fatalf("err %v, verbs %q", u.err, fm.called())
	}
}

func TestReenrolReleasesTheLockBeforeTheGate(t *testing.T) {
	fm := newFakeManager("hello", agentrt.PhaseRunning)
	released := false
	listsAtRelease := -1
	u := ensure(t, upApp(t), fm, reenrolRequest(fm), func(d *Deps) {
		d.ManagerLock = func(string) (func(), error) {
			return func() {
				if !released {
					released = true
					fm.mu.Lock()
					listsAtRelease = fm.lists
					fm.mu.Unlock()
				}
			}, nil
		}
	})
	if u.err != nil {
		t.Fatal(u.err)
	}
	if !released || listsAtRelease != 1 {
		t.Fatalf("released %v after %d lists, want the release before the gate's first list", released, listsAtRelease)
	}
}

func newSessionRequest(fm *fakeManager, backupErr, beginErr error) ManagerRequest {
	return ManagerRequest{
		Intent: ManagerNewSession, Subject: "conversation", Task: "new task",
		WhileSuspended: func(context.Context) error {
			fm.mu.Lock()
			fm.note("backup")
			fm.mu.Unlock()
			return backupErr
		},
		BeginSession: func() (func() error, error) {
			fm.mu.Lock()
			fm.note("begin")
			fm.mu.Unlock()
			return func() error { return nil }, beginErr
		},
	}
}

func TestNewSessionOrder(t *testing.T) {
	fm := newFakeManager("hello", agentrt.PhaseRunning)
	u := ensure(t, upApp(t), fm, newSessionRequest(fm, nil, nil), nil)
	if u.err != nil {
		t.Fatal(u.err)
	}
	if got := fm.called(); got != "suspend backup stop begin resume-task(new task)" {
		t.Fatalf("verbs %q", got)
	}
}

func TestNewSessionFailureBeforeTheStopResumes(t *testing.T) {
	fm := newFakeManager("hello", agentrt.PhaseRunning)
	u := ensure(t, upApp(t), fm, newSessionRequest(fm, errors.New("backup failed"), nil), nil)
	if u.err == nil || errors.Is(u.err, ErrSessionEnded) || !strings.Contains(u.err.Error(), "on its own conversation") {
		t.Fatalf("err %v", u.err)
	}
	if got := fm.called(); got != "suspend backup resume" {
		t.Fatalf("verbs %q", got)
	}
}

func TestNewSessionFailureAfterTheStopEndsTheSession(t *testing.T) {
	fm := newFakeManager("hello", agentrt.PhaseRunning)
	u := ensure(t, upApp(t), fm, newSessionRequest(fm, nil, errors.New("record write failed")), nil)
	if !errors.Is(u.err, ErrSessionEnded) {
		t.Fatalf("err %v, want ErrSessionEnded", u.err)
	}
	if got := fm.called(); got != "suspend backup stop begin" {
		t.Fatalf("verbs %q", got)
	}
}

func TestNewSessionStopThatDidNotLandResumes(t *testing.T) {
	fm := newFakeManager("hello", agentrt.PhaseRunning)
	fm.stopErr = errors.New("record locked")
	u := ensure(t, upApp(t), fm, newSessionRequest(fm, nil, nil), nil)
	if u.err == nil || errors.Is(u.err, ErrSessionEnded) {
		t.Fatalf("err %v", u.err)
	}
	if got := fm.called(); got != "suspend backup stop resume" {
		t.Fatalf("verbs %q", got)
	}
}

func TestNewSessionStopThatLandedGoesOn(t *testing.T) {
	fm := newFakeManager("hello", agentrt.PhaseSuspended)
	fm.stopErr, fm.stopLands = errors.New("answer lost"), true
	u := ensure(t, upApp(t), fm, newSessionRequest(fm, nil, nil), nil)
	if u.err != nil {
		t.Fatal(u.err)
	}
	if got := fm.called(); got != "backup stop begin resume-task(new task)" {
		t.Fatalf("verbs %q", got)
	}
}

func restoreRequest(fm *fakeManager, swapErr error) ManagerRequest {
	return ManagerRequest{Intent: ManagerRestore, Subject: "conversation", WhileSuspended: func(context.Context) error {
		fm.mu.Lock()
		fm.note("swap")
		fm.mu.Unlock()
		return swapErr
	}}
}

func TestRestoreFailedSwapResumes(t *testing.T) {
	fm := newFakeManager("hello", agentrt.PhaseRunning)
	u := ensure(t, upApp(t), fm, restoreRequest(fm, errors.New("swap failed")), nil)
	if u.err == nil {
		t.Fatal("a failed swap passed")
	}
	if got := fm.called(); got != "suspend swap resume" {
		t.Fatalf("verbs %q", got)
	}
}

func TestRestoreDoneSwapResumesOnce(t *testing.T) {
	fm := newFakeManager("hello", agentrt.PhaseRunning)
	u := ensure(t, upApp(t), fm, restoreRequest(fm, nil), nil)
	if u.err != nil {
		t.Fatal(u.err)
	}
	if got := fm.called(); got != "suspend swap resume" {
		t.Fatalf("verbs %q", got)
	}
	// A resume that fails after a done swap leaves the manager suspended.
	fm = newFakeManager("hello", agentrt.PhaseRunning)
	fm.resumeErr = errors.New("podman run failed")
	u = ensure(t, upApp(t), fm, restoreRequest(fm, nil), nil)
	if u.err == nil {
		t.Fatal("a failed resume passed")
	}
	if got := fm.called(); got != "suspend swap resume" {
		t.Fatalf("verbs %q: one resume, no second after a done swap", got)
	}
}

func TestParkIsOneSuspend(t *testing.T) {
	fm := newFakeManager("hello", agentrt.PhaseRunning)
	u := ensure(t, upApp(t), fm, ManagerRequest{Intent: ManagerPark, Subject: "lever stop"}, nil)
	if u.err != nil || fm.called() != "suspend" {
		t.Fatalf("err %v, verbs %q", u.err, fm.called())
	}
	// A stopped manager keeps its fresh next start.
	fm = newFakeManager("hello", agentrt.PhaseStopped)
	if u := ensure(t, upApp(t), fm, ManagerRequest{Intent: ManagerPark}, nil); u.err != nil || fm.called() != "" || !fm.nextFresh {
		t.Fatalf("stopped: err %v, verbs %q, next fresh %v", u.err, fm.called(), fm.nextFresh)
	}
	// A reading that fails still halts.
	fm = newFakeManager("hello", agentrt.PhaseRunning)
	fm.listErr = errors.New("podman hung")
	if u := ensure(t, upApp(t), fm, ManagerRequest{Intent: ManagerPark}, nil); u.err != nil || fm.called() != "suspend" {
		t.Fatalf("unreadable: err %v, verbs %q", u.err, fm.called())
	}
	// A running manager whose next start is fresh is stopped, so it stays
	// fresh; one with no record is left alone.
	fm = newFakeManager("hello", agentrt.PhaseRunning)
	fm.initNextFresh = true
	if u := ensure(t, upApp(t), fm, ManagerRequest{Intent: ManagerPark}, nil); u.err != nil || fm.called() != "stop" || !fm.nextFresh {
		t.Fatalf("fresh next start: err %v, verbs %q", u.err, fm.called())
	}
	fm = newFakeManager("hello", "")
	if u := ensure(t, upApp(t), fm, ManagerRequest{Intent: ManagerPark}, nil); u.err != nil || fm.called() != "" {
		t.Fatalf("no record: err %v, verbs %q", u.err, fm.called())
	}
	fm = newFakeManager("hello", agentrt.PhaseRunning)
	fm.suspendErr = errors.New("no such record")
	if u := ensure(t, upApp(t), fm, ManagerRequest{Intent: ManagerPark}, nil); !errors.Is(u.err, fm.suspendErr) {
		t.Fatalf("err %v, want the suspend's own error", u.err)
	}
}

func TestManagerTaskCap(t *testing.T) {
	app := upApp(t)
	big := strings.Repeat("x", agentrt.MaxTaskBytes+1)
	if err := os.WriteFile(filepath.Join(app.Tree, "prompt.md"), []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ManagerTask(app); err == nil || !strings.Contains(err.Error(), "prompt.md") {
		t.Fatalf("err %v", err)
	}
	ok := strings.Repeat("x", 20<<10) // over the old 15 KiB tmux cap
	if err := os.WriteFile(filepath.Join(app.Tree, "prompt.md"), []byte(ok), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ManagerTask(app); err != nil {
		t.Fatalf("a 20 KiB prompt: %v", err)
	}
}

func TestManagerSpecFromTheConfig(t *testing.T) {
	app := upApp(t)
	app.Manager.LLMAuth = config.LLMAuthAPIKey
	app.Manager.SkipRmConfirm = true
	app.Manager.Model = "claude-opus-4-1"
	s := managerSpec(app, "/lever", "be good")
	if s.Name != "hello" || !s.APIKey || !s.SkipRmConfirm || s.Instructions != "be good" || s.Model != app.ManagerModel() {
		t.Fatalf("spec %+v", s)
	}
	if s.Image != app.ManagerAgentImage() {
		t.Fatalf("image %q", s.Image)
	}
	// Unset manager.model: the spec names config.DefaultModel, so the
	// manager's start always passes --model.
	app.Manager.Model = ""
	if s := managerSpec(app, "/lever", ""); s.Model != config.DefaultModel {
		t.Fatalf("model %q, want %q", s.Model, config.DefaultModel)
	}
}

// A new session whose start fails its mount check is both ended and
// refused.
func TestNewSessionMountMismatchIsEndedAndRefused(t *testing.T) {
	fm := newFakeManager("hello", agentrt.PhaseRunning)
	fm.resumeErr = podmanrt.ErrMountMismatch
	u := ensure(t, upApp(t), fm, newSessionRequest(fm, nil, nil), nil)
	if !errors.Is(u.err, ErrSessionEnded) || !errors.Is(u.err, ErrManagerRefused) {
		t.Fatalf("err %v", u.err)
	}
}

// A restore whose host check fails after the swap leaves the manager
// suspended and says so.
func TestRestoreHostCheckAfterTheSwapRefuses(t *testing.T) {
	app := upApp(t)
	prot := filepath.Join(app.Tree, "protected")
	if err := os.MkdirAll(prot, 0o755); err != nil {
		t.Fatal(err)
	}
	app.Manager.ReadOnly = []string{"protected"}
	fm := newFakeManager("hello", agentrt.PhaseRunning)
	q := restoreRequest(fm, nil)
	swap := q.WhileSuspended
	q.WhileSuspended = func(ctx context.Context) error {
		_ = os.Remove(prot)
		_ = os.Symlink(t.TempDir(), prot)
		return swap(ctx)
	}
	u := ensure(t, app, fm, q, nil)
	if !errors.Is(u.err, ErrManagerRefused) || !strings.Contains(u.err.Error(), "stays suspended") {
		t.Fatalf("err %v", u.err)
	}
	if got := fm.called(); got != "suspend swap" {
		t.Fatalf("verbs %q", got)
	}
}

// The heal bounces only a record meant to run: a manager suspended or
// stopped on purpose is refused, and nothing is done to it.
func TestReenrolRefusesAManagerNotMeantToRun(t *testing.T) {
	for _, phase := range []string{agentrt.PhaseSuspended, agentrt.PhaseStopped} {
		fm := newFakeManager("hello", phase)
		u := ensure(t, upApp(t), fm, reenrolRequest(fm), nil)
		if !errors.Is(u.err, ErrManagerRefused) || fm.called() != "" {
			t.Fatalf("%s: err %v, verbs %q", phase, u.err, fm.called())
		}
	}
}

// A new session lever starts on its own is fenced first (the session
// record's skill check), after the old container is gone and right before
// the resume; a fence that fails, or none wired, starts nothing. A resume
// that continues a session is not fenced.
func TestFreshResumeIsFenced(t *testing.T) {
	fence := func(fm *fakeManager, err error) func(*Deps) {
		return func(d *Deps) {
			d.FenceUnattendedSession = func(agent string) error {
				fm.mu.Lock()
				fm.note("fence(%s)", agent)
				fm.mu.Unlock()
				return err
			}
		}
	}
	fm := newFakeManager("hello", agentrt.PhaseStopped)
	if u := ensure(t, upApp(t), fm, ManagerRequest{Intent: ManagerKeep}, fence(fm, nil)); u.err != nil {
		t.Fatal(u.err)
	}
	if got := fm.called(); got != "reshape rearm fence(hello) resume-task(boot prompt)" {
		t.Fatalf("up over a stopped manager: verbs %q", got)
	}
	fm = newFakeManager("hello", agentrt.PhaseRunning)
	fm.initNextFresh = true
	if u := ensure(t, upApp(t), fm, reenrolRequest(fm), fence(fm, nil)); u.err != nil {
		t.Fatal(u.err)
	}
	if got := fm.called(); got != "stop stage fence(hello) resume-task(boot prompt)" {
		t.Fatalf("heal of a manager whose next start is fresh: verbs %q", got)
	}
	fm = newFakeManager("hello", agentrt.PhaseStopped)
	if u := ensure(t, upApp(t), fm, ManagerRequest{Intent: ManagerKeep}, fence(fm, errors.New("disk full"))); u.err == nil || strings.Contains(fm.called(), "resume") {
		t.Fatalf("a failed fence: err %v, verbs %q", u.err, fm.called())
	}
	fm = newFakeManager("hello", agentrt.PhaseStopped)
	d := managerDeps(Deps{
		RearmBootstrap: func(context.Context) error { return nil },
		Log:            func(string, ...any) {},
	}, fm)
	d.FenceUnattendedSession = nil
	if _, err := EnsureManager(context.Background(), upApp(t), d, ManagerRequest{Intent: ManagerKeep}); err == nil || strings.Contains(fm.called(), "resume") {
		t.Fatalf("no fence wired: err %v, verbs %q", err, fm.called())
	}
	fm = newFakeManager("hello", agentrt.PhaseSuspended)
	if u := ensure(t, upApp(t), fm, ManagerRequest{Intent: ManagerKeep}, fence(fm, nil)); u.err != nil || strings.Contains(fm.called(), "fence") {
		t.Fatalf("a continued resume was fenced: err %v, verbs %q", u.err, fm.called())
	}
}
