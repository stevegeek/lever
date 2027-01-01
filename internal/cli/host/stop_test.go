package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/apply"
	"github.com/stevegeek/lever/v2/internal/backend"
	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/brokerctl"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/hostledger"
	"github.com/stevegeek/lever/v2/internal/proc"
	"github.com/stevegeek/lever/v2/internal/state"
	"github.com/stevegeek/lever/v2/internal/testutil"
)

// fakeStopRuntime is the one runtime lever stop suspends on: every agent by
// name and phase, the manager's included.
type fakeStopRuntime struct {
	mu     sync.Mutex
	phases map[string]string
	fail   map[string]error
	calls  []string
	// onSuspend runs at each suspend.
	onSuspend func()
}

func newFakeStopRuntime(phases map[string]string) *fakeStopRuntime {
	return &fakeStopRuntime{phases: phases, fail: map[string]error{}}
}

func (f *fakeStopRuntime) List(context.Context, string) ([]agentrt.Agent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []agentrt.Agent
	for name, phase := range f.phases {
		out = append(out, agentrt.Agent{Slug: name, Phase: phase})
	}
	slices.SortFunc(out, func(a, b agentrt.Agent) int { return strings.Compare(a.Slug, b.Slug) })
	return out, nil
}

func (f *fakeStopRuntime) halt(verb, agent, phase string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, verb+" "+agent)
	if f.onSuspend != nil {
		f.onSuspend()
	}
	if err := f.fail[agent]; err != nil {
		return err
	}
	f.phases[agent] = phase
	return nil
}

func (f *fakeStopRuntime) Suspend(_ context.Context, agent, _ string) error {
	return f.halt("suspend", agent, agentrt.PhaseSuspended)
}
func (f *fakeStopRuntime) Stop(_ context.Context, agent, _ string) error {
	return f.halt("stop", agent, agentrt.PhaseStopped)
}

var errNotAtStop = errors.New("fake: lever stop makes no such change")

func (f *fakeStopRuntime) StartManager(context.Context, apply.ManagerSpec, string) error {
	return errNotAtStop
}
func (f *fakeStopRuntime) Reshape(context.Context, apply.ManagerSpec) error { return errNotAtStop }
func (f *fakeStopRuntime) Resume(context.Context, string, string) error     { return errNotAtStop }
func (f *fakeStopRuntime) ResumeTask(context.Context, string, string, string) error {
	return errNotAtStop
}
func (f *fakeStopRuntime) Delete(context.Context, string, string) error { return errNotAtStop }
func (f *fakeStopRuntime) LastExit(context.Context, string) (int, bool, error) {
	return 0, false, nil
}

func (f *fakeStopRuntime) callList() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, ",")
}

// useStopRuntime makes f the runtime lever stop finds.
func useStopRuntime(t *testing.T, f *fakeStopRuntime) {
	t.Helper()
	old := stopRuntime
	stopRuntime = func(backend.Backend, *config.App, state.State) (workerSuspender, apply.ManagerRuntime, error) {
		return f, f, nil
	}
	t.Cleanup(func() { stopRuntime = old })
}

// TestStopSuspendsManager: with a reachable jail, `lever stop` suspends the
// manager on podman before powering off: a suspended record resumes on its
// conversation. Nothing goes through the jail runner.
func TestStopSuspendsManager(t *testing.T) {
	dir := writeInstance(t, managerYAML)
	t.Chdir(dir)
	rt := newFakeStopRuntime(map[string]string{"demo": agentrt.PhaseRunning})
	useStopRuntime(t, rt)
	f := proc.NewFakeRunner()
	sb := &stubBackend{runner: f}
	root := stubRoot(sb)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"stop"})
	if err := root.Execute(); err != nil {
		t.Fatalf("stop: %v\n%s", err, out.String())
	}
	if !sb.stopped {
		t.Fatal("stop must call Backend.Stop")
	}
	if got := rt.callList(); got != "suspend demo" {
		t.Fatalf("calls = %q, want one suspend of the manager", got)
	}
	if len(f.Calls) != 0 {
		t.Fatalf("the jail was called: %+v", f.Calls)
	}
}

const twoWorkersYAML = scratchWorkerYAML + "  - name: idle\n    dir: workers/idle\n"

