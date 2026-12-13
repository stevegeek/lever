package apply

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/scion"
	"github.com/stevegeek/lever/internal/scion/layout"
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
	if d.Scion == nil {
		d.Scion = scion.New(scionOKRunner(), scion.Options{})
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
	if d.ManagerMigration == nil {
		d.ManagerMigration = noMigration()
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
	if d.EnsureHubIdentity == nil {
		d.EnsureHubIdentity = func(context.Context) error { return nil }
	}
	if d.EnsureProjectProvider == nil {
		d.EnsureProjectProvider = func(context.Context, string) error { return nil }
	}
	if d.WaitBrokerReady == nil {
		d.WaitBrokerReady = func(context.Context, string) (bool, error) { return true, nil }
	}
	if d.BrokerOnline == nil {
		d.BrokerOnline = func(context.Context) (bool, string, error) { return true, "", nil }
	}
	if d.MintManagerBootstrap == nil {
		d.MintManagerBootstrap = func(context.Context) (BootstrapMaterial, error) {
			return BootstrapMaterial{Ticket: "minted-this-run"}, nil
		}
	}
	if d.RearmBootstrap == nil {
		d.RearmBootstrap = func(context.Context) error { return nil }
	}
	if d.EnsureHubAuth == nil {
		d.EnsureHubAuth = func(context.Context) (string, error) { return "", nil }
	}
	if d.EnsureScionTelemetry == nil {
		d.EnsureScionTelemetry = func(context.Context) (bool, error) { return false, nil }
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
	if d.MigrateProjectMarker == nil {
		d.MigrateProjectMarker = func(context.Context, string) error { return nil }
	}
	if d.RemoveProjectMarker == nil {
		d.RemoveProjectMarker = func(context.Context, string) error { return nil }
	}
	if d.RemoveScionProjectConfigs == nil {
		d.RemoveScionProjectConfigs = func(context.Context, string) error { return nil }
	}
	if d.ScionProjectRegistered == nil {
		d.ScionProjectRegistered = func(context.Context, string) (bool, error) { return false, nil }
	}
	if d.ProjectLinked == nil {
		d.ProjectLinked = func(context.Context, string) (bool, error) { return true, nil }
	}
	if d.StripProjectSharedDirs == nil {
		d.StripProjectSharedDirs = func(context.Context, string) error { return nil }
	}
	if d.RepairScionHubEndpoint == nil {
		d.RepairScionHubEndpoint = func(context.Context, string) error { return nil }
	}
	if d.EnsureAgentRoleCeiling == nil {
		d.EnsureAgentRoleCeiling = func(context.Context, string) error { return nil }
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

// isObserveList tells scion.Client.List (one project, no --all) apart from
// waitHubReady's `list --all` liveness probe. The probe runs before
// start-manager's observe List and must fall through to the blanket "ok"
// script, not consume or corrupt the observe-first fakes' state.
func isObserveList(args []string) bool {
	return len(args) > 0 && args[0] == "list" && !slices.Contains(args, "--all")
}

// alreadyUpRunner simulates a fully-up instance on re-apply: `scion server
// start` and agent `start` return "already running". Its first observe List
// reports the slug absent so Start is still called and its AlreadyRunning
// tolerance exercised; later ones report it running.
type alreadyUpRunner struct {
	*proc.FakeRunner
	slug      string
	listCalls int
}

func (r *alreadyUpRunner) RunIn(ctx context.Context, dir string, env map[string]string, name string, args ...string) (proc.Result, error) {
	if name == "scion" {
		if isObserveList(args) {
			return absentThenRunningList(r.FakeRunner, &r.listCalls, r.slug, proc.Call{Name: name, Args: args, Env: env, Dir: dir})
		}
		hasServer, hasStart := false, false
		for _, a := range args {
			if a == "server" {
				hasServer = true
			}
			if a == "start" {
				hasStart = true
			}
		}
		if hasServer && hasStart {
			return proc.Result{Code: 1, Stderr: "Error: server is already running (PID: 123)"}, fmt.Errorf("exit status 1")
		}
		if hasStart && !hasServer {
			return proc.Result{Code: 1, Stderr: "Error: agent already running"}, fmt.Errorf("exit status 1")
		}
	}
	return r.FakeRunner.RunIn(ctx, dir, env, name, args...)
}

// RunStdin is the manager start's path: it always carries inline config.
func (r *alreadyUpRunner) RunStdin(ctx context.Context, _ io.Reader, env map[string]string, name string, args ...string) (proc.Result, error) {
	return r.RunIn(ctx, "", env, name, args...)
}

func (r *alreadyUpRunner) Run(ctx context.Context, env map[string]string, name string, args ...string) (proc.Result, error) {
	return r.RunIn(ctx, "", env, name, args...)
}

// agentLifecycleRunner fakes `scion list/start/resume/suspend/delete` around a
// single manager-agent record. An empty initPhase means absent; a successful
// start/resume advances the record to liveWhenPhase/liveWhenContainer
// (default "running"); delete clears it; the *Err fields make a verb fail and
// leave the record unchanged. Other scion verbs fall through to the wrapped
// FakeRunner. Intercepted calls are recorded into f.Calls too, so argv
// assertions work either way.
//
// The zero value (only slug set) models "nothing running yet": the first list
// reads absent and the create-then-verify path is taken.
type agentLifecycleRunner struct {
	*proc.FakeRunner
	slug string

	initPhase, initContainerStatus   string
	liveWhenPhase, liveWhenContainer string

	resumeErr, deleteErr, startErr, listErr error
	// resumeFailsThenSucceed, when > 0, makes resume fail for exactly this
	// many calls, then succeed (a transient broker race). Zero with resumeErr
	// set fails every call.
	resumeFailsThenSucceed int
	deleteFailsThenSucceed int
	// dieAfterLiveLists, when > 0, keeps the live record running for this
	// many list calls and then flips it to error/Exited: the harness died
	// after scion reported success.
	dieAfterLiveLists int
	liveLists         int
	// listFailsThenSucceed, when > 0, makes the observe List fail for exactly
	// this many calls, then succeed. Zero with listErr set fails every call.
	listFailsThenSucceed int
	// healerRecoversOnResumeFail models the broker's auto-re-enrol healer
	// bouncing the record concurrently: resume errors but the agent comes up.
	healerRecoversOnResumeFail bool
	// settleAfterLists, when > 0, flips a transitional record to
	// settlePhase/settleContainer after this many observe lists.
	settleAfterLists             int
	settlePhase, settleContainer string

	phase, containerStatus string
	inited                 bool
	// image is the record's image, lever.local/img:amd64 when unset;
	// noImage lists the record with no image at all.
	image   string
	noImage bool

	startCalls, resumeCalls, deleteCalls, listCalls int
	resumeForceCalls                                int // subset of resumeCalls carrying --force
	suspendCalls                                    int
	suspendErr                                      error
	// stopCalls counts scion stop on the record; stop moves it to stopped,
	// or to stopPhase when set (a stop that did not take), or fails with stopErr.
	stopCalls int
	stopErr   error
	stopPhase string
	// startRevealsPhase, when set, makes a start that fails with startErr
	// reveal the record in this phase: the observe step missed it.
	startRevealsPhase string
}

func (r *agentLifecycleRunner) ensureInit() {
	if !r.inited {
		r.phase, r.containerStatus = r.initPhase, r.initContainerStatus
		r.inited = true
	}
}

func (r *agentLifecycleRunner) goLive() {
	p, c := r.liveWhenPhase, r.liveWhenContainer
	if p == "" {
		p = "running"
	}
	if c == "" {
		c = "running"
	}
	r.phase, r.containerStatus = p, c
}

func (r *agentLifecycleRunner) record(dir string, env map[string]string, name string, args []string) {
	r.FakeRunner.Calls = append(r.FakeRunner.Calls, proc.Call{Name: name, Args: args, Env: env, Dir: dir})
}

// verb skips the leading `-g <project>` pair that scion.Client.Start puts
// before its verb.
func (r *agentLifecycleRunner) verb(args []string) string {
	if len(args) == 0 {
		return ""
	}
	// `start --help` is the agent-role capability probe; it must not count as
	// a start or mutate the record.
	if len(args) == 2 && args[0] == "start" && args[1] == "--help" {
		return "role-probe"
	}
	if args[0] == "-g" && len(args) > 2 {
		return args[2]
	}
	if args[0] == "list" && !isObserveList(args) {
		// waitHubReady's probe (see isObserveList).
		return ""
	}
	return args[0]
}

func (r *agentLifecycleRunner) RunIn(ctx context.Context, dir string, env map[string]string, name string, args ...string) (proc.Result, error) {
	if name != "scion" {
		return r.FakeRunner.RunIn(ctx, dir, env, name, args...)
	}
	r.ensureInit()
	switch r.verb(args) {
	case "role-probe":
		// Answer as a scion WITHOUT --role, matching the pins lever can fetch.
		return proc.Result{Stdout: "Flags:\n      --harness-auth string   Override auth method\n"}, nil
	case "list":
		r.listCalls++
		r.record(dir, env, name, args)
		if r.settleAfterLists > 0 && r.listCalls > r.settleAfterLists {
			r.phase, r.containerStatus = r.settlePhase, r.settleContainer
			r.settleAfterLists = 0
		}
		if r.dieAfterLiveLists > 0 && r.phase == "running" {
			r.liveLists++
			if r.liveLists > r.dieAfterLiveLists {
				r.phase, r.containerStatus = "error", "Exited (1) 2 seconds ago"
			}
		}
		if r.listErr != nil && (r.listFailsThenSucceed == 0 || r.listCalls <= r.listFailsThenSucceed) {
			return proc.Result{Code: 1, Stderr: r.listErr.Error()}, r.listErr
		}
		if r.phase == "" {
			return proc.Result{Stdout: "[]"}, nil
		}
		if r.noImage {
			return proc.Result{Stdout: fmt.Sprintf(`[{"slug":%q,"phase":%q,"containerStatus":%q}]`, r.slug, r.phase, r.containerStatus)}, nil
		}
		return proc.Result{Stdout: fmt.Sprintf(`[{"slug":%q,"phase":%q,"containerStatus":%q,"image":%q}]`, r.slug, r.phase, r.containerStatus, cmp.Or(r.image, "lever.local/img:amd64"))}, nil
	case "start":
		r.startCalls++
		r.record(dir, env, name, args)
		if r.startErr != nil {
			if r.startRevealsPhase != "" {
				r.phase, r.containerStatus = r.startRevealsPhase, "stopped"
			}
			return proc.Result{Code: 1, Stderr: r.startErr.Error()}, r.startErr
		}
		r.goLive()
		return proc.Result{Stdout: "ok"}, nil
	case "resume":
		r.resumeCalls++
		for _, a := range args {
			if a == "--force" {
				r.resumeForceCalls++
			}
		}
		r.record(dir, env, name, args)
		if r.resumeErr != nil && (r.resumeFailsThenSucceed == 0 || r.resumeCalls <= r.resumeFailsThenSucceed) {
			if r.healerRecoversOnResumeFail {
				r.goLive()
			}
			return proc.Result{Code: 1, Stderr: r.resumeErr.Error()}, r.resumeErr
		}
		r.goLive()
		if slices.Contains(args, "--json") {
			return proc.Result{Stdout: `{"status":"success","command":"start","details":{"phase":"running"}}`}, nil
		}
		return proc.Result{Stdout: "ok"}, nil
	case "suspend":
		r.suspendCalls++
		r.record(dir, env, name, args)
		if r.suspendErr != nil {
			return proc.Result{Code: 1, Stderr: r.suspendErr.Error()}, r.suspendErr
		}
		r.phase, r.containerStatus = "suspended", "stopped"
		return proc.Result{Stdout: "ok"}, nil
	case "stop":
		r.stopCalls++
		r.record(dir, env, name, args)
		if r.stopErr != nil {
			return proc.Result{Code: 1, Stderr: r.stopErr.Error()}, r.stopErr
		}
		r.phase, r.containerStatus = cmp.Or(r.stopPhase, "stopped"), ""
		return proc.Result{Stdout: "ok"}, nil
	case "delete":
		r.deleteCalls++
		r.record(dir, env, name, args)
		if r.deleteErr != nil && (r.deleteFailsThenSucceed == 0 || r.deleteCalls <= r.deleteFailsThenSucceed) {
			return proc.Result{Code: 1, Stderr: r.deleteErr.Error()}, r.deleteErr
		}
		r.phase, r.containerStatus = "", ""
		return proc.Result{Stdout: "ok"}, nil
	}
	return r.FakeRunner.RunIn(ctx, dir, env, name, args...)
}

func (r *agentLifecycleRunner) Run(ctx context.Context, env map[string]string, name string, args ...string) (proc.Result, error) {
	return r.RunIn(ctx, "", env, name, args...)
}

// RunStdin is Start's transport when the manager has standing instructions
// (`--config -`). The stream is kept on the recorded call for assertions.
func (r *agentLifecycleRunner) RunStdin(ctx context.Context, stdin io.Reader, env map[string]string, name string, args ...string) (proc.Result, error) {
	var in []byte
	if stdin != nil {
		in, _ = io.ReadAll(stdin)
	}
	res, err := r.RunIn(ctx, "", env, name, args...)
	if n := len(r.FakeRunner.Calls); n > 0 && len(in) > 0 {
		r.FakeRunner.Calls[n-1].Stdin = string(in)
	}
	return res, err
}

func newObserveFirstApp(t *testing.T) (*config.App, *proc.FakeRunner) {
	t.Helper()
	f := scionOKRunner()
	app := helloApp(t.TempDir())
	return app, f
}

// keptHub answers the hub probe with a hub started as lever starts it for
// app, so the scion-server step keeps it and only looks at its broker.
func keptHub(f *proc.FakeRunner, app *config.App) {
	scriptRunningHub(f, runningHubOut(42, matchingHubArgv(app), testHubAuthEnv()))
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
	r := &alreadyUpRunner{FakeRunner: scionOKRunner(), slug: "demo"}
	fm := newFakeManager("demo", "running")
	mintCalled, staged := false, false
	deps := Deps{
		Scion:        scion.New(r, scion.Options{}),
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
	r := &alreadyUpRunner{FakeRunner: scionOKRunner(), slug: "demo"}
	deps := Deps{
		Scion:     scion.New(r, scion.Options{}),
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
		Scion:        scion.New(&alreadyUpRunner{FakeRunner: scionOKRunner(), slug: "demo"}, scion.Options{}),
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
		Scion:        scion.New(&alreadyUpRunner{FakeRunner: scionOKRunner(), slug: "demo"}, scion.Options{}),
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
		Scion: scion.New(&alreadyUpRunner{FakeRunner: scionOKRunner(), slug: "demo"}, scion.Options{}),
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
	d := fillDeps(Deps{Scion: scion.New(scionOKRunner(), scion.Options{})})
	d.StageManagerTicket, d.ManagerVerbs, d.ManagerRecord = nil, nil, nil
	if err := Run(context.Background(), app, d, PlanOpts{BrokerOnly: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(tree, ".lever", "bootstrap.json")); err != nil {
		t.Fatal(err)
	}
}

func TestRunDispatchesStepsInOrder(t *testing.T) {
	f := scionOKRunner()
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
		Scion: hubScion(f, app),
	}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !loadImg {
		t.Fatal("host step load-image not called")
	}
	j := joinedCalls(f)
	for _, want := range []string{"init --machine", "config set --global --non-interactive image_registry lever.local", "server start", "init --non-interactive", "hub link"} {
		if !strings.Contains(j, want) {
			t.Fatalf("missing scion call %q in: %q", want, j)
		}
	}
}

// serverStartOrderRunner appends "server-start" to *order on `scion server
// start`, so a test can order it against an injected Deps func.
type serverStartOrderRunner struct {
	*agentLifecycleRunner
	order *[]string
}

func (r *serverStartOrderRunner) RunIn(ctx context.Context, dir string, env map[string]string, name string, args ...string) (proc.Result, error) {
	if name == "scion" {
		hasServer, hasStart := false, false
		for _, a := range args {
			if a == "server" {
				hasServer = true
			}
			if a == "start" {
				hasStart = true
			}
		}
		if hasServer && hasStart {
			*r.order = append(*r.order, "server-start")
		}
	}
	return r.agentLifecycleRunner.RunIn(ctx, dir, env, name, args...)
}

func (r *serverStartOrderRunner) Run(ctx context.Context, env map[string]string, name string, args ...string) (proc.Result, error) {
	return r.RunIn(ctx, "", env, name, args...)
}

// TestRunHubIdentityRunsOnceAfterScionServer: hub-identity talks to the live
// hub, so it runs exactly once and after `scion server start`.
func TestRunHubIdentityRunsOnceAfterScionServer(t *testing.T) {
	f := scionOKRunner()
	app := helloApp(t.TempDir())
	var order []string
	alr := &agentLifecycleRunner{FakeRunner: f, slug: app.Name}
	sr := &serverStartOrderRunner{agentLifecycleRunner: alr, order: &order}
	ensureCalls := 0
	deps := Deps{
		Scion: scion.New(sr, scion.Options{}),
		EnsureHubIdentity: func(context.Context) error {
			ensureCalls++
			order = append(order, "hub-identity")
			return nil
		},
	}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if ensureCalls != 1 {
		t.Fatalf("EnsureHubIdentity calls = %d, want 1", ensureCalls)
	}
	hiIdx, serverIdx := slices.Index(order, "hub-identity"), slices.Index(order, "server-start")
	if hiIdx < 0 || serverIdx < 0 {
		t.Fatalf("expected both hub-identity and server-start recorded; order=%v", order)
	}
	if !(serverIdx < hiIdx) {
		t.Fatalf("hub-identity must run after scion-server; order=%v", order)
	}
}

func TestRunHubIdentityFailureFailsTheApply(t *testing.T) {
	f := scionOKRunner()
	app := helloApp(t.TempDir())
	boom := errors.New("boom")
	fm := newFakeManager(app.Name, "")
	err := runApply(app, Deps{
		Scion:             hubScion(f, app),
		ManagerVerbs:      fm,
		EnsureHubIdentity: func(context.Context) error { return boom },
	})
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), "hub-identity") {
		t.Fatalf("err = %v, want the hub-identity failure", err)
	}
	if fm.called() != "" {
		t.Fatalf("the manager started after hub-identity failed; verbs %q", fm.called())
	}
}

func TestRunStartsTheHub(t *testing.T) {
	f := scionOKRunner()
	app := helloApp(t.TempDir())
	deps := Deps{
		Scion: scion.New(&agentLifecycleRunner{FakeRunner: f, slug: app.Name}, scion.Options{}),
	}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}
	var sawServerStart bool
	for _, c := range f.Calls {
		if c.Name == "scion" {
			hasServer, hasStart := false, false
			for _, a := range c.Args {
				if a == "server" {
					hasServer = true
				}
				if a == "start" {
					hasStart = true
				}
			}
			if hasServer && hasStart {
				sawServerStart = true
			}
		}
	}
	if !sawServerStart {
		t.Fatalf("scion-server did not start the hub; calls=%+v", f.Calls)
	}
}

// TestRunScionServerEmitsWebFlagsWhenRemoteEnabled: with remote access on,
// `server start` carries --enable-web but not the tailnet base_url (see the
// agent-endpoint test below).
func TestRunScionServerEmitsWebFlagsWhenRemoteEnabled(t *testing.T) {
	f := scionOKRunner()
	app := helloApp(t.TempDir())
	app.Remote = config.Remote{Enabled: true, BaseURL: "https://mac.tail.ts.net"}
	deps := Deps{
		Scion: hubScion(f, app),
	}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}
	j := joinedCalls(f)
	if want := "server start --web-port 8080 --dev-auth=false --enable-web --host=127.0.0.1|"; !strings.Contains(j, want) {
		t.Fatalf("missing scion call %q in: %q", want, j)
	}
}

// TestRunScionServerEmitsSessionSecret: the hub signs session cookies with
// the host-persisted key, not a per-boot random one.
func TestRunScionServerEmitsSessionSecret(t *testing.T) {
	f := scionOKRunner()
	app := helloApp(t.TempDir())
	f.Script("sh -c", proc.Result{Stdout: "ok"})
	deps := Deps{
		Scion:            hubScion(f, app),
		HubSessionSecret: "sessionsecrethex",
	}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, c := range f.Calls {
		if c.Name == "sh" && strings.Contains(strings.Join(c.Args, " "), "server start --web-port 8080 --dev-auth=false") {
			if c.Stdin != "sessionsecrethex\n" || strings.Contains(strings.Join(c.Args, " "), "sessionsecrethex") {
				t.Fatalf("server start: stdin %q, argv %q", c.Stdin, c.Args)
			}
			return
		}
	}
	t.Fatalf("no server start through the secret shim in: %q", joinedCalls(f))
}

// TestRunScionServerPointsTheHubAtStagedAssets: a remote-enabled instance on
// a `version:` pin has no embedded SPA, so the hub must be pointed at the
// staged layout.WebAssetsDir.
func TestRunScionServerPointsTheHubAtStagedAssets(t *testing.T) {
	f := scionOKRunner()
	app := helloApp(t.TempDir())
	app.Scion = config.ScionConfig{Version: "e82a2a08"}
	app.Remote = config.Remote{Enabled: true, BaseURL: "https://mac.tail.ts.net"}
	deps := Deps{
		Scion: hubScion(f, app),
	}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}
	j := joinedCalls(f)
	if want := "--enable-web --web-assets-dir=" + layout.WebAssetsDir + " --host=127.0.0.1|"; !strings.Contains(j, want) {
		t.Fatalf("missing scion call %q in: %q", want, j)
	}
}

// Binary mode builds no assets, so the flag must stay off: a non-empty value
// would make scion serve an empty directory instead of the binary's own SPA.
func TestRunScionServerOmitsAssetsDirForBinaryMode(t *testing.T) {
	f := scionOKRunner()
	app := helloApp(t.TempDir())
	app.Scion = config.ScionConfig{Binary: "/host/scion-linux-arm64"}
	app.Remote = config.Remote{Enabled: true, BaseURL: "https://mac.tail.ts.net"}
	deps := Deps{
		Scion: hubScion(f, app),
	}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, c := range f.Calls {
		if strings.Contains(strings.Join(c.Args, " "), "--web-assets-dir") {
			t.Fatalf("binary mode must not claim staged assets: %v", c.Args)
		}
	}
}

// containerBridgeHost is the only host name that reaches the machine's
// loopback from an agent's netns: podman answers it with 169.254.1.2, and
// lever's pasta --map-host-loopback drop-in maps that to the machine. A hub
// endpoint naming anything else is unreachable from the jail.
const containerBridgeHost = "host.containers.internal"

// agentHubEndpoint models the SCION_HUB_ENDPOINT scion injects into every
// agent container, given lever's `scion server start` argv, so tests assert
// what agents see rather than the flags lever passed.
//
// It holds only in scion workstation mode (no --hosted, no --enable-hub),
// where scion forces enableHub on and so consults --base-url. If lever ever
// passes --hosted, re-derive this model. Then, in scion:
//
//  1. resolveHubEndpoint: --base-url wins; without it the server falls back
//     to http://localhost:<web-port>. Lever leaves the other precedence arms
//     unset and repairs the project-recorded endpoint to loopback
//     (Deps.RepairScionHubEndpoint).
//  2. applyContainerBridgeOverride: a loopback endpoint is rewritten onto the
//     container bridge host, keeping its port; any other endpoint reaches the
//     agent verbatim.
func agentHubEndpoint(t *testing.T, serverStart []string) string {
	t.Helper()
	flagVal := func(name string) string {
		for i, a := range serverStart {
			if a == name && i+1 < len(serverStart) {
				return serverStart[i+1]
			}
			if v, ok := strings.CutPrefix(a, name+"="); ok {
				return v
			}
		}
		return ""
	}
	endpoint := flagVal("--base-url")
	if endpoint == "" {
		port := flagVal("--web-port")
		if port == "" {
			port = "8080" // scion's default web port
		}
		endpoint = "http://localhost:" + port
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		t.Fatalf("hub endpoint %q does not parse: %v", endpoint, err)
	}
	switch u.Hostname() {
	case "localhost", "127.0.0.1", "::1":
		u.Host = net.JoinHostPort(containerBridgeHost, u.Port())
	}
	return u.String()
}

// TestRunScionServerKeepsAgentHubEndpointJailReachable: a tailnet --base-url
// would become every agent's SCION_HUB_ENDPOINT, a name the jail cannot
// resolve and egress drops, breaking status, notifications and agent token
// refresh. Turning remote access on must leave agents the same
// container-bridge endpoint a headless instance gives them. It asserts the
// agent-facing outcome, not the argv.
func TestRunScionServerKeepsAgentHubEndpointJailReachable(t *testing.T) {
	serverStartArgs := func(t *testing.T, app *config.App) []string {
		t.Helper()
		f := scionOKRunner()
		deps := Deps{
			Scion: hubScion(f, app),
		}
		if err := runApply(app, deps); err != nil {
			t.Fatalf("Run: %v", err)
		}
		for _, c := range f.Calls {
			if c.Name == "scion" && len(c.Args) >= 2 && c.Args[0] == "server" && c.Args[1] == "start" {
				return c.Args
			}
		}
		t.Fatal("no `scion server start` call")
		return nil
	}

	newApp := func(t *testing.T, remote config.Remote) *config.App {
		return &config.App{
			Name: "hello", Backend: "orbstack", Tree: t.TempDir(),
			Manager: config.Manager{Image: "img"},
			Remote:  remote,
		}
	}

	headless := agentHubEndpoint(t, serverStartArgs(t, newApp(t, config.Remote{})))
	if got, want := headless, "http://"+containerBridgeHost+":8080"; got != want {
		t.Fatalf("headless agent hub endpoint = %q, want %q", got, want)
	}

	remote := agentHubEndpoint(t, serverStartArgs(t, newApp(t, config.Remote{
		Enabled: true, BaseURL: "https://mac.tail.ts.net",
	})))
	if remote != headless {
		t.Errorf("remote access changed the agents' hub endpoint: got %q, want %q (the jail resolves only %s; a tailnet host reaches nothing)",
			remote, headless, containerBridgeHost)
	}
}

// TestRunScionServerOmitsWebFlagsWhenRemoteDisabled: a headless hub must not
// serve the SPA, so `server start` gains neither --enable-web nor --base-url.
func TestRunScionServerOmitsWebFlagsWhenRemoteDisabled(t *testing.T) {
	f := scionOKRunner()
	app := helloApp(t.TempDir())
	deps := Deps{
		Scion: hubScion(f, app),
	}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, c := range f.Calls {
		if c.Name != "scion" {
			continue
		}
		joined := strings.Join(c.Args, " ")
		if strings.HasPrefix(joined, "server start") && (strings.Contains(joined, "--enable-web") || strings.Contains(joined, "--base-url")) {
			t.Fatalf("server start must not carry web flags when remote is disabled: %q", joined)
		}
	}
}

func TestRunRemoteProxyStepInvokesStartWhenEnabled(t *testing.T) {
	f := scionOKRunner()
	app := helloApp(t.TempDir())
	app.Remote = config.Remote{Enabled: true, BaseURL: "https://mac.tail.ts.net"}
	var starts int
	deps := Deps{
		Scion:            hubScion(f, app),
		StartRemoteProxy: func(context.Context) error { starts++; return nil },
	}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if starts != 1 {
		t.Fatalf("StartRemoteProxy calls = %d, want 1", starts)
	}
}

// TestRunRemoteProxyStepOrderedAfterScionServer: the proxy needs the hub up,
// so it must start after `scion server start` runs.
func TestRunRemoteProxyStepOrderedAfterScionServer(t *testing.T) {
	f := scionOKRunner()
	app := helloApp(t.TempDir())
	app.Remote = config.Remote{Enabled: true, BaseURL: "https://mac.tail.ts.net"}
	var order []string
	alr := &agentLifecycleRunner{FakeRunner: f, slug: app.Name}
	sr := &serverStartOrderRunner{agentLifecycleRunner: alr, order: &order}
	deps := Deps{
		Scion: scion.New(sr, scion.Options{}),
		StartRemoteProxy: func(context.Context) error {
			order = append(order, "remote-proxy")
			return nil
		},
	}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}
	ssIdx, rpIdx := -1, -1
	for i, v := range order {
		if v == "server-start" && ssIdx < 0 {
			ssIdx = i
		}
		if v == "remote-proxy" && rpIdx < 0 {
			rpIdx = i
		}
	}
	if ssIdx < 0 || rpIdx < 0 {
		t.Fatalf("expected both server-start and remote-proxy recorded; order=%v", order)
	}
	if !(ssIdx < rpIdx) {
		t.Fatalf("remote-proxy must run after scion-server; order=%v", order)
	}
}

