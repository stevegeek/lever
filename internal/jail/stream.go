package jail

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/stevegeek/lever/v2/internal/proc"
)

// The web terminal's exec (plan 4.4 and spike S2): `podman exec -i -t` in
// the agent's container, reached over plain pipes through the jail prefix.
// The terminal is made in the container; the host side has none, so the ssh
// client inside `limactl shell` reads no escapes from what is typed.

// Stream is a streaming exec on the host: In is its stdin, Out its stdout.
// Wait waits for it to exit (call it once); Kill ends its whole host process
// group with SIGKILL and may be called any number of times.
type Stream struct {
	In   io.WriteCloser
	Out  io.ReadCloser
	Wait func() error
	Kill func()
}

// MaxTermSize bounds each of the client's rows and columns.
const MaxTermSize = 500

// attachScript prints the shell's pid first: after the exec it is the tmux
// client's, which the broker ends by it in the container (closing the pipes
// ends nothing there). Then it sizes the client, and attaches to the agent's
// session without resizing the window (-f ignore-size). $1 and $2 are the
// two checked integers; nothing else of a request reaches it.
const attachScript = `echo "pid=$$"; stty rows "$1" cols "$2"; exec tmux attach-session -f ignore-size -t ` + AttachSession

// AttachCommand is the fixed argv the terminal runs in the jail: the same
// bytes for every request but the container id (a full podman id, as
// podmanrt.LiveContainer finds it by the instance's labels, never a name)
// and the two integers.
// --detach-keys "" turns podman's own detach keys off.
func AttachCommand(container string, rows, cols int) ([]string, error) {
	if !containerIDRE.MatchString(container) {
		return nil, fmt.Errorf("attach: %q is not a container id", container)
	}
	if rows < 1 || rows > MaxTermSize || cols < 1 || cols > MaxTermSize {
		return nil, fmt.Errorf("attach: a size of %dx%d is not within 1 to %d", cols, rows, MaxTermSize)
	}
	return []string{"podman", "exec", "-i", "-t", "--detach-keys", "", "--user", AgentUser, container,
		"sh", "-c", attachScript, "sh", strconv.Itoa(rows), strconv.Itoa(cols)}, nil
}

// streamWaitDelay bounds Wait's output copy after the exec exited.
const streamWaitDelay = 2 * time.Second

// startStream starts argv on the host with pipes, in its own process group;
// a test seam.
var startStream = startHostStream

func startHostStream(argv []string) (*Stream, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	// Not StdoutPipe: Wait would close it under the reader and drop the
	// last output. Wait waits for this copy, which a closed Out ends.
	outR, outW := io.Pipe()
	cmd.Stdout = outW
	// stderr is the prefix's and podman's: never read, never logged.
	cmd.Stderr = io.Discard
	// Its own group, so a kill reaches every host process it made (the
	// prefix and its ssh child).
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// A grandchild that keeps stdout open cannot hold Wait after the exec
	// exits: the copy is abandoned after this.
	cmd.WaitDelay = streamWaitDelay
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	pid := cmd.Process.Pid
	var mu sync.Mutex
	reaped := false
	return &Stream{
		In:  in,
		Out: outR,
		Wait: func() error {
			err := cmd.Wait()
			_ = outW.Close()
			mu.Lock()
			reaped = true
			mu.Unlock()
			return err
		},
		// Never a group that was reaped: its pid may be another's now.
		Kill: func() {
			mu.Lock()
			defer mu.Unlock()
			if !reaped {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}
		},
	}, nil
}

// Attach starts the terminal's exec in container at rows x cols. ctx ending
// kills it. The caller reads the "pid=N" line first (ReadClientPID), and
// ends the session with Kill and HangupClient.
func (r *Runner) Attach(ctx context.Context, container string, rows, cols int) (*Stream, error) {
	inner, err := AttachCommand(container, rows, cols)
	if err != nil {
		return nil, err
	}
	s, err := startStream(r.AttachArgv(inner))
	if err != nil {
		return nil, fmt.Errorf("attach: %w", err)
	}
	stop := context.AfterFunc(ctx, s.Kill)
	wait := s.Wait
	s.Wait = func() error {
		err := wait()
		stop()
		return err
	}
	return s, nil
}

