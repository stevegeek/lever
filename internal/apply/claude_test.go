package apply

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/jail"
)

func TestWarnManagerClaude(t *testing.T) {
	var logs []string
	var refs []string
	app := &config.App{Name: "assistant", Manager: config.Manager{
		ClaudeSettings: config.ClaudeSettings{AutoCompactWindow: 400000}, AfterCompactNote: "Re-read NOTES.md"}}
	r := &run{app: app, d: Deps{Log: func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }}}
	read := func(d jail.ClaudeDelivered, err error) func(context.Context, string) (jail.ClaudeDelivered, error) {
		return func(_ context.Context, ref string) (jail.ClaudeDelivered, error) {
			refs = append(refs, ref)
			return d, err
		}
	}

	r.warnManagerClaude(context.Background(), "/lever/proj")
	if len(logs) != 0 {
		t.Fatalf("no reader: %q", logs)
	}

	r.d.ReadClaudeSettings = read(jail.ClaudeDelivered{AutoCompactWindow: 400000, NoteSum: jail.NoteSum("Re-read NOTES.md")}, nil)
	r.warnManagerClaude(context.Background(), "/lever/proj")
	if len(logs) != 0 || refs[0] != jail.ContainerName("proj", "assistant") {
		t.Fatalf("as configured: logs %q refs %q", logs, refs)
	}

	r.d.ReadClaudeSettings = read(jail.ClaudeDelivered{AutoCompactWindow: 200000}, nil)
	r.warnManagerClaude(context.Background(), "/lever/proj")
	if len(logs) != 1 || !strings.Contains(logs[0], "runs with claude settings window 200000, but the config sets window 400000, after-compact note") ||
		!strings.Contains(logs[0], "lever stop && lever start") || !strings.Contains(logs[0], "make lever-image") ||
		strings.Contains(logs[0], "--fresh") {
		t.Fatalf("differs: %q", logs)
	}

	logs = nil
	r.d.ReadClaudeSettings = read(jail.ClaudeDelivered{}, errors.New("boom"))
	r.warnManagerClaude(context.Background(), "/lever/proj")
	if len(logs) != 0 {
		t.Fatalf("a failed read is the doctor row's to report: %q", logs)
	}

	// Config removed while the manager still holds lever's values: warn.
	r.app = &config.App{Name: "assistant"}
	r.d.ReadClaudeSettings = read(jail.ClaudeDelivered{AutoCompactWindow: 400000}, nil)
	r.warnManagerClaude(context.Background(), "/lever/proj")
	if len(logs) != 1 || !strings.Contains(logs[0], "runs with claude settings window 400000, but the config sets none") {
		t.Fatalf("removed: %q", logs)
	}
	logs = nil

	r.d.ReadClaudeSettings = read(jail.ClaudeDelivered{}, nil)
	r.warnManagerClaude(context.Background(), "/lever/proj")
	if len(logs) != 0 {
		t.Fatalf("unset: %q", logs)
	}
}

func TestWarnManagerStatusLine(t *testing.T) {
	var logs []string
	off := false
	r := &run{app: &config.App{Name: "assistant"}, d: Deps{Log: func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }}}
	read := func(d jail.ClaudeDelivered) {
		logs = nil
		r.d.ReadClaudeSettings = func(context.Context, string) (jail.ClaudeDelivered, error) { return d, nil }
		r.warnManagerClaude(context.Background(), "/lever/proj")
	}

	read(jail.ClaudeDelivered{AgentViewOff: true, StatusLine: true})
	if len(logs) != 0 {
		t.Fatalf("on as configured: %q", logs)
	}
	read(jail.ClaudeDelivered{})
	if len(logs) != 0 {
		t.Fatalf("a file boot did not write: %q", logs)
	}
	read(jail.ClaudeDelivered{AgentViewOff: true})
	if len(logs) != 1 || !strings.Contains(logs[0], "status line off, but the config turns it on") || !strings.Contains(logs[0], "lever stop && lever start") {
		t.Fatalf("turned on: %q", logs)
	}

	r.app.StatusLine = &off
	read(jail.ClaudeDelivered{AgentViewOff: true})
	if len(logs) != 0 {
		t.Fatalf("off as configured: %q", logs)
	}
	read(jail.ClaudeDelivered{StatusLine: true})
	if len(logs) != 1 || !strings.Contains(logs[0], "status line on, but the config turns it off") {
		t.Fatalf("turned off: %q", logs)
	}
}
