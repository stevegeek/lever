package apply

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/testutil"
)

func runApply(app *config.App, deps Deps) error {
	return Run(context.Background(), app, fillDeps(deps), PlanOpts{})
}

// fillDeps fills every required collaborator the test left nil with an inert
// one, so a test names only what it asserts on. The inert mint returns fresh
// material (boot.minted = true); a test that models a spent latch wires
// spentLatchMint instead.
func fillDeps(d Deps) Deps {
	if d.ManagerLock == nil {
		d.ManagerLock = HeldManagerLock
	}
	// The production default holds the manager live for 10 s; a test that
	// does not model the settle window must not pay for it.
	if d.ManagerLiveRetry == (RetryBudget{}) {
		d.ManagerLiveRetry = RetryBudget{Attempts: 15, Interval: time.Millisecond}
	}
	if d.StartingWait == (RetryBudget{}) {
		d.StartingWait = RetryBudget{Attempts: 5, Interval: time.Millisecond}
	}
	if d.ManagerVerbs == nil {
		fm := newFakeManager("hello", "")
		d.ManagerVerbs, d.ManagerRecord = fm, fm.record
	}
	if d.ManagerRecord == nil {
		if fm, ok := d.ManagerVerbs.(*fakeManager); ok {
			d.ManagerRecord = fm.record
		}
	}
	if d.StageManagerTicket == nil {
		d.StageManagerTicket = func(context.Context, BootstrapMaterial) error { return nil }
	}
	if d.LoadImage == nil {
		d.LoadImage = func(context.Context, string) error { return nil }
	}
	if d.ImageLoaded == nil {
		d.ImageLoaded = func(context.Context, string) bool { return false }
	}
	if d.LoadImageTar == nil {
		d.LoadImageTar = func(context.Context, string, string, func(string) error) error { return nil }
	}
	if d.ImageLoadedTar == nil {
		d.ImageLoadedTar = func(context.Context, string, string) bool { return false }
	}
	if d.PruneImages == nil {
		d.PruneImages = func(context.Context) error { return nil }
	}
	if d.WarmImage == nil {
		d.WarmImage = func(context.Context, string) error { return nil }
	}
	if d.StartBroker == nil {
		d.StartBroker = func(context.Context) error { return nil }
	}
	if d.BrokerHealthy == nil {
		d.BrokerHealthy = func(context.Context) error { return nil }
	}
	if d.MintManagerBootstrap == nil {
		d.MintManagerBootstrap = func(context.Context) (BootstrapMaterial, error) {
			return BootstrapMaterial{Ticket: "minted-this-run"}, nil
		}
	}
	if d.RearmBootstrap == nil {
		d.RearmBootstrap = func(context.Context) error { return nil }
	}
	if d.StartRemoteProxy == nil {
		d.StartRemoteProxy = func(context.Context) error { return nil }
	}
	if d.StopRemoteProxy == nil {
		d.StopRemoteProxy = func(context.Context) error { return nil }
	}
	if d.FenceRemoteLogins == nil {
		d.FenceRemoteLogins = func(context.Context) error { return nil }
	}
	if d.Log == nil {
		d.Log = func(string, ...any) {}
	}
	return d
}

// spentLatchMint models a re-apply against a broker whose single-use
// /bootstrap latch is already consumed: a ticket from the earlier apply is
// staged in tree, and the mint reports ErrBootstrapLatched, so the step
// tolerates it and boot.minted stays false.
func spentLatchMint(t *testing.T, tree string) func(context.Context) (BootstrapMaterial, error) {
	t.Helper()
	if err := StageBootstrapMaterial(tree, BootstrapMaterial{Ticket: "from-an-earlier-apply"}); err != nil {
		t.Fatal(err)
	}
	return func(context.Context) (BootstrapMaterial, error) {
		return BootstrapMaterial{}, ErrBootstrapLatched
	}
}

func newObserveFirstApp(t *testing.T) (*config.App, *proc.FakeRunner) {
	t.Helper()
	return helloApp(t.TempDir()), proc.NewFakeRunner()
}