// maxPIDLine bounds the first line of an attach.
const maxPIDLine = 32

// maxClientPID is above any Linux pid (pid_max is at most 2^22).
const maxClientPID = 1 << 22

// ErrNoPID is an attach whose first line is not "pid=N".
var ErrNoPID = errors.New("attach: no pid line")

// ReadClientPID reads the attach's first line, "pid=N" (the terminal in the
// container ends it with CR LF), one byte at a time so nothing after it is
// taken. It is the container's word: only a bounded integer comes of it,
// and it is used only to signal that pid in the same container.
func ReadClientPID(out io.Reader) (int, error) {
	var line []byte
	b := make([]byte, 1)
	for len(line) <= maxPIDLine {
		if _, err := io.ReadFull(out, b); err != nil {
			return 0, ErrNoPID
		}
		if b[0] == '\n' {
			s, ok := strings.CutPrefix(strings.TrimSuffix(string(line), "\r"), "pid=")
			n, err := strconv.Atoi(s)
			if !ok || err != nil || n < 2 || n > maxClientPID || strconv.Itoa(n) != s {
				return 0, ErrNoPID
			}
			return n, nil
		}
		line = append(line, b[0])
	}
	return 0, ErrNoPID
}

// HangupClient sends SIGHUP to the terminal's tmux client, pid in container:
// a closed host pipe leaves it and its exec session running in the guest.
func (p AgentProbe) HangupClient(ctx context.Context, container string, pid int) error {
	if !containerIDRE.MatchString(container) {
		return fmt.Errorf("hangup: %q is not a container id", container)
	}
	if pid < 2 || pid > maxClientPID {
		return fmt.Errorf("hangup: pid %d is out of range", pid)
	}
	ctx, cancel := BoundAgentExec(ctx)
	defer cancel()
	res, err := runGuestBounded(ctx, p.R, "podman", "exec", "--user", AgentUser, container, "kill", "-HUP", strconv.Itoa(pid))
	if err != nil {
		return fmt.Errorf("hangup in %s: %w", container, probeFailure(ctx, err, res))
	}
	return nil
}

// TermSize is the size a terminal client takes so it never resizes the
// agent's window (spike S2): the window's width, and its height plus the
// status lines (none when tmux's status is off), read from tmux. Each is
// checked to be 1 to MaxTermSize.
func (p AgentProbe) TermSize(ctx context.Context, container string) (cols, rows int, err error) {
	if !containerIDRE.MatchString(container) {
		return 0, 0, fmt.Errorf("terminal size: %q is not a container id", container)
	}
	ctx, cancel := BoundAgentExec(ctx)
	defer cancel()
	res, err := runGuestBounded(ctx, p.R, "podman", "exec", "--user", AgentUser, container,
		"tmux", "display-message", "-p", "-t", AttachSession+":agent", "#{window_width} #{window_height} #{status}")
	if err != nil {
		if !errors.Is(err, proc.ErrOutputLimit) && notRunning(res.Stderr) {
			return 0, 0, fmt.Errorf("terminal size in %s: %w", container, ErrNotRunning)
		}
		return 0, 0, fmt.Errorf("terminal size in %s: %w", container, probeFailure(ctx, err, res))
	}
	return parseTermSize(res.Stdout)
}

// ErrSizeShape is a size answer that is not two integers in range.
var ErrSizeShape = errors.New("unexpected output")

// parseTermSize reads "width height status": tmux's status option is "off",
// "on" (one line) or the number of lines, 2 to 5.
func parseTermSize(out string) (cols, rows int, err error) {
	f := strings.Fields(out)
	if len(f) != 3 {
		return 0, 0, ErrSizeShape
	}
	w, err1 := strconv.Atoi(f[0])
	h, err2 := strconv.Atoi(f[1])
	lines := 0
	switch f[2] {
	case "off":
	case "on":
		lines = 1
	default:
		n, err := strconv.Atoi(f[2])
		if err != nil || n < 2 || n > 5 {
			return 0, 0, ErrSizeShape
		}
		lines = n
	}
	if err1 != nil || err2 != nil || w < 1 || w > MaxTermSize || h < 1 || h+lines > MaxTermSize {
		return 0, 0, ErrSizeShape
	}
	return w, h + lines, nil
}
