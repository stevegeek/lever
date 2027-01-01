package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/apply"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/convbackup"
	"github.com/stevegeek/lever/v2/internal/jail"
	"github.com/stevegeek/lever/v2/internal/podmanrt"
	"github.com/stevegeek/lever/v2/internal/proc"
	"github.com/stevegeek/lever/v2/internal/sessionrec"
	"github.com/stevegeek/lever/v2/internal/state"
)

// fakeConvRuntime is a manager record a restore or a new conversation drives:
// Suspend, Stop and Resume move its phase, and every call is recorded.
type fakeConvRuntime struct {
	mu         sync.Mutex
	phase      string
	activity   string
	calls      []string
	suspendErr error
	resumeErr  error
	// stopErr fails Stop; stopLands says whether the phase moves anyway.
	stopErr   error
	stopLands bool
	// task is the last task ResumeTask passed ("" for none).
	task string
	// container, when set, is the container status List reports until a
	// verb changes the phase; otherwise it follows the phase.
	container string
	// deadAfterResume: a resume's container exits at once.
	deadAfterResume bool
}

// The verbs no conversation command makes.
func (f *fakeConvRuntime) StartManager(context.Context, apply.ManagerSpec, string) error {
	return errors.New("fake: no create here")
}
func (f *fakeConvRuntime) Reshape(context.Context, apply.ManagerSpec) error {
	return errors.New("fake: no reshape here")
}
func (f *fakeConvRuntime) Delete(context.Context, string, string) error {
	return errors.New("fake: no delete here")
}

// LastExit reports a container that has not exited.
func (f *fakeConvRuntime) LastExit(context.Context, string) (int, bool, error) {
	return 0, false, nil
}

func (f *fakeConvRuntime) List(context.Context, string) ([]agentrt.Agent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.phase == "" {
		return nil, nil
	}
	cs := "stopped"
	if f.phase == agentrt.PhaseRunning {
		cs = "Up 1 minute"
	}
	if f.container != "" {
		cs = f.container
	}
	return []agentrt.Agent{{Slug: "mgr", Phase: f.phase, Activity: f.activity, ContainerStatus: cs, Image: "lever.local/lever-claude:1"}}, nil
}

func (f *fakeConvRuntime) Stop(context.Context, string, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "stop")
	f.container = ""
	if f.stopErr == nil || f.stopLands {
		f.phase = agentrt.PhaseStopped
	}
	return f.stopErr
}

func (f *fakeConvRuntime) Suspend(context.Context, string, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "suspend")
	f.container = ""
	if f.suspendErr != nil {
		return f.suspendErr
	}
	f.phase = agentrt.PhaseSuspended
	return nil
}

// Resume continues a suspended record's session ("resume") and starts a
// stopped one in a new session ("resume-fresh"), as the hub does.
func (f *fakeConvRuntime) Resume(context.Context, string, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.container = ""
	if f.phase == agentrt.PhaseStopped {
		f.calls = append(f.calls, "resume-fresh")
	} else {
		f.calls = append(f.calls, "resume")
	}
	if f.resumeErr != nil {
		return f.resumeErr
	}
	f.phase = agentrt.PhaseRunning
	if f.deadAfterResume {
		f.container = "Exited (1) 1 second ago"
	}
	return nil
}

// ResumeTask is Resume with a task; on a suspended record the hub would add
// it to the continued session ("resume-task"), which no caller may do.
func (f *fakeConvRuntime) ResumeTask(ctx context.Context, w, p, task string) error {
	f.mu.Lock()
	f.task = task
	if f.phase != agentrt.PhaseStopped {
		f.calls = append(f.calls, "resume-task")
		f.mu.Unlock()
		return errors.New("fake: a task on a record that is not stopped")
	}
	f.mu.Unlock()
	return f.Resume(ctx, w, p)
}

