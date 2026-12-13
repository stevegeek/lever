package apply

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/cli"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/fsutil"
	"github.com/stevegeek/lever/internal/jail"
	"github.com/stevegeek/lever/internal/podmanrt"
	"github.com/stevegeek/lever/internal/progress"
	"github.com/stevegeek/lever/internal/state"
	"github.com/stevegeek/lever/internal/termsafe"
	"github.com/stevegeek/lever/internal/wait"
	"github.com/stevegeek/lever/internal/wire"
)

// ErrBootstrapLatched is returned by MintManagerBootstrap when the broker's
// single-use /bootstrap latch is already consumed (HTTP 403). The mint step
// tolerates it; a broker restart reopens the latch.
var ErrBootstrapLatched = errors.New("broker /bootstrap latch already consumed")

// RetryBudget bounds one of apply's polls: Attempts tries, Interval apart.
// A zero value means the production default (see Deps).
type RetryBudget struct {
	Attempts int
	Interval time.Duration
	// Settle is how long a record must stay live after it is first seen live
	// before the manager counts as up. Only the manager liveness budget reads it.
	Settle time.Duration
}

// or fills unset Attempts and Interval from def. Only the all-zero budget
// inherits def's Settle: a zero settle is a legitimate explicit choice.
func (b RetryBudget) or(def RetryBudget) RetryBudget {
	if b == (RetryBudget{}) {
		return def
	}
	if b.Attempts == 0 {
		b.Attempts = def.Attempts
	}
	if b.Interval == 0 {
		b.Interval = def.Interval
	}
	return b
}

// spec is b as a wait of b.Attempts probes b.Interval apart.
func (b RetryBudget) spec(name string) wait.Spec {
	return wait.Attempts(name, b.Attempts, b.Interval)
}

// defaultManagerLiveRetry bounds waitManagerLive's post-start poll. podman's
// start returns once the container runs, before claude has run a line; the
// 10 s settle catches a death in the first seconds with margin but is still
// probabilistic. It applies to a gate that never saw claude's pane; after
// that the window is harnessSettle, counted from the pane.
var defaultManagerLiveRetry = RetryBudget{
	Attempts: wait.ManagerRunning.MinAttempts, Interval: wait.ManagerRunning.Interval, Settle: wait.ManagerSettle,
}

// BootstrapMaterial is what the manager's lever-agent consumes to enrol.
type BootstrapMaterial = wire.Bootstrap

// run is one apply execution: the config it converges, its collaborators, and
// the cross-step state the plan carries.
type run struct {
	app                       *config.App
	d                         Deps
	managerLive, startingWait RetryBudget
	// minted records whether this run minted and staged a fresh enrolment
	// ticket rather than tolerating a spent latch (ErrBootstrapLatched); a
	// start or resume re-arms the broker when it did not.
	minted bool
	// deferMint: the mint step left the ticket to the create, which mints and
	// stages it once the discarded manager is deleted.
	deferMint bool
	// progress is the start-manager progress line; nil outside that window.
	progress *Progress
	// fresh is PlanOpts.Fresh: discard any present manager record at
	// start-manager.
	fresh bool
	// brokerOnly is PlanOpts.BrokerOnly: no hub, no project, no manager.
	brokerOnly bool
	// attach is PlanOpts.Attach: the gate for a manager this run created ends once
	// claude's pane is alive; a resume's gate still waits for claude's session
	// start.
	attach bool
	// managerCreated records that this run created the manager record.
	managerCreated bool
	// subject prefixes the manager's messages; empty means "start-manager".
	subject string
	// chatImportNoRecords: hub-chat-import found no agent record on the
	// hub, so its done mark is written once migrate-agents completes.
	chatImportNoRecords bool
}

func (r *run) subjectName() string {
	if r.subject != "" {
		return r.subject
	}
	return "start-manager"
}

// StageBootstrapMaterial writes m as the manager's one-time enrolment ticket
// to treeDir/.lever/bootstrap.json (0600). Only the broker-only plan (the VM
// acceptance gate, which runs lever-agent boot over the tree) stages there;
// the manager's ticket goes to its start directory in the guest
// (Deps.StageManagerTicket), outside the tree.
func StageBootstrapMaterial(treeDir string, m BootstrapMaterial) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("stage bootstrap: marshal: %w", err)
	}
	// treeDir is the mount point, the one component the agent cannot replace.
	// Everything below it is agent-writable, so the write refuses a symlink at
	// .lever and replaces bootstrap.json by rename rather than opening
	// whatever the agent left there.
	if err := fsutil.ReplaceInTreeNoLinks(treeDir, ".lever/bootstrap.json", raw, 0o700, 0o600); err != nil {
		return fmt.Errorf("stage bootstrap: %w", err)
	}
	return nil
}