// TestRunIdempotentReapply: a re-apply over a running manager and a spent
// latch keeps the manager, mints (tied to the live broker, not a stale
// file), and changes nothing.
func TestRunIdempotentReapply(t *testing.T) {
	tree := t.TempDir()
	app := &config.App{
		Name: "demo", Backend: "orbstack", Tree: tree,
		Manager: config.Manager{Image: "img"},
	}
	fm := newFakeManager("demo", "running")
	mintCalled, staged := false, false
	deps := Deps{
		JailMount:    "/lever",
		ManagerVerbs: fm,
		MintManagerBootstrap: func(context.Context) (BootstrapMaterial, error) {
			mintCalled = true
			return BootstrapMaterial{}, ErrBootstrapLatched
		},
		StageManagerTicket: func(context.Context, BootstrapMaterial) error { staged = true; return nil },
	}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("re-apply of a fully-up instance must be a clean no-op: %v", err)
	}
	if !mintCalled || staged {
		t.Fatalf("mint called %v, staged %v: the mint must be called and tolerate the latch", mintCalled, staged)
	}
	if got := fm.called(); got != "" {
		t.Fatalf("verbs %q over a running manager", got)
	}
}

// TestRunMintBootstrapPropagatesRealError: a non-latch mint error must not be
// swallowed.
func TestRunMintBootstrapPropagatesRealError(t *testing.T) {
	tree := t.TempDir()
	app := &config.App{Name: "demo", Backend: "orbstack", Tree: tree, Manager: config.Manager{Image: "img"}}
	deps := Deps{
		JailMount: "/lever",
		MintManagerBootstrap: func(context.Context) (BootstrapMaterial, error) {
			return BootstrapMaterial{}, fmt.Errorf("broker /bootstrap: connection refused")
		},
	}
	if err := runApply(app, deps); err == nil {
		t.Fatal("a real mint error (not the latch) must propagate, not be tolerated")
	}
}

// TestRunMintStagesOutsideTheTree: the mint stages the ticket through
// StageManagerTicket, and nothing lands in the tree.
func TestRunMintStagesOutsideTheTree(t *testing.T) {
	tree := t.TempDir()
	app := &config.App{Name: "demo", Backend: "orbstack", Tree: tree, Manager: config.Manager{Image: "img"}}
	fm := newFakeManager("demo", "")
	var staged []string
	deps := Deps{
		ManagerVerbs: fm,
		StageManagerTicket: func(_ context.Context, m BootstrapMaterial) error {
			staged = append(staged, m.Ticket)
			return nil
		},
		RearmBootstrap: func(context.Context) error { t.Fatal("re-armed after a fresh mint"); return nil },
	}
	if err := runApply(app, deps); err != nil {
		t.Fatal(err)
	}
	if len(staged) != 1 || staged[0] != "minted-this-run" {
		t.Fatalf("staged %q", staged)
	}
	if _, err := os.Stat(filepath.Join(tree, ".lever")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the tree holds .lever: %v", err)
	}
	if got := fm.called(); got != "start()" {
		t.Fatalf("verbs %q", got)
	}
}

// TestRunSpentLatchRearmsBeforeTheResume: lever cannot see from the host
// whether the ticket staged last time is unspent, so a spent latch makes
// the resume re-arm the broker first.
func TestRunSpentLatchRearmsBeforeTheResume(t *testing.T) {
	tree := t.TempDir()
	app := &config.App{Name: "demo", Backend: "orbstack", Tree: tree, Manager: config.Manager{Image: "img"}}
	fm := newFakeManager("demo", "suspended")
	deps := Deps{
		ManagerVerbs: fm,
		MintManagerBootstrap: func(context.Context) (BootstrapMaterial, error) {
			return BootstrapMaterial{}, ErrBootstrapLatched
		},
		RearmBootstrap: func(context.Context) error {
			fm.mu.Lock()
			fm.note("rearm")
			fm.mu.Unlock()
			return nil
		},
	}
	if err := runApply(app, deps); err != nil {
		t.Fatal(err)
	}
	if got := fm.called(); got != "reshape rearm resume" {
		t.Fatalf("verbs %q", got)
	}
}

