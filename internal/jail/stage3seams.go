package jail

import (
	"context"
	"fmt"
	"strings"

	"github.com/stevegeek/lever/internal/proc"
)

// Stage 3 seams. No hub token is staged for an attach any more (stage 3,
// package 5): lever attach on podman needs none. Package 4 rewrites
// internal/cli/host's attach and doctor, which still call what is kept here
// (StageHubToken and WithHubTokenFromFile in attach.go; AgentProbe.HubToken
// and HubTokenTimes in agentprobe.go, read by doctor_checks.go and
// stop_test.go). The packages ship in one release: this file, its test,
// AgentProbe.HubToken with HubTokenTimes and ErrTokenShape go with package
// 4's merge.
//
// AttachArgv: stdin is the user's terminal, so StageHubToken writes a 0600
// file in the run user's XDG_RUNTIME_DIR (a 0700 tmpfs), which
// hubTokenReadScript reads and removes before the exec. The script refuses
// to run without XDG_RUNTIME_DIR rather than fall back to a shared path.

const hubTokenFile = "$XDG_RUNTIME_DIR/lever-hub.pat"

// stageHubTokenScript removes the old file first so the write never follows
// a planted link and the mode is set by umask, not inherited.
const stageHubTokenScript = `[ -n "$XDG_RUNTIME_DIR" ] || exit 1; umask 077; rm -f "` + hubTokenFile + `" && cat > "` + hubTokenFile + `"`

// hubTokenReadScript removes the file before the exec, so the PAT is not at
// rest in the guest for the session: the attach is a syscall.Exec on the
// host, so nothing host-side could clean up afterwards. `$(…)` strips
// trailing newlines only, which the token never carries.
const hubTokenReadScript = `[ -n "$XDG_RUNTIME_DIR" ] || exit 1; t=$(cat "` + hubTokenFile + `") || exit 1; rm -f "` + hubTokenFile + `"; export ` + hubTokenEnv + `="$t"; exec "$@"`

// StageHubToken writes tok (mode 0600) to the run user's runtime directory
// inside the jail for WithHubTokenFromFile; the token travels on stdin. Call
// it right before every attach: the read script removes the file, so an
// attach without a fresh stage fails rather than run token-less.
func StageHubToken(ctx context.Context, r proc.Runner, tok string) error {
	if tok == "" {
		return fmt.Errorf("staging hub token: empty token")
	}
	if err := checkHubToken(tok); err != nil {
		return fmt.Errorf("staging hub token: %w", err)
	}
	res, err := r.RunStdin(ctx, strings.NewReader(tok), nil, "sh", "-c", stageHubTokenScript)
	if err != nil {
		return fmt.Errorf("staging hub token in the jail: %w: %s", err, strings.TrimSpace(res.Stderr))
	}
	return nil
}

// WithHubTokenFromFile wraps an in-jail interactive command so the guest
// shell exports the token StageHubToken staged, then execs inner unchanged.
func WithHubTokenFromFile(inner []string) []string {
	return append([]string{"sh", "-c", hubTokenReadScript, "_"}, inner...)
}
