package jail

import (
	"context"
	"errors"
	"io"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/proc"
)

// The argv is the same bytes whatever the request holds, apart from the
// container id and the two integers.
func TestAttachCommandIsFixed(t *testing.T) {
	got, err := AttachCommand(testCID, 41, 120)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"podman", "exec", "-i", "-t", "--detach-keys", "", "--user", AgentUser, testCID,
		"sh", "-c", `echo "pid=$$"; stty rows "$1" cols "$2"; exec tmux attach-session -f ignore-size -t lever`,
		"sh", "41", "120"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("argv\n %q\nwant\n %q", got, want)
	}
	other, err := AttachCommand(strings.Repeat("ab", 32), 1, 500)
	if err != nil {
		t.Fatal(err)
	}
	for i := range want {
		switch i {
		case 8, 13, 14:
			continue
		}
		if other[i] != want[i] {
			t.Errorf("argv[%d] = %q differs from %q", i, other[i], want[i])
		}
	}
	for _, c := range []struct {
		id         string
		rows, cols int
	}{
		{testCID, 0, 80}, {testCID, 24, 0}, {testCID, 501, 80}, {testCID, 24, 501}, {testCID, -1, 80},
		{"lever--worker", 24, 80}, {"-a", 24, 80}, {"", 24, 80}, {strings.ToUpper(testCID), 24, 80}, {testCID[:12], 24, 80}, {testCID + "0", 24, 80},
		{"0123456789ab; rm", 24, 80},
	} {
		if argv, err := AttachCommand(c.id, c.rows, c.cols); err == nil {
			t.Errorf("%q %dx%d: allowed %q", c.id, c.cols, c.rows, argv)
		}
	}
}

type fakeStream struct {
	argv   []string
	killed atomic.Int32
}

func TestRunnerAttach(t *testing.T) {
	fs := &fakeStream{}
	old := startStream
	t.Cleanup(func() { startStream = old })
	exited := make(chan struct{})
	startStream = func(argv []string) (*Stream, error) {
		fs.argv = argv
		inR, inW := io.Pipe()
		go func() { _, _ = io.Copy(io.Discard, inR) }()
		return &Stream{In: inW, Out: io.NopCloser(strings.NewReader("")),
			Wait: func() error { <-exited; return nil },
			Kill: func() {
				if fs.killed.Add(1) == 1 {
					close(exited)
				}
			}}, nil
	}
	jr := New(Config{Host: proc.NewFakeRunner(), Prefix: []string{"limactl", "shell", "lever-x"}, UID: "501"})
	ctx, cancel := context.WithCancel(context.Background())
	s, err := jr.Attach(ctx, testCID, 40, 100)
	if err != nil {
		t.Fatal(err)
	}
	inner, _ := AttachCommand(testCID, 40, 100)
	if want := jr.AttachArgv(inner); !reflect.DeepEqual(fs.argv, want) {
		t.Fatalf("host argv %q, want %q", fs.argv, want)
	}
	if fs.argv[0] != "limactl" || fs.argv[3] != "env" {
		t.Fatalf("not through the jail prefix: %q", fs.argv)
	}
	// The context ending kills the host process group.
	cancel()
	done := make(chan error, 1)
	go func() { done <- s.Wait() }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("ctx did not kill the stream")
	}
	if _, err := jr.Attach(context.Background(), "name", 40, 100); err == nil {
		t.Fatal("a name was attached")
	}
	if _, err := jr.Attach(context.Background(), testCID, 501, 100); err == nil {
		t.Fatal("an oversized client was attached")
	}
}