// Deps are the executor's collaborators, injected so Run is testable offline.
// Scion runs in the jail for the hub steps; the manager runs on podman
// (ManagerVerbs). Every func field except ImageTagPolicy and the optional
// probes is required: Run refuses (Deps.check) before its first step when
// one is nil, so a wiring gap fails loudly instead of skipping a step.
type Deps struct {
	LoadImage func(ctx context.Context, imageRef string) error
	// ImageLoaded reports whether the jail already holds imageRef at the host's
	// image ID, so a re-apply skips the multi-GB re-stream. It is fail-open (false
	// on any uncertainty): a wrong answer costs a redundant load, never a wrongly
	// skipped one.
	ImageLoaded func(ctx context.Context, imageRef string) bool
	// LoadImageTar and ImageLoadedTar are the same pair for an image shipped as a
	// docker archive (Step.TarPath); neither touches host docker. Same fail-open
	// contract. The load takes ImageTagPolicy as its allowTag.
	LoadImageTar   func(ctx context.Context, imageRef, tarPath string, allowTag func(ref string) error) error
	ImageLoadedTar func(ctx context.Context, imageRef, tarPath string) bool
	// ImageTagPolicy is applied to every tag an image_tar archive carries before
	// any byte is streamed into the jail: an archive can hold several images and
	// podman load imports all of them, so the config ref passing the registry
	// allowlist proves nothing about the rest. Optional: nil means no policy.
	ImageTagPolicy func(ref string) error
	// PruneImages removes dangling images after a load, so a rebuilt image does
	// not grow the grow-only jail disk by a full image. Best-effort.
	PruneImages func(ctx context.Context) error
	// WarmImage starts imageRef once under the agents' user-namespace mapping
	// so the first agent start finds podman's id-mapped layer copy built. It
	// runs on an image the jail held already only when no finished warm-up of
	// the same inputs is recorded (Fingerprints), bounded by imageWarmTimeout.
	// Best-effort.
	WarmImage func(ctx context.Context, imageRef string) error
	// Fingerprints records what a step last converged on, so a converge skips
	// work that step's own check still vouches for. It never gates a fence.
	// nil skips nothing.
	Fingerprints StepFingerprints
	// Scion is the scion client of the hub steps (hubsteps.go).
	Scion     *HubClient
	JailMount string // jail path where app.Tree is bind-mounted (e.g. "/lever"); "" disables translation
	// HubSessionSecret is the hub's session-cookie signing key, passed to every
	// hub start (HubServerOpts) so browser sessions survive hub restarts. It is
	// argv-only: a running hub keeps its old key, and apply does not restart the
	// hub to adopt it, since a restart would force the logout the key prevents.
	// "" omits the flag (scion then uses a per-boot random key).
	HubSessionSecret string
	StartBroker      func(ctx context.Context) error
	BrokerHealthy    func(ctx context.Context) error
	// EnsureHubIdentity runs the hub-identity step against the live hub: the
	// admin and controller identities, scion's experiments lever keeps off,
	// the project, the controller PAT and the remote logins (invited and bound
	// before they first sign in). It is idempotent, never lists containers,
	// and runs while agents run.
	EnsureHubIdentity func(ctx context.Context) error
	// HubAuthEnv pins the hub's auth configuration on every hub start (see
	// scion.ServerOpts.Env). It also carries the assertion key's fingerprint,
	// so a hub started before a key change is detected and restarted.
	HubAuthEnv map[string]string
	// HubConduitEnv reads the running hub's conduit environment, which
	// scion's RunningHub does not report, so HubRestartReason compares the
	// conduit policy HubAuthEnv carries (HubEnv) too. Optional: nil reads
	// none.
	HubConduitEnv func(ctx context.Context) (map[string]string, error)
	// EnsureProjectProvider runs before each hub link (whose agent sync needs a
	// broker) and again when the project settles: when the instance's hub
	// project lists no runtime broker, it links the jail's broker to it as
	// lever-admin, or fails. A project the hub does not list is left alone.
	EnsureProjectProvider func(ctx context.Context, jailWorkspacePath string) error
	// WaitBrokerReady blocks until the hub's runtime broker is registered and
	// online, for a hub the scion-server step found running. It is fail-soft
	// (nil on timeout) and reports whether it saw the broker online.
	WaitBrokerReady func(ctx context.Context, project string) (online bool, err error)
	// BrokerOnline asks the hub once whether it lists an online runtime
	// broker; seen describes what it listed, for a timeout's evidence. It is
	// the probe of the hard wait after lever starts or restarts the hub, so
	// it must work before hub-identity has minted any token.
	BrokerOnline func(ctx context.Context) (online bool, seen string, err error)
	// MintManagerBootstrap mints the manager's one-time enrolment ticket at
	// the broker's single-use /bootstrap latch.
	MintManagerBootstrap func(ctx context.Context) (BootstrapMaterial, error)
	// StageManagerTicket stages the manager's one-time enrolment ticket. lever
	// wires jail.StageWorkerTicket for the manager's name: its start
	// directory in the guest, mounted read-only into the manager's container
	// only. A broker-only plan (the VM acceptance gate) may wire
	// StageBootstrapMaterial into the tree; nil there stages into the tree.
	StageManagerTicket func(ctx context.Context, m BootstrapMaterial) error
	// RearmBootstrap restarts the broker to re-arm its single-use /bootstrap latch
	// (the CA and signing keys persist, so agent certs and capability tokens
	// survive), then mints and stages a fresh ticket as StageManagerTicket
	// does. A start or resume calls it when this apply staged none.
	RearmBootstrap func(ctx context.Context) error
	// EnsureHubAuth installs the assertion public key in the guest and
	// converges the hub's auth settings before the hub starts. It names what
	// changed that a running hub reads only at start ("" for nothing).
	EnsureHubAuth func(ctx context.Context) (restart string, err error)
	// BeforeHubRestart, when set, writes the database settings the hub reads
	// only at start (scion's experiments) into a hub the scion-server step is
	// about to restart, so that one restart takes them. An error is logged:
	// hub-identity converges them after the restart and restarts again if it
	// must.
	BeforeHubRestart func(ctx context.Context) error
	// EnsureScionSettings converges the guest's ~/.scion/settings.yaml for
	// the hub before the scion-server step reads it.
	EnsureScionSettings func(ctx context.Context) error
	// BeginSession, when set, is called before the manager is created and returns
	// what records that fresh start (package sessionrec): it notes the skill on
	// disk now, and commit writes the record once the record is created. It is
	// never called on a resume, so a resumed conversation is never recorded as
	// fresh. The remote proxy lets a contact post to an agent only after such a
	// record. A commit error is logged, not fatal: without the record contacts
	// are refused (fail closed). Nil records nothing.
	BeginSession func(agent string) (commit func() error)
	// FenceUnattendedSession runs right before a resume of the manager whose
	// next start is fresh (a new session lever starts on its own), once no
	// container of it is left: unless the skill on disk is the one its last
	// recorded session started with, it records a session that matches no
	// skill (brokerctl.FenceUnattendedSession). An error refuses the resume.
	// Such a resume is refused when it is nil.
	FenceUnattendedSession func(agent string) error
	// BackupManagerConversation, when set, runs under PlanOpts.Fresh just before
	// the manager record is deleted (the delete removes its home and
	// conversation); rec is the manager as the plan read it. An error stops the
	// fresh start with nothing deleted. Nil backs nothing up.
	BackupManagerConversation func(ctx context.Context, rec *agentrt.Agent) error
	// InspectContainerMounts reads a jail container's mounts, and
	// CheckLiveMounts checks a running container's mounts from the guest side
	// (mountinfo plus device and inode; nothing runs inside the
	// agent-controlled container). Both are read only to warn when a manager
	// apply kept running lacks the manager.read_only plan the config asks for
	// now (warnManagerTreeMounts); a start checks its own mounts in podmanrt.
	// nil: the warning says it could not check.
	InspectContainerMounts func(ctx context.Context, ref string) ([]jail.Mount, error)
	CheckLiveMounts        LiveMountChecker
	// ProbeContainerDevice reports whether path is a character device in a
	// running container: the warning when a kept manager's /dev/kvm differs
	// from nested_virt. Optional.
	ProbeContainerDevice func(ctx context.Context, ref, path string) (bool, error)
	// ReadClaudeSettings reads back the Claude config in a running agent
	// container, to warn when the live manager holds other claude_settings or
	// after_compact_note than the config (they apply only at start). Optional.
	ReadClaudeSettings func(ctx context.Context, ref string) (jail.ClaudeDelivered, error)
	// AgentSession probes claude's tmux pane in the manager's container for
	// the liveness gate. nil: the gate reads the record alone.
	AgentSession AgentSessionProbe
	// ContainerRunning asks podman whether an agent container runs. The
	// manager gate reads it when claude's pane is not alive, to tell a stopped
	// container (a failed boot) from a booting one, and as its fallback when
	// the pane cannot be probed.
	ContainerRunning func(ctx context.Context, ref string) (bool, error)
	// HarnessWait bounds how long the manager gate waits, once the record reads
	// running, for claude's tmux pane (init's boot runs first). Zero means
	// 2 min.
	HarnessWait time.Duration
	// ReadyWait bounds how long the manager gate waits, once claude's pane is
	// alive, for claude's session-start marker. Zero means 2 min.
	ReadyWait time.Duration
	// clock and progressTicker drive the progress line; nil means time.Now and a
	// real ticker.
	clock          func() time.Time
	progressTicker func(time.Duration) (<-chan time.Time, func())
	// StartRemoteProxy starts, or confirms running, the daemonized lever remote
	// serve proxy. Plan includes its step only when remote access is on.
	StartRemoteProxy func(ctx context.Context) error
	// AutostartWorker asks the running broker to resume or start a worker
	// that sets autostart, and waits until it is live. nil: autostart steps
	// warn and do nothing.
	AutostartWorker func(ctx context.Context, worker string) error
	// MigrateAgents asks the running broker to move every worker and
	// spawned agent the hub still holds off scion (the operator socket's
	// migrate-agents route) and returns its report. Once the move is done it
	// is a no-op. nil: the step is skipped, and the agents still on scion stay refused.
	MigrateAgents func(ctx context.Context) (MigrateReport, error)
	// HubChatImport is the hub-chat-import step's collaborators (plan 5.2).
	// nil: the step is skipped (tests, a broker-only plan).
	HubChatImport *HubChatImport
	// StopRemoteProxy stops the remote proxy by pidfile, tolerating an absent or
	// stale one. Run calls it whenever remote access is off, so a proxy left by a
	// prior apply stops serving traffic the config no longer authorizes.
	StopRemoteProxy func(ctx context.Context) error
	// FenceRemoteLogins runs before every step: it records what each remote
	// login may now do, which a running proxy checks on every request, and
	// stops the proxy when remote access is off. A removed or narrowed login
	// so loses the proxy at once, whatever a later step does: nothing an
	// agent can disturb (the hub, the controller's address) stands between
	// the operator's edit and the revocation.
	FenceRemoteLogins func(ctx context.Context) error
	// MigrateProjectMarker converts the tree's one-file project marker, which
	// scions before the directory marker wrote, into the marker directory with
	// the same project ID, and does nothing to any other marker. scion refuses
	// every `-g <tree>` verb while the file is there, so Run calls it before any
	// step.
	MigrateProjectMarker func(ctx context.Context, jailWorkspacePath string) error
	// RemoveProjectMarker removes the tree's stale project marker (the
	// project-id in the .scion directory, or a link or file at .scion) through
	// the jail's own view, so the removal cannot race the in-jail scion init
	// across VirtioFS (a host-side unlink is not promptly visible in the guest's
	// directory cache). It never removes a directory.
	RemoveProjectMarker func(ctx context.Context, jailWorkspacePath string) error
	// RemoveScionProjectConfigs removes stale ~/.scion/project-configs
	// registrations of jailWorkspacePath before the register-project step
	// re-inits; otherwise every scion init leaves another registration behind.
	RemoveScionProjectConfigs func(ctx context.Context, jailWorkspacePath string) error
	// ScionProjectRegistered reports whether jailWorkspacePath already has exactly
	// one valid scion registration (one project-configs entry and the in-tree
	// marker). true skips the destructive clean and init. A query error falls
	// through to the destructive path (fail-open: zero, duplicate or torn
	// registrations need it).
	ScionProjectRegistered func(ctx context.Context, jailWorkspacePath string) (bool, error)
	// RefuseReregister runs before that destructive path. It refuses when
	// the path would remove any registration of the tree while lever had
	// recorded a hub project before this run: the marker that sends apply
	// there is in every agent's reach. nil checks nothing.
	RefuseReregister func(ctx context.Context, jailWorkspacePath string) error
	// ClearScionConfigLatch runs at the start of start-manager. While the
	// broker holds a worker on record whose container mounted the tree's
	// .scion (and so starts no worker), it clears that record once the
	// tree's scion project configuration checks out, and errs, failing the
	// step, when it does not. nil checks nothing.
	ClearScionConfigLatch func(ctx context.Context, jailWorkspacePath string) error
	// ProjectLinked reports whether the jail's scion settings for
	// jailWorkspacePath say the project is hub-linked to the project ID
	// hub-identity recorded. A sound registration that is not linked is
	// re-linked, never settled as is.
	ProjectLinked func(ctx context.Context, jailWorkspacePath string) (bool, error)
	// StripProjectSharedDirs removes scion's default scratchpad shared dir from
	// the hub's record of the project. The hub stamps it on every new project.
	// A failure is fatal to apply. The project name is the workspace basename.
	StripProjectSharedDirs func(ctx context.Context, projectName string) error
	// EnsureAgentRoleCeiling writes the project's max and default agent role so
	// the hub refuses any create above the role lever stamps. It runs on both
	// register paths, and a failure is fatal.
	EnsureAgentRoleCeiling func(ctx context.Context, projectName string) error
	// RepairScionHubEndpoint rewrites the project's recorded hub endpoint when it
	// differs from the real hub's, on the register step's skip path.
	RepairScionHubEndpoint func(ctx context.Context, jailWorkspacePath string) error
	// Log surfaces a user-facing progress or warning line, such as the --fresh
	// discard notice, which must reach the user.
	Log func(format string, args ...any)
	// StepTail, when set, names where a failure of a step of this kind is
	// explained: the returned function runs only on failure and gives the source's
	// name and its last lines. nil, or a nil function, shows no tail.
	StepTail func(kind StepKind) func() (string, []string)
	// ManagerLiveRetry bounds the post-start liveness poll; StartingWait the
	// wait for a record in phase starting. Zero values take the defaults.
	ManagerLiveRetry RetryBudget
	StartingWait     RetryBudget
	// ManagerLock is the lifecycle lock EnsureManager takes before it reads or
	// changes the manager. nil: EnsureManager refuses.
	ManagerLock ManagerLock
	// ManagerVerbs is the manager's runtime: *podmanrt.Runtime. Required.
	ManagerVerbs ManagerRuntime
	// ManagerRecord reports the manager's record: whether one exists and
	// whether its next start is a fresh session. podmanrt.List does not carry
	// the next start, which picks the resume that hands a new session the
	// boot prompt.
	ManagerRecord func() (exists, nextFresh bool, err error)
	// ManagerMigration is the manager's one-time move off scion, run by the
	// migrate-agents step after the broker's move of the workers. Required
	// unless the plan is broker-only.
	ManagerMigration *ManagerMigration
}

