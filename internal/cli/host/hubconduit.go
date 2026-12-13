package host

import (
	"context"

	"github.com/stevegeek/lever/internal/conduit"
	"github.com/stevegeek/lever/internal/proc"
)

// conduitScion is what hubConduitControls asks the jail.
type conduitScion interface {
	ConduitControls(ctx context.Context) (bool, error)
	LiveHub(ctx context.Context) (conduit.LiveHub, error)
}

// jailConduit asks the jail's scion and its running hub.
type jailConduit struct{ jr proc.Runner }

// jailScionBin is the scion the jail runner finds on its PATH (lever
// installs it root-owned in /usr/local/bin).
const jailScionBin = "scion"

func (j jailConduit) ConduitControls(ctx context.Context) (bool, error) {
	return conduit.Controls(ctx, j.jr, jailScionBin)
}

func (j jailConduit) LiveHub(ctx context.Context) (conduit.LiveHub, error) {
	return conduit.ReadLiveHub(ctx, j.jr)
}

// hubConduitControls reports whether the jail's scion validates lever's
// conduit policy settings: the hub starts with the policy env whenever it
// does. Conduit itself stays pinned off (ensureHubExperiments).
func hubConduitControls(ctx context.Context, sc conduitScion) bool {
	controls, err := sc.ConduitControls(ctx)
	if err == nil {
		return controls
	}
	// A probe that did not answer must not drop the policy from a hub lever
	// started with it.
	live, lerr := sc.LiveHub(ctx)
	return lerr == nil && len(live.Env) > 0
}
