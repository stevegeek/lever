package brokerctl

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/apply"
	"github.com/stevegeek/lever/internal/backend"
	"github.com/stevegeek/lever/internal/backend/registry"
	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/cap/ca"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/daemon"
	"github.com/stevegeek/lever/internal/hostledger"
	"github.com/stevegeek/lever/internal/hubapi"
	"github.com/stevegeek/lever/internal/jail"
	"github.com/stevegeek/lever/internal/logging"
	"github.com/stevegeek/lever/internal/opsig"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/scion"
	"github.com/stevegeek/lever/internal/scion/layout"
	"github.com/stevegeek/lever/internal/state"
)

// ServeEnv is what `lever apply` hands the detached `broker serve` child
// through the environment (detachedSelfCmd). Without it (a manual `lever
// broker serve`) the worker-dispatch runtime stays unset and the server cert
// carries no IP SAN.
type ServeEnv struct {
	// JailUser and JailUID are the jail's run user; both must be set for the
	// broker to build its worker-dispatch runtime.
	JailUser, JailUID string
	// HostAliasIP is the jail's resolved host-alias IP, added to the server
	// cert as an IP SAN and used as the broker URL host under closed-internet
	// egress.
	HostAliasIP string
	// ContactSession reports why a contact's post may not reach an agent
	// now (broker.ChatConfig.ContactSession). Set by the caller, not the
	// environment; nil: a contact's post reaches no agent.
	ContactSession func(agent string) error
}

func ServeEnvFromOS() ServeEnv {
	return ServeEnv{
		JailUser:    os.Getenv("LEVER_JAIL_USER"),
		JailUID:     os.Getenv("LEVER_JAIL_UID"),
		HostAliasIP: os.Getenv("LEVER_HOST_ALIAS_IP"),
	}
}

func machineName(app *config.App) string { return "lever-" + app.Name }

// workerLiveSettle is DispatchConfig.LiveSettle in production.
const workerLiveSettle = 10 * time.Second

// HostScionClient builds the host-side scion client every operator-side verb
// uses. DefaultHubEndpoint is load-bearing: an empty HubEndpoint would defer
// to the scion binary's default. The controller PAT is read at call time, so
// a PAT minted mid-apply is picked up. An empty agentRole omits --role.
func HostScionClient(jr proc.Runner, st state.State, agentRole string) *scion.Client {
	return scion.New(jr, scion.Options{
		HubEndpoint:     scion.DefaultHubEndpoint,
		HubTokenSource:  controllerPAT(st),
		AgentRole:       agentRole,
		SettingsWarnLog: StateLogAppender(st),
	})
}

