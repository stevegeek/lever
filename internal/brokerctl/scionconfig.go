package brokerctl

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/jail"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/scion/layout"
	"github.com/stevegeek/lever/internal/scion/projectmarker"
	"github.com/stevegeek/lever/internal/state"
)

// ScionConfigSound reports whether the tree's scion project configuration is
// as lever left it: the project tier empty (config.App.CheckScionProjectTier),
// and the marker's project-id, read in the guest at jp, naming the hub
// project lever recorded, or a local ID whose jail-side scion config pins
// hub.projectId to it (what register-project's re-init leaves; getProject
// reads that, and nil skips it). A worker that had .scion read-write could
// have planted either. Errors wrap broker.ErrScionConfigUnsafe for what the
// tree holds; any other error means lever could not tell.
func ScionConfigSound(ctx context.Context, app *config.App, st state.State, jr proc.Runner, getProject func(ctx context.Context, dir, key string) (string, error), jp string) error {
	if _, err := app.CheckScionProjectTier(); err != nil {
		return fmt.Errorf("%w: %w", broker.ErrScionConfigUnsafe, err)
	}
	rec, found, err := st.LoadHubIdentity()
	if err != nil {
		return err
	}
	if !found || rec.ProjectID == "" {
		return errors.New("lever has recorded no hub project for the tree yet; run `lever apply`")
	}
	id, err := jail.ReadProjectMarkerID(ctx, jr, jp)
	if err != nil {
		return fmt.Errorf("%w: %w", broker.ErrScionConfigUnsafe, err)
	}
	if id == rec.ProjectID {
		return nil
	}
	if getProject != nil {
		if pinned, err := getProject(ctx, jp, "hub.projectId"); err == nil && pinned == rec.ProjectID {
			return nil
		}
	}
	return fmt.Errorf("%w: the project marker %s names project %s, but lever recorded hub project %s and scion's config for that ID does not point at it",
		broker.ErrScionConfigUnsafe, path.Join(jp, layout.ProjectMarker, projectmarker.ProjectIDFile), id, rec.ProjectID)
}

// ScionConfigLatched errs, wrapping broker.ErrScionConfigLatched, while
// lever has a worker on record whose container mounted the tree's .scion
// (state.ScionConfigBreach). A record it cannot read counts.
func ScionConfigLatched(st state.State) error {
	rec, found, err := st.LoadScionConfigBreach()
	switch {
	case !found:
		return nil
	case err != nil:
		return fmt.Errorf("%w (%s is set but unreadable: %v)", broker.ErrScionConfigLatched, st.ScionConfigBreachFile(), err)
	}
	return fmt.Errorf("%w (worker %q mounted it at %q, at %s, recorded in %s)", broker.ErrScionConfigLatched, rec.Worker, rec.Mounts, rec.At.Format(time.RFC3339), st.ScionConfigBreachFile())
}

// latchScionConfig is broker.DispatchConfig.LatchScionConfig. With the
// state directory inside the tree an agent could remove the record, so it
// is not trusted to hold the latch: the error latches the broker in memory,
// until it restarts.
func latchScionConfig(st state.State, insideTree bool) func(worker string, mounts []string) error {
	return func(worker string, mounts []string) error {
		if insideTree {
			return fmt.Errorf("the state directory %s is inside the tree, where an agent could remove the record", st.Dir)
		}
		return st.SaveScionConfigBreach(state.ScionConfigBreach{Worker: worker, Mounts: mounts, At: time.Now().UTC()})
	}
}

// liveAgentContainers is broker.DispatchConfig.LiveContainers: the live
// containers of project's agents (jail.ContainerName), by agent name.
func liveAgentContainers(ctx context.Context, jr proc.Runner, project string) (map[string]string, error) {
	live, err := jail.LiveContainerStarts(ctx, jr)
	if err != nil {
		return nil, err
	}
	prefix := jail.ContainerName(project, "")
	out := map[string]string{}
	for name, key := range live {
		if agent, ok := strings.CutPrefix(name, prefix); ok && agent != "" {
			out[agent] = key
		}
	}
	return out, nil
}