// TestRunBrokerOnlyLatchedWithoutStagedBootstrapFails: in the broker-only
// plan a spent latch with no ticket in the tree means a stale broker is
// being reused, so the mint step fails and points at `lever down`.
func TestRunBrokerOnlyLatchedWithoutStagedBootstrapFails(t *testing.T) {
	tree := t.TempDir() // nothing staged
	app := &config.App{Name: "demo", Backend: "orbstack", Tree: tree, Manager: config.Manager{Image: "img"}}
	deps := Deps{
		MintManagerBootstrap: func(context.Context) (BootstrapMaterial, error) {
			return BootstrapMaterial{}, ErrBootstrapLatched
		},
	}
	err := Run(context.Background(), app, fillDeps(deps), PlanOpts{BrokerOnly: true})
	testutil.WantErrContaining(t, err, "lever down")
	if err := StageBootstrapMaterial(tree, BootstrapMaterial{Ticket: "x"}); err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), app, fillDeps(deps), PlanOpts{BrokerOnly: true}); err != nil {
		t.Fatalf("a staged ticket in the tree: %v", err)
	}
}

// TestRunBrokerOnlyStagesIntoTheTree: with no stager wired the broker-only
// plan stages the ticket where lever-agent boot reads it over the tree.
func TestRunBrokerOnlyStagesIntoTheTree(t *testing.T) {
	tree := t.TempDir()
	app := &config.App{Name: "demo", Backend: "orbstack", Tree: tree, Manager: config.Manager{Image: "img"}}
	d := fillDeps(Deps{})
	d.StageManagerTicket, d.ManagerVerbs, d.ManagerRecord = nil, nil, nil
	if err := Run(context.Background(), app, d, PlanOpts{BrokerOnly: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(tree, ".lever", "bootstrap.json")); err != nil {
		t.Fatal(err)
	}
}

func TestRunDispatchesStepsInOrder(t *testing.T) {
	app := &config.App{
		Name: "hello", Backend: "orbstack", Tree: t.TempDir(),
		Manager: config.Manager{Image: "lever.local/lever-claude:latest"},
		Workers: []config.Worker{{Name: "worker", Dir: "workers/worker"}},
	}
	var loadImg bool
	deps := Deps{
		LoadImage: func(_ context.Context, ref string) error {
			loadImg = (ref == "lever.local/lever-claude:latest")
			return nil
		},
	}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !loadImg {
		t.Fatal("host step load-image not called")
	}
}

func TestRunRemoteProxyStepInvokesStartWhenEnabled(t *testing.T) {
	app := helloApp(t.TempDir())
	app.Remote = config.Remote{Enabled: true, BaseURL: "https://mac.tail.ts.net"}
	var starts int
	deps := Deps{
		StartRemoteProxy: func(context.Context) error { starts++; return nil },
	}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if starts != 1 {
		t.Fatalf("StartRemoteProxy calls = %d, want 1", starts)
	}
}

// TestRunRemoteProxyStepSkipsCleanlyWhenNil: a nil StartRemoteProxy must not
// error even though the step is in the plan.
func TestRunRemoteProxyStepSkipsCleanlyWhenNil(t *testing.T) {
	app := helloApp(t.TempDir())
	app.Remote = config.Remote{Enabled: true, BaseURL: "https://mac.tail.ts.net"}
	deps := Deps{}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run must not fail when StartRemoteProxy is nil: %v", err)
	}
}

// TestRunConvergesRemoteProxyOffWhenDisabled: Plan omits the remote-proxy
// step when remote is disabled, so Run itself must call StopRemoteProxy to
// stop a proxy left by an earlier remote-enabled apply.
func TestRunConvergesRemoteProxyOffWhenDisabled(t *testing.T) {
	app := helloApp(t.TempDir())
	var stops int
	deps := Deps{
		StopRemoteProxy: func(context.Context) error { stops++; return nil },
	}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if stops != 1 {
		t.Fatalf("StopRemoteProxy calls = %d, want 1", stops)
	}
}