func TestReadClientPID(t *testing.T) {
	for _, c := range []struct {
		in   string
		want int
		rest string
	}{
		{"pid=4321\r\n\x1b[H screen", 4321, "\x1b[H screen"},
		{"pid=77\n", 77, ""},
	} {
		r := strings.NewReader(c.in)
		n, err := ReadClientPID(r)
		rest, _ := io.ReadAll(r)
		if err != nil || n != c.want || string(rest) != c.rest {
			t.Errorf("%q: %d %v rest %q", c.in, n, err, rest)
		}
	}
	for _, in := range []string{"", "pid=\n", "pid=1\n", "pid=-5\n", "pid=+5\n", "pid=05\n", "pid=99999999\n",
		"hello\n", "pid=12 13\n", "pid=" + strings.Repeat("1", 40) + "\n", "pid=12"} {
		if n, err := ReadClientPID(strings.NewReader(in)); !errors.Is(err, ErrNoPID) {
			t.Errorf("%q: %d %v", in, n, err)
		}
	}
}

func TestHangupClientAndTermSize(t *testing.T) {
	var calls []string
	p := AgentProbe{R: codeRunner{proc.Result{}, &calls}}
	if err := p.HangupClient(context.Background(), testCID, 4321); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(calls[0], "podman exec --user lever "+testCID+" kill -HUP 4321") || !strings.HasPrefix(calls[0], "timeout ") {
		t.Fatalf("hangup argv %q", calls[0])
	}
	for _, c := range []struct {
		id  string
		pid int
	}{{"name", 5}, {testCID, 1}, {testCID, 0}, {testCID, 1 << 23}} {
		if err := p.HangupClient(context.Background(), c.id, c.pid); err == nil {
			t.Errorf("%q %d: ran", c.id, c.pid)
		}
	}

	calls = nil
	// The status lines are added only when tmux shows them.
	for _, c := range []struct {
		out  string
		rows int
	}{{"200 50 on\n", 51}, {"200 50 off\n", 50}, {"200 50 2\n", 52}, {"200 500 off", 500}} {
		calls = nil
		p = AgentProbe{R: codeRunner{proc.Result{Stdout: c.out}, &calls}}
		cols, rows, err := p.TermSize(context.Background(), testCID)
		if err != nil || cols != 200 || rows != c.rows {
			t.Fatalf("%q: size %dx%d %v", c.out, cols, rows, err)
		}
	}
	if !strings.HasSuffix(calls[0], "podman exec --user lever "+testCID+" tmux display-message -p -t lever:agent #{window_width} #{window_height} #{status}") {
		t.Fatalf("size argv %q", calls[0])
	}
	for _, out := range []string{"", "200", "200 50", "200 50 1", "200 50 6", "200 50 yes", "x 50 on", "0 50 on", "501 50 on", "200 500 on", "200 -1 on", "200 50x on", "200 50 on x"} {
		p := AgentProbe{R: codeRunner{proc.Result{Stdout: out}, &calls}}
		if _, _, err := p.TermSize(context.Background(), testCID); !errors.Is(err, ErrSizeShape) {
			t.Errorf("%q: %v", out, err)
		}
	}
	p = AgentProbe{R: codeRunner{proc.Result{Code: 125, Stderr: "can only create exec sessions on running containers SECRET"}, &calls}}
	if _, _, err := p.TermSize(context.Background(), testCID); !errors.Is(err, ErrNotRunning) || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("not running: %v", err)
	}
}

// A grandchild that keeps the exec's stdout open cannot hold Wait after the
// exec exits: WaitDelay abandons the copy.
func TestHostStreamWaitWithAGrandchildHoldingStdout(t *testing.T) {
	s, err := startHostStream([]string{"sh", "-c", "sleep 30 & echo $!"})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Wait() }()
	var line [16]byte
	n, _ := s.Out.Read(line[:])
	if pid, err := strconv.Atoi(strings.TrimSpace(string(line[:n]))); err == nil {
		t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	}
	go func() { _, _ = io.Copy(io.Discard, s.Out) }()
	select {
	case <-done:
	case <-time.After(streamWaitDelay + 3*time.Second):
		t.Fatal("Wait held by a grandchild's stdout")
	}
}
