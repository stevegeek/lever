package podmanrt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/fsutil"
	"github.com/stevegeek/lever/internal/jail"
)

// StartFileVersion is the only start.json version init reads.
const StartFileVersion = 1

// Start modes (StartFile.Mode): the record's NextStart at the start.
const (
	ModeFresh    = NextFresh
	ModeContinue = NextContinue
)

// StartFile is /run/lever/start.json, which the host writes before every
// start, with or without a task, and lever-agent init refuses to start
// without. It says how init starts Claude; nothing in the agent's home can.
type StartFile struct {
	V            int    `json:"v"`
	Mode         string `json:"mode"` // ModeFresh | ModeContinue
	Task         string `json:"task,omitempty"`
	Model        string `json:"model,omitempty"`
	Instructions string `json:"instructions,omitempty"`
}

// oauthTokenEnv is the variable Claude Code reads a subscription token from.
const oauthTokenEnv = "CLAUDE_CODE_OAUTH_TOKEN"

// maxTaskBytes bounds a task in start.json. The broker bounds tasks first;
// this keeps the staged file within jail.AgentStartMaxBytes whatever it
// holds once JSON escapes it.
const maxTaskBytes = 256 << 10

// instructionsFile is agent's instructions file on the host, written at
// create.
func (r *Runtime) instructionsFile(agent string) string {
	return filepath.Join(r.c.InstructionsDir, agent+".md")
}

// writeInstructions stores text as agent's instructions, 0600, or removes
// the file when text is empty.
func (r *Runtime) writeInstructions(agent, text string) error {
	if len(text) > agentrt.MaxInstructionsBytes {
		return fmt.Errorf("podmanrt: instructions for %q are over %d bytes", agent, agentrt.MaxInstructionsBytes)
	}
	if text == "" {
		return r.removeInstructions(agent)
	}
	if err := os.MkdirAll(r.c.InstructionsDir, 0o700); err != nil {
		return fmt.Errorf("podmanrt: instructions directory: %w", err)
	}
	if err := fsutil.WriteFileAtomic(r.instructionsFile(agent), []byte(text), 0o600); err != nil {
		return fmt.Errorf("podmanrt: write instructions for %q: %w", agent, err)
	}
	return nil
}

func (r *Runtime) removeInstructions(agent string) error {
	if err := os.Remove(r.instructionsFile(agent)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("podmanrt: remove instructions for %q: %w", agent, err)
	}
	return nil
}

// readInstructions is agent's instructions; no file is none.
func (r *Runtime) readInstructions(agent string) (string, error) {
	b, err := fsutil.ReadRegularFile(r.instructionsFile(agent), agentrt.MaxInstructionsBytes)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("podmanrt: read instructions for %q: %w", agent, err)
	}
	return string(b), nil
}

// stageStart writes start.json for one start of rec in mode with task.
func (r *Runtime) stageStart(ctx context.Context, rec Record, mode, task string) error {
	if mode != ModeFresh && mode != ModeContinue {
		return fmt.Errorf("podmanrt: invalid start mode %q", mode)
	}
	if len(task) > maxTaskBytes {
		return fmt.Errorf("podmanrt: the task for %q is over %d bytes", rec.Name, maxTaskBytes)
	}
	instr, err := r.readInstructions(rec.Name)
	if err != nil {
		return err
	}
	b, err := json.Marshal(StartFile{V: StartFileVersion, Mode: mode, Task: task, Model: rec.Model, Instructions: instr})
	if err != nil {
		return fmt.Errorf("podmanrt: encode start file: %w", err)
	}
	if err := jail.StageAgentStart(ctx, r.c.Runner, rec.Name, b); err != nil {
		return fmt.Errorf("podmanrt: %w", err)
	}
	return nil
}

// stageEnv writes the subscription token to agent's env file and returns
// its path, which must be the one runArgv expects. The token is read at
// every start and refused when empty or when it holds a line break or a
// control character.
func (r *Runtime) stageEnv(ctx context.Context, agent string) (string, error) {
	if r.c.Credential == nil {
		return "", fmt.Errorf("podmanrt: %q is in subscription mode and no credential is configured", agent)
	}
	tok, err := r.c.Credential()
	if err != nil {
		return "", fmt.Errorf("podmanrt: read the subscription credential: %w", err)
	}
	tok = strings.TrimSpace(tok)
	if tok == "" || strings.ContainsFunc(tok, func(c rune) bool { return c < 0x20 || c == 0x7f }) {
		return "", errors.New("podmanrt: the subscription credential is empty or holds a line break or control character")
	}
	p, err := jail.StageAgentEnv(ctx, r.c.Runner, agent, []byte(oauthTokenEnv+"="+tok+"\n"))
	if err == nil && p != envFile(r.c, agent) {
		err = fmt.Errorf("the env file for %q is not at the expected path", agent)
	}
	if err != nil {
		// A failed stage may have written the file: remove it. The error
		// names the agent and the step, never the token.
		return "", errors.Join(fmt.Errorf("podmanrt: %w", err), jail.RemoveAgentEnv(cleanupCtx(ctx), r.c.Runner, agent))
	}
	return p, nil
}
