package jail

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/proc"
)

// The screens in testdata/screens: whether each shows a question. ask, ask-last,
// bypass, idle, model, perm, slash, trust and typed were captured from Claude Code
// 2.1.354; the account question's words are from a report of it, and the rest are made up.
var questionScreens = map[string]bool{
	"trust": true, "bypass": true, "model": true, "ask": true, "ask-last": true, "perm": true,
	"account": true, "account-plain": true,
	"idle": false, "typed": false, "slash": false, "working": false, "nobox": false,
	"newbox": false, "newbox-idle": false, "narrow": false, "lone": true, "last": true,
}

// screenTmux is a shell function in tmux's place that shows the file SCREEN.
const screenTmux = `tmux() { case "$*" in *capture-pane*) cat "$SCREEN";; *) echo "$*" >> "$LOG"; [ "$1" != load-buffer ] || cat > /dev/null;; esac; }
sleep() { :; }
`

func runOnScreen(t *testing.T, script, screen string, args ...string) (out, log string, code int) {
	t.Helper()
	logf := filepath.Join(t.TempDir(), "log")
	cmd := exec.Command("sh", append([]string{"-c", screenTmux + script, "sh"}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "SCREEN=" + screen, "LOG=" + logf}
	cmd.Stdin = strings.NewReader("hello")
	b, err := cmd.Output()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	l, _ := os.ReadFile(logf)
	return string(b), string(l), code
}

func TestQuestionScreens(t *testing.T) {
	files, err := filepath.Glob("testdata/screens/*.txt")
	if err != nil || len(files) != len(questionScreens) {
		t.Fatalf("%d screens, want %d (%v)", len(files), len(questionScreens), err)
	}
	for name, asks := range questionScreens {
		screen := filepath.Join("testdata/screens", name+".txt")
		want := map[bool]string{true: "question\n", false: "none\n"}[asks]
		if out, _, code := runOnScreen(t, questionScript, screen); out != want || code != 0 {
			t.Errorf("%s: %q (%d), want %q", name, out, code, want)
		}
		for _, intr := range []string{"0", "1"} {
			_, log, code := runOnScreen(t, deliverScript, screen, testBuffer, intr)
			switch {
			case asks && (code != 14 || log != ""):
				t.Errorf("%s: a message sent over the question: exit %d, tmux %q", name, code, log)
			case !asks && (code != 0 || !strings.Contains(log, "paste-buffer")):
				t.Errorf("%s: a message not pasted: exit %d, tmux %q", name, code, log)
			}
		}
	}
}

func TestAsksQuestion(t *testing.T) {
	exit := errors.New("exit status")
	for _, c := range []struct {
		name string
		res  proc.Result
		err  error
		asks bool
		want error
	}{
		{"question", proc.Result{Stdout: "question\n"}, nil, true, nil},
		{"none", proc.Result{Stdout: "none\n"}, nil, false, nil},
		{"other words", proc.Result{Stdout: "SECRET\n"}, nil, false, ErrQuestionShape},
		{"not running", proc.Result{Code: 125, Stderr: "Error: can only create exec sessions on running containers: SECRET"}, exit, false, ErrNotRunning},
		{"gone", proc.Result{Code: 125, Stderr: `Error: no such container "SECRET"`}, exit, false, ErrNotRunning},
	} {
		r := &deliverRunner{res: c.res, err: c.err}
		asks, err := AgentProbe{R: r}.AsksQuestion(context.Background(), testCID)
		if asks != c.asks || !errors.Is(err, c.want) || (err != nil && strings.Contains(err.Error(), "SECRET")) {
			t.Errorf("%s: %v, %v", c.name, asks, err)
		}
	}
	r := &deliverRunner{}
	if _, err := (AgentProbe{R: r}).AsksQuestion(context.Background(), "--all"); err == nil || len(r.calls) != 0 {
		t.Errorf("a flag as the container: %v, %d calls", err, len(r.calls))
	}
}
