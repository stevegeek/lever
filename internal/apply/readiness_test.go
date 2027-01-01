package apply

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/jail"
)

func shortHarnessSettle(t *testing.T, d time.Duration) {
	t.Helper()
	was := harnessSettle
	harnessSettle = d
	t.Cleanup(func() { harnessSettle = was })
}

// liveGateDeps is a running record with a probe whose answers p scripts,
// and a long budget Settle: what a gate holds when it never sees the pane.
func liveGateDeps(p *gateProbe, settle time.Duration) Deps {
	r := &fakeManager{name: "hello", initPhase: "running", initContainerStatus: "Up 2 seconds"}
	return Deps{
		ManagerVerbs:     r,
		ManagerRecord:    r.record,
		AgentSession:     p,
		ContainerRunning: p.ContainerRunning,
		HarnessWait:      time.Second,
		ManagerLiveRetry: RetryBudget{Attempts: 3, Interval: time.Millisecond, Settle: settle},
		Log:              func(string, ...any) {},
	}
}

// TestSettleCountsFromClaudesPane: once claude's pane is seen
// alive the window is the short harnessSettle, not the budget's Settle.
func TestSettleCountsFromClaudesPane(t *testing.T) {
	shortHarnessSettle(t, 10*time.Millisecond)
	p := &gateProbe{alive: []harnessAnswer{{alive: true}}}
	d := liveGateDeps(p, time.Minute)
	start := time.Now()
	if err := WaitManagerLive(context.Background(), d, "hello", "/lever", nil); err != nil {
		t.Fatalf("gate: %v", err)
	}
	if el := time.Since(start); el > 20*time.Second {
		t.Fatalf("the gate held %s: the budget's window, not the one after the pane", el)
	}
	if p.aliveN != 2 {
		t.Fatalf("pane probes = %d, want 2 (seen, then confirmed after the window)", p.aliveN)
	}
}

// TestNoPaneSignalHoldsTheLongWindow: a probe that cannot run hands over
// to the window, which is then the budget's Settle, counted from the
// record.
func TestNoPaneSignalHoldsTheLongWindow(t *testing.T) {
	shortHarnessSettle(t, time.Millisecond)
	p := &gateProbe{
		alive:   []harnessAnswer{{err: errors.New("exec timed out")}},
		running: []runningAnswer{{up: true}},
	}
	settle := 150 * time.Millisecond
	d := liveGateDeps(p, settle)
	start := time.Now()
	if err := WaitManagerLive(context.Background(), d, "hello", "/lever", nil); err != nil {
		t.Fatalf("gate: %v", err)
	}
	if el := time.Since(start); el < settle {
		t.Fatalf("the gate held %s, want at least the budget's %s", el, settle)
	}
}

func attachGate(ctx context.Context, d Deps, name, project string) error {
	return gateManagerLive(ctx, d, d.ManagerLiveRetry.or(defaultManagerLiveRetry), name, project, "start", nil, gateOpts{attach: true})
}

// TestAttachGateEndsAtThePane: under a start that attaches next the gate ends
// once the pane is alive, with no window and no second look.
func TestAttachGateEndsAtThePane(t *testing.T) {
	shortHarnessSettle(t, time.Minute)
	p := &gateProbe{alive: []harnessAnswer{{alive: true}}}
	d := liveGateDeps(p, time.Minute)
	start := time.Now()
	if err := attachGate(context.Background(), d, "hello", "/lever"); err != nil {
		t.Fatalf("gate: %v", err)
	}
	if el := time.Since(start); el > 20*time.Second {
		t.Fatalf("the attach gate held a window (%s)", el)
	}
	if p.aliveN != 1 {
		t.Fatalf("pane probes = %d, want 1", p.aliveN)
	}
}

// TestAttachGateStillRefusesADeath: the attach gate is not a shortcut past
// a claude that never comes up.
func TestAttachGateStillRefusesADeath(t *testing.T) {
	p := &gateProbe{
		alive:   []harnessAnswer{{alive: false}},
		running: []runningAnswer{{up: false}},
	}
	err := attachGate(context.Background(), liveGateDeps(p, time.Minute), "hello", "/lever")
	if !errors.Is(err, agentrt.ErrAgentDied) {
		t.Fatalf("want ErrAgentDied, got %v", err)
	}
}

