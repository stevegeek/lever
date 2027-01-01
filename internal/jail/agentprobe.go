package jail

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/stevegeek/lever/v2/internal/proc"
)

// AgentUser is the user every probe execs as, whatever USER the image
// declares: it owns the agent's tmux server. Its home is /home/lever.
const AgentUser = "lever"

// Every exec into an agent container runs a program, or reads a file, the
// agent may have replaced (lever treats the agent as root there; a FIFO makes
// `head` block): each gets its own deadline, so a hostile agent cannot hang
// doctor, apply or the broker, and its output is capped, so it cannot grow
// the host process.
const agentExecOutputLimit = 64 << 10

var agentExecTimeout = 10 * time.Second

// BoundAgentExec returns ctx with the deadline and output cap every exec
// into an agent container runs under. The caller defers cancel.
func BoundAgentExec(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(proc.WithOutputLimit(ctx, agentExecOutputLimit), agentExecTimeout)
}

// AgentProbe reads an agent's session from inside its container.
// Everything it returns is the agent's own word: only a time, a boolean or
// an error, and no error carries text from the container.
type AgentProbe struct {
	R proc.Runner
}

// ErrNoTmuxServer is HarnessAlive's answer when tmux in the container finds
// no server on the socket it tries: lever-agent init has not started it
// yet, it is gone, or the exec reached another socket. Not proof either way.
var ErrNoTmuxServer = errors.New("no tmux server answered")

// ErrProbeTimedOut is a probe exec that passed its deadline.
var ErrProbeTimedOut = errors.New("the probe timed out")

// ProbeExitError is a probe exec that exited non-zero. It carries only the
// exit code: the output is the agent's word.
type ProbeExitError struct{ Code int }

func (e *ProbeExitError) Error() string { return "exit status " + strconv.Itoa(e.Code) }

// ProbeErrorClass names the class of a probe error in fixed words, so an
// operator line repeats nothing the container printed.
func ProbeErrorClass(err error) string {
	var exit *ProbeExitError
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrNoContainer):
		return "no container"
	case errors.Is(err, ErrNoTmuxServer):
		return "no tmux server"
	case errors.Is(err, ErrProbeTimedOut):
		return "timed out"
	case errors.Is(err, proc.ErrOutputLimit):
		return "output over its limit"
	case errors.Is(err, ErrClaudeShape), errors.Is(err, ErrSessionsShape), errors.Is(err, ErrReadyShape), errors.Is(err, ErrSizeShape), errors.Is(err, ErrNoPID):
		return "unexpected output"
	case errors.As(err, &exit):
		return exit.Error()
	}
	return "error"
}

// HarnessAlive reports whether the pane of the session's `agent` tmux window
// is alive: lever-agent init runs claude in that window, so its pane dies
// when claude exits. Only tmux
// saying it cannot find the window or session is a false; any other failure
// is an error.
func (p AgentProbe) HarnessAlive(ctx context.Context, ref string) (bool, error) {
	if err := checkRef(ref); err != nil {
		return false, fmt.Errorf("probing agent harness: %w", err)
	}
	ctx, cancel := BoundAgentExec(ctx)
	defer cancel()
	res, err := runGuestBounded(ctx, p.R, "podman", "exec", "--user", AgentUser, ref, "tmux", "list-panes", "-t", "lever:agent", "-F", "#{pane_dead}")
	if err == nil {
		for _, ln := range strings.Fields(res.Stdout) {
			if ln == "0" {
				return true, nil
			}
		}
		return false, nil
	}
	s := strings.ToLower(res.Stderr)
	switch {
	case ctx.Err() != nil, errors.Is(err, ErrProbeTimedOut):
		return false, fmt.Errorf("probing agent harness in %s: %w", ref, ErrProbeTimedOut)
	case errors.Is(err, proc.ErrOutputLimit):
		// Checked before the stderr matches: a capped stderr says nothing.
		return false, fmt.Errorf("probing agent harness in %s: %w", ref, proc.ErrOutputLimit)
	case noSuchContainer(res.Stderr):
		return false, fmt.Errorf("probing agent harness in %s: %w", ref, ErrNoContainer)
	case strings.Contains(s, "can't find window"), strings.Contains(s, "can't find session"):
		return false, nil
	}
	// "no server running" and "error connecting to" also mean this exec
	// reached another socket than init's (another uid or TMUX_TMPDIR), so
	// they are not proof the harness exited. A distinct error lets the
	// manager gate tell "not started yet" from a probe that could not run.
	if strings.Contains(s, "no server running") || strings.Contains(s, "error connecting to") {
		return false, fmt.Errorf("probing agent harness in %s: %w", ref, ErrNoTmuxServer)
	}
	return false, fmt.Errorf("probing agent harness in %s: %w", ref, &ProbeExitError{Code: res.Code})
}

// probeFailure classes a failed probe exec: a missing
// container, the output cap, the deadline (the host's or the guest's), or
// else the bare exit code. It carries no text from the container.
func probeFailure(ctx context.Context, err error, res proc.Result) error {
	switch {
	case noSuchContainer(res.Stderr):
		return ErrNoContainer
	case errors.Is(err, proc.ErrOutputLimit):
		return proc.ErrOutputLimit
	case ctx.Err() != nil, errors.Is(err, ErrProbeTimedOut):
		return ErrProbeTimedOut
	}
	return &ProbeExitError{Code: res.Code}
}

