package config

import (
	"fmt"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/stevegeek/lever/v2/internal/wire"
)

// ClaudeSettings is the allowlisted part of an agent's Claude Code settings
// that lever delivers. An unknown key is a load error, so a typo never
// passes as an unset value. A new key also needs its check in validate and
// its delivery in wire.Claude and lever-agent boot.
type ClaudeSettings struct {
	// AutoCompactWindow is Claude Code's CLAUDE_CODE_AUTO_COMPACT_WINDOW, in
	// tokens.
	AutoCompactWindow int `yaml:"auto_compact_window"`
	// OwnHooks lets the agent run Claude Code hooks beside lever's. Unset:
	// true for the manager, false for a worker or a template's agent.
	OwnHooks *bool `yaml:"own_hooks" json:",omitempty"`
}

var claudeSettingKeys = []string{"auto_compact_window", "own_hooks"}

// UnmarshalYAML is strict, unlike the rest of the config.
func (c *ClaudeSettings) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: claude_settings must be a mapping", n.Line)
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := n.Content[i]
		if !slices.Contains(claudeSettingKeys, k.Value) {
			return fmt.Errorf("line %d: claude_settings: unknown key %q (lever delivers only: %s)", k.Line, k.Value, strings.Join(claudeSettingKeys, ", "))
		}
	}
	type plain ClaudeSettings
	return n.Decode((*plain)(c))
}

func claudeFor(s ClaudeSettings, note string, statusLineOff, ownHooks bool) *wire.Claude {
	c := &wire.Claude{AutoCompactWindow: s.AutoCompactWindow, AfterCompactNote: note, StatusLineOff: statusLineOff, ManagedHooksOnly: !ownHooks}
	if s.OwnHooks != nil {
		c.ManagedHooksOnly = !*s.OwnHooks
	}
	if c.IsZero() {
		return nil
	}
	return c
}

// StatusLineOn reports whether agents show lever's Claude Code status line:
// true unless status_line is false.
func (a *App) StatusLineOn() bool {
	return a.StatusLine == nil || *a.StatusLine
}

// ManagerClaude is the manager's Claude Code config for its bootstrap
// envelope; nil when none is set.
func (a *App) ManagerClaude() *wire.Claude {
	return claudeFor(a.Manager.ClaudeSettings, a.Manager.AfterCompactNote, !a.StatusLineOn(), true)
}

// WorkerClaude is worker g's Claude Code config. The window and the note are
// g's own, not inherited from the manager: they describe one agent's work.
// The status line is the instance's.
func (a *App) WorkerClaude(g Worker) *wire.Claude {
	return claudeFor(g.ClaudeSettings, g.AfterCompactNote, !a.StatusLineOn(), false)
}

func validateClaude(who string, s ClaudeSettings, note string) error {
	if err := claudeFor(s, note, false, true).Validate(); err != nil {
		return fmt.Errorf("config: %s: %w", who, err)
	}
	return nil
}
