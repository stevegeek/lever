package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/spf13/cobra"
	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/cli"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/hostledger"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/state"
)

// `lever chat serve`, `lever chat card` and `lever chat admin`, the
// standalone chat server, were removed: a hub runs the central chat server
// (chat.serve, started by lever hub serve) and the broker runs the local
// one as `lever broker chat`. Every command under `lever chat` is refused
// in one line that names the replacement; the code below the refusal is
// unreachable.

// What replaces each command under `lever chat`.
const (
	chatServeReplacement = "run the chat server on a hub: hub: with chat.serve in its lever.yaml, started by lever hub serve"
	chatCardReplacement  = "use lever identity show --server on the hub"
	chatAdminReplacement = "connection requests are gone: a hub serves the instances its lever.yaml lists in chat.serve.instances, " +
		"and rooms with other instances are made on the owner's page"
)

func newChatCmd() *cobra.Command {
	c := &cobra.Command{Use: "chat", Short: "Removed: the standalone chat server", Hidden: true}
	card, admin := newChatCardCmd(), newChatAdminCmd()
	c.AddCommand(newChatServeCmd(), card, admin)
	refuseCmd(c, chatServeReplacement)
	refuseCmd(card, chatCardReplacement)
	refuseCmd(admin, chatAdminReplacement)
	return c
}

// refuseCmd makes c and every command under it fail, whatever the
// arguments and flags, with one line: the command was removed, and what
// replaces it.
func refuseCmd(c *cobra.Command, replacement string) {
	c.Args = cobra.ArbitraryArgs
	c.DisableFlagParsing = true
	c.PreRun, c.PreRunE, c.PersistentPreRun, c.PersistentPreRunE = nil, nil, nil, nil
	c.PostRun, c.PostRunE, c.PersistentPostRun, c.PersistentPostRunE = nil, nil, nil, nil
	c.Run = nil
	c.RunE = func(cmd *cobra.Command, _ []string) error {
		return cli.WithExitCode(fmt.Errorf("%s was removed: %s", cmd.CommandPath(), replacement), 2)
	}
	for _, s := range c.Commands() {
		refuseCmd(s, replacement)
	}
}

// chatServeOpts are the flags of `lever chat serve`.
type chatServeOpts struct {
	local                   bool
	state, socket, instance string
	config                  string
}

func newChatServeCmd() *cobra.Command {
	var o chatServeOpts
	c := &cobra.Command{
		Use:   "serve (--config chat-server.yaml | --local --state DIR --socket PATH --instance UUID)",
		Args:  cobra.NoArgs,
		Short: "Run the chat server (foreground; the broker starts the local one)",
		Long: "Run the chat server in the foreground.\n\n" +
			"--config runs a central server for the instances chat-server.yaml pins, over TLS 1.3 with pinned " +
			"self-signed certificates. Its operator can read every message of every instance it serves.\n\n" +
			"--local serves one instance on a Unix socket. The broker starts it as its child: it exits when its " +
			"standard input closes, so it never outlives the broker.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := o.check(); err != nil {
				return cli.WithExitCode(fmt.Errorf("chat serve: %w", err), 2)
			}
			daemonLogging(cmd, "chat")
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()
			if o.config != "" {
				return runCentralChatServe(ctx, cmd.ErrOrStderr(), o.config)
			}
			return runChatServe(ctx, cmd.InOrStdin(), o)
		},
	}
	f := c.Flags()
	f.BoolVar(&o.local, "local", false, "serve one instance on a Unix socket; exits when standard input closes")
	f.StringVar(&o.state, "state", "", "the server's state directory (absolute)")
	f.StringVar(&o.socket, "socket", "", "the Unix socket to serve on (absolute)")
	f.StringVar(&o.instance, "instance", "", "the instance UUID the local server serves")
	f.StringVar(&o.config, "config", "", "run a central server from this chat-server.yaml")
	return c
}

// check refuses flags that make neither a local nor a central server.
func (o chatServeOpts) check() error {
	if o.config != "" {
		if o.local || o.state != "" || o.socket != "" || o.instance != "" {
			return errors.New("--config takes no other flag")
		}
		return nil
	}
	switch {
	case !o.local:
		return errors.New("give --config chat-server.yaml, or --local")
	case o.state == "" || !filepath.IsAbs(o.state):
		return errors.New("--state must be an absolute path")
	case o.socket == "" || !filepath.IsAbs(o.socket):
		return errors.New("--socket must be an absolute path")
	case !ids.ValidInstance(o.instance):
		return errors.New("--instance must be an instance UUID (lower-case version 4)")
	}
	return nil
}

// runChatServe binds the local server and serves until ctx ends or stdin
// closes: the broker holds the other end of stdin, so when the broker dies
// the server stops and releases the store's lock.
func runChatServe(ctx context.Context, stdin io.Reader, o chatServeOpts) error {
	srv, err := chatserver.Listen(chatserver.Config{StateDir: o.state, Socket: o.socket, Local: o.instance})
	if err != nil {
		return cli.WithExitCode(fmt.Errorf("chat serve: %w", err), 1)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		_, _ = io.Copy(io.Discard, stdin)
		cancel()
	}()
	if err := srv.Serve(ctx); err != nil {
		return cli.WithExitCode(fmt.Errorf("chat serve: %w", err), 1)
	}
	return nil
}

