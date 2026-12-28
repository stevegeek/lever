package jail

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/proc"
)

// A podman agent's start is staged in the guest by the host before every
// podman run, in one file only the run user can reach:
//
//   - start.json, beside the enrolment ticket in the agent's ticket
//     directory (a 0700 tmpfs directory, mounted read-only at /run/lever in
//     the agent's container alone). It says how init starts Claude: the mode,
//     the task, the model and the instructions. The agent can read it but
//     never write it, so no stale task can be replayed.
//
// As with the ticket, every payload rides the child's
// stdin behind a fixed script, so it never appears on a host or guest argv.
// The agent name is the one positional, checked here. Each script removes
// the old file first, so the write never follows a planted link and the mode
// comes from umask, and refuses to run without XDG_RUNTIME_DIR rather than
// fall back to a shared path.

// agentStartFile is the name lever-agent init reads (LEVER_START).
const agentStartFile = "start.json"

// AgentStartMaxBytes bounds start.json: the instructions (512 KiB at most)
// and a task, JSON-escaped.
const AgentStartMaxBytes = 4 << 20

// agentEnvRoot is where an older lever staged env files holding the
// subscription token.
const agentEnvRoot = "$XDG_RUNTIME_DIR/lever/env"

// agentStageTimeout bounds one staging or removal script; agentStageOutput
// caps what it may print (a path at most).
const (
	agentStageTimeout = 20 * time.Second
	agentStageOutput  = 4 << 10
)

const stageAgentStartScript = `[ -n "$XDG_RUNTIME_DIR" ] || exit 1; umask 077; d="` + workerTicketRoot + `/$1"; mkdir -p "$d" && rm -f "$d/` + agentStartFile + `" && cat > "$d/` + agentStartFile + `"`

// sweepAgentEnvScript removes the whole env directory and confirms it is
// gone.
const sweepAgentEnvScript = `[ -n "$XDG_RUNTIME_DIR" ] || exit 1; d="` + agentEnvRoot + `"; rm -rf -- "$d"; [ ! -e "$d" ] && [ ! -L "$d" ]`

// AgentStartFile is the guest path of agent's staged start.json.
func AgentStartFile(uid, agent string) string {
	return WorkerTicketDir(uid, agent) + "/" + agentStartFile
}

func agentStageCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(proc.WithOutputLimit(ctx, agentStageOutput), agentStageTimeout)
}

// StageAgentStart writes payload (a marshalled start file) as agent's
// start.json, mode 0600, in the agent's ticket directory, creating the
// directory. Call it right before every start: init refuses to start
// without it.
func StageAgentStart(ctx context.Context, r proc.Runner, agent string, payload []byte) error {
	if err := checkWorkerName(agent); err != nil {
		return fmt.Errorf("staging agent start: %w", err)
	}
	if len(payload) == 0 || len(payload) > AgentStartMaxBytes {
		return fmt.Errorf("staging agent start for %q: payload of %d bytes is empty or too large", agent, len(payload))
	}
	ctx, cancel := agentStageCtx(ctx)
	defer cancel()
	if _, err := runGuestBoundedStdin(ctx, r, bytes.NewReader(payload), "sh", "-c", stageAgentStartScript, "_", agent); err != nil {
		return fmt.Errorf("staging agent start for %q in the jail: %w", agent, err)
	}
	return nil
}

// SweepAgentEnv deletes every env file an older lever left in the guest and
// confirms none is left. The broker runs it once at start.
func SweepAgentEnv(ctx context.Context, r proc.Runner) error {
	ctx, cancel := agentStageCtx(ctx)
	defer cancel()
	if _, err := runGuestBounded(ctx, r, "sh", "-c", sweepAgentEnvScript); err != nil {
		return fmt.Errorf("sweeping agent env files in the jail: %w", err)
	}
	return nil
}

// RemoveAgentStartDir deletes agent's start directory (the ticket and
// start.json), under the guest's timeout and with fixed error text: no
// guest output reaches the error.
func RemoveAgentStartDir(ctx context.Context, r proc.Runner, agent string) error {
	if err := checkWorkerName(agent); err != nil {
		return fmt.Errorf("removing agent start directory: %w", err)
	}
	ctx, cancel := agentStageCtx(ctx)
	defer cancel()
	if _, err := runGuestBounded(ctx, r, "sh", "-c", removeWorkerTicketScript, "_", agent); err != nil {
		return fmt.Errorf("removing agent start directory for %q in the jail: %w", agent, err)
	}
	return nil
}

// PodmanErrTail is podman's output for an operator's audit line: its end,
// sanitized, bounded and on one line. It is never for a wire answer or an
// agent.
func PodmanErrTail(stderr, stdout string) string {
	out := stderr
	if strings.TrimSpace(stdout) != "" {
		out += "\n" + stdout
	}
	return podmanErrTail(out)
}
