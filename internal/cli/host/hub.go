package host

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"syscall"

	"github.com/spf13/cobra"
	"github.com/stevegeek/lever/v2/internal/brokerctl"
	"github.com/stevegeek/lever/v2/internal/cli"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/hostledger"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/remoteproxy"
	"github.com/stevegeek/lever/v2/internal/state"
	"github.com/stevegeek/lever/v2/internal/termsafe"
)

// `lever hub serve`: a hub (config hub:) as one foreground service, for a
// service manager. The broker (rooms, room records, chat identity; with
// chat.serve, the central chat server as a child process) and the remote
// proxy (the chat page) run side by side; there is no backend, jail,
// manager or agent. Every other command that would act on a
// jail refuses a hub (config.ErrHubConfig, errHubNoJail).

// errHubNoJail is what the commands that start, stop or reach a jail
// answer for a hub's directory.
var errHubNoJail = hubRefusal("this lever.yaml is a hub (hub:): it has no jail, manager or agents, so this command does not apply. " +
	"A hub runs as one service (lever hub serve): check it with lever doctor and lever remote status, " +
	"and stop or restart that service (for example systemctl stop lever-hub)")

// hubRefusal is a refusal of a hub that errors.Is reads as
// config.ErrHubConfig.
type hubRefusal string

func (e hubRefusal) Error() string        { return string(e) }
func (e hubRefusal) Is(target error) bool { return target == config.ErrHubConfig }

// refuseHubDir is errHubNoJail when the current directory's lever.yaml is a
// hub, in any form: for the commands that read no config but would build
// a jail (provision).
func refuseHubDir() error {
	if p, err := resolveConfigPath(""); err == nil && config.IsHubFile(p) {
		return errHubNoJail
	}
	return nil
}

// hubEUID is the user hub serve runs as; a test plays root.
var hubEUID = os.Geteuid

func newHubCmd() *cobra.Command {
	c := &cobra.Command{Use: "hub", Short: "Run a hub: the chat page and rooms of its operators, with no jail or agents"}
	c.AddCommand(newHubServeCmd())
	return c
}

func newHubServeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "serve [CONFIG]",
		Args:  cobra.MaximumNArgs(1),
		Short: "Run a hub (lever.yaml with hub: {}) in the foreground, for a service manager",
		Long: "Run a hub as one foreground service: its broker (rooms, room records, identity) on a 0600\n" +
			"operator socket in the state directory, with chat.serve the central chat server as a child\n" +
			"process, and its chat page on a loopback port for the authenticating front. There is no jail,\n" +
			"manager or agent.\n" +
			"It exits non-zero when either part stops or chat is off; SIGTERM stops both.",
		RunE: func(cmd *cobra.Command, args []string) error {
			daemonLogging(cmd, "hub")
			path, err := resolveConfigPath(argOrEmpty(args))
			if err != nil {
				return err
			}
			app, err := config.LoadHubAware(path)
			if err != nil {
				return err
			}
			if !app.IsHub() {
				return fmt.Errorf("hub serve: %w", brokerctl.ErrNotHub)
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()
			return runHub(ctx, cmd, app, stateFor(path))
		},
	}
}

// runHub serves the hub until ctx ends or a part stops. It refuses root:
// the page's parser, the hub's key and the chat server it supervises
// would share one root process. Everything it makes is private (umask
// 077), whatever the service manager's umask is. It takes the lifecycle
// lock first, for its whole life, so a second hub on the same directory
// exits before it touches the first's socket.
func runHub(ctx context.Context, cmd *cobra.Command, app *config.App, st state.State) error {
	if hubEUID() == 0 {
		return errors.New("hub serve: refusing to run as root: run the hub as its own user (for example User= in its unit)")
	}
	defer syscall.Umask(syscall.Umask(0o077))
	if err := brokerctl.CheckHubState(st, app.ServesChat(), app.PushOn(), hubEUID()); err != nil {
		return err
	}
	if err := brokerctl.CheckChatState(app, st); err != nil {
		return err
	}
	if err := os.MkdirAll(st.Dir, 0o700); err != nil {
		return err
	}
	unlock, err := hostledger.TryLockFileAs(st.ConversationLock(), fmt.Sprintf("lever hub serve (pid %d)", os.Getpid()))
	if errors.Is(err, hostledger.ErrLocked) {
		holder := cmp.Or(termsafe.Sanitize(hostledger.LockHolder(st.ConversationLock())), "another lever command")
		return fmt.Errorf("hub serve: %s holds this hub's state directory %s; one hub runs per directory", holder, st.Dir)
	}
	if err != nil {
		return err
	}
	defer unlock()
	// The proxy admits a login only while its grant is the one written last
	// (remoteLoginCurrent). In one process that loads the config once this
	// only fences against a later hub serve with another config; the grants
	// must exist all the same, or every login is refused.
	if err := fenceNow(app, st); err != nil {
		return err
	}
	printRemoteWarnings(cmd, app)
	auditFn, auditCloser, err := remoteproxy.OpenAudit(st.RemoteAudit())
	if err != nil {
		return err
	}
	defer auditCloser.Close()
	push, err := remotePush(app, st, auditFn, cmd.ErrOrStderr())
	if err != nil {
		return err
	}
	cfg := hubRemoteConfig(app, st, auditFn, push)
	cfg.Hooks = remoteHooks(app, cmd.ErrOrStderr())
	handler := remoteproxy.NewHandler(cfg)
	cmd.Printf("hub %q: chat page on %s (identity header %s), operator socket %s\n",
		app.Name, app.RemoteListenAddr(), app.EffectiveRemoteIdentityHeader(), st.OperatorSock())
	return brokerctl.ServeHub(ctx, app, st, cli.VersionString(), func(ctx context.Context) error {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		pushDone, eventsDone := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(pushDone)
			if push != nil {
				push.Run(ctx)
			}
		}()
		go func() {
			defer close(eventsDone)
			remoteproxy.RunChatEvents(ctx, handler)
		}()
		err := remoteproxy.Serve(ctx, hubServeConfig(app, st, handler))
		cancel()
		<-pushDone
		<-eventsDone
		return err
	})
}