// The fence runs before every step, so a removed login loses the proxy even
// when an early step fails; its failure stops the apply before any step.
func TestRunFencesRemoteLoginsFirst(t *testing.T) {
	app := helloApp(t.TempDir())
	app.Remote = config.Remote{Enabled: true, BaseURL: "https://mac.tail.ts.net"}
	var order []string
	deps := Deps{
		FenceRemoteLogins: func(context.Context) error { order = append(order, "fence"); return nil },
		MintManagerBootstrap: func(context.Context) (BootstrapMaterial, error) {
			order = append(order, "mint")
			return BootstrapMaterial{}, errors.New("wedged")
		},
	}
	if err := runApply(app, deps); err == nil {
		t.Fatal("want the mint failure")
	}
	if len(order) != 2 || order[0] != "fence" {
		t.Fatalf("order %v: the fence must run before every step", order)
	}
	ran := false
	deps = Deps{
		FenceRemoteLogins:    func(context.Context) error { return errors.New("disk full") },
		MintManagerBootstrap: func(context.Context) (BootstrapMaterial, error) { ran = true; return BootstrapMaterial{}, nil },
	}
	if err := runApply(app, deps); err == nil || !strings.Contains(err.Error(), "disk full") || ran {
		t.Fatalf("err %v, mint ran %v", err, ran)
	}
}

func TestRunDoesNotStopRemoteProxyWhenEnabled(t *testing.T) {
	app := helloApp(t.TempDir())
	app.Remote = config.Remote{Enabled: true, BaseURL: "https://mac.tail.ts.net"}
	var stops int
	deps := Deps{
		StartRemoteProxy: func(context.Context) error { return nil },
		StopRemoteProxy:  func(context.Context) error { stops++; return nil },
	}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if stops != 0 {
		t.Fatalf("StopRemoteProxy calls = %d, want 0 (remote is enabled)", stops)
	}
}

func TestRunConvergeOffSkipsCleanlyWhenNil(t *testing.T) {
	app := helloApp(t.TempDir())
	deps := Deps{}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run must not fail when StopRemoteProxy is nil: %v", err)
	}
}

func TestJailPathTranslation(t *testing.T) {
	cases := []struct {
		host, tree, mount, want string
	}{
		{"/tmp/foo", "/tmp/foo", "/lever", "/lever"},
		{"/tmp/foo/workers/worker", "/tmp/foo", "/lever", "/lever/workers/worker"},
		{"/tmp/foo", "/tmp/foo", "", "/tmp/foo"},
		{"/elsewhere", "/tmp/foo", "/lever", "/elsewhere"},
	}
	for _, c := range cases {
		if got := JailPath(c.host, c.tree, c.mount); got != c.want {
			t.Errorf("JailPath(%q, %q, %q) = %q, want %q", c.host, c.tree, c.mount, got, c.want)
		}
	}
}

