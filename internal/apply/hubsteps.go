package apply

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/hubauth"
	"github.com/stevegeek/lever/internal/imageref"
	"github.com/stevegeek/lever/internal/scion"
	"github.com/stevegeek/lever/internal/scion/layout"
	"github.com/stevegeek/lever/internal/wait"
)

// The hub steps: scion-server, register-project and their helpers. The hub
// still serves web identity until stage 4; no agent starts through it. With
// managermigrate.go, these are the only files of the package that call
// scion (TestOnlyTheHubStepsCallScion).

// HubClient is the scion client the hub steps drive in the jail.
type HubClient = scion.Client

// scionServer runs the scion-server step. It restarts a running hub only when
// it was started with other auth settings, another key, or another argv than
// this run wants (HubRestartReason), or when the guest's key file or
// settings changed in a way the hub reads only at startup: a restart drops
// every agent's hub connection.
func (r *run) scionServer(ctx context.Context) error {
	telemetryChanged, err := r.d.EnsureScionTelemetry(ctx)
	if err != nil {
		return fmt.Errorf("scion telemetry: %w", err)
	}
	if telemetryChanged {
		r.d.Log("lever: telemetry in the jail's scion settings is now off; a hub that was already running keeps the old setting until `lever stop && lever up`")
	}
	guestRestart, err := r.d.EnsureHubAuth(ctx)
	if err != nil {
		return fmt.Errorf("hub auth: %w", err)
	}
	opts := r.hubServerOpts()
	live, err := r.d.Scion.RunningHub(ctx)
	if err != nil {
		return fmt.Errorf("hub auth: %w", err)
	}
	if live.Running && r.d.HubConduitEnv != nil {
		env, err := r.d.HubConduitEnv(ctx)
		if err != nil {
			return fmt.Errorf("hub conduit policy: %w", err)
		}
		live.Env = maps.Clone(live.Env)
		if live.Env == nil {
			live.Env = map[string]string{}
		}
		maps.Copy(live.Env, env)
	}
	reason := HubRestartReason(live, opts)
	if reason == "" && guestRestart != "" && live.Running {
		reason = "what it reads at start changed: " + guestRestart
	}
	if reason != "" {
		// The database settings the hub reads at start go in first, so this one
		// restart takes them too and hub-identity has none left to make.
		if r.d.BeforeHubRestart != nil {
			if err := r.d.BeforeHubRestart(ctx); err != nil {
				r.d.Log("lever: %v; hub-identity pins them after the restart", err)
			}
		}
		return RestartHub(ctx, r.app, r.d, reason)
	}
	// On a running hub the start only waits until it answers.
	if err := r.d.Scion.ServerStart(ctx, opts); err != nil {
		return err
	}
	if !live.Running {
		if err := hubBrokerOnline(ctx, r.d, hubColdBroker); err != nil {
			return fmt.Errorf("scion-server: %w", err)
		}
		return nil
	}
	// A hub that kept running: its runtime broker is only looked at (the
	// project's hub link needs one); the wait is fail-soft.
	if _, err := r.d.WaitBrokerReady(ctx, scionGlobalProject); err != nil {
		return fmt.Errorf("scion-server: waiting for runtime broker: %w", err)
	}
	return nil
}

// RestartHub is the one way lever restarts the hub: stop it (stop-then-start,
// not scion server restart, which replays the old argv without this run's
// env and refuses when no daemon runs), converge the guest settings it reads
// at start again (agents can rewrite them while it runs), start it, and hold
// it to the start's postcondition (hubBrokerOnline). reason, when set, is
// logged.
func RestartHub(ctx context.Context, app *config.App, d Deps, reason string) error {
	if reason != "" {
		d.Log("lever: restarting the hub: %s", reason)
	}
	if err := d.Scion.ServerStop(ctx); err != nil {
		return fmt.Errorf("restart the hub: %w", err)
	}
	if _, err := d.EnsureHubAuth(ctx); err != nil {
		return fmt.Errorf("the hub is stopped: it was stopped for a restart, and converging its settings before the start failed (%w); fix the cause and run `lever up`, which starts it again", err)
	}
	opts := HubServerOpts(app, d.HubSessionSecret, d.HubAuthEnv)
	opts.Progress = d.Log
	if err := d.Scion.ServerStart(ctx, opts); err != nil {
		return fmt.Errorf("the hub is stopped: it was stopped for a restart, and starting it again failed (%w); fix the cause and run `lever up`, which starts it again", err)
	}
	return hubBrokerOnline(ctx, d, hubRestartedBroker)
}