// hubServeConfig is the hub page's listener. AllowNonLoopback is false
// here, never read from the config: config refuses a hub's non-loopback
// bind, and the listener refuses it again. Whoever reaches the port can
// claim any login. There is no stamp: no apply reuses a hub's proxy.
func hubServeConfig(app *config.App, st state.State, h http.Handler) remoteproxy.ServeConfig {
	return remoteproxy.ServeConfig{
		Port:             app.EffectiveRemotePort(),
		Bind:             app.EffectiveRemoteBind(),
		AllowNonLoopback: false,
		Handler:          h,
		PIDPath:          st.RemotePID(),
	}
}

// hubRemoteConfig is the proxy of a hub: the gate, the rooms through the
// operator socket, the page rooms, push (nil: off), and no agent, files,
// voice, spawn, terminal or lifecycle source.
func hubRemoteConfig(app *config.App, st state.State, auditFn func(remoteproxy.AuditLine), push *remoteproxy.Push) remoteproxy.Config {
	return remoteproxy.Config{
		ServeHost:      remoteServeHost(app.Remote.BaseURL),
		ListenPort:     app.EffectiveRemotePort(),
		AllowedUsers:   app.Remote.Logins(),
		LoginCurrent:   remoteLoginCurrent(app, st),
		IdentityHeader: app.EffectiveRemoteIdentityHeader(),
		BindHost:       remoteBindHost(app),
		Audit:          auditFn,
		Chat:           remoteChatBackend(remoteChat(app, st)),
		Operators:      app.Remote.LoginsWithTier(config.TierOperator),
		Handles:        remoteHandles(app),
		ChatCentral:    remoteChatCentral(app),
		ChatOrigins:    slices.Clone(app.Remote.ChatOrigins),
		ChatWriting:    app.Remote.ChatWriting,
		Peers:          remotePeers(app),
		RoomAdmin:      remoteRoomAdmin(remoteAdmin(app, st)),
		Files:          remoteFiles(app),
		Push:           push,
		Hub:            app.Name,
	}
}

// loadHubAwareAppAndState is loadAppAndState for the commands that also
// serve a hub (identity).
func loadHubAwareAppAndState(args []string) (*config.App, state.State, error) {
	path, err := resolveConfigPath(argOrEmpty(args))
	if err != nil {
		return nil, state.State{}, err
	}
	app, err := config.LoadHubAware(path)
	if err != nil {
		return nil, state.State{}, err
	}
	return app, stateFor(path), nil
}

// identityErrFor is identityErr, with a hub's busy answer: a hub has no
// lever stop.
func identityErrFor(app *config.App, verb string, err error) error {
	if app.IsHub() && errors.Is(err, identity.ErrBusy) {
		return cli.WithExitCode(fmt.Errorf("identity %s: the hub is running: stop its service first (for example systemctl stop lever-hub)", verb), 1)
	}
	return identityErr(verb, err)
}

// identityRestartFor is identityRestartMsg for app.
func identityRestartFor(app *config.App) string {
	if app.IsHub() {
		return "A running hub still uses the identity it loaded at its start: restart its service (for example systemctl restart lever-hub)."
	}
	return identityRestartMsg
}