func TestDefaultReadCredRejectsWorldReadable(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "tok")
	if err := os.WriteFile(good, []byte("sk-ant-xyz\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if v, err := defaultReadCred(good); err != nil || v != "sk-ant-xyz" {
		t.Fatalf("0600 cred: got %q err %v", v, err)
	}
	bad := filepath.Join(dir, "open")
	if err := os.WriteFile(bad, []byte("sk-ant-xyz"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := defaultReadCred(bad); err == nil {
		t.Fatal("world-readable credential should be rejected")
	}
}

func loadImageStep(d Deps) error {
	return (&run{app: &config.App{}, d: fillDeps(d)}).step(context.Background(), Step{Kind: "load-image", Target: "img"})
}

// TestRunStepUnknownKind: an unknown StepKind is a hard error naming the
// kind, never a silent no-op.
func TestRunStepUnknownKind(t *testing.T) {
	err := (&run{app: &config.App{}}).step(context.Background(), Step{Kind: "no-such-kind"})
	testutil.WantErrContaining(t, err, "no-such-kind")
}

// TestLoadImageStepSkipsWhenAlreadyLoaded: when the jail already holds the
// exact image, neither re-import nor prune runs.
func TestLoadImageStepSkipsWhenAlreadyLoaded(t *testing.T) {
	var loads, prunes int
	d := Deps{
		LoadImage:   func(context.Context, string) error { loads++; return nil },
		ImageLoaded: func(context.Context, string) bool { return true },
		PruneImages: func(context.Context) error { prunes++; return nil },
	}
	if err := loadImageStep(d); err != nil {
		t.Fatalf("runStep: %v", err)
	}
	if loads != 0 {
		t.Errorf("LoadImage calls = %d, want 0 (image already loaded)", loads)
	}
	if prunes != 0 {
		t.Errorf("PruneImages calls = %d, want 0 (nothing was loaded)", prunes)
	}
}

// TestLoadImageStepLoadsAndPrunesWhenAbsent: a not-loaded (or rebuilt-ID)
// image is loaded, then the superseded dangling image is pruned.
func TestLoadImageStepLoadsAndPrunesWhenAbsent(t *testing.T) {
	var loads, prunes int
	d := Deps{
		LoadImage:   func(context.Context, string) error { loads++; return nil },
		ImageLoaded: func(context.Context, string) bool { return false },
		PruneImages: func(context.Context) error { prunes++; return nil },
	}
	if err := loadImageStep(d); err != nil {
		t.Fatalf("runStep: %v", err)
	}
	if loads != 1 {
		t.Errorf("LoadImage calls = %d, want 1", loads)
	}
	if prunes != 1 {
		t.Errorf("PruneImages calls = %d, want 1 (prune after load)", prunes)
	}
}

func TestLoadImageStepNilGuardLoads(t *testing.T) {
	var loads int
	d := Deps{LoadImage: func(context.Context, string) error { loads++; return nil }}
	if err := loadImageStep(d); err != nil {
		t.Fatalf("runStep: %v", err)
	}
	if loads != 1 {
		t.Errorf("LoadImage calls = %d, want 1 (no guard ⇒ always load)", loads)
	}
}

// TestLoadImageStepLoadErrorIsFatal: a real load failure propagates and the
// prune does not run.
func TestLoadImageStepLoadErrorIsFatal(t *testing.T) {
	var prunes int
	d := Deps{
		LoadImage:   func(context.Context, string) error { return errBoom },
		ImageLoaded: func(context.Context, string) bool { return false },
		PruneImages: func(context.Context) error { prunes++; return nil },
	}
	testutil.WantErrIs(t, loadImageStep(d), errBoom)
	if prunes != 0 {
		t.Errorf("PruneImages calls = %d, want 0 (no prune after a failed load)", prunes)
	}
}

// TestLoadImageStepPruneErrorIsNonFatal: the image loaded, so a prune failure
// is logged, not returned.
func TestLoadImageStepPruneErrorIsNonFatal(t *testing.T) {
	d := Deps{
		ImageLoaded: func(context.Context, string) bool { return false },
		PruneImages: func(context.Context) error { return fmt.Errorf("prune boom") },
	}
	if err := loadImageStep(d); err != nil {
		t.Fatalf("runStep: a prune failure must be non-fatal, got %v", err)
	}
}

// TestLoadImageStepWarmsEveryImage: the warm-up runs after a
// load and on an image that was already loaded, so an apply that loaded the
// image and then died before its warm-up finished is completed by the next.
func TestLoadImageStepWarmsEveryImage(t *testing.T) {
	for _, loaded := range []bool{false, true} {
		var warmed []string
		d := Deps{
			ImageLoaded: func(context.Context, string) bool { return loaded },
			WarmImage: func(ctx context.Context, ref string) error {
				if _, ok := ctx.Deadline(); !ok {
					t.Errorf("loaded=%v: the warm-up must be bounded (no deadline on its context)", loaded)
				}
				warmed = append(warmed, ref)
				return nil
			},
		}
		if err := loadImageStep(d); err != nil {
			t.Fatalf("loaded=%v: runStep: %v", loaded, err)
		}
		if !slices.Equal(warmed, []string{"img"}) {
			t.Errorf("loaded=%v: warmed %v, want [img]", loaded, warmed)
		}
	}
}

// TestLoadImageStepWarmErrorIsNonFatal: a failed warm-up warns and the step
// still succeeds.
func TestLoadImageStepWarmErrorIsNonFatal(t *testing.T) {
	var logs []string
	d := Deps{
		WarmImage: func(context.Context, string) error { return errBoom },
		Log:       func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) },
	}
	if err := loadImageStep(d); err != nil {
		t.Fatalf("runStep: a warm-up failure must be non-fatal, got %v", err)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "warning: warming img failed") || !strings.Contains(logs[0], "boom") {
		t.Errorf("logs = %q, want one warning naming the image and the cause", logs)
	}
}