// check refuses Deps with a required collaborator unset. A broker-only plan
// starts no manager and touches no hub, so it needs neither.
func (d Deps) check(opts PlanOpts) error {
	required := []struct {
		name string
		nil_ bool
	}{
		{"LoadImage", d.LoadImage == nil},
		{"ImageLoaded", d.ImageLoaded == nil},
		{"LoadImageTar", d.LoadImageTar == nil},
		{"ImageLoadedTar", d.ImageLoadedTar == nil},
		{"PruneImages", d.PruneImages == nil},
		{"WarmImage", d.WarmImage == nil},
		{"Scion", d.Scion == nil},
		{"StartBroker", d.StartBroker == nil},
		{"BrokerHealthy", d.BrokerHealthy == nil},
		{"EnsureHubIdentity", d.EnsureHubIdentity == nil},
		{"EnsureProjectProvider", d.EnsureProjectProvider == nil},
		{"WaitBrokerReady", d.WaitBrokerReady == nil},
		{"BrokerOnline", d.BrokerOnline == nil},
		{"MintManagerBootstrap", d.MintManagerBootstrap == nil},
		{"RearmBootstrap", d.RearmBootstrap == nil},
		{"EnsureHubAuth", d.EnsureHubAuth == nil},
		{"EnsureScionSettings", d.EnsureScionSettings == nil},
		{"StartRemoteProxy", d.StartRemoteProxy == nil},
		{"StopRemoteProxy", d.StopRemoteProxy == nil},
		{"FenceRemoteLogins", d.FenceRemoteLogins == nil},
		{"MigrateProjectMarker", d.MigrateProjectMarker == nil},
		{"RemoveProjectMarker", d.RemoveProjectMarker == nil},
		{"RemoveScionProjectConfigs", d.RemoveScionProjectConfigs == nil},
		{"ScionProjectRegistered", d.ScionProjectRegistered == nil},
		{"ProjectLinked", d.ProjectLinked == nil},
		{"StripProjectSharedDirs", d.StripProjectSharedDirs == nil},
		{"RepairScionHubEndpoint", d.RepairScionHubEndpoint == nil},
		{"Log", d.Log == nil},
	}
	if !opts.BrokerOnly {
		required = append(required, []struct {
			name string
			nil_ bool
		}{
			{"ManagerVerbs", d.ManagerVerbs == nil},
			{"ManagerRecord", d.ManagerRecord == nil},
			{"StageManagerTicket", d.StageManagerTicket == nil},
			{"ManagerMigration", d.ManagerMigration == nil},
		}...)
	}
	for _, r := range required {
		if r.nil_ {
			return fmt.Errorf("apply: Deps.%s is not set", r.name)
		}
	}
	return nil
}