// TestStopSuspendsRunningWorkers: stop suspends the manager, then runs the
// worker pass on the same runtime: a running declared worker is suspended,
// a suspended one and an agent the config does not declare are left alone.
// A failed manager suspend only warns, unless the record reads suspended
// already. suspendRunningWorkers itself is
// TestSuspendRunningWorkersReportsInConfigOrder.
func TestStopSuspendsRunningWorkers(t *testing.T) {
	for _, tc := range []struct {
		name      string
		fail      error
		phase     string // the manager's
		wantCalls string
		wantOut   string
	}{
		{name: "both suspended", phase: agentrt.PhaseRunning, wantCalls: "suspend demo,suspend scratch", wantOut: `worker "scratch" suspended`},
		{name: "manager suspend fails", phase: agentrt.PhaseRunning, fail: errors.New("podman: \x1b[31mbusy\x1b[0m"),
			wantCalls: "suspend demo,suspend scratch", wantOut: `warning: suspending manager "demo" failed`},
		{name: "manager already suspended", phase: agentrt.PhaseSuspended, fail: errors.New("podman: no container"),
			wantCalls: "suspend demo,suspend scratch", wantOut: `manager "demo" is already suspended`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeInstance(t, managerYAML+twoWorkersYAML)
			t.Chdir(dir)
			rt := newFakeStopRuntime(map[string]string{"demo": tc.phase, "scratch": agentrt.PhaseRunning,
				"idle": agentrt.PhaseSuspended, "stray": agentrt.PhaseRunning})
			if tc.fail != nil {
				rt.fail["demo"] = tc.fail
			}
			useStopRuntime(t, rt)
			sb := &stubBackend{runner: proc.NewFakeRunner()}
			root := stubRoot(sb)
			var out bytes.Buffer
			root.SetOut(&out)
			root.SetErr(&out)
			root.SetArgs([]string{"stop"})
			if err := root.Execute(); err != nil {
				t.Fatalf("stop must succeed whatever the suspends do: %v\n%s", err, out.String())
			}
			if !sb.stopped {
				t.Fatal("stop must power the machine off")
			}
			if got := rt.callList(); got != tc.wantCalls {
				t.Fatalf("calls = %q, want %q", got, tc.wantCalls)
			}
			if !strings.Contains(out.String(), tc.wantOut) || strings.Contains(out.String(), "\x1b") {
				t.Fatalf("output %q does not contain %q (or holds an escape)", out.String(), tc.wantOut)
			}
			if !strings.Contains(out.String(), "stopped — disk preserved") {
				t.Fatalf("stop did not report the power-off: %q", out.String())
			}
		})
	}
}

// parkManager makes one suspend and nothing else; a stopped manager, or
// none, is left as it is.
func TestParkManagerOneSuspend(t *testing.T) {
	for _, tc := range []struct {
		phase string
		want  string
	}{
		{agentrt.PhaseRunning, "suspend demo"},
		{agentrt.PhaseError, "suspend demo"},
		{agentrt.PhaseStopped, ""},
		{"", ""},
	} {
		phases := map[string]string{}
		if tc.phase != "" {
			phases["demo"] = tc.phase
		}
		rt := newFakeStopRuntime(phases)
		cmd := &cobra.Command{}
		var out bytes.Buffer
		cmd.SetErr(&out)
		if err := parkManager(context.Background(), cmd, &config.App{Name: "demo", Tree: t.TempDir()}, rt, "/lever"); err != nil {
			t.Fatalf("%q: %v", tc.phase, err)
		}
		if got := rt.callList(); got != tc.want {
			t.Fatalf("%q: calls %q, want %q", tc.phase, got, tc.want)
		}
	}
}

// TestStopDoesNotClearStagedState: unlike destroy, stop keeps the staged
// bootstrap ticket so `lever start` can resume without re-applying.
func TestStopDoesNotClearStagedState(t *testing.T) {
	dir := writeInstance(t, managerYAML)
	tree := filepath.Join(dir, "workspace")
	if err := os.MkdirAll(filepath.Join(tree, ".lever"), 0o700); err != nil {
		t.Fatal(err)
	}
	bootstrap := filepath.Join(tree, ".lever", "bootstrap.json")
	if err := os.WriteFile(bootstrap, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	sb := &stubBackend{resolveRunUserErr: errors.New("machine not up")}
	root := stubRoot(sb)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"stop"})

	if err := root.Execute(); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if !sb.stopped {
		t.Fatal("stop must still call Backend.Stop")
	}
	if _, err := os.Stat(bootstrap); err != nil {
		t.Fatalf("bootstrap.json must survive `lever stop`, stat err = %v", err)
	}
}

