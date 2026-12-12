package apply

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/jail"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/scion"
)

// fakeSessionProbe: HubToken answers tok on its first call and afterReset
// (when set) on later ones; onReport lets a test flip the fake hub record the
// way sciontool's report would.
type fakeSessionProbe struct {
	tok, afterReset jail.HubTokenTimes
	tokErr          error
	alive           bool
	aliveErr        error
	reportErr       error
	onReport        func()

	refs                                []string
	tokenCalls, aliveCalls, reportCalls int
}

func (p *fakeSessionProbe) HubToken(_ context.Context, ref string) (jail.HubTokenTimes, error) {
	p.refs = append(p.refs, ref)
	p.tokenCalls++
	if p.tokErr != nil {
		return jail.HubTokenTimes{}, p.tokErr
	}
	if p.tokenCalls > 1 && !p.afterReset.Expiry.IsZero() {
		return p.afterReset, nil
	}
	return p.tok, nil
}

func (p *fakeSessionProbe) HarnessAlive(_ context.Context, ref string) (bool, error) {
	p.refs = append(p.refs, ref)
	p.aliveCalls++
	return p.alive, p.aliveErr
}

func (p *fakeSessionProbe) ReportSessionRunning(_ context.Context, ref string) error {
	p.refs = append(p.refs, ref)
	p.reportCalls++
	if p.reportErr != nil {
		return p.reportErr
	}
	if p.onReport != nil {
		p.onReport()
	}
	return nil
}

var healNow = time.Date(2026, 10, 6, 19, 30, 0, 0, time.UTC)

func validToken() jail.HubTokenTimes {
	return jail.HubTokenTimes{Expiry: healNow.Add(8 * time.Hour), Now: healNow}
}

func expiredToken() jail.HubTokenTimes {
	return jail.HubTokenTimes{Expiry: healNow.Add(-20 * time.Minute), Now: healNow}
}

func countCalls(f *proc.FakeRunner, verb string) int {
	n := 0
	for _, c := range f.Calls {
		if c.Name == "scion" && len(c.Args) > 0 && c.Args[0] == verb {
			n++
		}
	}
	return n
}

func logged(sink *logSink, sub string) bool {
	for _, l := range sink.lines {
		if strings.Contains(l, sub) {
			return true
		}
	}
	return false
}

// TestHealAgentSessionResetsAnExpiredToken: the reset targets ITS slug, in
// its project.
func TestHealAgentSessionResetsAnExpiredToken(t *testing.T) {
	f := scionOKRunner()
	sc := scion.New(f, scion.Options{})
	probe := &fakeSessionProbe{tok: expiredToken(), afterReset: validToken()}
	var sink logSink
	rec := &agentrt.Agent{Slug: "assistant", Phase: "running", ContainerStatus: "Up 3 hours"}
	got := HealAgentSession(context.Background(), testHealer(sc, probe, sink.logf), "/lever", rec)
	if got != rec {
		t.Fatal("a token heal leaves the record as it was")
	}
	if !sawScionCall(f, "reset-auth assistant -g /lever --non-interactive") {
		t.Fatalf("no reset-auth for the agent: %q", joinedCalls(f))
	}
	if probe.refs[0] != "lever--assistant" {
		t.Fatalf("probed %q, want the agent's own container by name", probe.refs[0])
	}
	if !logged(&sink, "expired at 2026-10-06T19:10:00Z") || !logged(&sink, "new hub token, valid until") {
		t.Fatalf("log = %q", sink.lines)
	}
	if probe.aliveCalls != 0 {
		t.Fatal("a running record needs no harness probe")
	}
}

func TestHealAgentSessionLeavesAValidTokenAlone(t *testing.T) {
	f := scionOKRunner()
	probe := &fakeSessionProbe{tok: validToken()}
	var sink logSink
	HealAgentSession(context.Background(), testHealer(scion.New(f, scion.Options{}), probe, sink.logf), "/lever",
		&agentrt.Agent{Slug: "assistant", Phase: "running", ContainerStatus: "Up 3 hours"})
	if countCalls(f, "reset-auth") != 0 || len(sink.lines) != 0 {
		t.Fatalf("a valid token must not be reset: calls %q, log %q", joinedCalls(f), sink.lines)
	}
}