// TestLoadImageStepWarmNotice: a warm-up that runs past the notice delay says
// what it waits for; a fast one (an image already warm) prints nothing.
func TestLoadImageStepWarmNotice(t *testing.T) {
	old := imageWarmNoticeAfter
	imageWarmNoticeAfter = 10 * time.Millisecond
	t.Cleanup(func() { imageWarmNoticeAfter = old })
	for _, tc := range []struct {
		name  string
		delay time.Duration
		want  int
	}{{"fast", 0, 0}, {"slow", 100 * time.Millisecond, 1}} {
		var logs []string
		d := Deps{
			WarmImage: func(context.Context, string) error { time.Sleep(tc.delay); return nil },
			Log:       func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) },
		}
		if err := loadImageStep(d); err != nil {
			t.Fatalf("%s: runStep: %v", tc.name, err)
		}
		if len(logs) != tc.want {
			t.Fatalf("%s: logs = %q, want %d line(s)", tc.name, logs, tc.want)
		}
		if tc.want == 1 && !strings.Contains(logs[0], "warming the user-namespace layer copy of img") {
			t.Errorf("%s: notice = %q", tc.name, logs[0])
		}
	}
}

var (
	errForbidden = errors.New("403 Forbidden")
	errBoom      = errors.New("boom")
)

// TestRunRefusesIncompleteDeps: a nil required collaborator fails Run by name
// before any step runs.
func TestRunRefusesIncompleteDeps(t *testing.T) {
	app, f := newObserveFirstApp(t)
	deps := fillDeps(Deps{})
	deps.ManagerVerbs = nil
	err := Run(context.Background(), app, deps, PlanOpts{})
	if err == nil || err.Error() != "apply: Deps.ManagerVerbs is not set" {
		t.Fatalf("err = %v, want the missing field named", err)
	}
	if len(f.Calls) != 0 {
		t.Fatalf("no step may run before the check: %d calls", len(f.Calls))
	}
	for _, field := range []string{"ManagerRecord", "StageManagerTicket"} {
		d := fillDeps(Deps{})
		switch field {
		case "ManagerRecord":
			d.ManagerRecord = nil
		case "StageManagerTicket":
			d.StageManagerTicket = nil
		}
		if err := d.check(PlanOpts{}); err == nil || !strings.Contains(err.Error(), field) {
			t.Fatalf("%s unset: %v", field, err)
		}
		if err := d.check(PlanOpts{BrokerOnly: true}); err != nil {
			t.Fatalf("%s unset, broker-only: %v", field, err)
		}
	}
	if err := fillDeps(Deps{}).check(PlanOpts{}); err != nil {
		t.Fatalf("a complete Deps must pass: %v", err)
	}
	if err := (Deps{}).check(PlanOpts{}); err == nil {
		t.Fatal("an empty Deps must fail")
	}
}

// RetryBudget.or fills Attempts/Interval per field, so a budget that sets
// only Settle keeps it; the zero value is the default entirely.
func TestRetryBudgetOrFillsPerField(t *testing.T) {
	def := RetryBudget{Attempts: 15, Interval: time.Second, Settle: 10 * time.Second}
	if got := (RetryBudget{}).or(def); got != def {
		t.Fatalf("zero value must be the default, got %+v", got)
	}
	if got := (RetryBudget{Settle: 3 * time.Second}).or(def); got != (RetryBudget{Attempts: 15, Interval: time.Second, Settle: 3 * time.Second}) {
		t.Fatalf("settle-only budget must keep its settle and inherit the rest, got %+v", got)
	}
	if got := (RetryBudget{Attempts: 3, Interval: time.Millisecond}).or(def); got.Settle != 0 {
		t.Fatalf("an explicit zero settle beside a set budget must stay zero, got %+v", got)
	}
}

