package apply

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/stevegeek/lever/v2/internal/agent"
	"github.com/stevegeek/lever/v2/internal/agentrt"
)

// ExitHint is the fixed text lever prints for an agent container that
// exited with code; "" for a code it does not know. The codes are those of
// lever-agent init. The code is a hint: the agent can forge its harness exit
// status, so it selects one of these fixed strings and nothing else.
func ExitHint(code int) string {
	switch code {
	case agent.ExitBadStart:
		return "the start file was missing or invalid (a Lever fault; run `lever doctor`)"
	case agent.ExitBoot:
		return "enrolment or harness configuration failed (the broker is unreachable, or the ticket was spent); `lever start` stages a new ticket"
	case agent.ExitProvision:
		return "Claude's first-run state could not be written (the home is not writable)"
	case agent.ExitTmux:
		return "tmux did not start"
	case agent.ExitNoStatus:
		return "the tmux server ended without Claude's status: a tmux crash or a kill, usually the guest's OOM killer (`sudo dmesg` in the guest; cores in /var/lib/lever/cores)"
	case 137:
		return "the container was killed (SIGKILL): the OOM killer, or `podman kill`"
	}
	return ""
}

// exitHintTimeout bounds the one podman read withExitHint makes.
const exitHintTimeout = 15 * time.Second

// withExitHint adds the exit code of the manager's container, and its fixed
// hint, to a gate failure that says the manager died or is not live. Any
// other error, a container podman does not list as exited, or a read that
// fails leaves err as it is.
func withExitHint(ctx context.Context, d Deps, err error, name string) error {
	if err == nil || d.ManagerVerbs == nil || !(errors.Is(err, agentrt.ErrAgentDied) || errors.Is(err, agentrt.ErrAgentNotLive)) {
		return err
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), exitHintTimeout)
	defer cancel()
	code, exited, lerr := d.ManagerVerbs.LastExit(cctx, name)
	if lerr != nil || !exited {
		return err
	}
	if hint := ExitHint(code); hint != "" {
		return fmt.Errorf("%w; its container exited with code %d: %s", err, code, hint)
	}
	return fmt.Errorf("%w; its container exited with code %d", err, code)
}

// noteExitBeforeResume logs the exit code of the manager's container, and
// its fixed hint, before lever start resumes a manager that reads error, so the
// operator learns why it died, and says which start follows: fresh (the
// record's next start is a new session) or on its conversation. A read that
// fails, or a container podman does not list as exited (removed, say), logs
// nothing.
func noteExitBeforeResume(ctx context.Context, d Deps, subject, name string, fresh bool) {
	if d.ManagerVerbs == nil || d.Log == nil {
		return
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), exitHintTimeout)
	defer cancel()
	code, exited, err := d.ManagerVerbs.LastExit(cctx, name)
	if err != nil || !exited {
		return
	}
	msg := fmt.Sprintf("%s: manager %q reads error: its container exited with code %d", subject, name, code)
	if hint := ExitHint(code); hint != "" {
		msg += ": " + hint
	}
	if fresh {
		d.Log("%s; starting it in a new session", msg)
		return
	}
	d.Log("%s; resuming it on its conversation", msg)
}
