package host

import (
	"context"

	"github.com/stevegeek/lever/v2/internal/backend/guest"
	"github.com/stevegeek/lever/v2/internal/proc"
)

// checkJailRules is whether the jail's network rules were put in place in the
// VM's running boot. Without them the broker starts no agent.
func checkJailRules(ctx context.Context, jr proc.Runner) checkResult {
	const check = "jail network rules"
	if err := guest.CheckEgressStamp(ctx, jr); err != nil {
		return checkResult{check, false, "not known to be in place since the jail VM started, so no agent starts", "run `lever start`"}
	}
	return checkResult{check, true, "in place since the jail VM started", ""}
}