// checkRef refuses a container reference podman would read as a flag.
func checkRef(ref string) error {
	if strings.TrimSpace(ref) == "" || strings.HasPrefix(ref, "-") {
		return fmt.Errorf("invalid container reference %q", ref)
	}
	return nil
}

func noSuchContainer(stderr string) bool {
	s := strings.ToLower(stderr)
	return strings.Contains(s, "no such container") || strings.Contains(s, "no such object")
}

// AttachSession is the tmux session in an agent container (agent.TmuxSession),
// the one `lever attach` attaches to.
const AttachSession = "lever"

// detachClientsScript detaches the tmux clients of the agent's session that
// a `podman exec` started, and prints one "d" line for each. $1 is the /proc
// root (a test seam).
//
// It must spare any client the container's own processes hold: detaching
// one could stop the agent. An exec'd process has
// no parent inside the container's pid namespace, so its status reads
// "PPid: 0"; only those are detached. PID 1 also reads PPid 0 and is never
// detached. Anything unreadable is left attached.
const detachClientsScript = `clients=$(tmux list-clients -t ` + AttachSession + ` -F '#{client_pid} #{client_tty}' 2>/dev/null) || exit 0
printf '%s\n' "$clients" | while read -r pid tty; do
  case "$pid" in ''|*[!0-9]*|1) continue ;; esac
  [ -n "$tty" ] || continue
  ppid=
  while read -r k v; do
    if [ "$k" = PPid: ]; then ppid=$v; break; fi
  done 2>/dev/null < "$1/$pid/status" || continue
  [ "$ppid" = 0 ] || continue
  tmux detach-client -t "$tty" </dev/null 2>/dev/null && echo d
done
exit 0`

// DetachClients detaches the tmux clients that earlier attaches left on the
// agent's session and returns how many. A stale client whose terminal
// went away can freeze or misdraw the next attach. Only a count leaves the
// container.
func (p AgentProbe) DetachClients(ctx context.Context, ref string) (int, error) {
	if err := checkRef(ref); err != nil {
		return 0, fmt.Errorf("detaching tmux clients: %w", err)
	}
	ctx, cancel := BoundAgentExec(ctx)
	defer cancel()
	res, err := runGuestBounded(ctx, p.R, "podman", "exec", "--user", AgentUser, ref, "sh", "-c", detachClientsScript, "sh", "/proc")
	if err != nil {
		return 0, fmt.Errorf("detaching tmux clients in %s: %w", ref, probeFailure(ctx, err, res))
	}
	n := 0
	for _, f := range strings.Fields(res.Stdout) {
		if f == "d" {
			n++
		}
	}
	return n, nil
}

// PaneOutputLimit caps one CapturePane: a wide pane times MaxPaneRows is
// far below it, and a capture over it is refused, not cut.
const PaneOutputLimit = 1 << 20

// MaxPaneRows bounds how far back into the pane's history a capture starts.
const MaxPaneRows = 2000

// HistoryOutputLimit caps one CaptureHistory, whose colours make it longer.
const HistoryOutputLimit = 4 << 20

// ErrNotRunning is an exec into a container that exists but does not run.
var ErrNotRunning = errors.New("the container is not running")

// CapturePane prints the last rows of history and the visible screen of the
// agent's tmux window (lever:agent), in the manager's container as in a
// worker's. -J joins wrapped rows; without -e tmux writes no escape
// sequences. The text is the agent's own: the caller cleans it before
// anyone reads it. No error carries text from the container.
func (p AgentProbe) CapturePane(ctx context.Context, ref string, rows int) (string, error) {
	return p.capture(ctx, ref, rows, PaneOutputLimit, "-J")
}

// CaptureHistory is CapturePane as a terminal draws it: with the colours
// (-e), and wrapped rows left as the pane shows them. The pane is not
// touched: tmux's own copy mode would move it for everyone who watches.
func (p AgentProbe) CaptureHistory(ctx context.Context, ref string, rows int) (string, error) {
	return p.capture(ctx, ref, rows, HistoryOutputLimit, "-e")
}

func (p AgentProbe) capture(ctx context.Context, ref string, rows, limit int, flag string) (string, error) {
	if err := checkRef(ref); err != nil {
		return "", fmt.Errorf("capturing the agent's pane: %w", err)
	}
	if rows < 1 || rows > MaxPaneRows {
		return "", fmt.Errorf("capturing the agent's pane: rows %d is not within 1 to %d", rows, MaxPaneRows)
	}
	ctx, cancel := context.WithTimeout(proc.WithOutputLimit(ctx, limit), agentExecTimeout)
	defer cancel()
	res, err := runGuestBounded(ctx, p.R, "podman", "exec", "--user", AgentUser, ref,
		"tmux", "capture-pane", "-p", flag, "-t", AttachSession+":agent", "-S", "-"+strconv.Itoa(rows))
	if err != nil {
		if !errors.Is(err, proc.ErrOutputLimit) && notRunning(res.Stderr) {
			return "", fmt.Errorf("capturing the agent's pane in %s: %w", ref, ErrNotRunning)
		}
		return "", fmt.Errorf("capturing the agent's pane in %s: %w", ref, probeFailure(ctx, err, res))
	}
	return res.Stdout, nil
}

// notRunning matches podman's refusal to exec into a container that is not
// running.
func notRunning(stderr string) bool {
	s := strings.ToLower(stderr)
	return strings.Contains(s, "can only create exec sessions on running containers") ||
		strings.Contains(s, "container state improper")
}
