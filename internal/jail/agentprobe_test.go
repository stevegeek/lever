package jail

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/proc"
)

// codeRunner returns an error for a non-zero code, which FakeRunner does
// not.
type codeRunner struct {
	res   proc.Result
	calls *[]string
}

func (c codeRunner) Run(_ context.Context, _ map[string]string, name string, args ...string) (proc.Result, error) {
	*c.calls = append(*c.calls, proc.Call{Name: name, Args: args}.Argv())
	if c.res.Code != 0 {
		return c.res, errors.New("exit status")
	}
	return c.res, nil
}
func (c codeRunner) RunIn(ctx context.Context, _ string, env map[string]string, name string, args ...string) (proc.Result, error) {
	return c.Run(ctx, env, name, args...)
}
func (c codeRunner) RunStdin(ctx context.Context, _ io.Reader, env map[string]string, name string, args ...string) (proc.Result, error) {
	return c.Run(ctx, env, name, args...)
}

func TestAgentProbeHarnessAlive(t *testing.T) {
	for _, c := range []struct {
		name    string
		res     proc.Result
		alive   bool
		wantErr bool
	}{
		{"pane alive", proc.Result{Stdout: "0\n"}, true, false},
		{"pane dead", proc.Result{Stdout: "1\n"}, false, false},
		{"window gone", proc.Result{Code: 1, Stderr: "can't find window: agent"}, false, false},
		{"session gone", proc.Result{Code: 1, Stderr: "can't find session: lever"}, false, false},
		{"no tmux server is unknown", proc.Result{Code: 1, Stderr: "no server running on /tmp/tmux-1000/default"}, false, true},
		{"socket error is unknown", proc.Result{Code: 1, Stderr: "error connecting to /tmp/tmux-1000/default (Permission denied)"}, false, true},
		{"container not running", proc.Result{Code: 125, Stderr: "Error: can only create exec sessions on running containers"}, false, true},
	} {
		var calls []string
		jr := New(Config{Host: codeRunner{c.res, &calls}, Prefix: orbPrefix("lever-x", "u"), UID: "501"})
		alive, err := AgentProbe{R: jr}.HarnessAlive(context.Background(), "lever--assistant")
		if alive != c.alive || (err != nil) != c.wantErr {
			t.Errorf("%s: alive=%v err=%v, want %v err=%v", c.name, alive, err, c.alive, c.wantErr)
		}
		if noServer := strings.Contains(c.res.Stderr, "no server running") || strings.Contains(c.res.Stderr, "error connecting"); noServer != errors.Is(err, ErrNoTmuxServer) {
			t.Errorf("%s: err=%v, want ErrNoTmuxServer=%v", c.name, err, noServer)
		}
		if argv := calls[0]; !strings.Contains(argv, "podman exec --user lever lever--assistant tmux list-panes -t lever:agent") {
			t.Errorf("%s: argv %q", c.name, argv)
		}
	}
}

// hangRunner blocks every call until its context ends, like a probe reading
// a FIFO the agent put in place of a file it reads, and records the deadline
// and output cap it was given.
type hangRunner struct {
	deadlines []time.Duration
	limits    []int
}

func (h *hangRunner) Run(ctx context.Context, _ map[string]string, _ string, _ ...string) (proc.Result, error) {
	d, _ := ctx.Deadline()
	h.deadlines = append(h.deadlines, time.Until(d))
	n, _ := proc.OutputLimit(ctx)
	h.limits = append(h.limits, n)
	<-ctx.Done()
	return proc.Result{Code: -1}, ctx.Err()
}
func (h *hangRunner) RunIn(ctx context.Context, _ string, env map[string]string, name string, args ...string) (proc.Result, error) {
	return h.Run(ctx, env, name, args...)
}
func (h *hangRunner) RunStdin(ctx context.Context, _ io.Reader, env map[string]string, name string, args ...string) (proc.Result, error) {
	return h.Run(ctx, env, name, args...)
}

// TestAgentProbeExecsAreBounded: every probe exec, and the device probe,
// runs under its own deadline whatever the caller's context, so a
// hanging exec (a FIFO in place of a file, a fake tmux server) ends in an error instead of hanging doctor, apply or the broker.
func TestAgentProbeExecsAreBounded(t *testing.T) {
	old := agentExecTimeout
	agentExecTimeout = 50 * time.Millisecond
	t.Cleanup(func() { agentExecTimeout = old })
	h := &hangRunner{}
	p := AgentProbe{R: h}
	ctx := context.Background() // no deadline of its own
	start := time.Now()
	_, err1 := p.HarnessAlive(ctx, "lever--x")
	_, err2 := ContainerHasCharDevice(ctx, h, "lever--x", "/dev/kvm")
	_, err3 := p.ClaudeSettings(ctx, "lever--x")
	for i, err := range []error{err1, err2, err3} {
		if err == nil {
			t.Fatalf("exec %d: a hung exec must end in an error", i)
		}
	}
	for i, d := range h.deadlines {
		if d <= 0 || d > agentExecTimeout {
			t.Fatalf("exec %d had deadline %s, want within %s", i, d, agentExecTimeout)
		}
	}
	if len(h.deadlines) != 3 || time.Since(start) > 5*time.Second {
		t.Fatalf("deadlines %v after %s", h.deadlines, time.Since(start))
	}
	for i, n := range h.limits {
		if n != agentExecOutputLimit {
			t.Fatalf("exec %d output cap = %d, want %d", i, n, agentExecOutputLimit)
		}
	}
}