// TestStopSkipsSuspendWhenJailUnreachable: an unreachable jail skips the
// suspend and still powers off rather than failing.
func TestStopSkipsSuspendWhenJailUnreachable(t *testing.T) {
	dir := writeInstance(t, managerYAML)
	t.Chdir(dir)

	f := proc.NewFakeRunner() // no scripts: any call would error loudly
	sb := &stubBackend{resolveRunUserErr: errors.New("machine not up"), runner: f}
	root := stubRoot(sb)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"stop"})

	if err := root.Execute(); err != nil {
		t.Fatalf("stop must still succeed when the jail is unreachable: %v", err)
	}
	if !sb.stopped {
		t.Fatal("stop must power off even when suspend is skipped")
	}
	if len(f.Calls) != 0 {
		t.Fatalf("suspend must be skipped when ResolveRunUser errors, got calls: %+v", f.Calls)
	}
}

// TestStopAlsoStopsRemoteProxy pins that stop calls StopRemoteProxy; the
// mechanism is tested in internal/brokerctl.
func TestStopAlsoStopsRemoteProxy(t *testing.T) {
	dir := writeInstance(t, managerYAML)
	t.Chdir(dir)

	st := state.ForConfig(dir)
	if err := os.MkdirAll(st.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd, done := testutil.StartServeProcess(t, state.RemoteDaemon, filepath.Join(dir, "lever.yaml"))
	if err := os.WriteFile(st.RemotePID(), []byte(fmt.Sprintf("%d\n", cmd.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}

	sb := &stubBackend{}
	root := stubRoot(sb)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"stop"})

	if err := root.Execute(); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if _, err := os.Stat(st.RemotePID()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("remote.pid should be removed after stop, stat err = %v", err)
	}
	waitStopped(t, done, "the remote proxy")
}

func waitStopped(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s was not stopped", what)
	}
}

// An explicit --machine must not touch the current instance's host broker.
func TestStopWithExplicitMachineDoesNotStopBroker(t *testing.T) {
	sb := &stubBackend{}
	root := stubRoot(sb)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"stop", "--machine", "lever-other"})

	if err := root.Execute(); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if !sb.stopped {
		t.Fatal("stop must call Backend.Stop")
	}
	if got := out.String(); !bytes.Contains([]byte(got), []byte("broker is not stopped")) {
		t.Fatalf("expected a note that the broker is not stopped, got: %q", got)
	}
}

// Run from an instance root, --machine naming another jail powers that jail
// off and suspends nothing through it: this instance's agents are not there.
func TestStopOtherMachineFromAnInstanceSuspendsNothing(t *testing.T) {
	dir := writeInstance(t, managerYAML)
	t.Chdir(dir)
	rt := newFakeStopRuntime(map[string]string{"demo": agentrt.PhaseRunning})
	useStopRuntime(t, rt)
	defer func() {
		if got := rt.callList(); got != "" {
			t.Fatalf("suspended through another instance's jail: %q", got)
		}
	}()
	f := proc.NewFakeRunner()
	sb := &stubBackend{runner: f}
	root := stubRoot(sb)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"stop", "--machine", "lever-other"})
	if err := root.Execute(); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if !sb.stopped {
		t.Fatal("stop must call Backend.Stop")
	}
	if len(f.Calls) != 0 {
		t.Fatalf("the jail was called on another instance's machine: %+v", f.Calls)
	}
}

// TestStopHostDaemonsIsQuietWhenNothingRuns: with no broker.pid and no
// remote.pid both stops are no-ops and nothing is warned about.
func TestStopHostDaemonsIsQuietWhenNothingRuns(t *testing.T) {
	var errOut bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetErr(&errOut)
	stopHostDaemons(cmd, state.ForConfig(t.TempDir()))
	if errOut.Len() != 0 {
		t.Fatalf("unexpected warnings: %s", errOut.String())
	}
}

// fakeSuspender tracks the peak number of suspends in flight.
type fakeSuspender struct {
	agents  []agentrt.Agent
	suspend map[string]func(ctx context.Context) error

	mu       sync.Mutex
	inFlight int
	peak     int
	stopped  []string
}

func (f *fakeSuspender) List(context.Context, string) ([]agentrt.Agent, error) { return f.agents, nil }