// The production manager gate holds for ten seconds. Pinned here because the
// CHANGELOG promises it and every other test zeroes it.
func TestDefaultManagerLiveRetryHoldsForTenSeconds(t *testing.T) {
	if defaultManagerLiveRetry.Settle < 10*time.Second {
		t.Fatalf("default settle = %s, want >= 10s", defaultManagerLiveRetry.Settle)
	}
}

func tarStep(d Deps) error {
	return (&run{app: &config.App{}, d: fillDeps(d)}).step(context.Background(),
		Step{Kind: KindLoadImage, Target: "img", TarPath: "/inst/images/img.tar"})
}

// TestLoadImageStepUsesTarSourceWhenSet: with a TarPath the step loads from
// the archive and never consults host docker; the prune after a load is
// unchanged.
func TestLoadImageStepUsesTarSourceWhenSet(t *testing.T) {
	var dockerCalls, tarLoads, prunes int
	var gotRef, gotTar string
	d := Deps{
		LoadImage:   func(context.Context, string) error { dockerCalls++; return nil },
		ImageLoaded: func(context.Context, string) bool { dockerCalls++; return false },
		LoadImageTar: func(_ context.Context, ref, tar string, _ func(string) error) error {
			tarLoads++
			gotRef, gotTar = ref, tar
			return nil
		},
		ImageLoadedTar: func(context.Context, string, string) bool { return false },
		PruneImages:    func(context.Context) error { prunes++; return nil },
	}
	if err := tarStep(d); err != nil {
		t.Fatalf("step: %v", err)
	}
	if dockerCalls != 0 {
		t.Errorf("host-docker collaborators called %d times, want 0", dockerCalls)
	}
	if tarLoads != 1 || gotRef != "img" || gotTar != "/inst/images/img.tar" {
		t.Errorf("LoadImageTar calls = %d (%q, %q), want 1 (img, /inst/images/img.tar)", tarLoads, gotRef, gotTar)
	}
	if prunes != 1 {
		t.Errorf("PruneImages calls = %d, want 1", prunes)
	}
}

// TestLoadImageStepSkipsWhenTarAlreadyLoaded: the tar-digest guard skips the
// stream and the prune exactly as the host-docker guard does.
func TestLoadImageStepSkipsWhenTarAlreadyLoaded(t *testing.T) {
	var loads, prunes int
	d := Deps{
		LoadImageTar:   func(context.Context, string, string, func(string) error) error { loads++; return nil },
		ImageLoadedTar: func(context.Context, string, string) bool { return true },
		PruneImages:    func(context.Context) error { prunes++; return nil },
	}
	if err := tarStep(d); err != nil {
		t.Fatalf("step: %v", err)
	}
	if loads != 0 || prunes != 0 {
		t.Errorf("loads = %d, prunes = %d, want 0/0 (already loaded)", loads, prunes)
	}
}

// TestLoadImageStepTarLoadErrorIsFatal: a tar load failure propagates and
// the prune does not run.
func TestLoadImageStepTarLoadErrorIsFatal(t *testing.T) {
	var prunes int
	d := Deps{
		LoadImageTar: func(context.Context, string, string, func(string) error) error { return errors.New("tag mismatch") },
		PruneImages:  func(context.Context) error { prunes++; return nil },
	}
	err := tarStep(d)
	testutil.WantErrContaining(t, err, "tag mismatch")
	if prunes != 0 {
		t.Errorf("PruneImages calls = %d, want 0 after a failed load", prunes)
	}
}

// The tar collaborators are required like every other: a wiring gap fails
// loudly before the first step.
func TestRunRefusesMissingTarDeps(t *testing.T) {
	d := fillDeps(Deps{})
	d.LoadImageTar = nil
	testutil.WantErrContaining(t, d.check(PlanOpts{}), "LoadImageTar")
	d = fillDeps(Deps{})
	d.ImageLoadedTar = nil
	testutil.WantErrContaining(t, d.check(PlanOpts{}), "ImageLoadedTar")
}

