package jail

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/proc"
)

const (
	testCID    = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	testBuffer = "lever-msg-00112233aabbccdd-7"
)

// deliverRunner answers every RunStdin with res and err, and records the
// argv and the stdin it read.
type deliverRunner struct {
	res   proc.Result
	err   error
	calls []proc.Call
}

func (d *deliverRunner) Run(ctx context.Context, env map[string]string, name string, args ...string) (proc.Result, error) {
	return d.RunStdin(ctx, nil, env, name, args...)
}
func (d *deliverRunner) RunIn(ctx context.Context, _ string, env map[string]string, name string, args ...string) (proc.Result, error) {
	return d.RunStdin(ctx, nil, env, name, args...)
}
func (d *deliverRunner) RunStdin(_ context.Context, stdin io.Reader, _ map[string]string, name string, args ...string) (proc.Result, error) {
	var in []byte
	if stdin != nil {
		in, _ = io.ReadAll(stdin)
	}
	d.calls = append(d.calls, proc.Call{Name: name, Args: args, Stdin: string(in)})
	return d.res, d.err
}

func TestDeliverPaneArgvAndStdin(t *testing.T) {
	body := "hello $(id) `x` ; --flag\nline two"
	for _, intr := range []bool{false, true} {
		r := &deliverRunner{}
		got, err := AgentProbe{R: r}.DeliverPane(context.Background(), testCID, testBuffer, strings.NewReader(body), intr)
		if err != nil || got != Delivered {
			t.Fatalf("interrupt %v: got %v, %v", intr, got, err)
		}
		if len(r.calls) != 1 {
			t.Fatalf("calls: %d", len(r.calls))
		}
		c := r.calls[0]
		want := "0"
		if intr {
			want = "1"
		}
		if c.Name != "timeout" || len(c.Args) < 2 || c.Args[0] != "--kill-after=1s" {
			t.Fatalf("not under the guest's timeout: %v", c.Argv())
		}
		wantArgs := []string{"podman", "exec", "--interactive", "--user", AgentUser, testCID, "sh", "-c", deliverScript, "lever-deliver", testBuffer, want}
		if !slices.Equal(c.Args[2:], wantArgs) {
			t.Fatalf("argv:\n got %q\nwant %q", c.Args[2:], wantArgs)
		}
		// The guest timeout is set from the 20 s deadline, less the margin.
		if c.Args[1] != "18s" {
			t.Fatalf("guest timeout %q, want 18s", c.Args[1])
		}
		if c.Stdin != body {
			t.Fatalf("stdin %q", c.Stdin)
		}
		for _, a := range c.Args {
			if strings.Contains(a, "hello") || strings.Contains(a, "line two") {
				t.Fatalf("the body is on the argv: %q", a)
			}
		}
	}
}

func TestDeliverPaneExitStatuses(t *testing.T) {
	exitErr := errors.New("exit status")
	for _, c := range []struct {
		name string
		res  proc.Result
		err  error
		want DeliverResult
	}{
		{"delivered", proc.Result{}, nil, Delivered},
		{"load failed", proc.Result{Code: 10}, exitErr, NotDelivered},
		{"paste failed", proc.Result{Code: 11}, exitErr, NotDelivered},
		{"interrupt failed", proc.Result{Code: 13}, exitErr, NotDelivered},
		{"a question on the screen", proc.Result{Code: 14}, exitErr, NotDeliveredQuestion},
		{"enter failed", proc.Result{Code: 12}, exitErr, DeliveryUnknown},
		{"other status", proc.Result{Code: 1}, exitErr, DeliveryUnknown},
		{"podman error", proc.Result{Code: 125, Stderr: "Error: no such container"}, exitErr, DeliveryUnknown},
		{"guest timeout", proc.Result{Code: 124}, exitErr, DeliveryUnknown},
		{"guest kill", proc.Result{Code: 137}, exitErr, DeliveryUnknown},
		{"output limit", proc.Result{Code: 10}, proc.ErrOutputLimit, DeliveryUnknown},
		{"lost transport", proc.Result{}, errors.New("signal: killed"), DeliveryUnknown},
		{"code without error", proc.Result{Code: 10}, nil, DeliveryUnknown},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := &deliverRunner{res: c.res, err: c.err}
			got, err := AgentProbe{R: r}.DeliverPane(context.Background(), testCID, testBuffer, strings.NewReader("x"), false)
			if got != c.want {
				t.Fatalf("got %v, want %v (%v)", got, c.want, err)
			}
			if (got == Delivered) != (err == nil) {
				t.Fatalf("error %v for %v", err, got)
			}
			if err != nil && strings.Contains(err.Error(), "no such container") {
				t.Fatalf("container text in the error: %v", err)
			}
		})
	}
}

func TestDeliverPaneHostTimeout(t *testing.T) {
	old := deliverTimeout
	deliverTimeout = 50 * time.Millisecond
	t.Cleanup(func() { deliverTimeout = old })
	h := &hangRunner{}
	got, err := AgentProbe{R: h}.DeliverPane(context.Background(), testCID, testBuffer, strings.NewReader("x"), false)
	if got != DeliveryUnknown || !errors.Is(err, ErrProbeTimedOut) {
		t.Fatalf("got %v, %v", got, err)
	}
	if len(h.limits) != 1 || h.limits[0] != agentExecOutputLimit {
		t.Fatalf("output cap %v", h.limits)
	}
}