// StepFingerprints is the lifecycle record's step fingerprints
// (state.Lifecycle). inputs is a digest of everything the step's result
// depends on.
type StepFingerprints interface {
	Matches(step, inputs string) bool
	Record(step, inputs string) error
	Forget(step string) error
}

// Run executes the bring-up Plan for app. The jail is already up: the CLI needs
// it to build Deps.
func Run(ctx context.Context, app *config.App, d Deps, opts PlanOpts) error {
	if err := d.check(opts); err != nil {
		return err
	}
	r := &run{app: app, d: d,
		managerLive:  d.ManagerLiveRetry.or(defaultManagerLiveRetry),
		startingWait: d.StartingWait.or(defaultStartingWait),
		fresh:        opts.Fresh,
		brokerOnly:   opts.BrokerOnly,
		attach:       opts.Attach,
	}
	if err := d.FenceRemoteLogins(ctx); err != nil {
		return fmt.Errorf("remote-proxy: %w", err)
	}
	if !opts.BrokerOnly {
		if err := d.MigrateProjectMarker(ctx, JailPath(app.Tree, app.Tree, d.JailMount)); err != nil {
			return fmt.Errorf("project-marker: %w", err)
		}
	}
	steps := Plan(app, opts)
	rep := progress.From(ctx)
	rep.Group("apply", len(steps))
	// broker-up and load-image run alongside the steps after them (see runSteps).
	if err := r.runSteps(ctx, steps); err != nil {
		return err
	}
	rep.Group("", 0)
	// Plan omits the remote-proxy step when remote access is off, so a proxy left
	// running by a prior apply is converged off here.
	if !app.RemoteEnabled() {
		if err := d.StopRemoteProxy(ctx); err != nil {
			return fmt.Errorf("remote-proxy: %w", err)
		}
		// The staged hub SPA (layout.WebAssetsDir) is deliberately left in
		// place. Nothing lever starts reads it with remote access off (no
		// --web-assets-dir), stagedWebDigest keeps it from going stale, and the
		// few MB of it are not worth a delete path whose failure mode is 404ing
		// a UI the hub still serves.
	}
	return nil
}

