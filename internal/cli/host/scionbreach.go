package host

import (
	"context"
	"fmt"
	"strings"

	"github.com/stevegeek/lever/internal/brokerctl"
	"github.com/stevegeek/lever/internal/jail"
	"github.com/stevegeek/lever/internal/state"
	"github.com/stevegeek/lever/internal/termsafe"
)

// clearScionConfigLatch is apply.Deps.ClearScionConfigLatch. The latch
// (state.ScionConfigBreach) holds every worker start after one mounted the
// tree's .scion. Only the operator runs apply, so an apply that finds the
// tree's scion project configuration sound (sound: brokerctl.ScionConfigSound)
// clears it, and one that does not fails with what is wrong. It also fails
// while a worker container is live (workersLive, podman's view, names every
// live agent container but the manager's) or podman cannot say: the
// breaching worker, if its stop failed, could write .scion again right
// after the check.
func clearScionConfigLatch(ctx context.Context, st state.State, jp string, sound func(ctx context.Context, jp string) error, workersLive func(ctx context.Context) ([]string, error), log func(string, ...any)) error {
	latched := brokerctl.ScionConfigLatched(st)
	if latched == nil {
		return nil
	}
	running, err := workersLive(ctx)
	if err == nil && len(running) > 0 {
		for i, n := range running {
			running[i] = termsafe.Sanitize(n)
		}
		err = fmt.Errorf("worker containers still running: %s", strings.Join(running, ", "))
	}
	if err != nil {
		return fmt.Errorf("%v; lever clears that only while no worker runs, and %w. Stop them (`lever worker stop <name>`), check the tree's .scion, then run `lever apply` again", latched, err)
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

// liveWorkerContainers names the live containers of project's agents other
// than the manager's (jail.LiveContainers, jail.ContainerName).
func liveWorkerContainers(ctx context.Context, live func(context.Context) ([]string, error), project, manager string) ([]string, error) {
	names, err := live(ctx)
	if err != nil {
		return nil, err
	}
	prefix := jail.ContainerName(project, "")
	var out []string
	for _, n := range names {
		if strings.HasPrefix(n, prefix) && n != jail.ContainerName(project, manager) {
			out = append(out, n)
		}
	}
	return out, nil
}
