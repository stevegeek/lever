package host

import (
	"errors"
	"fmt"
	"time"

	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/hostledger"
	"github.com/stevegeek/lever/v2/internal/state"
	"github.com/stevegeek/lever/v2/internal/usageledger"
)

// checkUsageLedger reports the last 24 hours of token usage from the
// broker's usage ledger, and fails when the ledger cannot be read or is
// unsafe (another user could write it, so its counts prove nothing).
func checkUsageLedger(app *config.App, st state.State, now time.Time) checkResult {
	const name = "token usage"
	if inside, what, _ := stateInTree(app, st); inside {
		return checkResult{name, true, "off: " + what + " (agents mount the tree), so the broker records no token usage", ""}
	}
	p := st.UsageLedger()
	s, err := usageledger.Summarize(p, now.Add(-24*time.Hour), now, []string{usageledger.ByAgent})
	if errors.Is(err, hostledger.ErrUnsafe) {
		return checkResult{name, false, "the usage ledger is unsafe: " + err.Error(), "chmod 700 " + p + " and 600 its files (and replace any symlink in it), or move it aside; the broker writes a new one"}
	}
	if err != nil {
		return checkResult{name, false, "cannot read the usage ledger: " + err.Error(), "check " + stateRel(st, p)}
	}
	if s.Total.Calls == 0 {
		return checkResult{name, true, "no Claude API calls in the last 24h (" + stateRel(st, p) + "/)", ""}
	}
	detail := fmt.Sprintf("last 24h: %d calls by %d agents, %s tokens (%s in, %s out, %s cache read, %s cache write); `lever usage` for more",
		s.Total.Calls, len(s.Rows), tokens(s.Total.Tokens()), tokens(s.Total.Input), tokens(s.Total.Output),
		tokens(s.Total.CacheRead), tokens(s.Total.CacheWrite))
	if s.Total.ErrorCalls > 0 {
		detail += fmt.Sprintf("; %d calls refused or failed", s.Total.ErrorCalls)
	}
	return checkResult{name, true, detail, ""}
}