func planHas(steps []Step, kind StepKind) bool {
	for _, s := range steps {
		if s.Kind == kind {
			return true
		}
	}
	return false
}

// stepLabel adds an image step's reference, since the plan can load several.
func stepLabel(s Step) string {
	if (s.Kind == KindLoadImage || s.Kind == KindWorkerAutostart) && s.Target != "" {
		return string(s.Kind) + " " + s.Target
	}
	return string(s.Kind)
}

// scionSteps are the steps that run scion in the jail.
// migrate-agents runs scion suspend and delete: the manager's move here, the
// workers' through the broker's migration (whose scion client checks the
// tier before each call too).
var scionSteps = []StepKind{KindInitMachine, KindConfigRegistry, KindScionServer, KindHubIdentity, KindRegisterProject, KindMigrateAgents}

// The default arm is a hard error so a Plan emitting an unknown kind fails
// loudly.
//
// Before every step that runs scion, the tree's scion project tier must be
// empty (config.App.CheckScionProjectTier): scion reads the project's
// settings there in hub-identity and register-project (scion config get,
// init, hub link), so content there must stop the run before scion reads
// it, not only at the manager's start.
func (r *run) step(ctx context.Context, s Step) error {
	if slices.Contains(scionSteps, s.Kind) {
		if _, err := r.app.CheckScionProjectTier(); err != nil {
			return err
		}
	}
	switch s.Kind {
	case KindBrokerUp:
		return runBrokerUp(ctx, r.d)
	case KindLoadImage:
		return runLoadImage(ctx, s, r.d, r.app)
	case KindInitMachine:
		return r.d.Scion.InitMachine(ctx)
	case KindConfigRegistry:
		return r.d.Scion.ConfigSetGlobal(ctx, "image_registry", ImageRegistry)
	case KindScionServer:
		return r.scionServer(ctx)
	case KindHubIdentity:
		return r.d.EnsureHubIdentity(ctx)
	case KindRegisterProject:
		return r.registerProject(ctx, s)
	case KindHubChatImport:
		return r.hubChatImport(ctx)
	case KindMigrateAgents:
		return r.migrateAgents(ctx)
	case KindMintManagerBootstrap:
		return r.mintManagerBootstrap(ctx, s)
	case KindStartManager:
		return r.startManager(ctx, s)
	case KindRemoteProxy:
		// Plan includes this step only when remote access is on.
		return r.d.StartRemoteProxy(ctx)
	case KindWorkerAutostart:
		r.autostartWorker(ctx, s)
		return nil
	default:
		return fmt.Errorf("unknown step kind %q", s.Kind)
	}
}

// MigrateReport is the broker's answer to the migrate-agents step
// (broker.MigrateReport).
type MigrateReport struct {
	// Migrated are the agents moved off scion by this run.
	Migrated []MigratedAgent
	// Left are hub records lever does not know; they are not touched.
	Left []string
	// Failed are the agents this run could not move.
	Failed []MigrateFailure
	// Done: no agent is left to move, and every agent's verbs are open.
	Done bool
}

// MigratedAgent is one agent moved off scion: its conversation backup's id
// ("" when there was nothing to save) and its next start, "continue" or
// "fresh".
type MigratedAgent struct {
	Name, Backup, NextStart string
	// BackupSkipped: moved without a backup, as the operator asked
	// (`lever up --move-without-backup`).
	BackupSkipped bool
}

// MigrateFailure is an agent not moved, the step where it stopped, and why.
type MigrateFailure struct{ Name, Step, Error string }

// migrateAgentsTimeout bounds the migration: each agent's conversation
// backup may take minutes.
const migrateAgentsTimeout = 2 * time.Hour

// migrateAgents runs the migrate-agents step: the broker moves the workers,
// then apply moves the manager. An agent the broker could not move, or a
// hub record lever does not know, is a warning naming it, the step it
// stopped at and what to do; the manager is still moved. Then the hub is
// listed once more, and any agent record left on it fails the step, so the
// manager does not start while the hub still holds an agent (and the hub
// credential it was issued). The next apply continues where this one
// stopped.
func (r *run) migrateAgents(ctx context.Context) error {
	if err := r.migrateWorkers(ctx); err != nil {
		return err
	}
	if err := r.moveManager(ctx); err != nil {
		return err
	}
	if err := r.checkHubEmpty(ctx); err != nil {
		return err
	}
	return r.markChatImportNoRecords()
}

// checkHubEmpty fails while the hub holds any agent record of the recorded
// hub project (HubAgents, by its id). A list that fails fails the step
// too: lever cannot show the hub holds none.
func (r *run) checkHubEmpty(ctx context.Context) error {
	m := r.d.ManagerMigration
	if m == nil {
		return nil
	}
	if m.HubAgents == nil {
		return errors.New("internal error: the hub's agent list is not wired")
	}
	agents, err := m.HubAgents(ctx)
	if err != nil {
		return fmt.Errorf("listing the hub's agents to confirm it holds none: %s; run `lever up` again", termsafe.Sanitize(err.Error()))
	}
	if len(agents) == 0 {
		return nil
	}
	names := make([]string, 0, len(agents))
	for _, a := range agents {
		names = append(names, agentrt.BoundedQuote(a.Slug))
	}
	return fmt.Errorf("the hub still holds %d agent record(s) (%s), so the manager is not started. Fix what the warnings above name for each, then run `lever up` again; a record lever does not know goes with `lever worker purge NAME --orphan --force`",
		len(names), strings.Join(names, ", "))
}