// TestRunLoadImageTarForwardsImageTagPolicy: every tag in the archive is held
// to Deps.ImageTagPolicy and refused when it names another configured image,
// before a byte is streamed.
func TestRunLoadImageTarForwardsImageTagPolicy(t *testing.T) {
	sentinel := errors.New("policy sentinel")
	var got func(string) error
	var calls int
	d := fillDeps(Deps{
		ImageTagPolicy: func(string) error { return sentinel },
		LoadImageTar: func(_ context.Context, _, _ string, allow func(string) error) error {
			calls++
			got = allow
			return nil
		},
	})
	app := &config.App{Manager: config.Manager{Image: "lever.local/mgr:arm64"},
		Workers: []config.Worker{{Name: "w", Image: "lever.local/x:arm64"}}}
	step := Step{Target: "lever.local/x:arm64", TarPath: "/inst/images/x.tar"}
	if err := runLoadImage(context.Background(), step, d, app); err != nil {
		t.Fatalf("runLoadImage: %v", err)
	}
	if calls != 1 || got == nil || !errors.Is(got("anything"), sentinel) {
		t.Fatalf("the configured policy must reach LoadImageTar (calls=%d, got nil=%v)", calls, got == nil)
	}
	d.ImageTagPolicy = nil
	if err := runLoadImage(context.Background(), step, d, app); err != nil {
		t.Fatalf("runLoadImage: %v", err)
	}
	for _, ok := range []string{"lever.local/x:arm64", "x:arm64", "docker.io/x:arm64", "lever.local/other:1", "registry.local/mgr:arm64"} {
		if err := got(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"lever.local/mgr:arm64", "docker.io/mgr:arm64", "docker.io/library/mgr:arm64", "mgr:arm64"} {
		if err := got(bad); err == nil || !strings.Contains(err.Error(), "configured for another agent") {
			t.Errorf("%s: want refused, got %v", bad, err)
		}
	}
}

func TestWarnManagerNestedVirt(t *testing.T) {
	var logs []string
	r := &run{app: &config.App{Name: "assistant", Backend: config.BackendLima, NestedVirt: true}, d: Deps{Log: func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }}}
	r.d.ProbeContainerDevice = func(ctx context.Context, ref, p string) (bool, error) { return false, nil }
	r.warnManagerNestedVirt(context.Background(), "/lever/proj")
	if len(logs) != 1 || !strings.Contains(logs[0], "has no /dev/kvm") || !strings.Contains(logs[0], "lever stop && lever up") {
		t.Fatalf("on, lacks: logs = %q", logs)
	}
	logs = nil
	r.d.ProbeContainerDevice = func(ctx context.Context, ref, p string) (bool, error) { return true, nil }
	r.warnManagerNestedVirt(context.Background(), "/lever/proj")
	if len(logs) != 0 {
		t.Fatalf("on, has: no warning expected, got %q", logs)
	}

	// Off: a manager created while it was on keeps the device.
	r.app.NestedVirt = false
	r.warnManagerNestedVirt(context.Background(), "/lever/proj")
	if len(logs) != 1 || !strings.Contains(logs[0], "still has /dev/kvm") || !strings.Contains(logs[0], "lever stop && lever up") {
		t.Fatalf("off, has: logs = %q", logs)
	}
	logs = nil
	r.d.ProbeContainerDevice = func(ctx context.Context, ref, p string) (bool, error) { return false, nil }
	r.warnManagerNestedVirt(context.Background(), "/lever/proj")
	if len(logs) != 0 {
		t.Fatalf("off, lacks: no warning expected, got %q", logs)
	}
	r.d.ProbeContainerDevice = func(ctx context.Context, ref, p string) (bool, error) { return false, errors.New("boom") }
	r.warnManagerNestedVirt(context.Background(), "/lever/proj")
	if len(logs) != 0 {
		t.Fatalf("off, probe error: stays quiet, got %q", logs)
	}

	r.app.Backend = config.BackendOrbstack
	r.d.ProbeContainerDevice = func(ctx context.Context, ref, p string) (bool, error) {
		t.Fatal("must not probe a non-Lima instance with nested_virt off")
		return false, nil
	}
	r.warnManagerNestedVirt(context.Background(), "/lever/proj")
}
