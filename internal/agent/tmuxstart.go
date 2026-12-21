package agent

import (
	"fmt"
	"regexp"
	"strings"
)

// The tmux session and window the agent runs in: lever's delivery and
// probes target lever:agent.
const (
	TmuxSession = "lever"
	TmuxWindow  = "agent"
	tmuxTarget  = TmuxSession + ":" + TmuxWindow
)

// selfRE is a lever-agent path init may put in the pane's command: a plain
// path, with nothing a shell would read as more than one word.
var selfRE = regexp.MustCompile(`^[A-Za-z0-9._/+-]{1,256}$`)

// harnessEnv is what init adds to the container's environment for tmux and
// so for Claude (stage 2 plan section 1.5, as spike S4 corrected it). No
// ANTHROPIC_MODEL: the model goes to claude --model. The host names one for
// every agent it creates now (config.DefaultModel); a record from before
// keeps none and gets no --model.
var harnessEnv = []string{
	"ANTHROPIC_DEFAULT_HAIKU_MODEL=claude-haiku-4-5",
	providerManagedEnv + "=1",
	"DISABLE_AUTOUPDATER=1",
	"CLAUDE_CODE_ENABLE_TELEMETRY=0",
	// No D-Bus session bus: a libsecret lookup by a tool the agent runs
	// would otherwise start dbus and keyring daemons that are never reaped.
	"DBUS_SESSION_BUS_ADDRESS=disabled:",
	"COLORTERM=truecolor",
}

// providerManagedEnv tells Claude Code that the host manages its provider,
// which hides its model upgrade and fallback dialogs. With it set Claude Code
// also ignores ANTHROPIC_AUTH_TOKEN and ANTHROPIC_BASE_URL from settings.json,
// so an api-key agent is "Not logged in": only a subscription agent gets it
// (T2034).
const providerManagedEnv = "CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST"

// agentEnv is the environment tmux and Claude start with: base with
// harnessEnv over it, less providerManagedEnv for an api-key agent, wherever
// it came from (an image ENV included).
func agentEnv(base []string, llmAuth string) []string {
	env := withEnv(base, harnessEnv)
	if llmAuth != LLMAuthAPIKey {
		return env
	}
	out := env[:0]
	for _, kv := range env {
		if k, _, _ := strings.Cut(kv, "="); k != providerManagedEnv {
			out = append(out, kv)
		}
	}
	return out
}

// withEnv returns base with every name in add set to add's value: an
// existing entry is replaced, so each name appears once.
func withEnv(base, add []string) []string {
	names := map[string]bool{}
	for _, kv := range add {
		k, _, _ := strings.Cut(kv, "=")
		names[k] = true
	}
	out := make([]string, 0, len(base)+len(add))
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if !names[k] {
			out = append(out, kv)
		}
	}
	return append(out, add...)
}

// tmuxStartArgv is the one tmux command that starts the server with no
// config file from the home and the agent's session with the harness in it.
// The pane command is fixed and holds no task, so tmux's 16 KiB command
// limit no longer bounds the task.
func tmuxStartArgv(tmux, self, workspace string) ([]string, error) {
	if !selfRE.MatchString(self) {
		return nil, fmt.Errorf("tmux: lever-agent path %q is not a plain path", self)
	}
	argv := []string{tmux, "-f", "/dev/null", "start-server"}
	for _, opt := range [][]string{
		{"-g", "default-terminal", "xterm-256color"},
		{"-g", "history-limit", "10000"},
		{"-s", "escape-time", "0"},
		{"-g", "extended-keys", "always"},
		{"-as", "terminal-features", "xterm*:extkeys"},
		{"-g", "mouse", "on"},
		{"-g", "window-size", "latest"},
		{"-g", "allow-passthrough", "off"},
		{"-s", "set-clipboard", "off"},
		{"-g", "status-left", "[lever] "},
	} {
		argv = append(argv, ";", "set-option")
		argv = append(argv, opt...)
	}
	return append(argv, ";", "new-session", "-d", "-P", "-F", "#{pid}", "-s", TmuxSession, "-n", TmuxWindow,
		"-x", "200", "-y", "50", "-c", workspace, "exec "+self+" harness"), nil
}
