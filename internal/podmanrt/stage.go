package podmanrt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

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
	// The broker checks tasks first; this is the same check (init's cap,
	// never flag-shaped), so a start init would refuse is never staged.
	if err := agentrt.CheckTask(task); err != nil {
		return fmt.Errorf("podmanrt: the task for %q: %w", rec.Name, err)
	}
	if strings.ContainsRune(task, 0) || !utf8.ValidString(task) {
		return fmt.Errorf("podmanrt: the task for %q holds a NUL or is not UTF-8", rec.Name)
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

// SweepEnvFiles removes every env file in the guest. The broker calls it
// once at start: lever writes none now, but one an older lever left holds
// the subscription token.
func (r *Runtime) SweepEnvFiles(ctx context.Context) error {
	return jail.SweepAgentEnv(ctx, r.c.Runner)
}