func (f *fakeSuspender) Suspend(ctx context.Context, worker, _ string) error {
	f.mu.Lock()
	f.inFlight++
	f.peak = max(f.peak, f.inFlight)
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.inFlight--
		f.mu.Unlock()
	}()
	if do := f.suspend[worker]; do != nil {
		return do(ctx)
	}
	return nil
}

func (f *fakeSuspender) Stop(_ context.Context, worker, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped = append(f.stopped, worker)
	return nil
}

// A command run still going is stopped, never suspended; a finished one
// is left alone.
func TestStopEndsCommandRuns(t *testing.T) {
	st := broker.AgentsState{Agents: []broker.AgentRecord{
		{Name: "s-aaaaaa", State: broker.AgentActive}, {Name: "g-bbbbbb", State: broker.AgentActive, Kind: broker.KindCommand},
		{Name: "g-cccccc", State: broker.AgentActive, Kind: broker.KindCommand}, {Name: "g-dddddd", State: broker.AgentDestroyed, Kind: broker.KindCommand},
	}}
	agents, runs := splitRuns(st)
	if !slices.Equal(agents, []string{"s-aaaaaa"}) || !slices.Equal(runs, []string{"g-bbbbbb", "g-cccccc"}) {
		t.Fatalf("agents %v, runs %v", agents, runs)
	}
	suspended := map[string]bool{}
	f := &fakeSuspender{
		agents: []agentrt.Agent{{Slug: "s-aaaaaa", Phase: "running"}, {Slug: "g-bbbbbb", Phase: "running"}, {Slug: "g-cccccc", Phase: "stopped"}},
		suspend: map[string]func(context.Context) error{
			"s-aaaaaa": func(context.Context) error { suspended["s-aaaaaa"] = true; return nil },
			"g-bbbbbb": func(context.Context) error { suspended["g-bbbbbb"] = true; return nil },
		},
	}
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	if !suspendRunningWorkers(cmd, f, &config.App{}, "/lever", agents, runs) {
		t.Fatalf("%s", out.String())
	}
	if !slices.Equal(f.stopped, []string{"g-bbbbbb"}) || !suspended["s-aaaaaa"] || suspended["g-bbbbbb"] {
		t.Fatalf("stopped %v, suspended %v", f.stopped, suspended)
	}
	if !strings.Contains(out.String(), `command run "g-bbbbbb" stopped`) {
		t.Fatalf("%s", out.String())
	}
}

// The worker suspends run side by side, never more than the pool allows,
// and each error lands at its worker's index.
func TestSuspendWorkersIsBoundedParallel(t *testing.T) {
	slow := func(context.Context) error { time.Sleep(30 * time.Millisecond); return nil }
	f := &fakeSuspender{suspend: map[string]func(context.Context) error{}}
	var names []string
	for i := range 7 {
		name := fmt.Sprintf("w%d", i)
		names = append(names, name)
		f.suspend[name] = slow
	}
	f.suspend["w4"] = func(context.Context) error { time.Sleep(30 * time.Millisecond); return errors.New("w4 failed") }
	errs := suspendWorkers(context.Background(), f, names, "/lever", 3, time.Second)
	if f.peak < 2 || f.peak > 3 {
		t.Fatalf("peak suspends in flight = %d, want 2..3 (pool of 3)", f.peak)
	}
	for i, err := range errs {
		if (err != nil) != (i == 4) {
			t.Fatalf("errs = %v, want only index 4 to fail", errs)
		}
	}
}

// One hung suspend costs only its own timeout: the others finish, and the
// hung one fails with the deadline.
func TestSuspendWorkersTimesOutEachWorker(t *testing.T) {
	f := &fakeSuspender{suspend: map[string]func(context.Context) error{
		"hung": func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() },
	}}
	start := time.Now()
	errs := suspendWorkers(context.Background(), f, []string{"a", "hung", "b"}, "/lever", 2, 30*time.Millisecond)
	if d := time.Since(start); d > time.Second {
		t.Fatalf("the pass took %s", d)
	}
	if errs[0] != nil || errs[2] != nil || !errors.Is(errs[1], context.DeadlineExceeded) {
		t.Fatalf("errs = %v, want only hung to fail with the deadline", errs)
	}
}