// hubRestartedBroker and hubColdBroker bound the wait, after lever restarted
// or started the hub, for its runtime broker. A cold start also covers a
// freshly booted VM, where the broker's first connect is slowest.
var (
	hubRestartedBroker = wait.Spec{Name: "the hub's runtime broker to come online after the restart",
		Budget: 2 * time.Minute, MinAttempts: 3, Interval: time.Second, MaxInterval: 5 * time.Second}
	hubColdBroker = wait.Spec{Name: "the hub's runtime broker to come online after the start",
		Budget: 5 * time.Minute, MinAttempts: 3, Interval: time.Second, MaxInterval: 5 * time.Second}
)

// hubBrokerOnline is the postcondition of a hub lever started: the hub
// answers (ServerStart waited for that) and its runtime broker is online. A
// hub that serves before its broker registers fails every agent create and
// resume, so this is a hard requirement. A probe error is evidence, not the
// end of the wait: the hub may still be settling.
func hubBrokerOnline(ctx context.Context, d Deps, s wait.Spec) error {
	err := wait.For(ctx, s, func(ctx context.Context) wait.Result {
		online, seen, err := d.BrokerOnline(ctx)
		switch {
		case err != nil:
			return wait.NotYetErr(err)
		case online:
			return wait.Ready()
		}
		return wait.NotYet(seen)
	})
	if errors.Is(err, wait.ErrTimeout) {
		return fmt.Errorf("the hub is running, but its runtime broker did not come online: %w; "+
			"check the hub's log in the jail (~/.scion/server.log), then run `lever up` again", err)
	}
	return err
}

// HubRestartReason says why a running hub does not match the start opts, or ""
// when it does (or none runs). It compares the env lever pins, dev auth (a hub
// an operator started by hand gets scion's dev-auth default), a non-loopback
// --host and the web assets argv that toggling remote access changes. scion re-execs its daemon
// with a normalised argv, so the argv is compared flag by flag, not as a whole.
func HubRestartReason(live scion.RunningHub, want scion.ServerOpts) string {
	if !live.Running {
		return ""
	}
	for k, v := range want.Env {
		if got, ok := live.Env[k]; !ok || got != v {
			return fmt.Sprintf("it was started without lever's %s setting", k)
		}
	}
	for k := range live.Env {
		if _, ok := want.Env[k]; !ok {
			return fmt.Sprintf("it was started with %s, which lever does not set", k)
		}
	}
	if flagValue(live.Argv, "--dev-auth") != "false" {
		return "it was started without --dev-auth=false"
	}
	// No --host is scion's workstation default, 127.0.0.1; any other
	// value is a hub listening beyond guest loopback.
	if got := flagValue(live.Argv, "--host"); got != "" && got != scion.HubBindHost {
		return fmt.Sprintf("it binds %q, lever wants %s", got, scion.HubBindHost)
	}
	if got := flagValue(live.Argv, "--web-assets-dir"); got != want.WebAssetsDir {
		return fmt.Sprintf("its web assets argv is %q, lever wants %q", got, want.WebAssetsDir)
	}
	return ""
}

// flagValue returns the value of --name=value or --name value in argv; a bare
// boolean --name reads as "true".
func flagValue(argv []string, name string) string {
	for i, a := range argv {
		if v, ok := strings.CutPrefix(a, name+"="); ok {
			return v
		}
		if a == name {
			if i+1 < len(argv) && !strings.HasPrefix(argv[i+1], "-") {
				return argv[i+1]
			}
			return "true"
		}
	}
	return ""
}

// scionGlobalProject is the value of scion's -g flag that names its global
// settings (~/.scion, made by init-machine) instead of a project directory.
const scionGlobalProject = "global"

// hubServerOpts makes the run's log the start's progress sink, so a slow cold
// start says it is waiting.
func (r *run) hubServerOpts() scion.ServerOpts {
	opts := HubServerOpts(r.app, r.d.HubSessionSecret, r.d.HubAuthEnv)
	opts.Progress = r.d.Log
	return opts
}