// convFixture is an instance and a fake jail HOME with the manager "mgr"'s
// podman home (podmanrt's <homes root>/<agent>/home), which convOps.guest
// enters directly. The guest scripts run with
// the real bash and GNU tar. The manager holds one tree mount, kb, read-only.
type convFixture struct {
	ops       convOps
	sc        *fakeConvRuntime
	agentHome string
	home      string
	tree      string
	logs      []string
	mounts    *fakeMountChecks
}

// fakeMountChecks is the guest's read-back of the manager's tree mounts: one
// self-mount, kb, and the live check's answers in turn ("ok", "notrunning",
// "elsewhere"; the last repeats, none is ok).
type fakeMountChecks struct {
	mu      sync.Mutex
	answers []string
	checks  int
}

func (m *fakeMountChecks) inspect(context.Context, string) ([]jail.Mount, error) {
	return []jail.Mount{{Source: "/lever/kb", Destination: "/workspace/kb"}}, nil
}

func (m *fakeMountChecks) check(context.Context, string, []jail.LiveMount) ([]jail.LiveMountProblem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a := "ok"
	if len(m.answers) > 0 {
		a = m.answers[min(m.checks, len(m.answers)-1)]
	}
	m.checks++
	switch a {
	case "notrunning":
		return nil, jail.ErrContainerNotRunning
	case "elsewhere":
		return []jail.LiveMountProblem{{Target: "/workspace/kb", Reason: jail.LiveMountElsewhere}}, nil
	}
	return nil, nil
}

func newConvFixture(t *testing.T) *convFixture {
	t.Helper()
	if out, err := exec.Command("tar", "--version").Output(); err != nil || !strings.Contains(string(out), "GNU tar") {
		t.Skip("needs GNU tar")
	}
	if out, err := exec.Command("du", "--version").Output(); err != nil || !strings.Contains(string(out), "GNU") {
		t.Skip("needs GNU coreutils")
	}
	root := t.TempDir()
	tree := filepath.Join(root, "tree")
	stDir := filepath.Join(root, state.DirName)
	home := filepath.Join(root, "jailhome")
	for _, d := range []string{tree, stDir, home} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	ah := filepath.Join(home, ".lever", "agents", "lever", "mgr", "home")
	if err := os.MkdirAll(ah, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(tree, "kb"), 0o755); err != nil {
		t.Fatal(err)
	}
	f := &convFixture{sc: &fakeConvRuntime{phase: agentrt.PhaseRunning}, agentHome: ah, home: home, tree: tree,
		mounts: &fakeMountChecks{}}
	app := &config.App{Name: "mgr", Tree: tree}
	app.Manager.ReadOnly = []string{"kb"}
	log := func(format string, a ...any) { f.logs = append(f.logs, fmt.Sprintf(format, a...)) }
	f.ops = convOps{
		app:   app,
		st:    state.State{Dir: stDir},
		guest: convbackup.Guest{R: proc.RealRunner{}, Agent: "mgr", Home: ah},
		log:   log,
		deps: apply.Deps{
			ManagerVerbs: f.sc, JailMount: "/lever", ManagerLock: apply.HeldManagerLock, Log: log,
			InspectContainerMounts: f.mounts.inspect, CheckLiveMounts: f.mounts.check,
			ManagerLiveRetry: apply.RetryBudget{Attempts: 3, Interval: time.Millisecond},
		},
	}
	return f
}

func writeConvFile(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *convFixture) transcript(name string) string {
	return filepath.Join(f.agentHome, ".claude", "projects", "-workspace", name)
}

func (f *convFixture) latestSkill(t *testing.T) string {
	t.Helper()
	recs, err := sessionrec.Latest(f.ops.st.Sessions())
	if err != nil {
		t.Fatal(err)
	}
	return recs["mgr"].SkillHash
}

