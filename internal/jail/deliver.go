package jail

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"time"

	"github.com/stevegeek/lever/v2/internal/proc"
)

// DeliverResult is what DeliverPane knows about one delivery.
type DeliverResult int

const (
	// Delivered: the script pasted the body and sent its Enters.
	Delivered DeliverResult = iota
	// NotDelivered: nothing was pasted; the caller may send again.
	NotDelivered
	// DeliveryUnknown: the body may sit in the prompt. Never send it again:
	// a second paste would duplicate it.
	DeliveryUnknown
	// NotDeliveredQuestion: nothing was pasted, since a question is on the
	// screen (questionFn).
	NotDeliveredQuestion
)

// deliverScript pastes stdin into claude's pane as one bracketed paste and
// submits it. $1 is the tmux buffer name, $2 is 1 for an interrupt.
//
// Derived from the message delivery in pkg/agent/manager.go of an Apache
// License 2.0 project, Copyright Google LLC (named in NOTICE): the
// load-buffer, paste-buffer -p, Enter sequence and the interrupt keys sent
// first. That code runs each step as its own exec; Lever runs the same steps
// as one script in one exec, and targets the window by name, lever:agent,
// not by index.
//
//   - load-buffer reads the body from stdin: a body on tmux's command line
//     is capped at 16 KiB.
//
//   - paste-buffer -p is a bracketed paste, so claude takes the text as text
//     and no character acts as a key. -d deletes the buffer after the paste;
//     a failed paste deletes it explicitly.
//
//   - Enter submits, and two more Enters 300 ms apart catch an Enter the TUI
//     swallowed right after the paste.
//
//   - copy-mode -q first, in the same tmux command as each step: it leaves
//     any mode the pane is in. A turn of the mouse wheel in an attached
//     terminal puts the pane in copy mode, and until somebody leaves it tmux
//     hands every key to that mode, Enter included, with exit status 0,
//     while a paste still reaches claude, and not as a bracketed one. It
//     does nothing outside a mode.
//
//   - a question on the screen (questionFn) ends it before any key: the
//     Enter would answer it, and an interrupt's Escape or C-c too.
//
// The exit status says how far it got: 10, 11, 13 and 14 (a question) before
// anything was pasted, 12 after the paste.
const deliverScript = questionFn + `
t=lever:agent
question "$t" && exit 14
key() { tmux copy-mode -q -t "$t" ';' send-keys -t "$t" "$1"; }
if [ "$2" = 1 ]; then
  key Escape || exit 13
  key C-c || exit 13
fi
tmux load-buffer -b "$1" - || exit 10
tmux copy-mode -q -t "$t" ';' paste-buffer -t "$t" -p -d -b "$1" || { tmux delete-buffer -b "$1" 2>/dev/null; exit 11; }
key Enter || exit 12
sleep 0.3; key Enter || exit 12
sleep 0.3; key Enter || exit 12
exit 0`

// deliverArg0 is the script's $0, a fixed name in the container's ps.
const deliverArg0 = "lever-deliver"

// deliverTimeout bounds one delivery exec: two sleeps, six tmux calls and
// the podman exec round trip (about 0.8 s measured) with room for a loaded
// VM. A variable so tests can shorten it.
var deliverTimeout = 20 * time.Second

// deliverBufferRE is the buffer names podmanrt generates
// (lever-msg-<16 hex>-<counter>). Anything else is refused: the name is an
// argument of tmux in a container the agent owns.
var deliverBufferRE = regexp.MustCompile(`^lever-msg-[0-9a-f]{16}-[0-9]{1,20}$`)

// ErrDeliverArgs is a delivery refused before any exec: a container id that
// is not a full podman id, a buffer name of the wrong shape, or no body.
var ErrDeliverArgs = errors.New("delivery refused: invalid container id, buffer name or body")

// containerIDRE is a full podman container id.
var containerIDRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// DeliverPane pastes body into claude's pane (lever:agent) in container
// containerID with deliverScript, in one podman exec with a fixed argv. The
// body goes on stdin only. Only the exit status is read: stdout and stderr
// are capped and discarded, and no error carries text from the container.
//
// A timeout, the output cap, a lost transport or an unknown exit status is
// DeliveryUnknown: the agent owns tmux and sh there, and may have pasted.
func (p AgentProbe) DeliverPane(ctx context.Context, containerID, buffer string, body io.Reader, interrupt bool) (DeliverResult, error) {
	if !containerIDRE.MatchString(containerID) || !deliverBufferRE.MatchString(buffer) || body == nil {
		return NotDelivered, ErrDeliverArgs
	}
	intr := "0"
	if interrupt {
		intr = "1"
	}
	ctx, cancel := context.WithTimeout(proc.WithOutputLimit(ctx, agentExecOutputLimit), deliverTimeout)
	defer cancel()
	res, err := runGuestBoundedStdin(ctx, p.R, body, "podman", "exec", "--interactive", "--user", AgentUser, containerID,
		"sh", "-c", deliverScript, deliverArg0, buffer, intr)
	return deliverOutcome(ctx, res, err)
}

// deliverOutcome maps one delivery exec to its result. Exit 0 with no error
// is the only Delivered.
func deliverOutcome(ctx context.Context, res proc.Result, err error) (DeliverResult, error) {
	switch {
	case err == nil && res.Code == 0:
		return Delivered, nil
	case errors.Is(err, proc.ErrOutputLimit):
		return DeliveryUnknown, fmt.Errorf("delivering into the pane: %w", proc.ErrOutputLimit)
	case ctx.Err() != nil, errors.Is(err, ErrProbeTimedOut):
		return DeliveryUnknown, fmt.Errorf("delivering into the pane: %w", ErrProbeTimedOut)
	case err == nil:
		// A runner that reports a non-zero code with no error: not a
		// contract any runner keeps, so nothing is assumed.
		return DeliveryUnknown, fmt.Errorf("delivering into the pane: %w", &ProbeExitError{Code: res.Code})
	}
	switch res.Code {
	case 14:
		return NotDeliveredQuestion, fmt.Errorf("delivering into the pane: %w", &ProbeExitError{Code: res.Code})
	case 10, 11, 13:
		return NotDelivered, fmt.Errorf("delivering into the pane: %w", &ProbeExitError{Code: res.Code})
	}
	// 12 (pasted, an Enter failed), any other status, or a transport that
	// failed with no exit status.
	return DeliveryUnknown, fmt.Errorf("delivering into the pane: %w", &ProbeExitError{Code: res.Code})
}