func TestProbeErrorClass(t *testing.T) {
	var calls []string
	_, err := AgentProbe{R: codeRunner{res: proc.Result{Code: 2, Stderr: "SECRET"}, calls: &calls}}.ClaudeSettings(context.Background(), "x")
	if got := ProbeErrorClass(err); got != "exit status 2" {
		t.Fatalf("exit class = %q (%v)", got, err)
	}
	_, err = AgentProbe{R: codeRunner{res: proc.Result{Stdout: "SECRET not json"}, calls: &calls}}.ClaudeSettings(context.Background(), "x")
	if got := ProbeErrorClass(err); got != "unexpected output" {
		t.Fatalf("shape class = %q (%v)", got, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = AgentProbe{R: codeRunner{res: proc.Result{Code: -1}, calls: &calls}}.ClaudeSettings(ctx, "x")
	if got := ProbeErrorClass(err); got != "timed out" {
		t.Fatalf("timeout class = %q (%v)", got, err)
	}
	for err, want := range map[error]string{
		nil:                                 "",
		fmt.Errorf("w: %w", ErrNoContainer): "no container",
		proc.ErrOutputLimit:                 "output over its limit",
		errors.New("other"):                 "error",
	} {
		if got := ProbeErrorClass(err); got != want {
			t.Fatalf("ProbeErrorClass(%v) = %q, want %q", err, got, want)
		}
	}
}

// CaptureHistory keeps the colours and the pane's own rows.
func TestAgentProbeCaptureHistory(t *testing.T) {
	var calls []string
	out, err := AgentProbe{R: codeRunner{proc.Result{Stdout: "\x1b[31mred\x1b[0m\n"}, &calls}}.CaptureHistory(context.Background(), "lever--worker", 2000)
	if err != nil || out != "\x1b[31mred\x1b[0m\n" {
		t.Fatalf("CaptureHistory = %q, %v", out, err)
	}
	if len(calls) != 1 || !strings.Contains(calls[0], "podman exec --user lever lever--worker tmux capture-pane -p -e -t lever:agent -S -2000") {
		t.Fatalf("calls %q", calls)
	}
}

// CapturePane runs one fixed tmux command as the agent user, under its own deadline
// and a 1 MiB output cap; its failures are classed with no container text.
func TestAgentProbeCapturePane(t *testing.T) {
	var calls []string
	jr := New(Config{Host: codeRunner{proc.Result{Stdout: "line one\nline two\n"}, &calls}, Prefix: orbPrefix("lever-x", "u"), UID: "501"})
	out, err := AgentProbe{R: jr}.CapturePane(context.Background(), "lever--worker", 200)
	if err != nil || out != "line one\nline two\n" {
		t.Fatalf("CapturePane = %q, %v", out, err)
	}
	if !strings.Contains(calls[0], "podman exec --user lever lever--worker tmux capture-pane -p -J -t lever:agent -S -200") {
		t.Fatalf("argv %q", calls[0])
	}
	for _, c := range []struct {
		name string
		res  proc.Result
		want error
	}{
		{"not running", proc.Result{Code: 125, Stderr: "Error: can only create exec sessions on running containers: SECRET"}, ErrNotRunning},
		{"gone", proc.Result{Code: 125, Stderr: `Error: no such container "lever--worker"`}, ErrNoContainer},
	} {
		var calls []string
		jr := New(Config{Host: codeRunner{c.res, &calls}, Prefix: orbPrefix("lever-x", "u"), UID: "501"})
		_, err := AgentProbe{R: jr}.CapturePane(context.Background(), "lever--worker", 200)
		if !errors.Is(err, c.want) || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s: err = %v, want %v", c.name, err, c.want)
		}
	}
	var none []string
	for _, rows := range []int{0, -1, MaxPaneRows + 1} {
		if _, err := (AgentProbe{R: codeRunner{proc.Result{}, &none}}).CapturePane(context.Background(), "lever--worker", rows); err == nil {
			t.Errorf("rows %d: no error", rows)
		}
	}
	if _, err := (AgentProbe{R: codeRunner{proc.Result{}, &none}}).CapturePane(context.Background(), "-a", 10); err == nil || len(none) != 0 {
		t.Fatalf("a flag-shaped ref ran: %v %q", err, none)
	}
	old := agentExecTimeout
	agentExecTimeout = 50 * time.Millisecond
	t.Cleanup(func() { agentExecTimeout = old })
	h := &hangRunner{}
	if _, err := (AgentProbe{R: h}).CapturePane(context.Background(), "lever--worker", 10); !errors.Is(err, ErrProbeTimedOut) {
		t.Fatalf("a hung capture: %v", err)
	}
	if len(h.limits) != 1 || h.limits[0] != PaneOutputLimit || h.deadlines[0] > agentExecTimeout {
		t.Fatalf("limits %v deadlines %v", h.limits, h.deadlines)
	}
}