// centralChatServer loads chat-server.yaml and the server's own identity,
// made on first use in <state>/identity and bound to that directory. The
// identity lock is held until release is called: a second server on the
// same state directory is refused.
func centralChatServer(path string) (cfg chatserver.Config, release func(), err error) {
	f, err := config.LoadChatServer(path)
	if err != nil {
		return chatserver.Config{}, nil, err
	}
	id, held, err := chatServerIdentity(f.State)
	if err != nil {
		return chatserver.Config{}, nil, err
	}
	cfg = chatserver.Config{StateDir: f.State, Listen: f.Listen, Server: id, Name: f.Name, Description: f.Description, Requests: f.Requests, AdminListen: f.AdminListen,
		Quotas: map[string]chatserver.Quota{}, SharedStore: int64(f.SharedStoreMiB) << 20}
	for _, in := range f.Instances {
		cfg.Pins = append(cfg.Pins, in.Card.Pin())
		cfg.Quotas[in.Card.ID] = quotaFrom(in.Quota)
	}
	return cfg, held.Unlock, nil
}

// quotaFrom fills the defaults of the fields chat-server.yaml left out.
func quotaFrom(q config.ChatServerQuota) chatserver.Quota {
	out := chatserver.DefaultQuota
	if q.Posts > 0 {
		out.Posts = q.Posts
	}
	if q.BytesMiB > 0 {
		out.Bytes = int64(q.BytesMiB) << 20
	}
	if q.Rooms > 0 {
		out.Rooms = q.Rooms
	}
	if q.StoreMiB > 0 {
		out.Store = int64(q.StoreMiB) << 20
	}
	return out
}

// chatServerIdentity takes the identity lock of the server's state
// directory and loads or makes its identity. A directory that was moved or
// copied keeps no identity: its operator must decide, as for an instance.
func chatServerIdentity(stateDir string) (*identity.Identity, *identity.Held, error) {
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return nil, nil, err
	}
	if err := hostledger.CheckDir(stateDir, "chat server state"); err != nil {
		return nil, nil, err
	}
	instanceID, err := state.State{Dir: stateDir}.EnsureInstanceID()
	if err != nil {
		return nil, nil, err
	}
	held, err := identity.Lock(identity.Dir(stateDir))
	if errors.Is(err, identity.ErrBusy) {
		return nil, nil, fmt.Errorf("a chat server already runs on %s", stateDir)
	}
	if err != nil {
		return nil, nil, err
	}
	id, err := identity.LoadOrCreate(held, instanceID)
	if errors.Is(err, identity.ErrOtherInstance) {
		held.Unlock()
		return nil, nil, fmt.Errorf("the state directory %s was moved or copied: its identity belongs to the old place. "+
			"Move it back, or start with an empty state directory (a new identity every instance must pin again)", stateDir)
	}
	if err != nil {
		held.Unlock()
		return nil, nil, err
	}
	return id, held, nil
}

// chatCardIdentity is the server's identity for its card: read without the
// identity lock when it exists, so the card prints while the server runs;
// made under the lock on first use.
func chatCardIdentity(stateDir string) (*identity.Identity, func(), error) {
	st := state.State{Dir: stateDir}
	if iid, err := st.ReadInstanceID(); err == nil {
		if err := hostledger.CheckDir(stateDir, "chat server state"); err != nil {
			return nil, nil, err
		}
		id, err := identity.Load(identity.Dir(stateDir), iid)
		switch {
		case err == nil:
			return id, func() {}, nil
		case errors.Is(err, identity.ErrOtherInstance):
			return nil, nil, fmt.Errorf("the state directory %s was moved or copied: its identity belongs to the old place", stateDir)
		case !errors.Is(err, identity.ErrNone):
			return nil, nil, err
		}
	}
	id, held, err := chatServerIdentity(stateDir)
	if err != nil {
		return nil, nil, err
	}
	return id, held.Unlock, nil
}

// runCentralChatServe runs a central server until ctx ends. It prints the
// server's fingerprint first: the operators of the instances pin it.
func runCentralChatServe(ctx context.Context, w io.Writer, path string) error {
	cfg, release, err := centralChatServer(path)
	if err != nil {
		return cli.WithExitCode(fmt.Errorf("chat serve: %w", err), 1)
	}
	defer release()
	srv, err := chatserver.Listen(cfg)
	if err != nil {
		return cli.WithExitCode(fmt.Errorf("chat serve: %w", err), 1)
	}
	fmt.Fprintf(w, "chat server listening on %s for %d instances; fingerprint %s\n", srv.Addr(), len(cfg.Pins), cfg.Server.Fingerprint())
	if err := srv.Serve(ctx); err != nil {
		return cli.WithExitCode(fmt.Errorf("chat serve: %w", err), 1)
	}
	return nil
}

func newChatCardCmd() *cobra.Command {
	var path string
	c := &cobra.Command{
		Use:   "card --config chat-server.yaml",
		Args:  cobra.NoArgs,
		Short: "Print a central chat server's card, and its fingerprint on standard error",
		Long: "Print the central chat server's identity card on standard output, and its fingerprint on standard " +
			"error. Send the card to each instance's operator, and the fingerprint by another channel: they pin " +
			"both in lever.yaml (chat.server). Makes the identity on first use.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if path == "" {
				return cli.WithExitCode(errors.New("chat card: --config is required"), 2)
			}
			f, err := config.LoadChatServer(path)
			if err != nil {
				return cli.WithExitCode(fmt.Errorf("chat card: %w", err), 1)
			}
			id, release, err := chatCardIdentity(f.State)
			if err != nil {
				return cli.WithExitCode(fmt.Errorf("chat card: %w", err), 1)
			}
			defer release()
			name := f.Name
			if name == "" {
				name = "chat server"
			}
			card := id.Card(identity.KindServer, name, f.Description)
			fmt.Fprintf(cmd.OutOrStdout(), "%s\n", card.Marshal())
			fmt.Fprintf(cmd.ErrOrStderr(), "fingerprint: %s\n", card.Fingerprint())
			return nil
		},
	}
	c.Flags().StringVar(&path, "config", "", "the server's chat-server.yaml")
	return c
}
