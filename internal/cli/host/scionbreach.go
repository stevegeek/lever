package host

import (
	"context"
	"fmt"

	"github.com/stevegeek/lever/internal/brokerctl"
	"github.com/stevegeek/lever/internal/state"
)

// clearScionConfigLatch is apply.Deps.ClearScionConfigLatch. The latch
// (state.ScionConfigBreach) holds every worker start after one mounted the
// tree's .scion. Only the operator runs apply, so an apply that finds the
// tree's scion project configuration sound (sound: brokerctl.ScionConfigSound)
// clears it, and one that does not fails with what is wrong.
func clearScionConfigLatch(ctx context.Context, st state.State, jp string, sound func(ctx context.Context, jp string) error, log func(string, ...any)) error {
	latched := brokerctl.ScionConfigLatched(st)
	if latched == nil {
		return nil
	}
	if err := sound(ctx, jp); err != nil {
		return fmt.Errorf("%v; lever keeps refusing every worker start: %w. Fix what it names, check the tree's .scion for anything else lever did not write, then run `lever apply` again", latched, err)
	}
	if err := st.RemoveScionConfigBreach(); err != nil {
		return err
	}
	log("lever: %v; the tree's scion project configuration checks out (no templates, harness-configs or settings, and its project-id names lever's project), so workers may start again", latched)
	return nil
}
