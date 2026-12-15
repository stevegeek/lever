package host

import (
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"
	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/cli"
	"github.com/stevegeek/lever/internal/termsafe"
)

func newAgentRebindCmd() *cobra.Command {
	var force, asJSON bool
	c := &cobra.Command{
		Use:   "rebind NAME",
		Args:  cobra.ExactArgs(1),
		Short: "Record a spawned agent's workspace again after its device number changed",
		Long: "A spawned agent's record names the directory spawn created for it. A record from before 2.0.0-alpha.3\n" +
			"names it by device and inode, and on btrfs a host reboot changes the device number, so the agent is\n" +
			"refused (\"its device number changed\") although its directory is the same. rebind records the\n" +
			"directory again, in a form a reboot does not change. It refuses anything but a real directory, reached\n" +
			"with no symbolic link, that has the inode spawn recorded.\n\n" +
			"The manager can write to the tree, so check first that the directory is the agent's own: run\n" +
			"`stat -c '%w %n' TREE/DIR` and compare its birth time with the agent's creation (`lever agent list`).\n" +
			"Then re-run with --force.",
		RunE: func(cmd *cobra.Command, args []string) error {
			fail := func(err error, reason string, code int) error {
				if asJSON {
					printJSONLine(cmd, agentResult{Reason: reason, Error: err.Error(), Exit: code})
				}
				return cli.WithExitCode(fmt.Errorf("agent rebind: %w", err), code)
			}
			if !force {
				return fail(errors.New("check the directory is the agent's own first (see `lever agent rebind --help`), then re-run with --force"), reasonNoForce, exitWorkerRefused)
			}
			app, st, err := loadAppAndState(nil)
			if err != nil {
				return fail(err, "", 1)
			}
			sock, err := operatorSocket(app, st)
			if err != nil {
				return fail(err, reasonNoOperatorSocket, exitOperatorSocketMissing)
			}
			var resp broker.RebindResponse
			err = operatorPost(cmd.Context(), sock, broker.PathOperatorAgentRebind, broker.RebindRequest{Name: args[0]}, &resp)
			if ref, ok := operatorFailure(err, broker.PathOperatorAgentRebind); ok {
				return fail(ref, ref.Reason, agentExit(ref.Reason))
			} else if err != nil {
				return fail(err, "", 1)
			}
			if asJSON {
				printJSONLine(cmd, resp)
				return nil
			}
			name := safeToken(resp.Name)
			if resp.Unchanged {
				cmd.Printf("%s: its record already matches its workspace; nothing to do\n", name)
				return nil
			}
			cmd.Printf("%s: workspace %s (agent created %s) recorded again: %s -> %s\n", name, termsafe.Sanitize(resp.Dir),
				resp.CreatedAt.Local().Format(time.DateTime), termsafe.Sanitize(resp.Old), termsafe.Sanitize(resp.New))
			return nil
		},
	}
	c.Flags().BoolVar(&force, "force", false, "confirm you checked the directory is the agent's own")
	c.Flags().BoolVar(&asJSON, "json", false, "print one JSON object: name, dir, created_at, old_id, new_id, unchanged")
	return c
}