// HubServerOpts is the one description of how lever starts the hub for a
// config. Every start and restart shares it: a restart exists to replace an
// argv that no longer matches the config, and a second copy could re-apply the
// flags it should drop.
func HubServerOpts(app *config.App, sessionSecret string, authEnv map[string]string) scion.ServerOpts {
	opts := scion.ServerOpts{
		WebPort:       scion.DefaultHubPort,
		DevAuth:       false,
		EnableWeb:     app.RemoteEnabled(),
		SessionSecret: sessionSecret,
		Env:           authEnv,
	}
	if app.ScionWebAssets() {
		// Same predicate as the asset staging, so the flag never points at an empty
		// directory (see ServerOpts.WebAssetsDir).
		opts.WebAssetsDir = layout.WebAssetsDir
	}
	return opts
}

// ImageRegistry is the registry prefix scion rewrites an unqualified agent
// image name to. Agents lever starts run a qualified name scion never rewrites
// (imageref.Agent); the pin keeps an agent from pointing a record still on an
// unqualified name at an image of its own. scion keeps only the last path
// component, so such a record on x or a/x runs lever.local/x: the name
// load-image gives lever's freshly loaded x, or, with none loaded, a name the
// jail's registries.conf blocks (guest.go), so the start fails instead of resolving through podman's
// short-name path to a stale localhost/ image or a Docker Hub pull.
const ImageRegistry = imageref.Registry

// AgentRuntime is the container runtime the jail's scion starts agents with:
// load-image fills rootless podman's store, and the warm-up builds podman's
// layer copy.
const AgentRuntime = "podman"

func (r *run) registerProject(ctx context.Context, s Step) error {
	jp := JailPath(s.Target, r.app.Tree, r.d.JailMount)

	// Observe before anything destructive: a suspended agent record survives lever
	// stop and lever up, and its project linkage lives in this registration, so
	// tearing it down orphans the record and breaks scion resume. A query error or
	// an unsound registration (zero, duplicate or torn) falls through to the
	// destructive path: fail open, never a hard failure over an observe read.
	if ok, err := r.d.ScionProjectRegistered(ctx, jp); err == nil && ok {
		// The recorded hub endpoint can be another port's (a link made against a
		// throwaway hub), and this path skips the re-init that would rewrite it.
		if err := r.d.RepairScionHubEndpoint(ctx, jp); err != nil {
			return err
		}
		linked, err := r.d.ProjectLinked(ctx, jp)
		if err != nil {
			return fmt.Errorf("register-project: %w", err)
		}
		if !linked {
			// hub-identity registered the project with this ID and name, so the link
			// takes scion's already-linked path, which a project PAT may run. Its
			// agent sync needs a runtime broker on the project.
			if err := r.d.EnsureProjectProvider(ctx, jp); err != nil {
				return err
			}
			if err := r.hubLink(ctx, jp); err != nil {
				return err
			}
			if linked, err = r.d.ProjectLinked(ctx, jp); err != nil {
				return fmt.Errorf("register-project: %w", err)
			} else if !linked {
				return fmt.Errorf("register-project: scion hub link ran but the project is still not linked to the hub project lever recorded")
			}
		}
		return r.settleProject(ctx, jp)
	}

	if r.d.RefuseReregister != nil {
		if err := r.d.RefuseReregister(ctx, jp); err != nil {
			return fmt.Errorf("register-project: %w", err)
		}
	}

	// Remove the stale marker's project-id, so scion init records a new ID
	// rather than one whose registration is gone or torn.
	//
	// The removal must go through the jail's own filesystem view. Over the VirtioFS
	// bind mount a host-side unlink is not promptly visible to the guest.
	if err := r.d.RemoveProjectMarker(ctx, jp); err != nil {
		return err
	}
	// Clear stale registrations first so scion init leaves exactly one per
	// workspace.
	if err := r.d.RemoveScionProjectConfigs(ctx, jp); err != nil {
		return err
	}
	if err := r.d.Scion.InitProject(ctx, jp); err != nil {
		return err
	}
	if err := r.pinHubProject(ctx, jp); err != nil {
		return err
	}
	if err := r.d.EnsureProjectProvider(ctx, jp); err != nil {
		return err
	}
	if err := r.hubLink(ctx, jp); err != nil {
		return err
	}
	return r.settleProject(ctx, jp)
}

