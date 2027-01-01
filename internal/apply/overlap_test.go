package apply

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/progress"
	"github.com/stevegeek/lever/v2/internal/testutil"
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
	app, _ := newObserveFirstApp(t)
	rep := progress.New(progress.Options{Mode: progress.ModePlain, Out: out, Ticker: idleTicker})
	err := Run(progress.With(ctx, rep), app, fillDeps(deps), PlanOpts{})
	rep.Finish(err)
	return out.String(), err
}

func TestLoadImageRunsAlongsideTheMint(t *testing.T) {
	mintRan := make(chan struct{})
	var loadSawMint atomic.Bool
	out, err := runWithProgress(t, Deps{
		MintManagerBootstrap: func(context.Context) (BootstrapMaterial, error) {
			close(mintRan)
			return BootstrapMaterial{Ticket: "t"}, nil
		},
		LoadImage: func(ctx context.Context, _ string) error {
			select {
			case <-mintRan:
				loadSawMint.Store(true)
				return nil
			case <-time.After(overlapTimeout):
				return errors.New("mint-manager-bootstrap never ran while the image loaded")
			}
		},
	})
	if err != nil {
		t.Fatalf("Run: %v\n%s", err, out)
	}
	if !loadSawMint.Load() {
		t.Fatal("load-image did not overlap mint-manager-bootstrap")
	}
	if !strings.Contains(out, "load-image "+testImage+" ... (alongside the next steps)") || !strings.Contains(out, "load-image "+testImage+" ok") {
		t.Fatalf("progress list:\n%s", out)
	}
}

func TestImageLoadFailureStopsTheRunBeforeStartManager(t *testing.T) {
	fm := newFakeManager("hello", "")
	_, err := runWithProgress(t, Deps{
		ManagerVerbs: fm,
		LoadImage: func(context.Context, string) error {
			time.Sleep(20 * time.Millisecond)
			return errBoom
		},
	})
	testutil.WantErrIs(t, err, errBoom)
	if !strings.Contains(err.Error(), "step load-image") {
		t.Fatalf("error does not name the failed step: %v", err)
	}
	if got := fm.called(); got != "" {
		t.Fatalf("start-manager acted after the image load failed: %q", got)
	}
}