// TestRunRemoteProxyStepSkipsCleanlyWhenNil: a nil StartRemoteProxy must not
// error even though the step is in the plan.
func TestRunRemoteProxyStepSkipsCleanlyWhenNil(t *testing.T) {
	f := scionOKRunner()
	app := helloApp(t.TempDir())
	app.Remote = config.Remote{Enabled: true, BaseURL: "https://mac.tail.ts.net"}
	deps := Deps{
		Scion: hubScion(f, app),
	}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run must not fail when StartRemoteProxy is nil: %v", err)
	}
}

// TestRunConvergesRemoteProxyOffWhenDisabled: Plan omits the remote-proxy
// step when remote is disabled, so Run itself must call StopRemoteProxy to
// stop a proxy left by an earlier remote-enabled apply.
func TestRunConvergesRemoteProxyOffWhenDisabled(t *testing.T) {
	f := scionOKRunner()
	app := helloApp(t.TempDir())
	var stops int
	deps := Deps{
		Scion:           hubScion(f, app),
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
	f := scionOKRunner()
	app := helloApp(t.TempDir())
	app.Remote = config.Remote{Enabled: true, BaseURL: "https://mac.tail.ts.net"}
	var order []string
	deps := Deps{
		Scion:             hubScion(f, app),
		FenceRemoteLogins: func(context.Context) error { order = append(order, "fence"); return nil },
		EnsureHubIdentity: func(context.Context) error { order = append(order, "hub-identity"); return errors.New("wedged") },
	}
	if err := runApply(app, deps); err == nil {
		t.Fatal("want the hub-identity failure")
	}
	if len(order) != 2 || order[0] != "fence" {
		t.Fatalf("order %v: the fence must run before every step", order)
	}
	ran := false
	deps = Deps{
		Scion:             hubScion(f, app),
		FenceRemoteLogins: func(context.Context) error { return errors.New("disk full") },
		EnsureHubIdentity: func(context.Context) error { ran = true; return nil },
	}
	if err := runApply(app, deps); err == nil || !strings.Contains(err.Error(), "disk full") || ran {
		t.Fatalf("err %v, hub-identity ran %v", err, ran)
	}
}

func TestRunDoesNotStopRemoteProxyWhenEnabled(t *testing.T) {
	f := scionOKRunner()
	app := helloApp(t.TempDir())
	app.Remote = config.Remote{Enabled: true, BaseURL: "https://mac.tail.ts.net"}
	var stops int
	deps := Deps{
		Scion:            hubScion(f, app),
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
	f := scionOKRunner()
	app := helloApp(t.TempDir())
	deps := Deps{
		Scion: hubScion(f, app),
	}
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

func TestRegisterRemovesStaleMarkerBeforeInit(t *testing.T) {
	// A stale marker must be gone before `scion init` runs, or init resolves
	// it and skips creating the project.
	f := scionOKRunner()
	app := helloApp(t.TempDir())
	initSeen := func() bool { // the project init, not the earlier `init --machine`
		for _, c := range f.Calls {
			if c.Name == "scion" && len(c.Args) > 0 && c.Args[0] == "init" && !slices.Contains(c.Args, "--machine") {
				return true
			}
		}
		return false
	}
	removed := 0
	deps := Deps{
		JailMount: "/lever",
		Scion:     hubScion(f, app),
		RemoveProjectMarker: func(_ context.Context, p string) error {
			removed++
			if initSeen() {
				t.Errorf("RemoveProjectMarker(%s) ran AFTER scion init", p)
			}
			return nil
		},
	}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if removed != 1 || !initSeen() {
		t.Errorf("removed=%d initSeen=%v, want 1/true", removed, initSeen())
	}
}

// TestRunMigratesTheProjectMarkerFirst: the one-file marker makes scion refuse
// every verb on the tree, so its conversion runs before any step, with the
// tree's jail path, and a failed conversion stops the run.
func TestRunMigratesTheProjectMarkerFirst(t *testing.T) {
	f := scionOKRunner()
	app := helloApp(t.TempDir())
	var calls []string
	brokerStarted := false
	deps := Deps{
		JailMount: "/lever",
		Scion:     hubScion(f, app),
		MigrateProjectMarker: func(_ context.Context, jp string) error {
			if len(f.Calls) != 0 || brokerStarted {
				t.Errorf("MigrateProjectMarker ran after a step: scion calls %+v, broker started %v", f.Calls, brokerStarted)
			}
			calls = append(calls, jp)
			return nil
		},
		StartBroker: func(context.Context) error { brokerStarted = true; return nil },
	}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !slices.Equal(calls, []string{"/lever"}) {
		t.Fatalf("MigrateProjectMarker calls = %q, want [/lever]", calls)
	}

	refused := errors.New("marker refused")
	g := scionOKRunner()
	deps = Deps{
		JailMount:            "/lever",
		Scion:                hubScion(g, app),
		MigrateProjectMarker: func(context.Context, string) error { return refused },
	}
	testutil.WantErrIs(t, runApply(app, deps), refused)
	if len(g.Calls) != 0 {
		t.Fatalf("scion ran after a failed marker conversion: %+v", g.Calls)
	}
}

// TestRegisterRemovesMarkerThroughJailWhenProvided: with RemoveProjectMarker set,
// the stale marker is removed through it (jail path), not by the host-side
// fallback. The fake leaves the host file in place to prove that.
func TestRegisterRemovesMarkerThroughJailWhenProvided(t *testing.T) {
	tree := t.TempDir()
	marker := filepath.Join(tree, ".scion", "project-id")
	if err := os.MkdirAll(filepath.Dir(marker), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte("stale\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := scionOKRunner()
	app := helloApp(tree)
	var calls []string
	deps := Deps{
		JailMount: "/lever",
		Scion:     hubScion(f, app),
		RemoveProjectMarker: func(_ context.Context, jailPath string) error {
			calls = append(calls, jailPath)
			return nil // deliberately does NOT touch the host file
		},
	}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(calls) != 1 || calls[0] != "/lever" {
		t.Fatalf("RemoveProjectMarker calls = %+v, want exactly one call with \"/lever\"", calls)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("host marker should be untouched when RemoveProjectMarker handles removal, stat err=%v", err)
	}
}

// TestRegisterRemovesStaleScionProjectConfigsBeforeInit: RemoveScionProjectConfigs
// runs with the jail workspace path before `scion init`, or every apply adds
// another ~/.scion/project-configs/<uuid>. Workers get no registration of
// their own.
func TestRegisterRemovesStaleScionProjectConfigsBeforeInit(t *testing.T) {
	tree := t.TempDir()
	f := scionOKRunner()
	app := helloApp(tree)
	app.Workers = []config.Worker{{Name: "worker", Dir: "workers/worker"}}
	var removeCalls []string
	var initCalls []string
	// FakeRunner records calls synchronously, so zero init calls at removal
	// time proves the removal ran first.
	var initCountAtRemove []int
	deps := Deps{
		JailMount: "/lever",
		Scion:     hubScion(f, app),
		RemoveScionProjectConfigs: func(_ context.Context, jailWorkspacePath string) error {
			removeCalls = append(removeCalls, jailWorkspacePath)
			n := 0
			for _, c := range f.Calls {
				if strings.Contains(strings.Join(c.Args, " "), "init --non-interactive") {
					n++
				}
			}
			initCountAtRemove = append(initCountAtRemove, n)
			return nil
		},
	}

	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if len(removeCalls) != 1 {
		t.Fatalf("RemoveScionProjectConfigs calls = %+v, want exactly 1 (the instance project only)", removeCalls)
	}
	if removeCalls[0] != "/lever" {
		t.Errorf("remove call path = %q, want /lever", removeCalls[0])
	}
	wantCounts := []int{0}
	for i, n := range initCountAtRemove {
		if n != wantCounts[i] {
			t.Errorf("remove call %d (%s): %d init call(s) had already fired, want %d — it must run before init", i, removeCalls[i], n, wantCounts[i])
		}
	}

	for _, c := range f.Calls {
		j := strings.Join(c.Args, " ")
		if strings.Contains(j, "init --non-interactive") {
			initCalls = append(initCalls, c.Dir)
		}
	}
	if len(initCalls) != 1 {
		t.Fatalf("init calls = %+v, want exactly 1", initCalls)
	}
}

func TestRegisterToleratesNilRemoveScionProjectConfigs(t *testing.T) {
	tree := t.TempDir()
	f := scionOKRunner()
	app := helloApp(tree)
	deps := Deps{
		JailMount: "/lever",
		Scion:     hubScion(f, app),
	}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !sawScionCall(f, "init --non-interactive") {
		t.Fatal("scion init should still run when RemoveScionProjectConfigs is nil")
	}
}

// TestRegisterSkipsDestructivePathWhenAlreadyRegistered: a sound registration
// skips the clean+init path entirely (no marker removal, no
// RemoveScionProjectConfigs, no init or hub link), so a suspended manager's
// project linkage survives a re-apply.
func TestRegisterSkipsDestructivePathWhenAlreadyRegistered(t *testing.T) {
	tree := t.TempDir()
	marker := filepath.Join(tree, ".scion", "project-id")
	if err := os.MkdirAll(filepath.Dir(marker), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte("real\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := scionOKRunner()
	app := helloApp(tree)
	app.Workers = []config.Worker{{Name: "worker", Dir: "workers/worker"}}
	var removeJailCalls, removeConfigCalls, registeredCalls []string
	deps := Deps{
		JailMount: "/lever",
		Scion:     hubScion(f, app),
		RemoveProjectMarker: func(_ context.Context, jailPath string) error {
			removeJailCalls = append(removeJailCalls, jailPath)
			return nil
		},
		RemoveScionProjectConfigs: func(_ context.Context, wp string) error {
			removeConfigCalls = append(removeConfigCalls, wp)
			return nil
		},
		ScionProjectRegistered: func(_ context.Context, wp string) (bool, error) {
			registeredCalls = append(registeredCalls, wp)
			return true, nil
		},
	}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(registeredCalls) != 1 || registeredCalls[0] != "/lever" {
		t.Fatalf("ScionProjectRegistered calls = %+v, want [/lever]", registeredCalls)
	}
	if len(removeJailCalls) != 0 {
		t.Errorf("RemoveProjectMarker should not be called when already registered; got %+v", removeJailCalls)
	}
	if len(removeConfigCalls) != 0 {
		t.Errorf("RemoveScionProjectConfigs should not be called when already registered; got %+v", removeConfigCalls)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("real marker must survive when already registered, stat err=%v", err)
	}
	for _, c := range f.Calls {
		j := strings.Join(c.Args, " ")
		if strings.Contains(j, "init --non-interactive") || strings.Contains(j, "hub link") {
			t.Errorf("scion init/hub-link must not run when already registered; call=%+v", c)
		}
	}
}

// TestRegisterStripsSharedDirsOnBothPaths: scion mounts the default
// `scratchpad` shared dir read-write into every agent of a project, so
// register-project must strip it on both the already-registered and the
// re-init path, or the manager and workers share a writable directory.
func TestRegisterStripsSharedDirsOnBothPaths(t *testing.T) {
	for _, tc := range []struct {
		name       string
		registered bool
	}{
		{"already registered", true},
		{"fresh registration", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := t.TempDir()
			f := scionOKRunner()
			app := helloApp(tree)
			var stripCalls []string
			deps := Deps{
				JailMount: "/lever",
				Scion:     hubScion(f, app),
				ScionProjectRegistered: func(context.Context, string) (bool, error) {
					return tc.registered, nil
				},
				StripProjectSharedDirs: func(_ context.Context, project string) error {
					stripCalls = append(stripCalls, project)
					return nil
				},
			}
			if err := runApply(app, deps); err != nil {
				t.Fatalf("Run: %v", err)
			}
			// The hub knows the project by the workspace basename.
			if len(stripCalls) != 1 || stripCalls[0] != "lever" {
				t.Fatalf("StripProjectSharedDirs calls = %+v, want [lever]", stripCalls)
			}
		})
	}
}

// TestRegisterFailsWhenSharedDirStripFails: a strip failure (say a 403 from a
// PAT without project:update) must abort apply, not leave the manager and
// workers silently sharing a writable directory.
func TestRegisterFailsWhenSharedDirStripFails(t *testing.T) {
	tree := t.TempDir()
	f := scionOKRunner()
	app := helloApp(tree)
	deps := Deps{
		JailMount: "/lever",
		Scion:     hubScion(f, app),
		StripProjectSharedDirs: func(context.Context, string) error {
			return errForbidden
		},
	}
	testutil.WantErrIs(t, runApply(app, deps), errForbidden)
}

// TestRegisterRunsDestructivePathWhenNotRegistered: when ScionProjectRegistered
// reports false, the marker removal, RemoveScionProjectConfigs, init and hub
// link all run.
func TestRegisterRunsDestructivePathWhenNotRegistered(t *testing.T) {
	tree := t.TempDir()
	f := scionOKRunner()
	app := helloApp(tree)
	var removeJailCalls, removeConfigCalls []string
	deps := Deps{
		JailMount: "/lever",
		Scion:     hubScion(f, app),
		RemoveProjectMarker: func(_ context.Context, jailPath string) error {
			removeJailCalls = append(removeJailCalls, jailPath)
			return nil
		},
		RemoveScionProjectConfigs: func(_ context.Context, wp string) error {
			removeConfigCalls = append(removeConfigCalls, wp)
			return nil
		},
		ScionProjectRegistered: func(_ context.Context, wp string) (bool, error) {
			return false, nil
		},
	}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(removeJailCalls) != 1 || removeJailCalls[0] != "/lever" {
		t.Fatalf("RemoveProjectMarker calls = %+v, want exactly one call with \"/lever\"", removeJailCalls)
	}
	if len(removeConfigCalls) != 1 || removeConfigCalls[0] != "/lever" {
		t.Fatalf("RemoveScionProjectConfigs calls = %+v, want exactly one call with \"/lever\"", removeConfigCalls)
	}
	sawInit, sawHubLink := sawScionCall(f, "init --non-interactive"), sawScionCall(f, "hub link")
	if !sawInit || !sawHubLink {
		t.Fatalf("scion init and hub link must both run when not registered; init=%v hublink=%v", sawInit, sawHubLink)
	}
}

// TestRegisterRefusedReregisterRemovesNothing: a RefuseReregister refusal
// fails the step before the marker or any registration is removed and before
// scion init runs.
func TestRegisterRefusedReregisterRemovesNothing(t *testing.T) {
	tree := t.TempDir()
	f := scionOKRunner()
	app := helloApp(tree)
	var removed, asked []string
	deps := Deps{
		JailMount: "/lever",
		Scion:     hubScion(f, app),
		RemoveProjectMarker: func(_ context.Context, jp string) error {
			removed = append(removed, "marker "+jp)
			return nil
		},
		RemoveScionProjectConfigs: func(_ context.Context, wp string) error {
			removed = append(removed, "configs "+wp)
			return nil
		},
		ScionProjectRegistered: func(context.Context, string) (bool, error) { return false, nil },
		RefuseReregister: func(_ context.Context, jp string) error {
			asked = append(asked, jp)
			return errors.New("the marker names another project")
		},
	}
	err := runApply(app, deps)
	if err == nil || !strings.Contains(err.Error(), "register-project: the marker names another project") {
		t.Fatalf("Run = %v, want the refusal", err)
	}
	if len(asked) != 1 || asked[0] != "/lever" {
		t.Fatalf("RefuseReregister calls = %q", asked)
	}
	if len(removed) != 0 || sawScionCall(f, "init --non-interactive") {
		t.Fatalf("SECURITY: a refused re-register went ahead: removed=%q init=%v", removed, sawScionCall(f, "init --non-interactive"))
	}
}

// A sound registration never asks.
func TestRegisterSoundRegistrationSkipsRefuseReregister(t *testing.T) {
	tree := t.TempDir()
	f := scionOKRunner()
	app := helloApp(tree)
	deps := Deps{
		JailMount:              "/lever",
		Scion:                  hubScion(f, app),
		ScionProjectRegistered: func(context.Context, string) (bool, error) { return true, nil },
		RefuseReregister: func(context.Context, string) error {
			t.Fatal("RefuseReregister ran for a sound registration")
			return nil
		},
	}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

// TestRegisterFallsThroughToDestructivePathOnObserveError: an error from
// ScionProjectRegistered is not fatal; it takes the destructive path like a
// false result.
func TestRegisterFallsThroughToDestructivePathOnObserveError(t *testing.T) {
	tree := t.TempDir()
	f := scionOKRunner()
	app := helloApp(tree)
	var removeConfigCalls []string
	deps := Deps{
		JailMount: "/lever",
		Scion:     hubScion(f, app),
		RemoveScionProjectConfigs: func(_ context.Context, wp string) error {
			removeConfigCalls = append(removeConfigCalls, wp)
			return nil
		},
		// ok=true alongside an error: the error, not ok, must govern.
		ScionProjectRegistered: func(_ context.Context, wp string) (bool, error) {
			return true, fmt.Errorf("boom: guest unreachable")
		},
	}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run: %v (an observe error must fail OPEN to the destructive path, not fail the apply)", err)
	}
	if len(removeConfigCalls) != 1 {
		t.Fatalf("observe error must fall through to the destructive path; RemoveScionProjectConfigs calls = %+v", removeConfigCalls)
	}
	if !sawScionCall(f, "init --non-interactive") {
		t.Fatal("scion init should still run when the observe read errors")
	}
}

func TestRegisterToleratesNilScionProjectRegistered(t *testing.T) {
	tree := t.TempDir()
	f := scionOKRunner()
	app := helloApp(tree)
	deps := Deps{
		JailMount: "/lever",
		Scion:     hubScion(f, app),
	}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !sawScionCall(f, "init --non-interactive") {
		t.Fatal("scion init should still run when ScionProjectRegistered is nil")
	}
}

// TestRegisterUsesJailPaths: only the instance tree is registered, by its
// jail path; workers get no registration of their own.
func TestRegisterUsesJailPaths(t *testing.T) {
	tree := t.TempDir()
	f := scionOKRunner()
	app := helloApp(tree)
	app.Workers = []config.Worker{{Name: "worker", Dir: "workers/worker"}}
	deps := Deps{
		JailMount: "/lever",
		Scion:     hubScion(f, app),
	}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}
	var managerInit bool
	var initCalls int
	for _, c := range f.Calls {
		j := strings.Join(c.Args, " ")
		if strings.Contains(j, "init --non-interactive") {
			initCalls++
			if c.Dir != "/lever" {
				t.Errorf("init call used dir %q, want exactly /lever", c.Dir)
			}
			managerInit = true
		}
		if strings.Contains(j, "hub link") && c.Dir != "/lever" {
			t.Errorf("hub link call used dir %q, want /lever", c.Dir)
		}
	}
	if !managerInit {
		t.Errorf("project init not run with dir /lever")
	}
	if initCalls != 1 {
		t.Errorf("init calls = %d, want exactly 1 (single register-project step)", initCalls)
	}
}

// TestSingleProjectRegisterRunsOnceAcrossTwoWorkers: two workers are needed
// to tell one registration per instance from one per worker. Exactly one
// register-project step runs, against the instance jail path "/lever".
func TestSingleProjectRegisterRunsOnceAcrossTwoWorkers(t *testing.T) {
	tree := t.TempDir()
	f := scionOKRunner()
	app := &config.App{
		Name: "hello", Backend: "orbstack", Tree: tree,
		Manager: config.Manager{Image: "img"},
		Workers: []config.Worker{
			{Name: "a", Dir: "workers/a"},
			{Name: "b", Dir: "workers/b"},
		},
	}

	var regSteps []Step
	for _, s := range Plan(app, PlanOpts{}) {
		if s.Kind == "register-project" {
			regSteps = append(regSteps, s)
		}
	}
	if len(regSteps) != 1 {
		t.Fatalf("register-project steps = %+v, want exactly 1 (2 workers configured)", regSteps)
	}
	if regSteps[0].Target != tree {
		t.Fatalf("register-project target = %q, want the instance tree %q", regSteps[0].Target, tree)
	}

	var registeredCalls []string
	deps := Deps{
		JailMount: "/lever",
		Scion:     hubScion(f, app),
		ScionProjectRegistered: func(_ context.Context, wp string) (bool, error) {
			registeredCalls = append(registeredCalls, wp)
			return false, nil // force the destructive path
		},
	}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if len(registeredCalls) != 1 || registeredCalls[0] != "/lever" {
		t.Fatalf("ScionProjectRegistered calls = %+v, want exactly [\"/lever\"] (once, not per worker)", registeredCalls)
	}

	var initCalls, hubLinkCalls []string
	for _, c := range f.Calls {
		j := strings.Join(c.Args, " ")
		if strings.Contains(j, "init --non-interactive") {
			initCalls = append(initCalls, c.Dir)
		}
		if strings.Contains(j, "hub link") {
			hubLinkCalls = append(hubLinkCalls, c.Dir)
		}
	}
	if len(initCalls) != 1 || initCalls[0] != "/lever" {
		t.Fatalf("scion init calls = %+v, want exactly one at /lever (the OLD per-worker model would show 3 for 2 workers + manager)", initCalls)
	}
	if len(hubLinkCalls) != 1 || hubLinkCalls[0] != "/lever" {
		t.Fatalf("scion hub link calls = %+v, want exactly one at /lever", hubLinkCalls)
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

// TestRegisterRepairsHubEndpointOnTheSkipPath: a project linked against a
// hub on another port keeps that stale endpoint on the skip path, and bare
// scion verbs such as `lever attach` then dial it.
func TestRegisterRepairsHubEndpointOnTheSkipPath(t *testing.T) {
	tree := t.TempDir()
	if err := os.WriteFile(filepath.Join(tree, ".scion"), []byte("project-id: real\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := scionOKRunner()
	app := helloApp(tree)
	var repaired []string
	deps := Deps{
		JailMount:              "/lever",
		Scion:                  hubScion(f, app),
		ScionProjectRegistered: func(context.Context, string) (bool, error) { return true, nil },
		RepairScionHubEndpoint: func(_ context.Context, wp string) error {
			repaired = append(repaired, wp)
			return nil
		},
	}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(repaired) != 1 || repaired[0] != "/lever" {
		t.Fatalf("RepairScionHubEndpoint calls = %+v, want [/lever]", repaired)
	}
}

// The provider link runs on the register paths, for the tree's jail path,
// and its failure stops the bring-up before any agent starts.
func TestRegisterLinksAProviderBeforeSettling(t *testing.T) {
	for _, fail := range []bool{false, true} {
		tree := t.TempDir()
		if err := os.WriteFile(filepath.Join(tree, ".scion"), []byte("project-id: real\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		f := scionOKRunner()
		app := helloApp(tree)
		stripped := 0
		var asked []string
		alr := &agentLifecycleRunner{FakeRunner: f, slug: app.Name}
		fm := newFakeManager(app.Name, "")
		deps := Deps{
			ManagerVerbs:           fm,
			JailMount:              "/lever",
			Scion:                  scion.New(alr, scion.Options{HubEndpoint: testHubEndpoint}),
			ScionProjectRegistered: func(context.Context, string) (bool, error) { return true, nil },
			EnsureProjectProvider: func(_ context.Context, jp string) error {
				asked = append(asked, jp)
				if fail {
					return errors.New("no runtime broker")
				}
				return nil
			},
			StripProjectSharedDirs: func(context.Context, string) error { stripped++; return nil },
		}
		err := runApply(app, deps)
		if (err != nil) != fail {
			t.Fatalf("fail=%v: Run = %v", fail, err)
		}
		if len(asked) != 1 || asked[0] != "/lever" {
			t.Fatalf("fail=%v: EnsureProjectProvider asked for %v, want [/lever]", fail, asked)
		}
		if fail && (stripped != 0 || fm.called() != "") {
			t.Fatalf("after a failed provider link: strip=%d manager verbs %q", stripped, fm.called())
		}
	}
}

// A repair that cannot run must fail the bring-up rather than leave the project
// pointing at a hub that no longer exists.
func TestRegisterFailsWhenHubEndpointRepairFails(t *testing.T) {
	tree := t.TempDir()
	if err := os.WriteFile(filepath.Join(tree, ".scion"), []byte("project-id: real\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := scionOKRunner()
	app := helloApp(tree)
	deps := Deps{
		JailMount:              "/lever",
		Scion:                  hubScion(f, app),
		ScionProjectRegistered: func(context.Context, string) (bool, error) { return true, nil },
		RepairScionHubEndpoint: func(context.Context, string) error {
			return fmt.Errorf("guest unreachable")
		},
	}
	if err := runApply(app, deps); err == nil {
		t.Fatal("a failed endpoint repair must fail the bring-up")
	}
}

// TestScionServerWaitsForTheBroker: a just-started hub registers its runtime
// broker only after it serves, so the step waits for it before
// register-project's hub link: a hard wait after a start, a soft look on a
// kept hub. Each happens once, in the scion-server step.
func TestScionServerWaitsForTheBroker(t *testing.T) {
	for _, kept := range []bool{false, true} {
		f := scionOKRunner()
		app := &config.App{Name: "hello", Backend: "orbstack", Tree: t.TempDir(),
			Manager: config.Manager{Image: "img"},
			Remote:  config.Remote{Enabled: true, BaseURL: "https://mac.tail.ts.net"}}
		if kept {
			keptHub(f, app)
		}
		var events []string
		deps := Deps{
			Scion:      hubScion(f, app),
			HubAuthEnv: testHubAuthEnv(),
			BrokerOnline: func(context.Context) (bool, string, error) {
				events = append(events, "hard")
				return true, "", nil
			},
			WaitBrokerReady: func(_ context.Context, project string) (bool, error) {
				events = append(events, "soft "+project)
				// A kept hub's broker is only looked at: not online is no failure.
				return false, nil
			},
			EnsureProjectProvider: func(context.Context, string) error {
				events = append(events, "link")
				return nil
			},
		}
		if err := runApply(app, deps); err != nil {
			t.Fatalf("kept=%v: Run: %v", kept, err)
		}
		first := "hard"
		if kept {
			first = "soft global"
		}
		if len(events) < 2 || events[0] != first || slices.Index(events[1:], first) >= 0 || events[1] != "link" {
			t.Errorf("kept=%v: events = %q, want one %q first, before register-project's link", kept, events, first)
		}
	}
}

// flakyHubLinkRunner fails the first fails `scion hub link` calls with
// errText and passes everything else to inner.
type flakyHubLinkRunner struct {
	inner   *agentLifecycleRunner
	fails   int
	errText string
	links   int
}

func (r *flakyHubLinkRunner) RunStdin(ctx context.Context, stdin io.Reader, env map[string]string, name string, args ...string) (proc.Result, error) {
	return r.inner.RunStdin(ctx, stdin, env, name, args...)
}

func (r *flakyHubLinkRunner) RunIn(ctx context.Context, dir string, env map[string]string, name string, args ...string) (proc.Result, error) {
	if name == "scion" && len(args) >= 2 && args[0] == "hub" && args[1] == "link" {
		r.links++
		if r.links <= r.fails {
			return proc.Result{Code: 1, Stderr: r.errText}, fmt.Errorf("exit status 1: %s", r.errText)
		}
	}
	return r.inner.RunIn(ctx, dir, env, name, args...)
}

func (r *flakyHubLinkRunner) Run(ctx context.Context, env map[string]string, name string, args ...string) (proc.Result, error) {
	return r.RunIn(ctx, "", env, name, args...)
}

// TestHubLinkRetriesNoRuntimeBroker: register-project's hub link
// retries a 422 no_runtime_broker a bounded number of times, logging each
// retry, and fails at once on any other error.
func TestHubLinkRetriesNoRuntimeBroker(t *testing.T) {
	old := hubLinkRetryDelays
	hubLinkRetryDelays = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	t.Cleanup(func() { hubLinkRetryDelays = old })
	const brokerErr = `failed to register agent 'hello': 422 no_runtime_broker: No runtime brokers available for this project`
	for _, tc := range []struct {
		name      string
		fails     int
		errText   string
		wantErr   bool
		wantLinks int
	}{
		{"succeeds after two 422s", 2, brokerErr, false, 3},
		{"gives up after three retries", 9, brokerErr, true, 4},
		{"other error is not retried", 9, "not authenticated to Hub", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := scionOKRunner()
			app := helloApp(t.TempDir())
			runner := &flakyHubLinkRunner{inner: &agentLifecycleRunner{FakeRunner: f, slug: app.Name}, fails: tc.fails, errText: tc.errText}
			var sink logSink
			deps := Deps{
				JailMount: "/lever",
				Scion:     scion.New(runner, scion.Options{HubEndpoint: testHubEndpoint}),
				Log:       sink.logf,
			}
			err := runApply(app, deps)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if runner.links != tc.wantLinks {
				t.Errorf("hub link calls = %d, want %d", runner.links, tc.wantLinks)
			}
			retries := 0
			for _, l := range sink.lines {
				if strings.Contains(l, "retrying the hub link") {
					retries++
				}
			}
			if retries != tc.wantLinks-1 {
				t.Errorf("retry log lines = %d, want %d", retries, tc.wantLinks-1)
			}
		})
	}
}

// TestScionServerConvergesTelemetryWithoutRestarting: the telemetry edit runs
// before the hub starts, a failure fails the apply, and a change is only
// logged; it never restarts a running hub, which would drop every agent's
// connection.
func TestScionServerConvergesTelemetryWithoutRestarting(t *testing.T) {
	run := func(t *testing.T, changed bool, ensureErr error) (calls []proc.Call, logs []string, ensured int, err error) {
		t.Helper()
		f := scionOKRunner()
		app := &config.App{Name: "hello", Backend: "orbstack", Tree: t.TempDir(),
			Manager: config.Manager{Image: "img"}}
		deps := Deps{
			Scion: hubScion(f, app),
			EnsureScionTelemetry: func(context.Context) (bool, error) {
				ensured++
				for _, c := range f.Calls {
					if c.Name == "scion" && len(c.Args) >= 2 && c.Args[0] == "server" && c.Args[1] == "start" {
						t.Error("telemetry converged after the hub started — a first bring-up would start it on scion's default")
					}
				}
				return changed, ensureErr
			},
			Log: func(format string, a ...any) { logs = append(logs, fmt.Sprintf(format, a...)) },
		}
		err = runApply(app, deps)
		return f.Calls, logs, ensured, err
	}
	stopped := func(calls []proc.Call) bool {
		for _, c := range calls {
			if c.Name == "scion" && len(c.Args) >= 2 && c.Args[0] == "server" && c.Args[1] == "stop" {
				return true
			}
		}
		return false
	}
	mentions := func(logs []string) bool {
		for _, l := range logs {
			if strings.Contains(l, "telemetry") && strings.Contains(l, "lever stop && lever up") {
				return true
			}
		}
		return false
	}

	calls, logs, ensured, err := run(t, false, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if ensured != 1 {
		t.Fatalf("EnsureScionTelemetry called %d times, want 1", ensured)
	}
	if stopped(calls) || mentions(logs) {
		t.Fatalf("a converged telemetry block restarted the hub or logged a change: logs=%q", logs)
	}

	calls, logs, _, err = run(t, true, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if stopped(calls) {
		t.Fatal("a telemetry change restarted the hub — lever must not bounce a running hub for it")
	}
	if !mentions(logs) {
		t.Fatalf("a telemetry change did not tell the operator how to apply it: %q", logs)
	}

	if _, _, _, err := run(t, false, errors.New("guest unreachable")); err == nil {
		t.Fatal("EnsureScionTelemetry's failure did not fail the apply")
	}
}

// TestRemoteOffBrokerOnlyDoesNotDriveScion: a BrokerOnly plan need not have a
// scion binary, so converging remote access off must not touch the hub.
func TestRemoteOffBrokerOnlyDoesNotDriveScion(t *testing.T) {
	f := scionOKRunner()
	app := &config.App{Name: "hello", Backend: "orbstack", Tree: t.TempDir(),
		Manager: config.Manager{Image: "img"}}
	stopped := 0
	deps := Deps{
		Scion:           hubScion(f, app),
		StopRemoteProxy: func(context.Context) error { stopped++; return nil },
	}
	if err := Run(context.Background(), app, fillDeps(deps), PlanOpts{BrokerOnly: true}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if stopped != 1 {
		t.Fatalf("StopRemoteProxy called %d times, want 1", stopped)
	}
	if len(f.Calls) != 0 {
		t.Fatalf("the broker-only plan drove scion or the guest: %+v", f.Calls)
	}
}

// stoppedHubRunner answers `scion server stop` the way scion does when nothing
// is running.
type stoppedHubRunner struct {
	inner *agentLifecycleRunner
}

func (r *stoppedHubRunner) RunStdin(ctx context.Context, stdin io.Reader, env map[string]string, name string, args ...string) (proc.Result, error) {
	return r.inner.RunStdin(ctx, stdin, env, name, args...)
}

func (r *stoppedHubRunner) RunIn(ctx context.Context, dir string, env map[string]string, name string, args ...string) (proc.Result, error) {
	if name == "scion" && len(args) >= 2 && args[0] == "server" && args[1] == "stop" {
		r.inner.FakeRunner.Calls = append(r.inner.FakeRunner.Calls, proc.Call{Name: name, Args: args, Env: env, Dir: dir})
		return proc.Result{Code: 1, Stderr: "Error: server daemon is not running"}, fmt.Errorf("exit status 1")
	}
	return r.inner.RunIn(ctx, dir, env, name, args...)
}

func (r *stoppedHubRunner) Run(ctx context.Context, env map[string]string, name string, args ...string) (proc.Result, error) {
	return r.RunIn(ctx, "", env, name, args...)
}

// TestScionServerRestartsAHubThatIsAlreadyStopped: `scion server stop` exits
// non-zero with "server daemon is not running" on a hub that is already down,
// so a restart must treat that as a no-op and then start.
func TestScionServerRestartsAHubThatIsAlreadyStopped(t *testing.T) {
	f := scionOKRunner()
	app := &config.App{Name: "hello", Backend: "orbstack", Tree: t.TempDir(),
		Manager: config.Manager{Image: "img"},
		Remote:  config.Remote{Enabled: true, BaseURL: "https://mac.tail.ts.net"}}
	runner := &stoppedHubRunner{inner: &agentLifecycleRunner{FakeRunner: f, slug: app.Name}}
	// A running hub whose guest key file changed: the restart's stop meets a
	// daemon that already went away.
	scriptRunningHub(f, runningHubOut(42, matchingHubArgv(app), testHubAuthEnv()))
	deps := Deps{
		Scion:         scion.New(runner, scion.Options{HubEndpoint: testHubEndpoint}),
		HubAuthEnv:    testHubAuthEnv(),
		EnsureHubAuth: func(context.Context) (string, error) { return "/etc/lever/hub-auth.pub", nil },
	}

	if err := runApply(app, deps); err != nil {
		t.Fatalf("apply failed on a hub that was already stopped: %v", err)
	}
	var stopped, started bool
	for _, c := range f.Calls {
		if c.Name != "scion" || len(c.Args) < 2 || c.Args[0] != "server" {
			continue
		}
		switch c.Args[1] {
		case "stop":
			stopped = true
		case "start":
			started = true
			if !stopped {
				t.Fatal("the hub was started before the restart's stop leg ran")
			}
		}
	}
	if !stopped || !started {
		t.Fatalf("stop=%v start=%v, want the restart to stop (tolerantly) and then start", stopped, started)
	}
}

// TestRunRefusesIncompleteDeps: a nil required collaborator fails Run by name
// before any step runs.
func TestRunRefusesIncompleteDeps(t *testing.T) {
	app, f := newObserveFirstApp(t)
	deps := fillDeps(Deps{Scion: scion.New(f, scion.Options{})})
	deps.ManagerVerbs = nil
	err := Run(context.Background(), app, deps, PlanOpts{})
	if err == nil || err.Error() != "apply: Deps.ManagerVerbs is not set" {
		t.Fatalf("err = %v, want the missing field named", err)
	}
	if len(f.Calls) != 0 {
		t.Fatalf("no step may run before the check: %d calls", len(f.Calls))
	}
	for _, field := range []string{"ManagerRecord", "StageManagerTicket"} {
		d := fillDeps(Deps{Scion: scion.New(f, scion.Options{})})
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
	if err := fillDeps(Deps{Scion: scion.New(f, scion.Options{})}).check(PlanOpts{}); err != nil {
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
	d := fillDeps(Deps{Scion: scion.New(proc.NewFakeRunner(), scion.Options{})})
	d.LoadImageTar = nil
	testutil.WantErrContaining(t, d.check(PlanOpts{}), "LoadImageTar")
	d = fillDeps(Deps{Scion: scion.New(proc.NewFakeRunner(), scion.Options{})})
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
	for _, ok := range []string{"lever.local/x:arm64", "x:arm64", "docker.io/x:arm64", "lever.local/other:1", "scionlocal/mgr:arm64"} {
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

// TestRegisterEnsuresTheAgentRoleCeilingOnBothPaths: the ceiling is a
// project setting the hub enforces at agent create, so it must be written on
// both the already-registered and the re-init path.
func TestRegisterEnsuresTheAgentRoleCeilingOnBothPaths(t *testing.T) {
	for _, tc := range []struct {
		name       string
		registered bool
	}{
		{"already registered", true},
		{"fresh registration", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := t.TempDir()
			f := scionOKRunner()
			app := helloApp(tree)
			var calls []string
			deps := Deps{
				JailMount: "/lever",
				Scion:     hubScion(f, app),
				ScionProjectRegistered: func(context.Context, string) (bool, error) {
					return tc.registered, nil
				},
				EnsureAgentRoleCeiling: func(_ context.Context, project string) error {
					calls = append(calls, project)
					return nil
				},
			}
			if err := runApply(app, deps); err != nil {
				t.Fatalf("Run: %v", err)
			}
			if len(calls) != 1 || calls[0] != "lever" {
				t.Fatalf("EnsureAgentRoleCeiling calls = %+v, want [lever]", calls)
			}
		})
	}
}

// A ceiling the hub refused is a bring-up failure, or lever's own --role
// stamp would be the only role bound while the operator believes the hub
// enforces one too.
func TestRegisterFailsWhenTheCeilingFails(t *testing.T) {
	tree := t.TempDir()
	f := scionOKRunner()
	app := helloApp(tree)
	deps := Deps{
		JailMount: "/lever",
		Scion:     hubScion(f, app),
		EnsureAgentRoleCeiling: func(context.Context, string) error {
			return errForbidden
		},
	}
	testutil.WantErrIs(t, runApply(app, deps), errForbidden)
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

// TestRegisterPinsTheHubProjectBeforeTheLink: the re-init generates a new
// local project ID, and a hub link under the controller PAT refuses an ID the
// hub does not know (it cannot register a project), so the hub's record of the
// project is pinned in the tree's settings first. A name two hub projects
// share fails before the link rather than guess.
func TestRegisterPinsTheHubProjectBeforeTheLink(t *testing.T) {
	for _, tc := range []struct {
		name, projects string
		wantPin        string
		wantErr        bool
	}{
		{"hub knows the project", `[{"id": "hub-id-1", "name": "lever"}, {"id": "x", "name": "other"}]`, "hub-id-1", false},
		{"hub has no record yet", `[{"id": "x", "name": "other"}]`, "", false},
		{"two projects of that name", `[{"id": "a", "name": "lever"}, {"id": "b", "name": "lever"}]`, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := scionOKRunner()
			f.Script("scion hub projects", proc.Result{Stdout: tc.projects})
			app := helloApp(t.TempDir())
			err := runApply(app, Deps{JailMount: "/lever", Scion: hubScion(f, app)})
			if (err != nil) != tc.wantErr {
				t.Fatalf("Run err = %v, wantErr %v", err, tc.wantErr)
			}
			pin := f.CallIndex(proc.ArgvPrefix("scion", "config", "set", "--non-interactive", "hub.projectId"))
			link := f.CallIndex(proc.ArgvPrefix("scion", "hub", "link"))
			switch {
			case tc.wantErr:
				testutil.WantErrContaining(t, err, "will not guess")
				if pin >= 0 || link >= 0 {
					t.Fatalf("pin at %d, link at %d; want neither after a failed lookup", pin, link)
				}
			case tc.wantPin == "":
				if pin >= 0 || link < 0 {
					t.Fatalf("pin at %d, link at %d; want no pin and the link", pin, link)
				}
			default:
				if pin < 0 || link < 0 || pin > link {
					t.Fatalf("pin at %d, link at %d; want the pin before the link", pin, link)
				}
				c := f.Calls[pin]
				if c.Args[len(c.Args)-1] != tc.wantPin || c.Dir != "/lever" {
					t.Fatalf("pin call %+v, want hub.projectId %s set in /lever", c, tc.wantPin)
				}
			}
		})
	}
}

// start-manager asks ClearScionConfigLatch first, and its refusal fails the
// step before the manager is touched.
func TestStartManagerClearsScionConfigLatchFirst(t *testing.T) {
	for _, refuse := range []bool{false, true} {
		tree := t.TempDir()
		f := scionOKRunner()
		app := helloApp(tree)
		var asked []string
		fm := newFakeManager(app.Name, "")
		deps := Deps{
			JailMount:    "/lever",
			Scion:        hubScion(f, app),
			ManagerVerbs: fm,
			ClearScionConfigLatch: func(_ context.Context, jp string) error {
				asked = append(asked, jp)
				if refuse {
					return errors.New("the tree's .scion holds settings.yaml")
				}
				return nil
			},
		}
		err := runApply(app, deps)
		if len(asked) != 1 || asked[0] != "/lever" {
			t.Fatalf("refuse=%v: ClearScionConfigLatch calls = %q", refuse, asked)
		}
		if !refuse {
			if err != nil || fm.called() == "" {
				t.Fatalf("Run: %v, manager verbs %q", err, fm.called())
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "holds settings.yaml") {
			t.Fatalf("Run = %v, want the refusal", err)
		}
		if fm.called() != "" {
			t.Fatalf("the manager step went on past the refusal: %q", fm.called())
		}
	}
}
