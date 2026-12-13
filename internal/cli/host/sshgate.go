package host

import (
	"context"
	"errors"
	"fmt"

	"github.com/stevegeek/lever/internal/apply"
	"github.com/stevegeek/lever/internal/conduit"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/proc"
)

// sshOffPrefix leads every message that says why `lever ssh` is not
// available.
const sshOffPrefix = "lever ssh"

// conduitScion is what the gate asks the jail.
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

// sshGate held the decision whether conduit may be on for `lever ssh`.
// `lever ssh` and ssh.enabled are gone (stage 3), so on is never set and
// why stays empty; the gate keeps only controls, which decides whether the
// hub starts with the policy env, and policyLive for the experiments pin.
type sshGate struct {
	// controls: the jail's scion validates the policy settings. It decides
	// whether the hub starts with the policy env at all.
	controls bool
	// on: conduit is wanted on in this apply. Never set from stage 3.
	on bool
	// why says why conduit is off when it was asked for. Never set from
	// stage 3.
	why    string
	policy conduit.Policy
	sc     conduitScion
}

// newSSHGate probes the jail. `lever ssh` and ssh.enabled are gone (stage
// 3), so conduit stays off: it asks the jail's scion only whether it has the
// controls (the policy env is set whenever it does). The runner is unused,
// kept for the caller until stage 5 deletes the gate with the hub.
func newSSHGate(ctx context.Context, app *config.App, sc conduitScion, _ proc.Runner) sshGate {
	g := sshGate{policy: apply.ConduitPolicy(app), sc: sc}
	controls, err := sc.ConduitControls(ctx)
	g.controls = err == nil && controls
	if err != nil {
		// A probe that did not answer must not drop the policy from a hub
		// lever started with it: conduit may still be on until the
		// experiments pin turns it off later in this apply.
		if live, lerr := sc.LiveHub(ctx); lerr == nil && len(live.Env) > 0 {
			g.controls = true
		}
	}
	return g
}

// policyLive returns nil only when a hub runs with an environment that sets
// at least lever's policy (conduit.Policy.Covers).
func (g sshGate) policyLive(ctx context.Context) error {
	if g.sc == nil {
		return errors.New("no scion to ask")
	}
	live, err := g.sc.LiveHub(ctx)
	if err != nil {
		return fmt.Errorf("reading the running hub: %w", err)
	}
	if !live.Running {
		return errors.New("no hub is running")
	}
	if !g.policy.Covers(live.Env) {
		return errors.New("the running hub was not started with lever's conduit policy")
	}
	return nil
}