// start-manager waits for both lanes: the manager's image and the broker
// that enrols it.
func TestStartManagerWaitsForTheImagesAndTheBroker(t *testing.T) {
	var warmed, healthy atomic.Bool
	var ready atomic.Bool
	fm := newFakeManager("hello", "")
	fm.onList = func(*fakeManager) { ready.Store(warmed.Load() && healthy.Load()) }
	_, err := runWithProgress(t, Deps{
		ManagerVerbs: fm,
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
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !ready.Load() || fm.called() != "start()" {
		t.Fatalf("lanes done at start-manager's first look: %v; verbs %q", ready.Load(), fm.called())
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
	mintStarted := make(chan struct{})
	var mintDone atomic.Bool
	fm := newFakeManager("hello", "")
	out := &syncOut{}
	_, err := runWithProgressCtx(context.Background(), t, Deps{
		ManagerVerbs: fm,
		LoadImage: func(context.Context, string) error {
			select {
			case <-mintStarted:
			case <-time.After(overlapTimeout):
			}
			return errBoom
		},
		MintManagerBootstrap: func(context.Context) (BootstrapMaterial, error) {
			close(mintStarted)
			// The step in front ends only once the lane step is listed as
			// failed.
			out.waitFor(testImage + " FAILED")
			mintDone.Store(true)
			return BootstrapMaterial{Ticket: "t"}, nil
		},
	}, out)
	testutil.WantErrIs(t, err, errBoom)
	if !strings.Contains(err.Error(), "step load-image") {
		t.Fatalf("error does not name the failed step: %v", err)
	}
	if !mintDone.Load() {
		t.Fatal("the running foreground step was not left to finish")
	}
	if got := fm.called(); got != "" {
		t.Fatalf("a step after the background failure ran: %q", got)
	}
	if got := out.String(); !strings.Contains(got, "load-image "+testImage+" FAILED") || !strings.Contains(got, "mint-manager-bootstrap ok") {
		t.Fatalf("progress list:\n%s", got)
	}
}

// mint-manager-bootstrap waits for the broker lane; the image lane failing
// during that wait stops the run before the mint.
func TestLaneFailureStopsAStepWaitingForAnotherLane(t *testing.T) {
	var minted atomic.Bool
	out := &syncOut{}
	_, err := runWithProgressCtx(context.Background(), t, Deps{
		LoadImage: func(context.Context, string) error {
			time.Sleep(20 * time.Millisecond)
			return errBoom
		},
		BrokerHealthy: func(context.Context) error {
			if !out.waitFor("FAILED") {
				t.Errorf("the image step was never listed as failed:\n%s", out)
			}
			return nil
		},
		MintManagerBootstrap: func(context.Context) (BootstrapMaterial, error) {
			minted.Store(true)
			return BootstrapMaterial{Ticket: "t"}, nil
		},
	}, out)
	testutil.WantErrIs(t, err, errBoom)
	if minted.Load() {
		t.Fatal("mint-manager-bootstrap ran after the image lane failed")
	}
}

// The interrupt lands while the mint waits for the broker lane. The lane
// steps then end as stopped, which must not count as a lane finishing.
func TestInterruptListsLaneStepsAsStopped(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var minted atomic.Bool
	out := &syncOut{}
	_, err := runWithProgressCtx(ctx, t, Deps{
		LoadImage: func(lctx context.Context, _ string) error {
			<-lctx.Done()
			return lctx.Err()
		},
		BrokerHealthy: func(bctx context.Context) error {
			cancel()
			<-bctx.Done()
			return bctx.Err()
		},
		MintManagerBootstrap: func(context.Context) (BootstrapMaterial, error) {
			minted.Store(true)
			return BootstrapMaterial{Ticket: "t"}, nil
		},
	}, out)
	if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "load-image") {
		t.Fatalf("error: %v", err)
	}
	if minted.Load() {
		t.Fatal("the mint ran after the interrupt")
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
		MintManagerBootstrap: func(context.Context) (BootstrapMaterial, error) { return BootstrapMaterial{}, errBoom },
	})
	if err == nil || !strings.Contains(err.Error(), "step mint-manager-bootstrap") || !strings.Contains(err.Error(), errBoom.Error()) {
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

// The image lane fails first, then the foreground step: both failures are
// in the error. The foreground waits for the image step's FAILED line, which
// the lane prints only after it has recorded the failure.
func TestBothFailuresAreReported(t *testing.T) {
	mintStarted := make(chan struct{})
	errImage := errors.New("the image did not load")
	out := &syncOut{}
	_, err := runWithProgressCtx(context.Background(), t, Deps{
		LoadImage: func(context.Context, string) error {
			<-mintStarted
			return errImage
		},
		MintManagerBootstrap: func(context.Context) (BootstrapMaterial, error) {
			close(mintStarted)
			if !out.waitFor(testImage + " FAILED") {
				t.Errorf("the image step was never listed as failed:\n%s", out)
			}
			return BootstrapMaterial{}, errBoom
		},
	}, out)
	testutil.WantErrIs(t, err, errBoom)
	testutil.WantErrIs(t, err, errImage)
	if !strings.Contains(err.Error(), "step load-image") || !strings.Contains(err.Error(), "step mint-manager-bootstrap") {
		t.Fatalf("error: %v", err)
	}
}

func TestBrokerOnlyPlanMintsAfterTheBroker(t *testing.T) {
	app, _ := newObserveFirstApp(t)
	var started, ok atomic.Bool
	d := fillDeps(Deps{
		StartBroker: func(context.Context) error {
			time.Sleep(20 * time.Millisecond)
			started.Store(true)
			return nil
		},
		MintManagerBootstrap: func(context.Context) (BootstrapMaterial, error) {
			ok.Store(started.Load())
			return BootstrapMaterial{Ticket: "t"}, nil
		},
	})
	if err := Run(context.Background(), app, d, PlanOpts{BrokerOnly: true}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !ok.Load() {
		t.Fatal("mint ran before the broker started")
	}
}
