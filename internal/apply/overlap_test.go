package apply

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/progress"
	"github.com/stevegeek/lever/internal/scion"
	"github.com/stevegeek/lever/internal/testutil"
)

// overlapTimeout bounds a test's wait for the other side of an overlap, so a
// run that is not concurrent fails instead of hanging.
const overlapTimeout = 5 * time.Second

var testImage = helloApp("").ManagerImage()

// idleTicker's stop closes the channel, as a real one does.
func idleTicker(time.Duration) (<-chan time.Time, func()) {
	ch := make(chan time.Time)
	var once sync.Once
	return ch, func() { once.Do(func() { close(ch) }) }
}

func runWithProgress(t *testing.T, deps Deps) (string, error) {
	t.Helper()
	return runWithProgressCtx(context.Background(), t, deps, &syncOut{})
}

type syncOut struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (o *syncOut) Write(p []byte) (int, error) { o.mu.Lock(); defer o.mu.Unlock(); return o.b.Write(p) }
func (o *syncOut) String() string              { o.mu.Lock(); defer o.mu.Unlock(); return o.b.String() }

func (o *syncOut) waitFor(want string) bool {
	deadline := time.Now().Add(overlapTimeout)
	for time.Now().Before(deadline) {
		if strings.Contains(o.String(), want) {
			return true
		}
		time.Sleep(time.Millisecond)
	}
	return false
}

func runWithProgressCtx(ctx context.Context, t *testing.T, deps Deps, out *syncOut) (string, error) {
	t.Helper()
	app, f := newObserveFirstApp(t)
	if deps.Scion == nil {
		deps.Scion = scion.New(&agentLifecycleRunner{FakeRunner: f, slug: "hello"}, scion.Options{})
	}
	rep := progress.New(progress.Options{Mode: progress.ModePlain, Out: out, Ticker: idleTicker})
	err := Run(progress.With(ctx, rep), app, fillDeps(deps), PlanOpts{})
	rep.Finish(err)
	return out.String(), err
}

// setupHooks runs a hook before the fake scion's `init --machine`
// (init-machine) and its image_registry `config set` (config-registry): the
// foreground steps that run alongside the image lane. A hook's error fails
// the call.
type setupHooks struct {
	proc.Runner
	initMachine, configRegistry func(context.Context) error
}

func setupScion(t *testing.T, h *setupHooks) *scion.Client {
	t.Helper()
	_, f := newObserveFirstApp(t)
	h.Runner = &agentLifecycleRunner{FakeRunner: f, slug: "hello"}
	return scion.New(h, scion.Options{})
}

func (h *setupHooks) hook(name string, args []string) func(context.Context) error {
	switch {
	case name != "scion":
	case len(args) > 1 && args[0] == "init" && args[1] == "--machine":
		return h.initMachine
	case len(args) > 1 && args[0] == "config" && args[1] == "set" && slices.Contains(args, "image_registry"):
		return h.configRegistry
	}
	return nil
}

func (h *setupHooks) RunIn(ctx context.Context, dir string, env map[string]string, name string, args ...string) (proc.Result, error) {
	if fn := h.hook(name, args); fn != nil {
		if err := fn(ctx); err != nil {
			return proc.Result{Code: 1, Stderr: err.Error()}, err
		}
	}
	return h.Runner.RunIn(ctx, dir, env, name, args...)
}

func (h *setupHooks) Run(ctx context.Context, env map[string]string, name string, args ...string) (proc.Result, error) {
	return h.RunIn(ctx, "", env, name, args...)
}