func TestHealAgentSessionResetFailureNamesTheManualFix(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("scion reset-auth", proc.Result{Code: 1, Stderr: "hub unreachable"})
	sc := scion.New(failingScionRunner{f}, scion.Options{})
	var sink logSink
	HealAgentSession(context.Background(), testHealer(sc, &fakeSessionProbe{tok: expiredToken()}, sink.logf), "/lever",
		&agentrt.Agent{Slug: "assistant", Phase: "running", ContainerStatus: "Up 3 hours"})
	if !logged(&sink, "scion reset-auth failed") || !logged(&sink, "scion reset-auth assistant -g /lever") {
		t.Fatalf("log = %q", sink.lines)
	}
}

// failingScionRunner turns a non-zero scripted code into an error, as a real
// process exit would (FakeRunner returns a nil error for any script).
type failingScionRunner struct{ *proc.FakeRunner }

func (r failingScionRunner) RunIn(ctx context.Context, dir string, env map[string]string, name string, args ...string) (proc.Result, error) {
	res, err := r.FakeRunner.RunIn(ctx, dir, env, name, args...)
	if err == nil && res.Code != 0 {
		err = fmt.Errorf("exit status %d", res.Code)
	}
	return res, err
}

func (r failingScionRunner) Run(ctx context.Context, env map[string]string, name string, args ...string) (proc.Result, error) {
	return r.RunIn(ctx, "", env, name, args...)
}

func TestHealAgentSessionSkips(t *testing.T) {
	for _, rec := range []*agentrt.Agent{
		nil,
		{Slug: "assistant", Phase: "running", ContainerStatus: "Exited (0) 2 minutes ago"},
		{Slug: "assistant", Phase: "stopped", ContainerStatus: "stopped"},
		{Slug: "assistant", Phase: "suspended", ContainerStatus: "Up 1 second"},
		{Slug: "assistant", Phase: "error", ContainerStatus: "Up 1 second"},
	} {
		f := scionOKRunner()
		probe := &fakeSessionProbe{tok: expiredToken(), alive: true}
		var sink logSink
		HealAgentSession(context.Background(), testHealer(scion.New(f, scion.Options{}), probe, sink.logf), "/lever", rec)
		if len(probe.refs) != 0 || len(f.Calls) != 0 {
			t.Fatalf("%+v: probed %v, called %q", rec, probe.refs, joinedCalls(f))
		}
	}
	f := scionOKRunner()
	got := HealAgentSession(context.Background(), testHealer(scion.New(f, scion.Options{}), nil, (&logSink{}).logf), "/lever",
		&agentrt.Agent{Slug: "assistant", Phase: "stopped", ContainerStatus: "Up 1 hour"})
	if got == nil || len(f.Calls) != 0 {
		t.Fatal("a nil probe heals nothing")
	}
}

// TestStartManagerStoppedOverALiveHarnessContinues: another claude process
// fired SessionEnd while the manager's claude still runs. The agent reports
// its session running and is kept; a resume would start a new session.
func TestStartManagerStoppedOverALiveHarnessContinues(t *testing.T) {
	app, f := newObserveFirstApp(t)
	r := &agentLifecycleRunner{FakeRunner: f, slug: "hello", initPhase: "stopped", initContainerStatus: "Up 2 hours"}
	probe := &fakeSessionProbe{tok: validToken(), alive: true, onReport: func() { r.phase = "running" }}
	var sink logSink
	deps := Deps{Scion: scion.New(r, scion.Options{}), AgentSession: probe, Log: sink.logf}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if probe.reportCalls != 1 {
		t.Fatalf("reportCalls = %d, want 1", probe.reportCalls)
	}
	if r.resumeCalls != 0 || r.startCalls != 0 || r.deleteCalls != 0 {
		t.Fatalf("resume/start/delete = %d/%d/%d, want 0/0/0 (the live session is kept)", r.resumeCalls, r.startCalls, r.deleteCalls)
	}
	if !logged(&sink, "still runs in its container") || !logged(&sink, "conversation continues") {
		t.Fatalf("log = %q", sink.lines)
	}
}