// pinHubProject points the fresh registration at the hub's existing record of
// this project before the link. The re-init generated a new local ID, and a
// hub link under the controller PAT refuses an ID the hub does not know (a
// user token cannot register a project) instead of matching by name. With no
// record on the hub yet, the link decides as before.
func (r *run) pinHubProject(ctx context.Context, jp string) error {
	name := path.Base(jp)
	id, err := r.d.Scion.HubProjectID(ctx, name)
	if err != nil {
		return fmt.Errorf("looking up the hub's record of project %q: %w", name, err)
	}
	if id == "" {
		return nil
	}
	if err := r.d.Scion.PinHubProject(ctx, jp, id); err != nil {
		return fmt.Errorf("pointing %s at hub project %s: %w", jp, id, err)
	}
	return nil
}

// hubLinkRetryDelays are the waits before each retry of a hub link that failed
// with no_runtime_broker. Short first, so a broker that registers moments late
// costs a second; doubling reaches 31 s for a slow cold start.
var hubLinkRetryDelays = []time.Duration{1 * time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second}

// hubLink retries a 422 no_runtime_broker: the link's agent sync creates agents
// on the hub, which fails until the runtime broker registers, and the
// scion-server step's fail-soft wait gives up at 30 s while a cold Lima start
// can take longer. Only that error is retried; re-linking a linked project is
// scion's "already linked" path.
func (r *run) hubLink(ctx context.Context, jp string) error {
	err := r.d.Scion.HubLink(ctx, jp)
	for _, d := range hubLinkRetryDelays {
		if err == nil || !strings.Contains(err.Error(), "no_runtime_broker") {
			return err
		}
		r.d.Log("register-project: the hub has no runtime broker yet (no_runtime_broker); retrying the hub link in %s", d)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d):
		}
		err = r.d.Scion.HubLink(ctx, jp)
	}
	return err
}

// settleProject is the hub-side project state both register paths converge on:
// a runtime broker to start agents on, no cross-agent shared dir, and a role
// ceiling. All three must hold whether the registration was just made or found
// sound.
func (r *run) settleProject(ctx context.Context, jp string) error {
	projectName := path.Base(jp)
	if err := r.d.EnsureProjectProvider(ctx, jp); err != nil {
		return err
	}
	if err := r.d.StripProjectSharedDirs(ctx, projectName); err != nil {
		return err
	}
	return r.d.EnsureAgentRoleCeiling(ctx, projectName)
}

// HubAuthEnv is the env every hub start carries: scion's proxy auth mode with
// the JWT provider, invite-only sign-in and lever-admin as the only admin
// email. scion maps compound settings only when written without inner
// underscores (USERACCESSMODE, PUBLICKEYFILE); the underscored spellings are
// silently ignored, and an ignored user-access mode admits anyone.
// LEVER_HUB_AUTH_KEY records which key the hub read, for HubRestartReason.
//
// SCION_IMAGE_REGISTRY pins the agent image registry above every settings
// value: from scion e8160a10 (4dec8b3c1) the order is node env, then the hub
// database's active profile, then its top level, then the file. An agent can
// write the top level through the loopback registry route, and a profile
// value would outrank lever's reset of it; the env outranks both. The co-
// located runtime broker inherits it. An older scion ignores it.
func HubAuthEnv(instanceID, keyFingerprint string) map[string]string {
	return map[string]string{
		"SCION_SERVER_AUTH_MODE":                    "proxy",
		"SCION_SERVER_AUTH_USERACCESSMODE":          "invite_only",
		"SCION_SERVER_AUTH_PROXY_PROVIDER":          "jwt",
		"SCION_SERVER_AUTH_PROXY_JWT_ALGORITHM":     hubauth.Algorithm,
		"SCION_SERVER_AUTH_PROXY_JWT_HEADER":        hubauth.Header,
		"SCION_SERVER_AUTH_PROXY_JWT_ISSUER":        hubauth.Issuer(instanceID),
		"SCION_SERVER_AUTH_PROXY_JWT_AUDIENCE":      hubauth.Audience(instanceID),
		"SCION_SERVER_AUTH_PROXY_JWT_PUBLICKEYFILE": hubauth.GuestPublicKeyPath,
		"SCION_SERVER_HUB_ADMINEMAILS":              hubauth.AdminEmail,
		"SCION_SERVER_AUTH_DEFAULTUSERROLE":         "member",
		"LEVER_HUB_AUTH_KEY":                        keyFingerprint,
		"SCION_IMAGE_REGISTRY":                      ImageRegistry,
	}
}