// migrateWorkers asks the broker to move the workers and spawned agents.
func (r *run) migrateWorkers(ctx context.Context) error {
	if r.d.MigrateAgents == nil {
		// Not wired (tests, a caller with no operator socket): the gate stays
		// pending and every worker verb says to run `lever up`.
		progress.From(ctx).Note("skipped: no operator socket")
		return nil
	}
	mctx, cancel := context.WithTimeout(ctx, migrateAgentsTimeout)
	defer cancel()
	rep, err := r.d.MigrateAgents(mctx)
	if err != nil {
		return err
	}
	for _, m := range rep.Migrated {
		backup := "nothing to back up"
		switch {
		case m.BackupSkipped:
			backup = "its conversation was not backed up, as asked"
		case m.Backup != "":
			backup = "conversation backed up as " + m.Backup
		}
		r.d.Log("lever: moved %s off scion (%s); it is not running, and its next start is %s", m.Name, backup, m.NextStart)
	}
	for _, name := range rep.Left {
		if strings.HasPrefix(name, "(") {
			r.d.Log("lever: warning: the hub holds a record lever does not know %s; it was left alone", name)
			continue
		}
		r.d.Log("lever: warning: the hub holds a record lever does not know (%s); it was left alone. Remove it with `lever worker purge %s --orphan --force` if it is not yours", name, name)
	}
	failed := 0
	for _, f := range rep.Failed {
		if f.Name == "" {
			return fmt.Errorf("the move of the agents off scion could not record its end (%s: %s); run `lever up` again", f.Step, f.Error)
		}
		failed++
		hint := "fix what it names, then run `lever up` again (it continues where this stopped)"
		if f.Step == "backup" {
			hint += "; to move it without a backup of its conversation, run `lever up --move-without-backup " + f.Name + "`"
		}
		r.d.Log("lever: warning: %s was not moved off scion (at %s: %s); it stays refused, and the manager is not started while the hub holds its record. To finish it, %s", f.Name, f.Step, f.Error, hint)
	}
	if failed > 0 {
		progress.From(ctx).Note(fmt.Sprintf("%d moved, %d not moved", len(rep.Migrated), failed))
		return nil
	}
	if !rep.Done {
		return errors.New("the broker did not finish the move of the agents off scion; run `lever up` again")
	}
	if len(rep.Migrated) > 0 {
		progress.From(ctx).Note(fmt.Sprintf("%d moved", len(rep.Migrated)))
	}
	return nil
}

// autostartWorkerTimeout bounds one autostart: the broker waits for the
// worker's lock and then until it is live, and a bring-up must not hang on a
// worker.
const autostartWorkerTimeout = 3 * time.Minute

// autostartWorker never fails the bring-up: the manager is up, and a worker
// that does not start is the operator's to look at, with the command that
// retries it.
func (r *run) autostartWorker(ctx context.Context, s Step) {
	if r.d.AutostartWorker == nil {
		r.d.Log("lever: warning: worker %q sets autostart, but this run cannot reach the broker's operator socket; start it with `lever worker start %s`", s.Target, s.Target)
		progress.From(ctx).Note("not started")
		return
	}
	actx, cancel := context.WithTimeout(ctx, autostartWorkerTimeout)
	defer cancel()
	if err := r.d.AutostartWorker(actx, s.Target); err != nil {
		r.d.Log("lever: warning: autostart of worker %q failed: %v; the bring-up continues. Fix what the error names, then retry with `lever worker start %s`", s.Target, err, s.Target)
		progress.From(ctx).Note("not started: see the warning")
	}
}

func runBrokerUp(ctx context.Context, d Deps) error {
	if err := d.StartBroker(ctx); err != nil {
		return err
	}
	return d.BrokerHealthy(ctx)
}

func runLoadImage(ctx context.Context, s Step, d Deps, app *config.App) error {
	loaded, load := d.ImageLoaded, d.LoadImage
	if s.TarPath != "" {
		loaded = func(ctx context.Context, ref string) bool { return d.ImageLoadedTar(ctx, ref, s.TarPath) }
		allow := func(tag string) error {
			if d.ImageTagPolicy != nil {
				if err := d.ImageTagPolicy(tag); err != nil {
					return err
				}
			}
			if app != nil {
				return app.CheckTarTag(s.Target, tag)
			}
			return nil
		}
		load = func(ctx context.Context, ref string) error {
			return d.LoadImageTar(ctx, ref, s.TarPath, allow)
		}
	}
	rep := progress.From(ctx)
	key, inputs := warmFingerprint(s)
	if loaded(ctx, s.Target) {
		// The jail holds the configured image (by image ID), so the layer copy
		// the last finished warm-up of these inputs built is still the one an
		// agent start uses.
		if d.Fingerprints != nil && d.Fingerprints.Matches(key, inputs) {
			rep.Note("already loaded and warmed")
			return ctx.Err()
		}
		rep.Note("already loaded")
	} else {
		// A warm-up record that outlived the image it covered would skip the
		// warm-up of the image loaded next.
		if d.Fingerprints != nil {
			if err := d.Fingerprints.Forget(key); err != nil {
				return fmt.Errorf("load-image: forgetting the warm-up of the image the jail no longer holds: %w", err)
			}
		}
		rep.Detail("loading the image into the jail")
		if err := load(ctx, s.Target); err != nil {
			return err
		}
		rep.Note("loaded")
		// Prune the copy a rebuilt image leaves untagged, or the grow-only jail disk
		// ratchets up. Best-effort.
		if err := d.PruneImages(ctx); err != nil {
			d.Log("load-image: pruning superseded jail images failed: %v", err)
		}
	}
	// Warm an already-loaded image too: an earlier apply may have failed before its
	// warm-up finished.
	warmed := warmImage(ctx, s.Target, d)
	// A warm-up cut short by the run stopping or an interrupt is not a finished
	// step.
	if err := ctx.Err(); err != nil {
		return err
	}
	if warmed && d.Fingerprints != nil {
		if err := d.Fingerprints.Record(key, inputs); err != nil {
			d.Log("load-image: warning: could not record the warm-up of %s (the next bring-up warms it again): %v", s.Target, err)
		}
	}
	return nil
}

// warmFingerprint is the lifecycle key and the inputs of an image's warm-up:
// the reference, the archive it ships in as the host has it now, and this
// lever (whose warm-up run may differ). "" inputs never match.
func warmFingerprint(s Step) (key, inputs string) {
	in := struct {
		Ref, Tar, Version string
		Size              int64
		ModTime           time.Time
	}{Ref: s.Target, Tar: s.TarPath, Version: cli.VersionString()}
	if s.TarPath != "" {
		fi, err := os.Stat(s.TarPath)
		if err != nil {
			return "warm-image " + s.Target, ""
		}
		in.Size, in.ModTime = fi.Size(), fi.ModTime().UTC()
	}
	return "warm-image " + s.Target, state.HashJSON(in)
}