// TestKeptManagerWarningsAfterTheGate: over a manager apply kept running,
// the warnings about a config changed since its start are logged once the
// gate passed; over one it started, none run (the start applied the config).
func TestKeptManagerWarningsAfterTheGate(t *testing.T) {
	for _, c := range []struct {
		phase string
		warn  bool
	}{{"running", true}, {"suspended", false}, {"", false}} {
		app, _ := newObserveFirstApp(t)
		app.Manager.ClaudeSettings = config.ClaudeSettings{AutoCompactWindow: 400000}
		p := &gateProbe{alive: []harnessAnswer{{alive: true}}}
		sink := &logSink{}
		deps, fm := gateDeps(p)
		fm.initPhase = c.phase
		deps.Log = sink.logf
		reads := 0
		deps.ReadClaudeSettings = func(context.Context, string) (jail.ClaudeDelivered, error) {
			reads++
			return jail.ClaudeDelivered{AutoCompactWindow: 200000}, nil
		}
		if err := runApply(app, deps); err != nil {
			t.Fatalf("%q: Run: %v", c.phase, err)
		}
		warned := strings.Contains(strings.Join(sink.lines, "\n"), "runs with claude settings window 200000")
		if warned != c.warn || (reads > 0) != c.warn {
			t.Fatalf("%q: warned %v after %d reads, want %v: %q", c.phase, warned, reads, c.warn, sink.lines)
		}
	}
}

// TestCheckManagerAfterDetach: after an attach that skipped the
// window, a live pane is silence; a dead one, a stopped container or a
// record that left running is reported with what was seen; a probe and a
// list that both cannot answer say nothing.
func TestCheckManagerAfterDetach(t *testing.T) {
	alive := &gateProbe{alive: []harnessAnswer{{alive: true}}}
	if err := CheckManagerAfterDetach(context.Background(), liveGateDeps(alive, 0), "hello", "/lever"); err != nil {
		t.Fatalf("live: %v", err)
	}
	for name, p := range map[string]*gateProbe{
		"its container stopped": {alive: []harnessAnswer{{alive: false}}, running: []runningAnswer{{up: false}}},
		"pane":                  {alive: []harnessAnswer{{alive: false}}, running: []runningAnswer{{up: true}}},
		"no tmux server":        {alive: []harnessAnswer{{err: jail.ErrNoTmuxServer}}, running: []runningAnswer{{up: true}}},
	} {
		err := CheckManagerAfterDetach(context.Background(), liveGateDeps(p, 0), "hello", "/lever")
		if !errors.Is(err, agentrt.ErrAgentDied) || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "after the attach ended") {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// No probe: the record decides.
	dead := &fakeManager{name: "hello", initPhase: "error", initContainerStatus: "Exited (70) 2 seconds ago", exitCode: 70}
	d := Deps{ManagerVerbs: dead, ManagerLiveRetry: RetryBudget{Attempts: 1, Interval: time.Millisecond}}
	if err := CheckManagerAfterDetach(context.Background(), d, "hello", "/lever"); !errors.Is(err, agentrt.ErrAgentDied) || !strings.Contains(err.Error(), "tmux server ended") {
		t.Fatalf("error record: %v, want the death with the exit hint", err)
	}
	listFails := &fakeManager{name: "hello", listErr: errors.New("podman hung")}
	d = Deps{ManagerVerbs: listFails, ManagerLiveRetry: RetryBudget{Attempts: 1, Interval: time.Millisecond}}
	if err := CheckManagerAfterDetach(context.Background(), d, "hello", "/lever"); err != nil {
		t.Fatalf("no evidence must say nothing: %v", err)
	}
}

func TestApplyAttachEndsStartManagerAtThePane(t *testing.T) {
	shortHarnessSettle(t, time.Minute)
	app, f := newObserveFirstApp(t)
	p := &gateProbe{alive: []harnessAnswer{{alive: true}}}
	_ = f
	deps, _ := gateDeps(p)
	deps.ManagerLiveRetry.Settle = time.Minute
	if err := Run(context.Background(), app, fillDeps(deps), PlanOpts{Attach: true}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if p.aliveN != 1 {
		t.Fatalf("pane probes = %d, want 1 (no window, no second look)", p.aliveN)
	}
}