// TestFreshBackupThenRestore is the whole --keep-conversation path on one
// home: the backup before the delete stores the transcripts with the
// session's skill (the lifecycle suspended the manager before it); the fresh
// record's session is moved aside, the old one restored, the restored
// session recorded with the old skill, and the manager resumed and gated.
func TestFreshBackupThenRestore(t *testing.T) {
	f := newConvFixture(t)
	writeConvFile(t, f.transcript("old.jsonl"), "{\"old\":1}\n")
	t0 := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	if err := sessionrec.Append(f.ops.st.Sessions(), sessionrec.Record{Agent: "mgr", SkillHash: "skill-v1", Started: t0}); err != nil {
		t.Fatal(err)
	}

	var saved *convbackup.Meta
	if err := f.ops.backupBeforeDelete(&saved)(context.Background(), &agentrt.Agent{Slug: "mgr", Phase: agentrt.PhaseRunning}); err != nil {
		t.Fatal(err)
	}
	if saved == nil || saved.Files != 1 || saved.SkillHash != "skill-v1" || saved.Reason != "start --fresh" {
		t.Fatalf("saved = %+v", saved)
	}
	if len(f.sc.calls) != 0 {
		t.Fatalf("calls = %v, want none: the lifecycle suspends, the hook only copies", f.sc.calls)
	}
	fi, err := os.Stat(filepath.Join(f.ops.st.Dir, convbackup.DirName, saved.ID))
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("backup dir: %v %v", fi, err)
	}

	// The fresh create: a new home with the boot turn's session, a fresh session
	// record on the current skill, and a running manager.
	if err := os.RemoveAll(filepath.Join(f.agentHome, ".claude")); err != nil {
		t.Fatal(err)
	}
	writeConvFile(t, f.transcript("fresh.jsonl"), "{\"fresh\":1}\n")
	if err := sessionrec.Append(f.ops.st.Sessions(), sessionrec.Record{Agent: "mgr", SkillHash: "skill-v2", Started: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	f.sc.phase, f.sc.calls = agentrt.PhaseRunning, nil

	if err := f.ops.restore(context.Background(), saved.ID, false); err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.sc.calls, ",") != "suspend,resume" {
		t.Fatalf("calls = %v", f.sc.calls)
	}
	if b, err := os.ReadFile(f.transcript("old.jsonl")); err != nil || string(b) != "{\"old\":1}\n" {
		t.Fatalf("restored: %q %v", b, err)
	}
	if _, err := os.Stat(f.transcript("fresh.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("the fresh session is still where --continue looks: %v", err)
	}
	if got := f.latestSkill(t); got != "skill-v1" {
		t.Fatalf("session record skill = %q, want the restored conversation's skill-v1", got)
	}
}

// TestRestoreFailureResumesAndKeepsRecord: an install the agent blocked (a
// .claude link) resumes the manager the restore suspended, on its own
// conversation, and puts its session record back.
func TestRestoreFailureResumesAndKeepsRecord(t *testing.T) {
	f := newConvFixture(t)
	writeConvFile(t, f.transcript("old.jsonl"), "old\n")
	m, found, err := f.ops.backup(context.Background(), "manual")
	if err != nil || !found {
		t.Fatalf("backup: %v %v", found, err)
	}
	if err := sessionrec.Append(f.ops.st.Sessions(), sessionrec.Record{Agent: "mgr", SkillHash: "current", Started: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(f.home, "outside")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(f.agentHome, ".claude")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(f.agentHome, ".claude")); err != nil {
		t.Fatal(err)
	}
	err = f.ops.restore(context.Background(), m.ID, false)
	if !errors.Is(err, convbackup.ErrNotPlainDir) {
		t.Fatalf("err = %v", err)
	}
	if strings.Join(f.sc.calls, ",") != "suspend,resume" {
		t.Fatalf("calls = %v, want the manager resumed after the failure", f.sc.calls)
	}
	if got := f.latestSkill(t); got != "current" {
		t.Fatalf("session record = %q, want it put back to current", got)
	}
	if ents, _ := os.ReadDir(outside); len(ents) != 0 {
		t.Fatalf("wrote through the link: %v", ents)
	}
}

// TestRestoreUnknownSkillRefusesContacts: a backup that does not know its
// session's skill is recorded with a hash no skill has.
func TestRestoreUnknownSkillRefusesContacts(t *testing.T) {
	f := newConvFixture(t)
	writeConvFile(t, f.transcript("old.jsonl"), "old\n")
	m, _, err := f.ops.backup(context.Background(), "manual")
	if err != nil || m.SkillHash != "" {
		t.Fatalf("backup: %+v %v", m, err)
	}
	f.sc.phase = agentrt.PhaseSuspended
	if err := f.ops.restore(context.Background(), "", true); err != nil {
		t.Fatal(err)
	}
	if got := f.latestSkill(t); got != restoredUnknownSkill {
		t.Fatalf("session record = %q", got)
	}
	// backupFirst saved the replaced conversation: two backups now.
	store, _ := f.ops.store()
	if all, _ := store.List(); len(all) != 2 || all[0].Reason != "before restore" {
		t.Fatalf("backups = %+v", all)
	}
	// The manager was suspended already: no suspend, one resume.
	if strings.Join(f.sc.calls, ",") != "resume" {
		t.Fatalf("calls = %v", f.sc.calls)
	}
}

// TestRestoreRefusals: a manager in a phase a restore cannot use, no
// record, a suspend that fails (nothing changed), and a state directory
// inside the tree.
func TestRestoreRefusals(t *testing.T) {
	f := newConvFixture(t)
	writeConvFile(t, f.transcript("old.jsonl"), "old\n")
	m, _, err := f.ops.backup(context.Background(), "manual")
	if err != nil {
		t.Fatal(err)
	}

	f.sc.phase = agentrt.PhaseStopped
	if err := f.ops.restore(context.Background(), m.ID, false); err == nil || !strings.Contains(err.Error(), "running or suspended") {
		t.Fatalf("stopped: %v", err)
	}
	f.sc.phase = ""
	if err := f.ops.restore(context.Background(), m.ID, false); err == nil || !strings.Contains(err.Error(), "no manager record") {
		t.Fatalf("absent: %v", err)
	}
	if len(f.sc.calls) != 0 {
		t.Fatalf("calls = %v, want none", f.sc.calls)
	}

	f.sc.phase = agentrt.PhaseRunning
	f.sc.suspendErr = errors.New("podman: busy")
	if err := f.ops.restore(context.Background(), m.ID, false); err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Fatalf("suspend failure: %v", err)
	}
	if strings.Join(f.sc.calls, ",") != "suspend" {
		t.Fatalf("calls = %v: a manager whose suspend failed must not be resumed", f.sc.calls)
	}
	f.sc.suspendErr = nil

	in := *f.ops.app
	in.Tree = filepath.Dir(f.ops.st.Dir)
	f.ops.app = &in
	if _, _, err := f.ops.backup(context.Background(), "manual"); !errors.Is(err, errConvStateInTree) {
		t.Fatalf("state in tree: %v", err)
	}
}

// start hands start-manager a backup only for --fresh without --no-backup.
func TestUpBackup(t *testing.T) {
	var saved *convbackup.Meta
	conv := convOps{}
	for _, c := range []struct {
		fresh, noBackup, want bool
	}{{false, false, false}, {true, true, false}, {true, false, true}} {
		if got := startBackup(conv, c.fresh, c.noBackup, &saved) != nil; got != c.want {
			t.Errorf("fresh=%v noBackup=%v: backup wired %v, want %v", c.fresh, c.noBackup, got, c.want)
		}
	}
}

func TestCheckFreshFlags(t *testing.T) {
	for _, c := range []struct {
		fresh, noBackup, keep, ok bool
	}{
		{false, false, false, true},
		{true, false, false, true},
		{true, true, false, true},
		{true, false, true, true},
		{false, true, false, false},
		{false, false, true, false},
		{true, true, true, false},
	} {
		if err := checkFreshFlags(c.fresh, c.noBackup, c.keep); (err == nil) != c.ok {
			t.Errorf("fresh=%v noBackup=%v keep=%v: %v", c.fresh, c.noBackup, c.keep, err)
		}
	}
}

// lostInstallRunner fails every install like a lost transport: no exit status
// the script chose.
type lostInstallRunner struct{ proc.RealRunner }

func (lostInstallRunner) RunStdin(context.Context, io.Reader, map[string]string, string, ...string) (proc.Result, error) {
	return proc.Result{Code: 255}, errors.New("transport lost")
}

// TestRestoreUnsureInstallRefusesContacts: an install failure that may have
// come after the swap records the unknown skill, never the previous one, and
// says the manager holds either conversation.
func TestRestoreUnsureInstallRefusesContacts(t *testing.T) {
	f := newConvFixture(t)
	writeConvFile(t, f.transcript("old.jsonl"), "old\n")
	m, _, err := f.ops.backup(context.Background(), "manual")
	if err != nil {
		t.Fatal(err)
	}
	if err := sessionrec.Append(f.ops.st.Sessions(), sessionrec.Record{Agent: "mgr", SkillHash: "current", Started: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	f.ops.guest.R = lostInstallRunner{}
	err = f.ops.restore(context.Background(), m.ID, false)
	if err == nil || !strings.Contains(err.Error(), "whichever conversation") {
		t.Fatalf("err = %v", err)
	}
	if got := f.latestSkill(t); got != restoredUnknownSkill {
		t.Fatalf("session record = %q, want the unknown skill", got)
	}
	if strings.Join(f.sc.calls, ",") != "suspend,resume" {
		t.Fatalf("calls = %v", f.sc.calls)
	}
}

// TestFreshBackupNoHomeFailsClosed: a record whose home lever cannot find
// stops the fresh start; the hook changes nothing itself.
func TestFreshBackupNoHomeFailsClosed(t *testing.T) {
	f := newConvFixture(t)
	f.ops.guest.Home = filepath.Join(f.home, "elsewhere")
	var saved *convbackup.Meta
	err := f.ops.backupBeforeDelete(&saved)(context.Background(), &agentrt.Agent{Slug: "mgr", Phase: agentrt.PhaseRunning})
	if !errors.Is(err, convbackup.ErrNoHome) || saved != nil || len(f.sc.calls) != 0 {
		t.Fatalf("err = %v saved %v calls %v", err, saved, f.sc.calls)
	}
}

// TestRestoreResumeChecks: a refused host check before the resume leaves
// the manager suspended with the conversation restored; a start whose
// mounts podman's check refused (the container is removed) fails the
// restore as a refusal, before the gate.
func TestRestoreResumeChecks(t *testing.T) {
	for _, tc := range []struct {
		name      string
		noDir     bool
		resumeErr error
		wantErr   string
		wantCalls string
	}{
		{name: "before the resume", noDir: true, wantErr: "the manager stays suspended", wantCalls: "suspend"},
		{name: "the start's mount check", resumeErr: fmt.Errorf("%w: /workspace/kb", podmanrt.ErrMountMismatch), wantErr: "kb", wantCalls: "suspend,resume"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newConvFixture(t)
			writeConvFile(t, f.transcript("old.jsonl"), "old\n")
			m, found, err := f.ops.backup(context.Background(), "manual")
			if err != nil || !found {
				t.Fatalf("backup: %v %v", found, err)
			}
			if tc.noDir {
				if err := os.Remove(filepath.Join(f.tree, "kb")); err != nil {
					t.Fatal(err)
				}
			}
			f.sc.resumeErr = tc.resumeErr
			err = f.ops.restore(context.Background(), m.ID, false)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) || !errors.Is(err, apply.ErrManagerRefused) {
				t.Fatalf("err = %v, want a refusal naming %q", err, tc.wantErr)
			}
			if got := strings.Join(f.sc.calls, ","); got != tc.wantCalls {
				t.Fatalf("calls = %q, want %q", got, tc.wantCalls)
			}
		})
	}
}