// imageWarmTimeout bounds one image's warm-up. The measured first run of a
// 5 GB image took 44 s; the bound leaves room for a slow disk.
const imageWarmTimeout = 15 * time.Minute

// imageWarmNoticeAfter is how long a warm-up runs before the step says what it
// is waiting for. A warm image takes well under a second, so a re-apply prints
// nothing.
var imageWarmNoticeAfter = 3 * time.Second

// warmImage only warns on failure: the agent start may still succeed (a small
// image, a podman with native id-mapped mounts), and the start-manager error
// names the cause if it does not.
func warmImage(ctx context.Context, ref string, d Deps) (warmed bool) {
	wctx, cancel := context.WithTimeout(ctx, imageWarmTimeout)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- d.WarmImage(wctx, ref) }()
	var err error
	select {
	case err = <-done:
	case <-time.After(imageWarmNoticeAfter):
		if rep := progress.From(ctx); rep.Active() {
			rep.Detail("warming the user-namespace layer copy (the first run of a large image can take a minute)")
		} else {
			d.Log("load-image: warming the user-namespace layer copy of %s (the first run of a large image can take a minute)", ref)
		}
		err = <-done
	}
	if err != nil && ctx.Err() == nil {
		d.Log("load-image: warning: warming %s failed: %v. The first agent start on it may stay in phase created; see the start-manager error if it does", ref, err)
	}
	return err == nil
}

// mintManagerBootstrap mints the manager's enrolment ticket and stages it
// in its start directory (Deps.StageManagerTicket), outside the tree. It is
// idempotent against the live broker latch: a spent latch is tolerated, and
// the start or resume that follows re-arms the broker (ensureFreshBootstrap),
// since lever cannot see from the host whether the ticket staged last time
// is unspent. A broker-only plan stages into the tree instead and tolerates
// a spent latch only over a ticket already there.
//
// Under --fresh nothing is minted here: the manager being discarded may still
// run, and it shares the new manager's CN, so a ticket staged now could be
// redeemed by it. The create mints and stages the ticket once the delete
// confirmed that container gone (ensureFreshBootstrap).
func (r *run) mintManagerBootstrap(ctx context.Context, s Step) error {
	if r.fresh && !r.brokerOnly {
		r.deferMint = true
		return nil
	}
	// After a broker restart the latch reopens and a fresh ticket is deposited, so
	// a first apply that failed before the manager enrolled recovers on re-apply.
	m, err := r.d.MintManagerBootstrap(ctx)
	if err != nil {
		if !errors.Is(err, ErrBootstrapLatched) {
			return err
		}
		if !r.brokerOnly {
			return nil
		}
		// A spent latch with no staged ticket means a stale broker from a prior run is
		// being reused, and lever-agent could never enrol: fail loudly.
		staged := filepath.Join(s.Target, ".lever", "bootstrap.json")
		if _, statErr := os.Stat(staged); statErr == nil {
			return nil
		}
		return fmt.Errorf("broker /bootstrap latch already consumed but no bootstrap ticket is staged at %s; a stale broker is likely still running — run `lever down` then retry", staged)
	}
	if err := r.stageTicket(ctx, s.Target, m); err != nil {
		return err
	}
	r.minted = true
	return nil
}

// stageTicket stages m through Deps.StageManagerTicket; a broker-only plan
// with none wired stages into the tree.
func (r *run) stageTicket(ctx context.Context, tree string, m BootstrapMaterial) error {
	if r.d.StageManagerTicket == nil {
		if !r.brokerOnly {
			return fmt.Errorf("%s: internal error: no ticket stager is wired", r.subjectName())
		}
		return StageBootstrapMaterial(tree, m)
	}
	if err := r.d.StageManagerTicket(ctx, m); err != nil {
		return fmt.Errorf("%s: staging the enrolment ticket: %w", r.subjectName(), err)
	}
	return nil
}

// startManager is the start-manager step: the manager's one lifecycle
// (EnsureManager) with what this run knows: the ticket the mint step staged,
// or left to the create.
func (r *run) startManager(ctx context.Context, _ Step) error {
	jp := JailPath(r.app.Tree, r.app.Tree, r.d.JailMount)
	if r.d.ClearScionConfigLatch != nil {
		if err := r.d.ClearScionConfigLatch(ctx, jp); err != nil {
			return err
		}
	}
	intent := ManagerKeep
	if r.fresh {
		intent = ManagerFresh
	}
	_, err := EnsureManager(ctx, r.app, r.d, ManagerRequest{
		Intent: intent, Subject: "start-manager", Attach: r.attach,
		TicketStaged: r.minted, TicketDeferred: r.deferMint,
	})
	return err
}

// ManagerTask reads the manager's boot prompt (manager.prompt_file) as a
// fresh session's task; "" when none is set.
func ManagerTask(app *config.App) (string, error) {
	p := app.ManagerPromptPath()
	if p == "" {
		return "", nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", fmt.Errorf("reading manager prompt %s: %w", p, err)
	}
	task := strings.TrimSpace(string(b))
	// The task travels in start.json, under the cap init and podmanrt apply.
	// Fail here, naming the file, before anything is changed.
	if err := agentrt.CheckTask(task); err != nil {
		return "", fmt.Errorf("manager prompt %s: %w", p, err)
	}
	return task, nil
}

// managerInstructions is read up front like the prompt and passed as content:
// the runtime writes it to the host instructions file, and init into the
// managed block of the manager's CLAUDE.md.
func (r *run) managerInstructions() (string, error) {
	p := r.app.ManagerInstructionsPath()
	if p == "" {
		return "", nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", fmt.Errorf("reading manager instructions %s: %w", p, err)
	}
	if err := agentrt.CheckInstructions(string(b)); err != nil {
		return "", fmt.Errorf("manager instructions %s: %w", p, err)
	}
	return string(b), nil
}