// The pass reports in config order whatever order the suspends finish in,
// and a failure's text is sanitised before it reaches the terminal.
func TestSuspendRunningWorkersReportsInConfigOrder(t *testing.T) {
	app := &config.App{Workers: []config.Worker{{Name: "first"}, {Name: "second"}, {Name: "third"}, {Name: "asleep"}}}
	f := &fakeSuspender{
		agents: []agentrt.Agent{
			{Slug: "first", Phase: "running"}, {Slug: "second", Phase: "running"},
			{Slug: "third", Phase: "starting"}, {Slug: "asleep", Phase: "suspended"},
		},
		suspend: map[string]func(context.Context) error{
			"first":  func(context.Context) error { time.Sleep(40 * time.Millisecond); return nil },
			"second": func(context.Context) error { return errors.New("hub said \x1b[31mno\x1b[0m") },
		},
	}
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	suspendRunningWorkers(cmd, f, app, "/lever", nil, nil)
	got := out.String()
	i1, i2, i3 := strings.Index(got, `"first"`), strings.Index(got, `"second"`), strings.Index(got, `"third"`)
	if i1 < 0 || i2 < 0 || i3 < 0 || i1 > i2 || i2 > i3 {
		t.Fatalf("output not in config order:\n%s", got)
	}
	if strings.Contains(got, "\x1b") {
		t.Fatalf("an escape sequence reached the output: %q", got)
	}
	if !strings.Contains(got, `warning: suspend of worker "second" failed`) || strings.Contains(got, `"asleep"`) {
		t.Fatalf("unexpected output:\n%s", got)
	}
}

// TestStopKeepVM: --keep-vm suspends the manager and stops the hub and host
// daemons but never powers off. The suspend comes before the hub stop.
func TestStopKeepVM(t *testing.T) {
	dir := writeInstance(t, managerYAML)
	t.Chdir(dir)

	st := state.ForConfig(dir)
	if err := os.MkdirAll(st.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	proxy, proxyDone := testutil.StartServeProcess(t, state.RemoteDaemon, filepath.Join(dir, "lever.yaml"))
	if err := os.WriteFile(st.RemotePID(), []byte(fmt.Sprintf("%d\n", proxy.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}

	f := proc.NewFakeRunner()
	rt := newFakeStopRuntime(map[string]string{"demo": agentrt.PhaseRunning})
	useStopRuntime(t, rt)
	sb := &stubBackend{runner: f}
	root := stubRoot(sb)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"stop", "--keep-vm"})

	if err := root.Execute(); err != nil {
		t.Fatalf("stop --keep-vm: %v", err)
	}
	if sb.stopped || sb.down {
		t.Fatal("--keep-vm must leave the VM running")
	}
	if rt.callList() != "suspend demo" {
		t.Fatalf("want the suspend; got %q", rt.callList())
	}
	if _, err := os.Stat(st.RemotePID()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the host daemons must be stopped too: remote.pid stat err = %v", err)
	}
	waitStopped(t, proxyDone, "the remote proxy")
	got := out.String()
	for _, want := range []string{"left running", "keeps its memory on the host", "`lever start`"} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
}

// With the jail not answering, --keep-vm suspended nothing: it never powers
// off and fails naming plain `lever stop` (an up VM still runs its agents).
func TestStopKeepVMJailUnreachable(t *testing.T) {
	dir := writeInstance(t, managerYAML)
	t.Chdir(dir)

	f := proc.NewFakeRunner()
	sb := &stubBackend{resolveRunUserErr: errors.New("machine not up"), runner: f}
	root := stubRoot(sb)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"stop", "--keep-vm"})
	err := root.Execute()
	if err == nil || !strings.Contains(err.Error(), "no agent was suspended") || !strings.Contains(err.Error(), "`lever stop`") {
		t.Fatalf("err = %v", err)
	}
	if sb.stopped || len(f.Calls) != 0 {
		t.Fatalf("stopped=%t calls=%+v", sb.stopped, f.Calls)
	}
}

// --keep-vm acts on the current instance only: with --machine, or outside
// an instance, it refuses before touching anything.
func TestStopKeepVMRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"machine", []string{"stop", "--keep-vm", "--machine", "lever-other"}, "without --machine"},
		{"no instance", []string{"stop", "--keep-vm"}, "needs an instance"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			sb := &stubBackend{}
			root := stubRoot(sb)
			var out bytes.Buffer
			root.SetOut(&out)
			root.SetErr(&out)
			root.SetArgs(tc.args)
			err := root.Execute()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if sb.stopped || sb.resolvedRunUser {
				t.Fatal("a refused --keep-vm must touch nothing")
			}
		})
	}
}