// StateLogAppender returns a sink that appends one line per call to the
// state directory's broker.log (O_APPEND keeps a record whole beside the
// broker's own writes). It keeps scion lines lever hides from the console in
// the log. A failure to open the file drops the line: it is only a record.
func StateLogAppender(st state.State) func(line string) {
	return func(line string) {
		f, err := os.OpenFile(st.Log(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return
		}
		defer f.Close()
		logging.New(f, "lever").Info("scion output hidden from the console",
			"reason", "known-benign settings warning (lever#169)", "line", line)
	}
}

// controllerPAT reads the PAT at call time, so a PAT minted mid-apply is
// picked up; a read failure reads as "no token".
func controllerPAT(st state.State) func() string {
	return func() string { t, _ := st.LoadControllerPAT(); return t }
}

// Serve runs the host-side broker for app until ctx is cancelled. version is
// reported by /epoch alongside ConfigHash(app) so apply can detect a stale
// broker. env is what apply passed through the environment. jobs are host
// work the broker runs while it serves; each ends when its context does.
func Serve(ctx context.Context, app *config.App, st state.State, version string, env ServeEnv, jobs ...func(context.Context)) error {
	kp, caInst, err := EnsureKeys(st)
	if err != nil {
		return err
	}

	// Routing through the registry keeps the mount dest coming from the
	// selected backend.
	be, err := registry.Select(app.Backend, proc.RealRunner{}, machineName(app))
	if err != nil {
		return err
	}

	cfg, err := BuildBroker(app, kp, caInst, ca.NewTicketStore())
	if err != nil {
		return err
	}
	if err := decorateConfig(&cfg, app, st, be, version, env); err != nil {
		return err
	}

	// The broker's audit decisions go to the state-dir log; without it the
	// broker discards them. Reused by the supervisor.
	logf, err := os.OpenFile(st.Log(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer logf.Close()
	cfg.Log = logging.New(logf, "broker")

	// Per-boot broker-to-tool shared secret: the gateway presents it to every
	// first-party tool, and a tool refuses any request without it (a direct
	// dial past the broker).
	toolSecret, err := NewToolSecret()
	if err != nil {
		return err
	}
	cfg.ToolSecret = toolSecret

	// The chat server starts before any listener is bound, and the
	// identity lock is held until the broker stops.
	chat := startChat(ctx, app, st, env)
	defer chat.stop()
	chat.cfg.UsedPath, chat.cfg.SentLedgerDir = cfg.Chat.UsedPath, cfg.Chat.SentLedgerDir
	// The room book, like the store, lies outside the tree, or there is none.
	if !StateInsideTree(app, st) {
		chat.cfg.RoomBookDir = st.RoomBook()
	}
	cfg.Chat = chat.cfg

	b := broker.New(cfg)

	jailLn, adminLn, dirLn, opLn, err := bindListeners(app, st)
	if err != nil {
		return err
	}
	// Own the listeners until ServeListeners takes over: an early return below
	// must not leak a bound port. ServeListeners closes them on its own
	// fail-closed paths.
	served := false
	defer func() {
		if !served {
			daemon.CloseListeners(jailLn, adminLn, dirLn, opLn)
		}
	}()
	adminURL := "http://" + adminLn.Addr().String()

	// Written once both listeners are bound, so a pid on disk means a broker
	// actually serving; removed when we stop.
	if err := daemon.WritePIDFile(st.PID()); err != nil {
		return err
	}
	defer daemon.RemovePIDFile(st.PID())
	// Spawns and destroys a restart interrupted, once this broker serves;
	// they hold no authority meanwhile.
	go b.RunReconcile(ctx)

	// A self-rotating serving cert: a broker that outlives a one-shot cert
	// fails every gateway handshake, including agents' /renew, and the fleet's
	// certs decay behind it. SANs: the backend's host alias as DNS, plus the
	// jail's host-alias IP when apply passed it, since under closed-internet
	// egress DNS is dropped and agents dial the allowlisted IP.
	serverName := be.HostToolAlias()
	certSrc, err := caInst.NewServerCertSource(serverName, []string{serverName}, []string{env.HostAliasIP})
	if err != nil {
		return err
	}

	specs, err := ToolSpecs(app)
	if err != nil {
		return err
	}
	sup := NewSupervisor(specs, adminURL, st.ToolLogDir(), toolSecret)
	// A tool whose program sits in the tree under manager.read_only starts
	// only once the running manager holds those mounts. Without the jail run
	// user (a manual `broker serve`) there is no way to look, and it stays
	// down.
	if env.JailUser != "" && env.JailUID != "" {
		jr, err := registry.JailRunner(app.Backend, proc.RealRunner{}, machineName(app), env.JailUser, env.JailUID)
		if err != nil {
			return err
		}
		sup.ReadOnlyGuard = readOnlyGuard(app, jr, be.MountDest())
	}
	if err := sup.Start(ctx); err != nil {
		return err
	}
	defer sup.Stop()

	// Started only once this broker holds the instance's ports: a second
	// broker for the same instance fails to bind and runs none.
	jobCtx, cancelJobs := context.WithCancel(ctx)
	var jobsDone sync.WaitGroup
	defer func() {
		cancelJobs()
		jobsDone.Wait()
	}()
	for _, job := range jobs {
		jobsDone.Go(func() { job(jobCtx) })
	}

	served = true
	return b.ServeListeners(ctx, jailLn, adminLn, dirLn, opLn, certSrc)
}

// decorateConfig fills the host-side groups of a broker.Config that
// BuildBroker leaves unset (Persistence, Directives, Dispatch) plus the
// /epoch Version, ConfigHash and InstanceID. Serve and
// single_project_dispatch_test both use it so the wiring cannot drift.
func decorateConfig(cfg *broker.Config, app *config.App, st state.State, be backend.Backend, version string, env ServeEnv) error {
	pe, err := persistenceConfig(st)
	if err != nil {
		return err
	}
	d, err := dispatchConfig(app, st, be, env, version)
	if err != nil {
		return err
	}
	cfg.Persistence = pe
	cfg.Dispatch = d
	if cfg.ServiceHosts, err = ServiceHostRoutes(app, st); err != nil {
		return err
	}
	if app.DirectivesEnabled() {
		cfg.Directives = broker.DirectiveConfig{
			Verifier:   &opsig.Verifier{AllowedSigners: app.OperatorAllowedSignersPath(), Principal: app.OperatorPrincipal()},
			InstanceID: app.Name,
			AuditPath:  st.DirectiveAudit(),
			ExpiryMax:  app.EffectiveDirectiveExpiryMax(),
		}
	}
	// The records agents verify messages against (sent ledger and
	// verified record) are never kept inside the tree, where an agent could
	// write them.
	cfg.Chat = broker.ChatConfig{}
	if !StateInsideTree(app, st) {
		cfg.Chat.UsedPath = st.ChatVerified()
		cfg.Chat.SentLedgerDir = st.SentLedger()
		// Token usage is host-side too: an agent that could write it could
		// rewrite what its calls cost.
		cfg.Usage = broker.UsageConfig{Dir: st.UsageLedger()}
		// The queue is host-side for the same reason: an agent that could
		// write it could queue a message in another sender's name.
		q := app.EffectiveMessageQueue()
		cfg.MessageQueue = broker.MessageQueueConfig{Dir: st.MessageQueue(), MaxMessages: q.MaxMessages, MaxBytes: q.MaxBytes, Expiry: q.Expiry}
	}
	cfg.AgentMessages = AgentMessages(app)
	cfg.Files = Files(app, st)
	cfg.Dispatch.BeginSession = func(agent string) func() error { return BeginSession(app, st, version, agent) }
	// With the state directory inside the tree an agent could rewrite the
	// registry (a record's template or spawner), so no agent is spawned or
	// given a template's grants there.
	if !StateInsideTree(app, st) {
		cfg.Dispatch.Templates = TemplateSpecs(app, be.MountDest(), env.JailUID, version)
		cfg.Dispatch.ArchiveDir = st.AgentArchives()
		cfg.Dispatch.ConversationDir = st.AgentConversations()
	} else {
		// Nor is its registry read: an agent could have written it.
		cfg.Persistence.Agents, cfg.Persistence.PersistAgents = broker.AgentsState{}, nil
	}
	if err := checkRegistryNames(app, cfg.Persistence.Agents); err != nil {
		return err
	}

	cfg.Version = version
	cfg.ConfigHash = ConfigHash(app)
	// Made here when apply did not make it first (a manual `lever broker
	// serve`), before any port is bound, so no broker of this instance ever
	// answers without it.
	id, err := st.EnsureInstanceID()
	if err != nil {
		return err
	}
	cfg.InstanceID = id
	return nil
}

func persistenceConfig(st state.State) (broker.PersistenceConfig, error) {
	rev, err := LoadRevocation(st)
	if err != nil {
		return broker.PersistenceConfig{}, err
	}
	dirs, err := LoadDirectives(st)
	if err != nil {
		return broker.PersistenceConfig{}, err
	}
	agents, err := LoadAgents(st)
	if err != nil {
		return broker.PersistenceConfig{}, err
	}
	return broker.PersistenceConfig{
		Revocation:        rev,
		PersistRevocation: func(rs broker.RevocationState) error { return SaveRevocation(st, rs) },
		Directives:        dirs,
		PersistDirectives: func(ds broker.DirectiveState) error { return SaveDirectives(st, ds) },
		Agents:            agents,
		PersistAgents:     func(as broker.AgentsState) error { return SaveAgents(st, as) },
	}, nil
}

func dispatchConfig(app *config.App, st state.State, be backend.Backend, env ServeEnv, version string) (broker.DispatchConfig, error) {
	jailMount := be.MountDest()
	d := broker.DispatchConfig{
		Workers:         WorkerSpecs(app, jailMount, env.JailUID),
		InstanceProject: jailMount,
		Rooms:           RoomsConfig(app),
		// Every agent's bootstrap.json, the manager's included, goes to the
		// guest through Tickets.
		AutoReenrol: string(app.EffectiveAutoReenrol()),
		// Confinement anchor for every staged bootstrap.json: the mount point,
		// which no agent can replace.
		Tree: app.Tree,
		// Worker workspaces may not be created through a symlink or over a
		// protected directory; shared_folders count too, or a worker workspace
		// over one would write it whatever its writers list says.
		ReadOnlyDirs: app.ProtectedDirs(),
		// scion reports the record running before the harness runs a line, and
		// every observed harness death landed within three seconds of that.
		// Same value as apply's manager gate.
		LiveSettle:        workerLiveSettle,
		MaxRunningWorkers: app.Broker.MaxRunningWorkers,
		MemoryBudget:      memoryBudget(app),
		// Closed-internet agents dial the host-alias IP; otherwise the alias
		// hostname (the cert's DNS SAN).
		BrokerURL: workerBrokerURL(cmp.Or(env.HostAliasIP, be.HostToolAlias()), app.EffectiveJailPort()),
	}
	if err := checkRooms(d.Rooms); err != nil {
		return broker.DispatchConfig{}, err
	}
	if caPEM, err := os.ReadFile(st.CACert()); err == nil {
		d.BrokerCAPEM = string(caPEM)
	} else {
		slog.Warn("could not read the broker CA", "err", err)
	}

	// Without the jail run user from apply (a manual `broker serve`) Runtime
	// stays nil and the worker handlers return 502 (runtimeReady).
	if env.JailUser == "" || env.JailUID == "" {
		return d, nil
	}
	jr, err := registry.JailRunner(app.Backend, proc.RealRunner{}, machineName(app), env.JailUser, env.JailUID)
	if err != nil {
		return broker.DispatchConfig{}, err
	}
	// The migration's scion client: it reads the hub's records and takes
	// each agent off it. Nothing else in the broker talks to the hub.
	// Authenticates against the dev-auth-off hub with the controller PAT
	// apply mints.
	sc := HostScionClient(patRetryRunner{r: jr, load: controllerPAT(st)}, st, app.Scion.AgentRole)
	instanceID, err := st.EnsureInstanceID()
	if err != nil {
		return broker.DispatchConfig{}, err
	}
	// One runtime for every agent, the manager included.
	pr, err := HostRuntime(app, st, jr, env.JailUID, instanceID)
	if errors.Is(err, ErrStateInTree) {
		// The records file would be manager-writable: no agent verb runs,
		// every worker handler answers 502 (runtimeReady), and the
		// manager's lifecycle is not wired (fail closed).
		slog.Warn("no agent runtime, and the manager's lifecycle is not wired", "why", err.Error())
		return d, nil
	}
	if err != nil {
		return broker.DispatchConfig{}, err
	}
	d.Runtime = BrokerRuntime(pr)
	// Every ticket, the manager's included, goes to the agent's own start
	// directory in the guest over the jail runner, never into the tree.
	d.Tickets = jailTicketStager{jr}
	// lever agent gc deletes a destroyed agent's backups.
	d.RemoveConversations = removeAgentConversations(app, st)
	// No broker serves a start yet, so any env file in the guest was left
	// by one that stopped between a start's staging and its removal: it
	// holds the subscription token, so it goes now.
	sweepCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	if err := pr.SweepEnvFiles(sweepCtx); err != nil {
		slog.Warn("leftover agent env files not swept", "err", err)
	}
	cancel()
	// The migration gate, per agent: no verb on an agent until its home has
	// moved off scion (d.Migration records who waits).
	d.MigrationPending = pr.MigrationPending
	d.AgentMigrated = pr.AgentMigrated
	// A destroy backs up the agent's conversation first.
	d.BackupConversation = agentConversationBackup(app, st, jr, pr.HomeDir, version)
	// The agents loop backs up each spawned agent's conversation daily.
	d.DailyBackup = agentDailyBackup(app, st, jr, pr.HomeDir, version)
	// Workers' named sessions live on the host, never in the tree.
	d.Sessions = WorkerSessions(app, st, jr, pr.HomeDir, version)
	// A recycle, purge or destroy deletes the record, container, home and
	// ticket.
	// Through the broker's wrapping: a purge never deletes the manager.
	d.Purge = jailWorkerPurger{rt: brokerRuntime{pr}, project: jailMount}
	// Every agent's reported status reaches its record, and the broker's
	// event log (beside the records) holds every agent's events, the
	// manager's included.
	d.Activity = podmanActivity{rt: pr}
	d.EventDir = st.RuntimeDir()
	// apply's migrate-agents step moves every worker and spawned agent off
	// scion, once, and then opens the gate.
	// The hub's records are listed by the recorded project id, never through
	// the tree (scion list -g), which the manager writes.
	hubAgents := RecordedHubAgents(st, &hubapi.Client{T: HubJailTransport(jr, st)})
	d.Migration = migrationConfig(app, st, jr, sc, hubAgents, pr, jailMount, version)
	// The remote proxy's pane capture, for the manager as for any agent: a
	// container by the id its labels resolve, never by name.
	d.CapturePane = func(ctx context.Context, agent string, rows int) (string, error) {
		id, err := pr.LiveContainer(ctx, agent)
		if err != nil {
			return "", err
		}
		return jail.AgentProbe{R: jr}.CapturePane(ctx, id, rows)
	}
	// The web terminal, on Lima only: spike S2 passed there. OrbStack has no
	// terminal until it is run there (plan 4.4, Backends).
	if app.Backend == config.BackendLima {
		if runner, ok := jr.(*jail.Runner); ok {
			probe := jail.AgentProbe{R: jr}
			d.Terminal = &broker.TerminalExec{
				Container: pr.LiveContainer,
				Size:      probe.TermSize,
				Attach:    runner.Attach,
				Hangup:    probe.HangupClient,
			}
		}
	}
	d.ContainerRunning = func(ctx context.Context, worker string) (bool, error) {
		return jail.ContainerRunning(ctx, jr, jail.ContainerName(filepath.Base(jailMount), worker))
	}
	d.ScionConfigMounts = func(ctx context.Context, worker string) ([]string, error) {
		hits, err := jail.ContainerMountsInside(ctx, jr, jail.ContainerName(filepath.Base(jailMount), worker), jailMount, layout.ProjectMarker)
		if errors.Is(err, jail.ErrContainerNotRunning) || errors.Is(err, jail.ErrNoContainer) {
			return nil, fmt.Errorf("%w: %w", broker.ErrContainerDown, err)
		}
		return hits, err
	}
	d.ScionConfigCheck = func(ctx context.Context) error {
		if err := ScionConfigLatched(st); err != nil {
			return err
		}
		return ScionConfigSound(ctx, app, st, jr, sc.ConfigGetProject, jailMount)
	}
	d.LatchScionConfig = latchScionConfig(st, StateInsideTree(app, st))
	d.LiveContainers = func(ctx context.Context) (map[string]string, error) {
		return liveAgentContainers(ctx, jr, filepath.Base(jailMount))
	}
	// With shared folders or templates configured, no worker or spawned
	// agent starts or resumes while the running manager lacks the mounts
	// that keep it from swapping a folder or a workspace for a link.
	d.SharedGuard = sharedGuard(app, jr, jailMount)
	// The broker's changes to the manager go through the manager's one
	// lifecycle, on the same runtime: the tree mount checks before the
	// resume and the liveness gate after it. The broker resumes the
	// manager's record as stored; only lever up and apply write its shape.
	managerDeps := apply.Deps{
		ManagerVerbs:  pr,
		ManagerRecord: ManagerRecord(pr, app.Name),
		Log:           daemon.Warnf,
		JailMount:     jailMount,
		ManagerLock:   managerLock(app, st),
		AgentSession:  jail.AgentProbe{R: jr},
		FenceUnattendedSession: func(agent string) error {
			return FenceUnattendedSession(app, st, version, agent)
		},
		ContainerRunning: func(ctx context.Context, ref string) (bool, error) {
			return jail.ContainerRunning(ctx, jr, ref)
		},
	}
	d.EnsureManager = managerLifecycle(app, managerDeps)
	// A resume is refused when the worker's record holds a shared mount the
	// config does not grant (broker.refuseStaleShares). With a folder
	// configured a failed read refuses the resume; with none, only a record
	// holding a /shared mount is refused and a failed read is ignored.
	if len(app.SharedFolders) > 0 {
		d.RecordVolumes = pr.Volumes
	} else {
		d.LeftoverShareVolumes = pr.Volumes
	}
	return d, nil
}

// bindListeners pre-binds the broker's loopback listeners so Serve learns the
// OS-assigned ports: the jail TCP listener, the admin TCP listener, the
// directive UDS (when directives are enabled) and the operator note UDS
// (when the state directory is outside the tree). Both sockets are 0600,
// gated by filesystem permissions rather than network origin. dirLn or opLn
// is nil when its channel is off.
//
// The operator note socket stays unbound when the state directory is inside
// the tree: agents mount the tree, and where a socket in a shared mount is
// connectable from a container, the manager could post notes recorded as the
// operator's. An operator socket that cannot be bound (path too long) is
// reported and skipped. On any other failure every bound listener is closed
// so no port leaks.
func bindListeners(app *config.App, st state.State) (jailLn, adminLn, dirLn, opLn net.Listener, err error) {
	jailLn, err = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", app.EffectiveJailPort()))
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("brokerctl: bind jail listener: %w", err)
	}
	adminLn, err = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", app.EffectiveAdminPort()))
	if err != nil {
		daemon.CloseListeners(jailLn)
		return nil, nil, nil, nil, fmt.Errorf("brokerctl: bind admin listener: %w", err)
	}
	if app.DirectivesEnabled() {
		ul, lerr := bindSocket(st.DirectiveSock())
		if lerr != nil {
			daemon.CloseListeners(jailLn, adminLn)
			return nil, nil, nil, nil, fmt.Errorf("brokerctl: directive socket: %w", lerr)
		}
		dirLn = ul
	}
	if !StateInsideTree(app, st) {
		ul, lerr := bindSocket(st.OperatorSock())
		if lerr != nil {
			slog.Warn("no operator socket; lever msg send is unavailable", "err", lerr)
		} else {
			opLn = ul
		}
	}
	return jailLn, adminLn, dirLn, opLn, nil
}

// maxSocketPath is the longest UNIX socket path every host platform binds
// (macOS's sun_path holds 104 bytes with the NUL; Linux's 108).
const maxSocketPath = 103

func bindSocket(sock string) (net.Listener, error) {
	if len(sock) > maxSocketPath {
		return nil, fmt.Errorf("%s is %d bytes, longer than a UNIX socket path may be (%d); move the state directory to a shorter path",
			sock, len(sock), maxSocketPath)
	}
	_ = os.Remove(sock) // stale socket from an unclean shutdown
	ul, err := net.Listen("unix", sock)
	if err != nil {
		return nil, fmt.Errorf("bind: %w", err)
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		daemon.CloseListeners(ul)
		return nil, fmt.Errorf("chmod: %w", err)
	}
	return ul, nil
}

type jailTicketStager struct{ r proc.Runner }

func (s jailTicketStager) StageWorkerTicket(ctx context.Context, worker string, payload []byte) error {
	return jail.StageWorkerTicket(ctx, s.r, worker, payload)
}

// managerLifecycle makes the broker's changes to the manager through
// apply.EnsureManager.
func managerLifecycle(app *config.App, d apply.Deps) func(context.Context, broker.ManagerChange) (broker.ManagerOutcome, error) {
	return func(ctx context.Context, c broker.ManagerChange) (broker.ManagerOutcome, error) {
		q := apply.ManagerRequest{Subject: "broker", What: c.What, UnderLock: c.UnderLock, StageTicket: c.StageTicket}
		switch c.Kind {
		case broker.ManagerReenrol:
			q.Intent = apply.ManagerReenrol
		default:
			return broker.ManagerOutcome{}, fmt.Errorf("internal error: unknown change %d to the manager", c.Kind)
		}
		res, err := apply.EnsureManager(ctx, app, d, q)
		if errors.Is(err, apply.ErrManagerRefused) {
			err = refusedChange{err}
		}
		return broker.ManagerOutcome{Verb: res.Verb}, err
	}
}

// refusedChange is an apply.ErrManagerRefused as the broker reads it.
type refusedChange struct{ error }

func (e refusedChange) Unwrap() error        { return e.error }
func (e refusedChange) Is(target error) bool { return target == broker.ErrManagerRefused }

// managerLock is the lifecycle lock as the broker takes it: without
// waiting, naming the broker to the command it turns away. With the state
// directory inside the tree there is no lock file (the agents could hold
// it), and the conversation commands, which suspend or stop the manager on
// purpose, refuse to run.
func managerLock(app *config.App, st state.State) apply.ManagerLock {
	if StateInsideTree(app, st) {
		return func(string) (func(), error) { return func() {}, nil }
	}
	return func(what string) (func(), error) {
		unlock, err := hostledger.TryLockFileAs(st.ConversationLock(), fmt.Sprintf("%s (pid %d)", what, os.Getpid()))
		if errors.Is(err, hostledger.ErrLocked) {
			return nil, fmt.Errorf("%w: %v", broker.ErrManagerBusy, err)
		}
		return unlock, err
	}
}

// memoryBudget is the broker's memory budget in bytes; 0: none.
func memoryBudget(app *config.App) int64 {
	n, ok := app.MemoryBudgetBytes()
	if !ok {
		return 0
	}
	return n
}
