package agentrt

import (
	"fmt"
	"strings"
)

// TaskFlagError reports a flag-shaped task (see flagShaped): claude reads
// its prompt as an argument, and a task is never a flag.
type TaskFlagError struct {
	Prefix string
}

func (e *TaskFlagError) Error() string {
	return fmt.Sprintf("agent task begins with %q: a task is never a flag; start the task with a word", e.Prefix)
}

// flagShaped reports whether task's first token would parse as a flag: one or
// two dashes followed by a letter, or a token made only of dashes. A markdown
// list item ("- do x") or a negative number is a task.
func flagShaped(task string) bool {
	tok, _, _ := strings.Cut(task, " ")
	if tok == "" || tok[0] != '-' {
		return false
	}
	rest := strings.TrimLeft(tok, "-")
	if rest == "" {
		return tok == task
	}
	c := rest[0]
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// MaxInstructionsBytes caps StartOpts.Instructions: the text is staged in the
// agent's start directory and projected into its CLAUDE.md at every start,
// and a bound keeps a config mistake from becoming a huge file there.
const MaxInstructionsBytes = 512 * 1024

// CheckInstructions returns a named error when text cannot be sent as an
// agent's standing instructions: over MaxInstructionsBytes. Empty passes.
func CheckInstructions(text string) error {
	if n := len(text); n > MaxInstructionsBytes {
		return fmt.Errorf("agent instructions are %d bytes, over lever's %d-byte cap", n, MaxInstructionsBytes)
	}
	return nil
}

// MaxTaskBytes caps an agent's task. The task travels in the agent's start
// file, not on a command line; the cap only bounds what one start may carry.
const MaxTaskBytes = 96 << 10

// TaskTooLongError reports an agent's task over MaxTaskBytes.
type TaskTooLongError struct {
	Bytes int
}

func (e *TaskTooLongError) Error() string {
	return fmt.Sprintf("agent task is %d bytes, over lever's %d-byte cap; move standing instructions into instructions_file and keep the task a first turn", e.Bytes, MaxTaskBytes)
}

// CheckTask returns a *TaskTooLongError past MaxTaskBytes and a
// *TaskFlagError when the task is flag-shaped, for every agent, the
// manager's boot prompt included.
func CheckTask(task string) error {
	if n := len(task); n > MaxTaskBytes {
		return &TaskTooLongError{Bytes: n}
	}
	if flagShaped(task) {
		prefix, _, _ := strings.Cut(task, " ")
		return &TaskFlagError{Prefix: prefix}
	}
	return nil
}