func TestDeliverPaneRefusesBadArgsBeforeExec(t *testing.T) {
	for _, c := range []struct{ id, buf string }{
		{"--all", testBuffer},
		{"proj--worker", testBuffer},
		{strings.ToUpper(testCID), testBuffer},
		{testCID + "0", testBuffer},
		{testCID, ""},
		{testCID, "-t"},
		{testCID, "lever-msg-00112233aabbccdd-7;x"},
		{testCID, "lever-msg-00112233aabbccd-7"},
		{testCID, "other-msg-00112233aabbccdd-7"},
		{testCID, "lever-msg-00112233aabbccdd-"},
	} {
		r := &deliverRunner{}
		got, err := AgentProbe{R: r}.DeliverPane(context.Background(), c.id, c.buf, strings.NewReader("x"), false)
		if got != NotDelivered || !errors.Is(err, ErrDeliverArgs) || len(r.calls) != 0 {
			t.Fatalf("%q %q: got %v, %v, %d calls", c.id, c.buf, got, err, len(r.calls))
		}
	}
	r := &deliverRunner{}
	if got, err := (AgentProbe{R: r}).DeliverPane(context.Background(), testCID, testBuffer, nil, false); got != NotDelivered || err == nil || len(r.calls) != 0 {
		t.Fatalf("nil body: %v, %v", got, err)
	}
}

// runDeliverScript runs deliverScript in a local sh with tmux and sleep
// replaced by shell functions, which take precedence over any program on
// PATH: no real tmux ever runs. The stub logs each tmux call, keeps what
// load-buffer read, and fails the call whose subcommand and first key
// match fail ("send-keys:Enter", "paste-buffer:", ...).
func runDeliverScript(t *testing.T, body, intr, fail string) (int, []string, string) {
	t.Helper()
	dir := t.TempDir()
	logf, buf := filepath.Join(dir, "log"), filepath.Join(dir, "buf")
	stub := `tmux() {
  [ "$1" = -u ] && return 0 # the look at the screen: TestQuestionScreens
  if [ "$1 $2 $3 $4 $5" = "copy-mode -q -t lever:agent ;" ]; then
    shift 5; printf 'leave any mode; ' >> "$LOG"
  fi
  key="$1:"
  [ "$1" = send-keys ] && key="$1:$4"
  printf '%s\n' "$*" >> "$LOG"
  [ "$1" = load-buffer ] && cat > "$BUF"
  [ "$key" = "$FAIL" ] && return 1
  return 0
}
sleep() { :; }
`
	cmd := exec.Command("sh", "-c", stub+deliverScript, "lever-deliver", testBuffer, intr)
	// PATH holds cat alone, the one program the stub runs: there is no
	// tmux on it to fall through to.
	bin := filepath.Join(dir, "bin")
	cat, err := exec.LookPath("cat")
	if err != nil {
		t.Skip("no cat")
	}
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cat, filepath.Join(bin, "cat")); err != nil {
		t.Fatal(err)
	}
	cmd.Env = []string{"PATH=" + bin, "LOG=" + logf, "BUF=" + buf, "FAIL=" + fail}
	cmd.Stdin = strings.NewReader(body)
	err = cmd.Run()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	logged, _ := os.ReadFile(logf)
	got, _ := os.ReadFile(buf)
	return code, strings.Split(strings.TrimSpace(string(logged)), "\n"), string(got)
}

func TestDeliverScriptSequence(t *testing.T) {
	body := strings.Repeat("x", 100<<10) + "\n$(id) END"
	code, log, got := runDeliverScript(t, body, "1", "")
	want := []string{
		"leave any mode; send-keys -t lever:agent Escape",
		"leave any mode; send-keys -t lever:agent C-c",
		"load-buffer -b " + testBuffer + " -",
		"leave any mode; paste-buffer -t lever:agent -p -d -b " + testBuffer,
		"leave any mode; send-keys -t lever:agent Enter",
		"leave any mode; send-keys -t lever:agent Enter",
		"leave any mode; send-keys -t lever:agent Enter",
	}
	if code != 0 || !slices.Equal(log, want) || got != body {
		t.Fatalf("code %d\nlog %q\nbody intact %v", code, log, got == body)
	}
	code, log, _ = runDeliverScript(t, "hi", "0", "")
	if code != 0 || !slices.Equal(log, want[2:]) {
		t.Fatalf("no interrupt: code %d log %q", code, log)
	}
}

func TestDeliverScriptExitStatuses(t *testing.T) {
	for _, c := range []struct {
		fail string
		intr string
		code int
		last string
	}{
		{"send-keys:Escape", "1", 13, "leave any mode; send-keys -t lever:agent Escape"},
		{"send-keys:C-c", "1", 13, "leave any mode; send-keys -t lever:agent C-c"},
		{"load-buffer:", "0", 10, "load-buffer -b " + testBuffer + " -"},
		{"paste-buffer:", "0", 11, "delete-buffer -b " + testBuffer},
		{"send-keys:Enter", "0", 12, "leave any mode; send-keys -t lever:agent Enter"},
	} {
		code, log, _ := runDeliverScript(t, "hi", c.intr, c.fail)
		if code != c.code || log[len(log)-1] != c.last {
			t.Fatalf("%s: code %d, log %q", c.fail, code, log)
		}
		if c.code != 12 && slices.Contains(log, "leave any mode; paste-buffer -t lever:agent -p -d -b "+testBuffer) && c.fail != "paste-buffer:" {
			t.Fatalf("%s: pasted before a not-delivered exit", c.fail)
		}
	}
}
