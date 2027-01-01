package host

import (
	"context"
	"fmt"
	"net/http"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/stevegeek/lever/v2/internal/brokerctl"
	"github.com/stevegeek/lever/v2/internal/cli"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/httpjson"
	"github.com/stevegeek/lever/v2/internal/state"
	"github.com/stevegeek/lever/v2/internal/wire"
)

func newBrokerCmd() *cobra.Command {
	c := &cobra.Command{Use: "broker", Short: "Run / control the capability broker"}
	c.AddCommand(newBrokerServeCmd(), newBrokerBumpEpochCmd(), newBrokerChatCmd())
	return c
}

// newBrokerChatCmd is the chat server child, hidden: the
// broker and lever hub serve start it with its listeners and key on
// descriptors 3 to 5, in the store, with no environment. Its flags are
// parsed by brokerctl.RunChatChild. --self-test, run in a state
// directory's chat/store, sandboxes the process as a child and tests that
// the identity file and a TCP port are refused.
func newBrokerChatCmd() *cobra.Command {
	return &cobra.Command{
		Use:                "chat --instance ID [--tcp] [--sandbox require|best] | --self-test",
		Short:              "The chat server child (started by the broker or lever hub serve)",
		Hidden:             true,
		DisableFlagParsing: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return brokerctl.RunChatChild(cmd.Context(), args, cmd.OutOrStdout())
		},
	}
}

func loadAppArg(args []string) (*config.App, error) {
	path, err := resolveConfigPath(argOrEmpty(args))
	if err != nil {
		return nil, err
	}
	return config.Load(path)
}

// stateFor returns the state dir beside the config file.
func stateFor(path string) state.State {
	return state.ForConfig(filepath.Dir(path))
}

func newBrokerServeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "serve [CONFIG]",
		Args:  cobra.MaximumNArgs(1),
		Short: "Run the capability broker + first-party tools (foreground)",
		RunE: func(cmd *cobra.Command, args []string) error {
			daemonLogging(cmd, "broker")
			path, err := resolveConfigPath(argOrEmpty(args))
			if err != nil {
				return err
			}
			app, err := config.Load(path)
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()
			cmd.Printf("broker %q serving on 127.0.0.1:%d (admin :%d)\n", app.Name, app.EffectiveJailPort(), app.EffectiveAdminPort())
			st := stateFor(path)
			var jobs []func(context.Context)
			if j := dailyResetJob(app, st, path); j != nil {
				jobs = append(jobs, j)
			}
			env := brokerctl.ServeEnvFromOS()
			// A contact's post reaches an agent only while its session is
			// fresh: the check the proxy makes, made again by the broker for
			// every recipient of a room post.
			env.ContactSession = func(agent string) error { return contactSession(app, st, agent) }
			return brokerctl.Serve(ctx, app, st, cli.VersionString(), env, jobs...)
		},
	}
}

func newBrokerBumpEpochCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "bump-epoch [CONFIG]",
		Args:  cobra.MaximumNArgs(1),
		Short: "Revoke all tokens at the current epoch (raise the floor)",
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := loadAppArg(args)
			if err != nil {
				return err
			}
			return adminPost(cmd.Context(), app, wire.PathBumpEpoch, nil)
		},
	}
}

func newRevokeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "revoke <agent> [CONFIG]",
		Args:  cobra.RangeArgs(1, 2),
		Short: "Revoke one agent on the running broker",
		RunE: func(cmd *cobra.Command, args []string) error {
			agent := args[0]
			app, err := loadAppArg(args[1:])
			if err != nil {
				return err
			}
			return adminPost(cmd.Context(), app, wire.PathRevoke, wire.RevokeRequest{Agent: agent})
		},
	}
}

// adminClient's short timeout bounds a wedged broker on the loopback admin
// port.
var adminClient = &http.Client{Timeout: 10 * time.Second}

// adminPost POSTs body as JSON to the running broker's admin port, after
// requireOwnBroker: another instance's broker on the same port would take the
// revoke for its own agents.
func adminPost(ctx context.Context, app *config.App, path string, body any) error {
	if err := requireOwnBroker(ctx, adminClient, app.EffectiveAdminPort(), state.ForConfig(app.InstanceDir())); err != nil {
		return err
	}
	url := fmt.Sprintf("http://127.0.0.1:%d%s", app.EffectiveAdminPort(), path)
	err := httpjson.Post(ctx, adminClient, url, body, nil)
	if code := httpjson.Status(err); code != 0 {
		return fmt.Errorf("broker admin returned %d", code)
	}
	if err != nil {
		return fmt.Errorf("contacting broker admin (is `lever broker serve` running?): %w", err)
	}
	return nil
}