func TestStartManagerStoppedWithClaudeGoneResumes(t *testing.T) {
	app, f := newObserveFirstApp(t)
	r := &agentLifecycleRunner{FakeRunner: f, slug: "hello", initPhase: "stopped", initContainerStatus: "Up 2 hours"}
	probe := &fakeSessionProbe{tok: validToken(), alive: false}
	var sink logSink
	if err := runApply(app, Deps{Scion: scion.New(r, scion.Options{}), AgentSession: probe, Log: sink.logf}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if probe.reportCalls != 0 || r.resumeCalls != 1 {
		t.Fatalf("reportCalls=%d resumeCalls=%d, want 0/1", probe.reportCalls, r.resumeCalls)
	}
	if !logged(&sink, "new claude session") || !logged(&sink, "/resume") {
		t.Fatalf("log = %q", sink.lines)
	}
}

// TestStartManagerStoppedReportThatDoesNotStickWarns: the hub still reads
// stopped after the report (its token was refused, say).
func TestStartManagerStoppedReportThatDoesNotStickWarns(t *testing.T) {
	old := sessionHealSettle
	sessionHealSettle = RetryBudget{Attempts: 2, Interval: time.Millisecond}
	t.Cleanup(func() { sessionHealSettle = old })
	app, f := newObserveFirstApp(t)
	r := &agentLifecycleRunner{FakeRunner: f, slug: "hello", initPhase: "stopped", initContainerStatus: "Up 2 hours"}
	probe := &fakeSessionProbe{tok: validToken(), alive: true}
	var sink logSink
	if err := runApply(app, Deps{Scion: scion.New(r, scion.Options{}), AgentSession: probe, Log: sink.logf}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if r.resumeCalls != 1 || !logged(&sink, `still reads phase "stopped"`) {
		t.Fatalf("resumeCalls=%d log=%q", r.resumeCalls, sink.lines)
	}
}

func TestStartManagerHealsTokenOfARunningManager(t *testing.T) {
	app, f := newObserveFirstApp(t)
	r := &agentLifecycleRunner{FakeRunner: f, slug: "hello", initPhase: "running", initContainerStatus: "Up 9 hours"}
	probe := &fakeSessionProbe{tok: expiredToken(), afterReset: validToken()}
	var sink logSink
	if err := runApply(app, Deps{Scion: scion.New(r, scion.Options{}), AgentSession: probe, Log: sink.logf}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !sawScionCall(f, "reset-auth hello") || r.resumeCalls != 0 {
		t.Fatalf("calls %q resumeCalls=%d", joinedCalls(f), r.resumeCalls)
	}
}

func TestStartManagerFreshSkipsTheHeal(t *testing.T) {
	app, f := newObserveFirstApp(t)
	r := &agentLifecycleRunner{FakeRunner: f, slug: "hello", initPhase: "stopped", initContainerStatus: "Up 2 hours"}
	probe := &fakeSessionProbe{tok: expiredToken(), alive: true}
	if err := runApplyFresh(app, Deps{Scion: scion.New(r, scion.Options{}), AgentSession: probe, Log: (&logSink{}).logf}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if probe.reportCalls != 0 || sawScionCall(f, "reset-auth hello") {
		t.Fatalf("--fresh healed the record it discards: reports=%d calls=%q", probe.reportCalls, joinedCalls(f))
	}
}

func TestHealNamedSessionsCoversWorkers(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("scion list", proc.Result{Stdout: `[{"slug":"hello","phase":"running","containerStatus":"Up 1 hour","image":"lever.local/img:amd64"},` +
		`{"slug":"scratch","phase":"running","containerStatus":"Up 5 minutes","image":"lever.local/img:amd64"},` +
		`{"slug":"stray","phase":"running","containerStatus":"Up 5 minutes","image":"lever.local/img:amd64"}]`})
	f.Script("scion reset-auth", proc.Result{Stdout: "ok"})
	app := helloApp(t.TempDir())
	app.Workers = []config.Worker{{Name: "scratch", Dir: "workers/scratch"}, {Name: "idle", Dir: "workers/idle"}}
	probe := &fakeSessionProbe{tok: expiredToken()}
	healNamedSessions(context.Background(), Deps{Scion: scion.New(f, scion.Options{}), AgentSession: probe, Log: (&logSink{}).logf,
		VerifyAgentRole: func(context.Context, string, string) error { return nil }}, "/lever", append([]string{app.Name}, workerNames(app)...))
	if !sawScionCall(f, "reset-auth hello") || !sawScionCall(f, "reset-auth scratch") || sawScionCall(f, "reset-auth stray") {
		t.Fatalf("calls %q", joinedCalls(f))
	}
	if countCalls(f, "list") != 1 {
		t.Fatalf("listed %d times, want once", countCalls(f, "list"))
	}
}

func TestHealAgentSessionTokenReadFailureIsAWarning(t *testing.T) {
	f := scionOKRunner()
	var sink logSink
	HealAgentSession(context.Background(), testHealer(scion.New(f, scion.Options{}), &fakeSessionProbe{tokErr: errors.New("exit status 1")}, sink.logf), "/lever",
		&agentrt.Agent{Slug: "assistant", Phase: "running", ContainerStatus: "Up 3 hours"})
	if countCalls(f, "reset-auth") != 0 || !logged(&sink, "could not read agent \"assistant\"'s hub token") {
		t.Fatalf("calls %q log %q", joinedCalls(f), sink.lines)
	}
}

func testHealer(sc *scion.Client, probe AgentSessionProbe, log func(string, ...any)) SessionHealer {
	return SessionHealer{Scion: sc, Probe: probe, Log: log,
		VerifyRole: func(context.Context, string, string) error { return nil }}
}

// TestHealAgentSessionRefusesAPreRoleRecord: a pre-role record resolves to
// full authority, so no reset runs when the guard refuses, nor without one.
func TestHealAgentSessionRefusesAPreRoleRecord(t *testing.T) {
	rec := &agentrt.Agent{Slug: "assistant", Phase: "running", ContainerStatus: "Up 3 hours"}
	f := scionOKRunner()
	var sink logSink
	var guarded []string
	h := SessionHealer{Scion: scion.New(f, scion.Options{}), Probe: &fakeSessionProbe{tok: expiredToken()}, Log: sink.logf,
		VerifyRole: func(_ context.Context, project, agent string) error {
			guarded = append(guarded, project+"/"+agent)
			return errors.New("record stores no role \x1b]0;x\x07")
		}}
	HealAgentSession(context.Background(), h, "/lever", rec)
	if countCalls(f, "reset-auth") != 0 || !logged(&sink, "NOT reset") || logged(&sink, "\x1b") {
		t.Fatalf("calls %q log %q", joinedCalls(f), sink.lines)
	}
	if len(guarded) != 1 || guarded[0] != "lever/assistant" {
		t.Fatalf("guard calls = %v, want the project key and the agent", guarded)
	}
	h.VerifyRole = nil
	HealAgentSession(context.Background(), h, "/lever", rec)
	if countCalls(f, "reset-auth") != 0 {
		t.Fatal("no guard, no reset")
	}
}

func TestStartManagerWorkerPreRoleRecordNotReset(t *testing.T) {
	app := helloApp(t.TempDir())
	app.Workers = []config.Worker{{Name: "scratch", Dir: "workers/scratch"}}
	f := proc.NewFakeRunner()
	f.Script("scion reset-auth", proc.Result{Stdout: "ok"})
	f.Script("scion list", proc.Result{Stdout: `[{"slug":"hello","phase":"running","containerStatus":"Up 1 hour","image":"lever.local/img:amd64"},` +
		`{"slug":"scratch","phase":"running","containerStatus":"Up 5 minutes","image":"lever.local/img:amd64"}]`})
	sc := scion.New(f, scion.Options{})
	var sink logSink
	deps := Deps{Scion: sc, AgentSession: &fakeSessionProbe{tok: expiredToken()}, Log: sink.logf,
		VerifyAgentRole: func(_ context.Context, _, agent string) error {
			if agent == "scratch" {
				return errPreRoleRefusal
			}
			return nil
		}}
	healNamedSessions(context.Background(), deps, "/lever", workerNames(app))
	if sawScionCall(f, "reset-auth scratch") || !logged(&sink, "NOT reset") {
		t.Fatalf("calls %q log %q", joinedCalls(f), sink.lines)
	}
}

// TestStartManagerHealRunsBeforeTheStaleMountCheck: the stale-mount check
// reads the healed phase. A record healed to running is kept, so a gone mount
// is only a warning; one still stopped would be resumed, so the gone mount
// refuses the bring-up.
func TestStartManagerHealRunsBeforeTheStaleMountCheck(t *testing.T) {
	for _, alive := range []bool{true, false} {
		_, app := readOnlyConfig(t, true)
		jp := JailPath(app.Tree, app.Tree, "")
		mounts := []jail.Mount{
			{Source: jp, Destination: "/workspace", RW: true},
			{Source: path.Join(jp, "assistant"), Destination: "/workspace/assistant", RW: true},
			{Source: path.Join(jp, "assistant/tools"), Destination: "/workspace/assistant/tools"},
			{Source: path.Join(jp, "gone"), Destination: "/workspace/gone"},
		}
		f := scionOKRunner()
		r := &agentLifecycleRunner{FakeRunner: f, slug: app.Name, initPhase: "stopped", initContainerStatus: "Up 2 hours"}
		probe := &fakeSessionProbe{tok: validToken(), alive: alive, onReport: func() { r.phase = "running" }}
		var sink logSink
		err := runApply(app, Deps{
			Scion: scion.New(r, scion.Options{}), AgentSession: probe, Log: sink.logf,
			InspectContainerMounts: func(context.Context, string) ([]jail.Mount, error) { return mounts, nil },
			CheckLiveMounts:        func(context.Context, string, []jail.LiveMount) ([]jail.LiveMountProblem, error) { return nil, nil },
		})
		if alive {
			if err != nil || r.resumeCalls != 0 || !logged(&sink, "no longer on the host") {
				t.Fatalf("healed: err=%v resumeCalls=%d log=%q", err, r.resumeCalls, sink.lines)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "cannot be resumed") || r.resumeCalls != 0 {
			t.Fatalf("not healed: err=%v resumeCalls=%d", err, r.resumeCalls)
		}
	}
}

// TestHealAgentSessionSkipsARevokedAgent: the role guard is not even asked.
func TestHealAgentSessionSkipsARevokedAgent(t *testing.T) {
	f := scionOKRunner()
	var sink logSink
	guarded := 0
	h := SessionHealer{Scion: scion.New(f, scion.Options{}), Probe: &fakeSessionProbe{tok: expiredToken()}, Log: sink.logf,
		VerifyRole: func(context.Context, string, string) error { guarded++; return nil },
		Revoked:    func(agent string) bool { return agent == "scratch" }}
	HealAgentSession(context.Background(), h, "/lever", &agentrt.Agent{Slug: "scratch", Phase: "running", ContainerStatus: "Up 1 hour"})
	if countCalls(f, "reset-auth") != 0 || guarded != 0 || !logged(&sink, "is revoked") {
		t.Fatalf("calls %q guard=%d log %q", joinedCalls(f), guarded, sink.lines)
	}
	HealAgentSession(context.Background(), h, "/lever", &agentrt.Agent{Slug: "hello", Phase: "running", ContainerStatus: "Up 1 hour"})
	if !sawScionCall(f, "reset-auth hello") {
		t.Fatalf("an unrevoked agent must still be reset: %q", joinedCalls(f))
	}
}

// TestHealAgentSessionRevokedSkipsEverything: a revoked agent's container is
// not probed at all, even when it reads stopped over a live harness.
func TestHealAgentSessionRevokedSkipsEverything(t *testing.T) {
	f := scionOKRunner()
	probe := &fakeSessionProbe{tok: expiredToken(), alive: true}
	var sink logSink
	h := testHealer(scion.New(f, scion.Options{}), probe, sink.logf)
	h.Revoked = func(string) bool { return true }
	HealAgentSession(context.Background(), h, "/lever", &agentrt.Agent{Slug: "scratch", Phase: "stopped", ContainerStatus: "Up 1 hour"})
	if len(probe.refs) != 0 || len(f.Calls) != 0 || !logged(&sink, "does not heal its session") {
		t.Fatalf("probed %v, called %q, log %q", probe.refs, joinedCalls(f), sink.lines)
	}
}

func TestHealAgentSessionLogsAResetOnlyWhenOneRuns(t *testing.T) {
	rec := &agentrt.Agent{Slug: "assistant", Phase: "running", ContainerStatus: "Up 3 hours"}
	for _, tc := range []struct {
		name   string
		verify func(context.Context, string, string) error
		want   string
		reset  bool
	}{
		{"guard passes", func(context.Context, string, string) error { return nil }, "resetting it", true},
		{"guard refuses", func(context.Context, string, string) error { return errors.New("pre-role") }, "it is NOT reset", false},
		{"no guard", nil, "it is not reset here", false},
	} {
		f := scionOKRunner()
		var sink logSink
		h := SessionHealer{Scion: scion.New(f, scion.Options{}), Probe: &fakeSessionProbe{tok: expiredToken()}, VerifyRole: tc.verify, Log: sink.logf}
		HealAgentSession(context.Background(), h, "/lever", rec)
		if logged(&sink, "resetting it") != tc.reset || !logged(&sink, tc.want) || sawScionCall(f, "reset-auth") != tc.reset {
			t.Fatalf("%s: log %q calls %q", tc.name, sink.lines, joinedCalls(f))
		}
	}
}
