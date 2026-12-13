package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/spf13/cobra"
	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/cli"
	"github.com/stevegeek/lever/internal/ids"
)

// `lever chat serve`: the chat server. In local mode the broker starts it
// as its child and is its only client; it is not a command to run by hand.

func newChatCmd() *cobra.Command {
	c := &cobra.Command{Use: "chat", Short: "The chat server, which keeps the rooms' messages"}
	c.AddCommand(newChatServeCmd())
	return c
}

// chatServeOpts are the flags of `lever chat serve --local`.
type chatServeOpts struct {
	local                   bool
	state, socket, instance string
}

func newChatServeCmd() *cobra.Command {
	var o chatServeOpts
	c := &cobra.Command{
		Use:   "serve --local --state DIR --socket PATH --instance UUID",
		Args:  cobra.NoArgs,
		Short: "Run the chat server (foreground; the broker starts the local one)",
		Long: "Run the chat server in the foreground.\n\n" +
			"--local serves one instance on a Unix socket. The broker starts it as its child: it exits when its " +
			"standard input closes, so it never outlives the broker.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := o.check(); err != nil {
				return cli.WithExitCode(fmt.Errorf("chat serve: %w", err), 2)
			}
			daemonLogging(cmd, "chat")
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()
			return runChatServe(ctx, cmd.InOrStdin(), o)
		},
	}
	f := c.Flags()
	f.BoolVar(&o.local, "local", false, "serve one instance on a Unix socket; exits when standard input closes")
	f.StringVar(&o.state, "state", "", "the server's state directory (absolute)")
	f.StringVar(&o.socket, "socket", "", "the Unix socket to serve on (absolute)")
	f.StringVar(&o.instance, "instance", "", "the instance UUID the local server serves")
	return c
}

// check refuses flags that do not make a local server.
func (o chatServeOpts) check() error {
	switch {
	case !o.local:
		return errors.New("only --local is supported")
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
