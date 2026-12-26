package config

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// ChatWake is chat.serve.instances[].wake: what the hub runs when a message
// waits for an agent of an instance that does not call the chat server, and
// the least time between two runs.
type ChatWake struct {
	Command     []string      `yaml:"command"`
	MinInterval time.Duration `yaml:"min_interval"`
}

const (
	DefaultWakeInterval = 5 * time.Minute
	minWakeInterval     = time.Minute
	maxWakeInterval     = 24 * time.Hour
	maxWakeArgs         = 32
	maxWakeArgBytes     = 1024
)

var chatWakeKeys = []string{"command", "min_interval"}

// EffectiveMinInterval is min_interval, or DefaultWakeInterval when unset.
func (w ChatWake) EffectiveMinInterval() time.Duration {
	if w.MinInterval == 0 {
		return DefaultWakeInterval
	}
	return w.MinInterval
}

// check refuses a command that is not one program by its path and its
// arguments. The errors name no argument: one may hold a secret.
func (w ChatWake) check() error {
	if len(w.Command) == 0 || len(w.Command) > maxWakeArgs {
		return fmt.Errorf("wake.command is a list of the program and its arguments, 1 to %d", maxWakeArgs)
	}
	for i, a := range w.Command {
		if len(a) > maxWakeArgBytes || !utf8.ValidString(a) || strings.ContainsFunc(a, unicode.IsControl) {
			return fmt.Errorf("wake.command: entry %d must be at most %d bytes of text with no control characters", i+1, maxWakeArgBytes)
		}
	}
	if !filepath.IsAbs(w.Command[0]) {
		return fmt.Errorf("wake.command: the program must be an absolute path (no shell runs it)")
	}
	if d := w.EffectiveMinInterval(); d < minWakeInterval || d > maxWakeInterval {
		return fmt.Errorf("wake.min_interval must be from %s to %s, as 5m", minWakeInterval, maxWakeInterval)
	}
	return nil
}
