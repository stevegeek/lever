package jail

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/proc"
)

// A podman agent's start is staged in the guest by the host before every
// podman run, in two files only the run user can reach:
//
//   - start.json, beside the enrolment ticket in the agent's ticket
//     directory (a 0700 tmpfs directory, mounted read-only at /run/lever in
//     the agent's container alone). It says how init starts Claude: the mode,
//     the task, the model and the instructions. The agent can read it but
//     never write it, so no stale task can be replayed.
//   - <agent>.env, in $XDG_RUNTIME_DIR/lever/env, for subscription mode
//     only: the line podman's --env-file reads the OAuth token from. It is
//     removed right after podman run returns.
//
// As with the ticket and the hub token, every payload rides the child's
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

// agentEnvRoot must match AgentEnvFile.
const agentEnvRoot = "$XDG_RUNTIME_DIR/lever/env"

// agentEnvMaxBytes bounds the env file: a token line or two.
const agentEnvMaxBytes = 64 << 10

// agentStageTimeout bounds one staging or removal script; agentStageOutput
// caps what it may print (a path at most).
const (
	agentStageTimeout = 20 * time.Second
	agentStageOutput  = 4 << 10
)

const stageAgentStartScript = `[ -n "$XDG_RUNTIME_DIR" ] || exit 1; umask 077; d="` + workerTicketRoot + `/$1"; mkdir -p "$d" && rm -f "$d/` + agentStartFile + `" && cat > "$d/` + agentStartFile + `"`

// stageAgentEnvScript prints the path it wrote, so the caller can check it
// is the one its podman argv names.
const stageAgentEnvScript = `[ -n "$XDG_RUNTIME_DIR" ] || exit 1; umask 077; d="` + agentEnvRoot + `"; mkdir -p "$d" && chmod 700 "$d" && f="$d/$1.env" && rm -f "$f" && cat > "$f" && printf '%s' "$f"`

// removeAgentEnvScript confirms the file is gone, so a removal that did not
// happen is never read as done.
const removeAgentEnvScript = `[ -n "$XDG_RUNTIME_DIR" ] || exit 1; f="` + agentEnvRoot + `/$1.env"; rm -f "$f"; [ ! -e "$f" ] && [ ! -L "$f" ]`

// sweepAgentEnvScript removes the whole env directory, with any env file a
// start left when the broker died between the staging and the removal, and
// confirms it is gone. The next staging makes it again.
const sweepAgentEnvScript = `[ -n "$XDG_RUNTIME_DIR" ] || exit 1; d="` + agentEnvRoot + `"; rm -rf -- "$d"; [ ! -e "$d" ] && [ ! -L "$d" ]`

// AgentStartFile is the guest path of agent's staged start.json.
func AgentStartFile(uid, agent string) string {
	return WorkerTicketDir(uid, agent) + "/" + agentStartFile
}

// AgentEnvFile is the guest path of agent's env file (subscription mode).
func AgentEnvFile(uid, agent string) string {
	return "/run/user/" + uid + "/lever/env/" + agent + ".env"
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

// envLineRE is one line podman's --env-file reads as KEY=VALUE: a plain
// variable name, and a value with no control character.
var envLineRE = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,127}=[^\x00-\x1f\x7f]+$`)

// StageAgentEnv writes lines (KEY=VALUE lines, each ending in a newline) as
// agent's env file, mode 0600 in a 0700 directory, and returns its guest
// path. The secret travels on stdin only. Remove it with RemoveAgentEnv
// right after podman run returns.
func StageAgentEnv(ctx context.Context, r proc.Runner, agent string, lines []byte) (string, error) {
	if err := checkWorkerName(agent); err != nil {
		return "", fmt.Errorf("staging agent env: %w", err)
	}
	if err := checkEnvLines(lines); err != nil {
		return "", fmt.Errorf("staging agent env for %q: %w", agent, err)
	}
	ctx, cancel := agentStageCtx(ctx)
	defer cancel()
	res, err := runGuestBoundedStdin(ctx, r, bytes.NewReader(lines), "sh", "-c", stageAgentEnvScript, "_", agent)
	if err != nil {
		return "", fmt.Errorf("staging agent env for %q in the jail: %w", agent, err)
	}
	p := res.Stdout
	if !strings.HasPrefix(p, "/run/user/") || !strings.HasSuffix(p, "/lever/env/"+agent+".env") || strings.ContainsAny(p, "\n\x00") {
		return "", fmt.Errorf("staging agent env for %q: the jail named an unexpected path", agent)
	}
	return p, nil
}

// checkEnvLines refuses anything but whole KEY=VALUE lines: a value with a
// line break would add a variable, and an empty value is no credential.
func checkEnvLines(lines []byte) error {
	if len(lines) == 0 || len(lines) > agentEnvMaxBytes || lines[len(lines)-1] != '\n' {
		return errors.New("env lines must be non-empty, bounded and end in a newline")
	}
	for _, l := range strings.Split(strings.TrimSuffix(string(lines), "\n"), "\n") {
		if !envLineRE.MatchString(l) {
			return errors.New("env lines must each be KEY=VALUE with no control character")
		}
	}
	return nil
}

// RemoveAgentEnv deletes agent's env file and confirms it is gone. An
// absent file is not an error.
func RemoveAgentEnv(ctx context.Context, r proc.Runner, agent string) error {
	if err := checkWorkerName(agent); err != nil {
		return fmt.Errorf("removing agent env: %w", err)
	}
	ctx, cancel := agentStageCtx(ctx)
	defer cancel()
	if _, err := runGuestBounded(ctx, r, "sh", "-c", removeAgentEnvScript, "_", agent); err != nil {
		return fmt.Errorf("removing agent env for %q in the jail: %w", agent, err)
	}
	return nil
}

// SweepAgentEnv deletes every agent's env file and confirms none is left.
// The broker runs it once at start, before it serves a start: an env file
// only lives between a start's staging and its podman create, so any there
// then was left by a broker that stopped in between.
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