func TestLoadImageRunsAlongsideTheMachineSetup(t *testing.T) {
	initRan := make(chan struct{})
	var loadSawInit atomic.Bool
	out, err := runWithProgress(t, Deps{
		Scion: setupScion(t, &setupHooks{initMachine: func(context.Context) error { close(initRan); return nil }}),
		LoadImage: func(ctx context.Context, _ string) error {
			select {
			case <-initRan:
				loadSawInit.Store(true)
				return nil
			case <-time.After(overlapTimeout):
				return errors.New("init-machine never ran while the image loaded")
			}
		},
	})
	if err != nil {
		t.Fatalf("Run: %v\n%s", err, out)
	}
	if !loadSawInit.Load() {
		t.Fatal("load-image did not overlap init-machine")
	}
	if !strings.Contains(out, "load-image "+testImage+" ... (alongside the next steps)") || !strings.Contains(out, "load-image "+testImage+" ok") {
		t.Fatalf("progress list:\n%s", out)
	}
}

// scion's server probes podman once as it starts; podman load holding the
// storage lock must not be what that probe meets.
func TestScionServerWaitsForTheImageLoad(t *testing.T) {
	var loaded, ok, started atomic.Bool
	_, err := runWithProgress(t, Deps{
		LoadImage: func(context.Context, string) error {
			time.Sleep(20 * time.Millisecond)
			loaded.Store(true)
			return nil
		},
		// scion-server's first call.
		EnsureScionTelemetry: func(context.Context) (bool, error) {
			started.Store(true)
			ok.Store(loaded.Load())
			return false, nil
		},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !started.Load() || !ok.Load() {
		t.Fatal("scion-server started before the image load finished")
	}
}

func TestImageLoadFailureStopsTheRunBeforeScionServer(t *testing.T) {
	var started atomic.Bool
	_, err := runWithProgress(t, Deps{
		LoadImage: func(context.Context, string) error {
			time.Sleep(20 * time.Millisecond)
			return errBoom
		},
		EnsureScionTelemetry: func(context.Context) (bool, error) {
			started.Store(true)
			return false, nil
		},
	})
	testutil.WantErrIs(t, err, errBoom)
	if !strings.Contains(err.Error(), "step load-image") {
		t.Fatalf("error does not name the failed step: %v", err)
	}
	if started.Load() {
		t.Fatal("scion-server started after the image load failed")
	}
}

// The hub kept running and its fake runtime broker never reports online, so
// start-manager makes its own runtime-broker wait and that call shows when
// it began.
func TestStartManagerWaitsForTheImagesAndTheBroker(t *testing.T) {
	var warmed, healthy atomic.Bool
	var mu sync.Mutex
	var ready []bool // per WaitBrokerReady call; start-manager's is the last
	_, f := newObserveFirstApp(t)
	keptHub(f, helloApp(""))
	_, err := runWithProgress(t, Deps{
		Scion:      scion.New(&agentLifecycleRunner{FakeRunner: f, slug: "hello"}, scion.Options{}),
		HubAuthEnv: testHubAuthEnv(),
		WarmImage: func(context.Context, string) error {
			time.Sleep(20 * time.Millisecond)
			warmed.Store(true)
			return nil
		},
		BrokerHealthy: func(context.Context) error {
			time.Sleep(20 * time.Millisecond)
			healthy.Store(true)
			return nil
		},
		WaitBrokerReady: func(context.Context, string) (bool, error) {
			mu.Lock()
			ready = append(ready, warmed.Load() && healthy.Load())
			mu.Unlock()
			return false, nil
		},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(ready) != 2 || !ready[1] {
		t.Fatalf("runtime-broker waits (lanes done at each) = %v; want two, start-manager's after the image warm-up and the broker health check", ready)
	}
}

// With the lanes running, the scion-server step's online answer still
// carries to start-manager (no lane step restarts the hub), so the runtime
// broker is asked about only once.
func TestRuntimeBrokerSeenOnlineSkipsStartManagersWait(t *testing.T) {
	var mu sync.Mutex
	var projects []string
	_, err := runWithProgress(t, Deps{
		WarmImage: func(context.Context, string) error {
			time.Sleep(20 * time.Millisecond)
			return nil
		},
		WaitBrokerReady: func(_ context.Context, project string) (bool, error) {
			mu.Lock()
			projects = append(projects, project)
			mu.Unlock()
			return true, nil
		},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(projects) != 0 {
		t.Fatalf("WaitBrokerReady calls = %q; want none after the scion-server step's hard wait", projects)
	}
}

func TestMintWaitsForTheBroker(t *testing.T) {
	var healthy, ok atomic.Bool
	_, err := runWithProgress(t, Deps{
		BrokerHealthy: func(context.Context) error {
			time.Sleep(20 * time.Millisecond)
			healthy.Store(true)
			return nil
		},
		MintManagerBootstrap: func(context.Context) (BootstrapMaterial, error) {
			ok.Store(healthy.Load())
			return BootstrapMaterial{Ticket: "t"}, nil
		},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !ok.Load() {
		t.Fatal("mint ran before the broker was healthy")
	}
}

func TestBackgroundFailureStopsTheRunAfterTheRunningStep(t *testing.T) {
	initStarted := make(chan struct{})
	var initDone, laterRan atomic.Bool
	out := &syncOut{}
	_, err := runWithProgressCtx(context.Background(), t, Deps{
		LoadImage: func(context.Context, string) error {
			select {
			case <-initStarted:
			case <-time.After(overlapTimeout):
			}
			return errBoom
		},
		Scion: setupScion(t, &setupHooks{
			initMachine: func(context.Context) error {
				close(initStarted)
				// The step in front ends only once the lane step is
				// listed as failed.
				out.waitFor(testImage + " FAILED")
				initDone.Store(true)
				return nil
			},
			configRegistry: func(context.Context) error {
				laterRan.Store(true)
				return nil
			},
		}),
	}, out)
	testutil.WantErrIs(t, err, errBoom)
	if !strings.Contains(err.Error(), "step load-image") {
		t.Fatalf("error does not name the failed step: %v", err)
	}
	if !initDone.Load() {
		t.Fatal("the running foreground step was not left to finish")
	}
	if laterRan.Load() {
		t.Fatal("a step after the background failure ran")
	}
	if got := out.String(); !strings.Contains(got, "load-image "+testImage+" FAILED") || !strings.Contains(got, "init-machine ok") {
		t.Fatalf("progress list:\n%s", got)
	}
}

// scion-server waits for the image lane; the broker lane failing during that
// wait stops the run before scion-server.
func TestLaneFailureStopsAStepWaitingForAnotherLane(t *testing.T) {
	imageRelease, registryDone := make(chan struct{}), make(chan struct{})
	var started atomic.Bool
	out := &syncOut{}
	_, err := runWithProgressCtx(context.Background(), t, Deps{
		LoadImage: func(context.Context, string) error {
			<-imageRelease
			return nil
		},
		// The step before scion-server: once it ran, scion-server is about
		// to wait for the image lane.
		Scion: setupScion(t, &setupHooks{configRegistry: func(context.Context) error {
			close(registryDone)
			return nil
		}}),
		BrokerHealthy: func(context.Context) error {
			<-registryDone
			time.Sleep(20 * time.Millisecond) // scion-server is waiting by now
			go func() {
				out.waitFor("broker-up FAILED")
				close(imageRelease)
			}()
			return errBoom
		},
		EnsureScionTelemetry: func(context.Context) (bool, error) {
			started.Store(true)
			return false, nil
		},
	}, out)
	testutil.WantErrIs(t, err, errBoom)
	if started.Load() {
		t.Fatal("scion-server ran after the broker lane failed")
	}
}

// The interrupt lands while scion-server waits for the image lane. The lane
// step then ends as stopped, which must not count as the lane finishing.
func TestInterruptListsLaneStepsAsStopped(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var started atomic.Bool
	out := &syncOut{}
	_, err := runWithProgressCtx(ctx, t, Deps{
		LoadImage: func(lctx context.Context, _ string) error {
			<-lctx.Done()
			return lctx.Err()
		},
		Scion: setupScion(t, &setupHooks{configRegistry: func(context.Context) error {
			cancel()
			return nil
		}}),
		EnsureScionTelemetry: func(context.Context) (bool, error) {
			started.Store(true)
			return false, nil
		},
	}, out)
	if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "load-image") {
		t.Fatalf("error: %v", err)
	}
	if started.Load() {
		t.Fatal("scion-server started after the interrupt")
	}
	got := out.String()
	if strings.Contains(got, testImage+" FAILED") || !strings.Contains(got, "stopped: the run was interrupted") {
		t.Fatalf("progress list:\n%s", got)
	}
}

func TestForegroundFailureStopsTheLanes(t *testing.T) {
	var cancelled atomic.Bool
	out, err := runWithProgress(t, Deps{
		LoadImage: func(ctx context.Context, _ string) error {
			select {
			case <-ctx.Done():
				cancelled.Store(true)
				return ctx.Err()
			case <-time.After(overlapTimeout):
				return nil
			}
		},
		Scion: setupScion(t, &setupHooks{initMachine: func(context.Context) error { return errBoom }}),
	})
	if err == nil || !strings.Contains(err.Error(), "step init-machine") || !strings.Contains(err.Error(), errBoom.Error()) {
		t.Fatalf("error: %v", err)
	}
	if strings.Contains(err.Error(), "load-image") || errors.Is(err, context.Canceled) {
		t.Fatalf("a stopped lane leaked into the error: %v", err)
	}
	if !cancelled.Load() {
		t.Fatal("the image load was not cancelled")
	}
	if !strings.Contains(out, "load-image "+testImage+" skipped") || !strings.Contains(out, "stopped: an earlier step failed") {
		t.Fatalf("progress list:\n%s", out)
	}
	if strings.Contains(out, "load-image "+testImage+" FAILED") {
		t.Fatalf("a stopped lane step listed as failed:\n%s", out)
	}
}

// The broker lane fails first, then the foreground step: both failures are
// in the error. The foreground waits for the broker step's FAILED line, which
// the lane prints only after it has recorded the failure. (Waiting for
// BrokerHealthy to return was not enough: the run's stop could then land
// before the lane recorded its failure, and the lane, seeing the stop,
// counted its own failure as stopped.)
func TestBothFailuresAreReported(t *testing.T) {
	identityStarted := make(chan struct{})
	errBroker := errors.New("broker did not become healthy")
	out := &syncOut{}
	_, err := runWithProgressCtx(context.Background(), t, Deps{
		BrokerHealthy: func(context.Context) error {
			<-identityStarted
			return errBroker
		},
		EnsureHubIdentity: func(context.Context) error {
			close(identityStarted)
			if !out.waitFor("broker-up FAILED") {
				t.Errorf("the broker step was never listed as failed:\n%s", out)
			}
			return errBoom
		},
	}, out)
	testutil.WantErrIs(t, err, errBoom)
	testutil.WantErrIs(t, err, errBroker)
	if !strings.Contains(err.Error(), "step broker-up") || !strings.Contains(err.Error(), "step hub-identity") {
		t.Fatalf("error: %v", err)
	}
}

func TestBrokerOnlyPlanMintsAfterTheBroker(t *testing.T) {
	app, f := newObserveFirstApp(t)
	var started, ok atomic.Bool
	d := fillDeps(Deps{
		Scion: hubScion(f, app),
		StartBroker: func(context.Context) error {
			time.Sleep(20 * time.Millisecond)
			started.Store(true)
			return nil
		},
		MintManagerBootstrap: func(context.Context) (BootstrapMaterial, error) {
			ok.Store(started.Load())
			return BootstrapMaterial{Ticket: "t"}, nil
		},
		// The broker-only VM has no scion to answer the role check.
		VerifyAgentRole: func(context.Context, string, string) error { return errors.New("no scion in the jail") },
	})
	if err := Run(context.Background(), app, d, PlanOpts{BrokerOnly: true}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !ok.Load() {
		t.Fatal("mint ran before the broker started")
	}
}