// A failed suspend under --keep-vm fails the command: that container goes on
// running in the VM.
func TestStopKeepVMSuspendFailureFails(t *testing.T) {
	dir := writeInstance(t, managerYAML)
	t.Chdir(dir)

	f := proc.NewFakeRunner()
	rt := newFakeStopRuntime(map[string]string{"demo": agentrt.PhaseRunning})
	rt.fail["demo"] = errors.New("podman said no")
	useStopRuntime(t, rt)
	sb := &stubBackend{runner: f}
	root := stubRoot(sb)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"stop", "--keep-vm"})
	err := root.Execute()
	if err == nil || !strings.Contains(err.Error(), "not every agent was suspended") {
		t.Fatalf("err = %v", err)
	}
	if sb.stopped {
		t.Fatal("--keep-vm must leave the VM running")
	}
	if strings.Contains(out.String(), "agents suspended") {
		t.Errorf("must not claim the agents are suspended:\n%s", out.String())
	}
}

// TestReportManagerSuspendErrorQuietWhenSuspended: a suspend refused because
// the record is already suspended is a note, not a warning; any other
// failure still warns.
func TestReportManagerSuspendErrorQuietWhenSuspended(t *testing.T) {
	for _, c := range []struct {
		phase string
		warn  bool
	}{{agentrt.PhaseSuspended, false}, {agentrt.PhaseRunning, true}, {"", true}} {
		var out, errOut strings.Builder
		cmd := &cobra.Command{}
		cmd.SetOut(&out)
		cmd.SetErr(&errOut)
		cmd.SetContext(context.Background())
		f := &fakeSuspender{}
		if c.phase != "" {
			f.agents = []agentrt.Agent{{Slug: "demo", Phase: c.phase}}
		}
		suspended := reportManagerSuspendError(cmd, f, "demo", "/lever", errors.New("cannot suspend: phase suspended"))
		if suspended == c.warn {
			t.Errorf("phase %q: reported suspended=%v", c.phase, suspended)
		}
		if got := strings.Contains(errOut.String(), "warning"); got != c.warn {
			t.Errorf("phase %q: warned=%v (stderr %q, stdout %q)", c.phase, got, errOut.String(), out.String())
		}
	}
}

// TestStopEndsTheBrokersHold: while the broker holds the lifecycle lock (a
// heal of the manager the manager can draw out), stop stops the broker
// first, which ends its hold; any other holder still turns stop away.
func TestStopEndsTheBrokersHold(t *testing.T) {
	for _, c := range []struct {
		holder      string
		stopsBroker bool
	}{
		{"the broker's certificate heal of the manager (pid 1)", true},
		{"`lever start` (pid 1, since 10:00:00 UTC)", false},
	} {
		dir := writeInstance(t, managerYAML)
		t.Chdir(dir)
		st := state.ForConfig(dir)
		if err := os.MkdirAll(st.Dir, 0o700); err != nil {
			t.Fatal(err)
		}
		unlock, err := hostledger.TryLockFileAs(st.ConversationLock(), c.holder)
		if err != nil {
			t.Fatal(err)
		}
		if got := brokerHoldsLock(st); got != c.stopsBroker {
			t.Fatalf("%s: brokerHoldsLock = %v", c.holder, got)
		}
		sb := &stubBackend{runner: proc.NewFakeRunner()}
		root := stubRoot(sb)
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		root.SetArgs([]string{"stop"})
		// The lock stays held here (this process holds it, not a broker), so
		// stop is still refused; what differs is that it tried the broker.
		if err := root.Execute(); err == nil || sb.stopped {
			t.Fatalf("%s: stop went on under a held lock: %v", c.holder, err)
		}
		if strings.Contains(out.String(), "stopping the broker first") != c.stopsBroker {
			t.Fatalf("%s: output %q", c.holder, out.String())
		}
		unlock()
	}
}

// With the state directory inside the tree no agent can run (lever start
// refuses to start one), so stop has nothing to suspend and says nothing.
func TestSuspendAgentsStateInTree(t *testing.T) {
	old := stopRuntime
	stopRuntime = func(backend.Backend, *config.App, state.State) (workerSuspender, apply.ManagerRuntime, error) {
		return nil, nil, brokerctl.ErrStateInTree
	}
	t.Cleanup(func() { stopRuntime = old })
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	if !suspendAgents(cmd, &stubBackend{}, &config.App{Name: "demo"}, state.State{}) || out.Len() != 0 {
		t.Fatalf("output %q", out.String())
	}
}