// managerSpec is the manager's container shape from the config: the image,
// model, auth mode, permissions switch, limits, the manager.read_only plan
// (each protected directory read-only over itself, each pin read-write),
// its shared folders and nested virtualization. jp is the tree's mount point
// in the guest. Every create and every Reshape writes it into the record.
func managerSpec(app *config.App, jp, instructions string) ManagerSpec {
	var tree []podmanrt.TreeMount
	for _, m := range app.ManagerTreeMounts() {
		tree = append(tree, podmanrt.TreeMount{Rel: m.Rel, ReadOnly: m.ReadOnly})
	}
	var shared []podmanrt.Mount
	for _, v := range SharedVolumes(jp, app.SharedMountsFor(app.Name)) {
		shared = append(shared, podmanrt.Mount{Source: v.Source, Target: v.Target, ReadOnly: v.ReadOnly})
	}
	return ManagerSpec{
		Name:          app.Name,
		Image:         app.ManagerAgentImage(),
		Model:         app.ManagerModel(),
		Instructions:  instructions,
		APIKey:        app.EffectiveManagerLLMAuth() == config.LLMAuthAPIKey,
		SkipRmConfirm: app.Manager.SkipRmConfirm,
		Resources:     AgentResources(app.Manager.Resources),
		TreeMounts:    tree,
		Shared:        shared,
		NestedVirt:    app.NestedVirt,
	}
}

// AgentResources is an agent's configured limits in the shape an
// agentrt.StartOpts carries; the zero value for none. The broker's worker
// specs and managerSpec use it.
func AgentResources(r config.Resources) agentrt.Resources {
	mem, cpu := r.ScionLimits()
	return agentrt.Resources{Memory: mem, CPU: cpu}
}

// SharedVolumes turns an agent's shared_folders plan into its extra mounts,
// read-only unless the agent writes the folder. The broker builds a worker's
// from it too, so the two plans cannot drift.
func SharedVolumes(jp string, mounts []config.SharedMount) []agentrt.VolumeMount {
	out := make([]agentrt.VolumeMount, 0, len(mounts))
	for _, m := range mounts {
		out = append(out, agentrt.VolumeMount{Source: path.Join(jp, m.Rel), Target: m.Target, ReadOnly: m.ReadOnly})
	}
	return out
}

// ResumeFailed is the error for a manager resume that failed: the record
// stays, and the operator decides. Scripts tell it by exit code
// (cli.ExitManagerResumeFailed). The fixed sentences come first and the
// runtime's words last: the cause can carry text an agent chose, which must
// never sit where a reader expects lever's own statement.
func ResumeFailed(verb string, err error) error {
	return cli.WithExitCode(fmt.Errorf("start-manager: %s of the manager failed. lever did NOT delete the manager: its record and its conversation are kept. "+
		"Run `lever up` again (a transient failure clears), and `lever doctor` for the cause if it does not. "+
		"`lever up --fresh` discards the session and starts a new manager. Cause: %s", verb, termsafe.Sanitize(err.Error())),
		cli.ExitManagerResumeFailed)
}

// ensureFreshBootstrap makes sure a fresh, enrolable ticket is staged before
// a manager start or resume: a no-op when this run staged one, otherwise
// RearmBootstrap re-arms the latch and stages it, once per run. A failed
// re-arm is a hard error: a manager without enrolable bootstrap would only
// crash-loop.
//
// A deferred mint (--fresh) runs here, after the delete confirmed the old
// container gone. It is tried on the live latch first, so a latch this run's
// broker start armed is not spent on a needless restart.
func (r *run) ensureFreshBootstrap(ctx context.Context) error {
	if r.minted {
		return nil
	}
	if r.deferMint {
		m, err := r.d.MintManagerBootstrap(ctx)
		switch {
		case err == nil:
			if err := r.stageTicket(ctx, r.app.Tree, m); err != nil {
				return err
			}
			r.minted = true
			return nil
		case !errors.Is(err, ErrBootstrapLatched):
			return fmt.Errorf("%s: minting the enrolment ticket: %w", r.subjectName(), err)
		}
	}
	if err := r.d.RearmBootstrap(ctx); err != nil {
		return fmt.Errorf("%s: re-arming the broker's spent bootstrap latch: %w", r.subjectName(), err)
	}
	r.minted = true
	return nil
}

// waitManagerLive is the gate after start-manager acted (or kept the
// manager). The record must read running over this record's own running
// container: podman's word, through podmanrt.List.
func (r *run) waitManagerLive(ctx context.Context, jp string, acted bool) error {
	b := r.managerLive
	if !acted {
		// Nothing was started: the manager was already running, so the settle window
		// would prove nothing and cost every apply ten seconds. One look still refuses
		// a running record over a dead container.
		b.Settle = 0
	}
	// Only a manager this run created is attached at its pane; a resume's gate
	// waits for claude's session start. A created manager's later death is
	// caught by CheckManagerAfterDetach.
	attach := r.attach && r.managerCreated
	err := gateManagerLive(ctx, r.d, b, r.app.Name, jp, "start-manager", r.progress, gateOpts{attach: attach})
	return withExitHint(ctx, r.d, err, r.app.Name)
}

// observeAttempts bounds CheckManagerAfterDetach's list retries: enough to
// ride out a transient error, short enough that an answer arrives in
// seconds.
const observeAttempts = 3

// JailPath maps a host path under tree to its location inside the jail. It
// returns hostPath unchanged when mount is empty or hostPath is not under tree.
func JailPath(hostPath, tree, mount string) string {
	if mount == "" || tree == "" {
		return hostPath
	}
	rel, err := filepath.Rel(tree, hostPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return hostPath
	}
	if rel == "." {
		return mount
	}
	return path.Join(mount, filepath.ToSlash(rel))
}

// maxCredentialBytes caps the credential file size — a token is small; a large
// file is a sign the path points at something that isn't a credential.
const maxCredentialBytes = 64 << 10

// ReadCredential reads the subscription credential file (0600 or tighter,
// bounded, trimmed), refusing group- or world-accessible and oversized
// files. The podman runtime reads it at every start of a subscription-mode
// agent, the manager included.
func ReadCredential(path string) (string, error) { return defaultReadCred(path) }

func defaultReadCred(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	// Group bits count too: this is the manager's subscription LLM credential, the
	// longest-lived secret lever handles, and every other credential is held to
	// 0600 (lever doctor fails a group-readable one).
	if info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("credential file %s is group- or world-accessible (%#o) — restrict it to 0600", path, info.Mode().Perm())
	}
	if info.Size() > maxCredentialBytes {
		return "", fmt.Errorf("credential file %s is %d bytes — too large to be a credential", path, info.Size())
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}
