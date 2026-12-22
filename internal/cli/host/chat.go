package host

import (
	"fmt"

	"github.com/spf13/cobra"
	"github.com/stevegeek/lever/internal/cli"
)

// The standalone chat server's commands were removed: a hub runs the
// central chat server (chat.serve, started by lever hub serve) and the
// broker runs the local one as `lever broker chat`. Each removed command,
// and every command under `lever chat`, is refused in one line that names
// the replacement.

// What replaces each command under `lever chat`.
const (
	chatServeReplacement = "run the chat server on a hub: hub: with chat.serve in its lever.yaml, started by lever hub serve"
	chatCardReplacement  = "use lever identity card --server on the hub"
	chatAdminReplacement = "connection requests are gone: a hub serves the instances its lever.yaml lists in chat.serve.instances, " +
		"and rooms with other instances are made on the owner's page"
)

func newChatCmd() *cobra.Command {
	c := &cobra.Command{Use: "chat", Short: "Removed: the standalone chat server", Hidden: true}
	serve := &cobra.Command{Use: "serve"}
	card := &cobra.Command{Use: "card"}
	admin := &cobra.Command{Use: "admin"}
	c.AddCommand(serve, card, admin)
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
	c.RunE = func(cmd *cobra.Command, _ []string) error {
		return cli.WithExitCode(fmt.Errorf("%s was removed: %s", cmd.CommandPath(), replacement), 2)
	}
	for _, s := range c.Commands() {
		refuseCmd(s, replacement)
	}
}
