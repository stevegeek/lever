package host

import (
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"

	"github.com/spf13/cobra"
	"github.com/stevegeek/lever/v2/internal/cli"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/state"
	"github.com/stevegeek/lever/v2/internal/termsafe"
)

// `lever identity`: the instance's identity card. The key file is read and
// written only by package identity, and nothing here prints the key.

const identityMovedMsg = "This state directory was moved or copied. Chat and agent messages are off. " +
	"Run `lever identity keep` if you moved it, or `lever identity new` if it is a copy."

const identityRestartMsg = "A running broker still uses the identity it loaded at its start: run `lever stop`, then `lever start`."

func newIdentityCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "identity",
		Short: "The instance's identity card: show, card, check, rotate, new, keep, records, pins",
	}
	c.AddCommand(newIdentityShowCmd(), newIdentityCardCmd(), newIdentityCheckCmd(),
		newIdentityRotateCmd(), newIdentityNewCmd(), newIdentityKeepCmd(), newIdentityRecordsCmd(), newIdentityPinsCmd())
	return c
}

// identityEnv is this instance's config, its state and its identity
// directory. It refuses a state directory inside the tree: such an instance
// has no identity.
func identityEnv(verb string, args []string) (*config.App, state.State, string, error) {
	app, st, err := loadHubAwareAppAndState(args)
	if err != nil {
		return nil, state.State{}, "", cli.WithExitCode(fmt.Errorf("identity %s: %w", verb, err), 1)
	}
	if inside, what, _ := stateInTree(app, st); inside {
		return nil, state.State{}, "", cli.WithExitCode(fmt.Errorf("identity %s: %s, so the instance has no identity and no chat", verb, what), 1)
	}
	return app, st, identity.Dir(st.Dir), nil
}

// identityNoneMsg is true today and stays true when the broker makes the
// identity (stage 4 package 4).
const identityNoneMsg = "this instance has no identity yet"

// identityInstanceID is this state directory's instance id, explaining each
// way there is none.
func identityInstanceID(verb string, st state.State, dir string) (string, error) {
	instanceID, err := st.ReadInstanceID()
	if errors.Is(err, state.ErrNoInstanceID) {
		_, statErr := os.Lstat(identity.Path(dir))
		if st.FromAnotherDir() || statErr == nil {
			return "", cli.WithExitCode(fmt.Errorf("identity %s: %s", verb, identityMovedMsg), 1)
		}
		return "", cli.WithExitCode(fmt.Errorf("identity %s: %s", verb, identityNoneMsg), 1)
	}
	if err != nil {
		return "", cli.WithExitCode(fmt.Errorf("identity %s: %w", verb, err), 1)
	}
	return instanceID, nil
}

// identityMovedWarning is the line `lever start` and `lever apply` print when
// this state directory's identity belongs to another directory (it was
// moved or copied), so the broker keeps chat off (plan 2.3); "" otherwise,
// and for a directory with no identity yet.
func identityMovedWarning(st state.State) string {
	dir := identity.Dir(st.Dir)
	instanceID, err := st.ReadInstanceID()
	if errors.Is(err, state.ErrNoInstanceID) {
		if _, statErr := os.Lstat(identity.Path(dir)); statErr == nil {
			return identityMovedMsg
		}
		return ""
	}
	if err != nil {
		return ""
	}
	if _, err := identity.Load(dir, instanceID); errors.Is(err, identity.ErrOtherInstance) {
		return identityMovedMsg
	}
	return ""
}

// identityErr explains an error of package identity's.
func identityErr(verb string, err error) error {
	switch {
	case errors.Is(err, identity.ErrNone):
		return cli.WithExitCode(fmt.Errorf("identity %s: %s", verb, identityNoneMsg), 1)
	case errors.Is(err, identity.ErrOtherInstance):
		return cli.WithExitCode(fmt.Errorf("identity %s: %s", verb, identityMovedMsg), 1)
	case errors.Is(err, identity.ErrBusy):
		return cli.WithExitCode(fmt.Errorf("identity %s: a broker is running: run `lever stop` first", verb), 1)
	}
	return cli.WithExitCode(fmt.Errorf("identity %s: %w", verb, err), 1)
}

// loadIdentity loads this state directory's identity, explaining each way
// there is none.
func loadIdentity(verb string, st state.State, dir string) (*identity.Identity, error) {
	instanceID, err := identityInstanceID(verb, st, dir)
	if err != nil {
		return nil, err
	}
	id, err := identity.Load(dir, instanceID)
	if err != nil {
		return nil, identityErr(verb, err)
	}
	return id, nil
}

func printCard(w io.Writer, c identity.Card, withFingerprint bool) {
	_, _ = w.Write(c.Marshal())
	if withFingerprint {
		fmt.Fprintf(w, "fingerprint: %s\n", c.Fingerprint())
	}
}

func instanceCard(id *identity.Identity, app *config.App) identity.Card {
	return id.Card(identity.KindInstance, app.Name, app.Description)
}

// printHubBlock writes the chat.instances entry, with its join block, that
// another instance pastes into its lever.yaml to take part in the rooms
// this one makes: this instance's id and fingerprint, and the join keys for
// that instance's operator to fill in (agents is required). Every line but
// the comments is indented, so no column-0 "fingerprint:" line is printed.
func printHubBlock(w io.Writer, c identity.Card) {
	fmt.Fprintf(w, "# For the lever.yaml of an instance whose agents take part in the rooms\n"+
		"# this instance makes; merge it into that file's chat: block, and list\n"+
		"# in join.agents the agents there that may take part (required): a name,\n"+
		"# template:<name> (every agent spawned from that template) or \"*\" (every\n"+
		"# agent of that instance, those spawned later included).\n"+
		"chat:\n"+
		"  instances:\n"+
		"    - instance: %s\n"+
		"      fingerprint: \"%s\"\n"+
		"      join:\n"+
		"        agents: []      # required: the agents of that instance that may take part\n"+
		"        operators: []   # logins of this instance whose word counts there as an operator's\n"+
		"        max_rooms: %d\n"+
		"        wake: false     # true lets those operators start a stopped agent\n",
		c.ID, c.Fingerprint(), config.DefaultJoinRooms)
}

func newIdentityShowCmd() *cobra.Command {
	var hub, server bool
	c := &cobra.Command{
		Use:   "show [config]",
		Args:  cobra.MaximumNArgs(1),
		Short: "Print the instance's identity card and its fingerprint",
		Long: "Print the instance's identity card and its fingerprint.\n\n" +
			"With --hub, print instead the chat.instances entry, with its join block, that another instance\n" +
			"of the same chat server pastes into its lever.yaml to take part in the rooms this one makes.\n\n" +
			"With --server, on a hub with chat.serve, print the hub's chat server card and its fingerprint: the card\n" +
			"each instance it serves pins as chat.server.card.",
		RunE: func(cmd *cobra.Command, args []string) error {
			app, st, dir, err := identityEnv("show", args)
			if err != nil {
				return err
			}
			if server {
				key, err := loadServerKey("show", app, st, dir)
				if err != nil {
					return err
				}
				printCard(cmd.OutOrStdout(), serverCard(key, app), true)
				return nil
			}
			id, err := loadIdentity("show", st, dir)
			if err != nil {
				return err
			}
			if hub {
				printHubBlock(cmd.OutOrStdout(), instanceCard(id, app))
				return nil
			}
			printCard(cmd.OutOrStdout(), instanceCard(id, app), true)
			return nil
		},
	}
	c.Flags().BoolVar(&hub, "hub", false, "print the chat.instances entry with join for another instance's lever.yaml")
	c.Flags().BoolVar(&server, "server", false, "print the chat server card of a hub with chat.serve")
	c.MarkFlagsMutuallyExclusive("hub", "server")
	return c
}

func newIdentityCardCmd() *cobra.Command {
	var server bool
	c := &cobra.Command{
		Use:   "card [config]",
		Args:  cobra.MaximumNArgs(1),
		Short: "Write the instance's identity card to standard output",
		Long: "Write the instance's identity card to standard output, for example:\n\n" +
			"  lever identity card > home-lab.card.json\n\n" +
			"The card holds no secret. Send its fingerprint (lever identity show) by another channel.\n\n" +
			"With --server, on a hub with chat.serve, write the hub's chat server card instead.",
		RunE: func(cmd *cobra.Command, args []string) error {
			app, st, dir, err := identityEnv("card", args)
			if err != nil {
				return err
			}
			if server {
				key, err := loadServerKey("card", app, st, dir)
				if err != nil {
					return err
				}
				printCard(cmd.OutOrStdout(), serverCard(key, app), false)
				return nil
			}
			id, err := loadIdentity("card", st, dir)
			if err != nil {
				return err
			}
			printCard(cmd.OutOrStdout(), instanceCard(id, app), false)
			return nil
		},
	}
	c.Flags().BoolVar(&server, "server", false, "write the chat server card of a hub with chat.serve")
	return c
}

func newIdentityCheckCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "check <card-file>",
		Args:  cobra.ExactArgs(1),
		Short: "Verify an identity card file and print its fingerprint",
		Long: "Verify an identity card file and print its fingerprint. Nothing is changed.\n\n" +
			"Compare the fingerprint with the one the card's operator gave you by another channel.\n" +
			"The name and description are the other side's words and prove nothing.",
		RunE: func(cmd *cobra.Command, args []string) error {
			b, err := readCheckedCard(args[0])
			if err != nil {
				return cli.WithExitCode(fmt.Errorf("identity check: %w", err), 1)
			}
			c, err := identity.ParseCard(b)
			if err != nil {
				return cli.WithExitCode(fmt.Errorf("identity check: %w", err), 1)
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "kind:        %s\n", c.Kind)
			fmt.Fprintf(w, "id:          %s\n", c.ID)
			fmt.Fprintf(w, "name:        %s\n", termsafe.Sanitize(c.Name))
			fmt.Fprintf(w, "description: %s\n", termsafe.Sanitize(c.Description))
			fmt.Fprintf(w, "fingerprint: %s\n", c.Fingerprint())
			return nil
		},
	}
}

// readCheckedCard reads at most one byte over the card limit, so ParseCard
// refuses a huge file without it all being read. It follows a symbolic link
// on purpose: the operator names a file to check, and nothing is trusted
// from it but what ParseCard verifies. It requires a regular file, and opens
// with O_NONBLOCK so a FIFO does not hang the open.
func readCheckedCard(p string) ([]byte, error) {
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", p)
	}
	return io.ReadAll(io.LimitReader(f, identity.MaxCardBytes+1))
}

func newIdentityRotateCmd() *cobra.Command {
	var forget, server bool
	c := &cobra.Command{
		Use:   "rotate [config]",
		Args:  cobra.MaximumNArgs(1),
		Short: "Give the instance a new key; the old private key is not kept",
		Long: "Give the instance a new key under the same id, and print the new card and fingerprint.\n\n" +
			"The old private key is not kept anywhere. Its public key is recorded in .lever-state/identity/retired.json,\n" +
			"so messages it signed stay readable on the page as past messages; no agent ever reads them. With --forget\n" +
			"(a leaked key) they are dropped as well. --forget applies to the key this rotation retires: choose it at the\n" +
			"rotation, since a key already retired cannot be marked later. Every instance that pins this one must pin the new\n" +
			"fingerprint; until it does, it still trusts the old key as this instance's current one.\n\n" +
			"A rotation that stopped midway leaves the current key listed in retired.json (doctor row chat keys says so):\n" +
			"run it again.\n\n" +
			"With --server, on a hub with chat.serve, replace the hub's chat server key instead: every instance it serves\n" +
			"must then pin the new server card (lever identity show --server).",
		RunE: func(cmd *cobra.Command, args []string) error {
			app, st, dir, err := identityEnv("rotate", args)
			if err != nil {
				return err
			}
			instanceID, err := identityInstanceID("rotate", st, dir)
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			if server {
				if forget {
					return cli.WithExitCode(errors.New("identity rotate: --forget is for the instance key; a chat server key signs nothing an instance keeps"), 2)
				}
				key, err := rotateServerKey(app, dir, instanceID)
				if err != nil {
					return err
				}
				printCard(w, serverCard(key, app), true)
				fmt.Fprintln(w, identityRestartFor(app))
				return nil
			}
			rotate := identity.Rotate
			if forget {
				rotate = identity.RotateForget
			}
			id, err := rotate(dir, instanceID)
			if err != nil {
				return identityErrFor(app, "rotate", err)
			}
			printCard(w, instanceCard(id, app), true)
			fmt.Fprintln(w, identityRestartFor(app))
			return nil
		},
	}
	c.Flags().BoolVar(&forget, "forget", false, "record the old key as forgotten: the messages it signed are dropped (a leaked key)")
	c.Flags().BoolVar(&server, "server", false, "replace the chat server key of a hub with chat.serve")
	return c
}

// errNoServerKey: the config is not a hub with chat.serve.
var errNoServerKey = errors.New("only a hub with chat.serve has a chat server key")

// rotateServerKey replaces a hub's chat server key, under the identity
// lock, which the running hub holds: it refuses while the hub runs.
func rotateServerKey(app *config.App, dir, instanceID string) (*identity.Identity, error) {
	if !app.ServesChat() {
		return nil, cli.WithExitCode(fmt.Errorf("identity rotate --server: %w", errNoServerKey), 1)
	}
	held, err := identity.Lock(dir)
	if err != nil {
		return nil, identityErrFor(app, "rotate", err)
	}
	defer held.Unlock()
	if _, err := identity.Load(dir, instanceID); err != nil {
		return nil, identityErrFor(app, "rotate", err)
	}
	key, err := identity.Replace(identity.ServerDir(dir), instanceID, true)
	if err != nil {
		return nil, identityErrFor(app, "rotate", err)
	}
	return key, nil
}

// loadServerKey is a hub's chat server key, which the hub makes at its
// first start.
func loadServerKey(verb string, app *config.App, st state.State, dir string) (*identity.Identity, error) {
	if !app.ServesChat() {
		return nil, cli.WithExitCode(fmt.Errorf("identity %s --server: %w", verb, errNoServerKey), 1)
	}
	instanceID, err := identityInstanceID(verb, st, dir)
	if err != nil {
		return nil, err
	}
	key, err := identity.Load(identity.ServerDir(dir), instanceID)
	if errors.Is(err, identity.ErrNone) {
		return nil, cli.WithExitCode(fmt.Errorf("identity %s --server: the hub has no chat server key yet; it makes one at its first start (lever hub serve)", verb), 1)
	}
	if err != nil {
		return nil, identityErr(verb, err)
	}
	return key, nil
}

// serverCard is a hub's chat server card: what an instance it serves pins
// as chat.server.card.
func serverCard(key *identity.Identity, app *config.App) identity.Card {
	return key.Card(identity.KindServer, app.Name, app.Description)
}

func newIdentityNewCmd() *cobra.Command {
	var force bool
	c := &cobra.Command{
		Use:   "new [config]",
		Args:  cobra.MaximumNArgs(1),
		Short: "Make a new identity for a copied state directory",
		Long: "Make a new identity (a new id and key) for this state directory, for a copy of another instance.\n\n" +
			"The old identity is gone: its messages no longer verify, and a central server must pin the new card.\n" +
			"On a hub with chat.serve the chat server key is replaced too, and every instance it serves must pin the\n" +
			"new server card (lever identity show --server).\n" +
			"An identity that is already this directory's own is replaced only with --force.",
		RunE: func(cmd *cobra.Command, args []string) error {
			app, st, dir, err := identityEnv("new", args)
			if err != nil {
				return err
			}
			instanceID, err := st.EnsureInstanceID()
			if err != nil {
				return cli.WithExitCode(fmt.Errorf("identity new: %w", err), 1)
			}
			hadServer := identity.HasServerKey(dir)
			id, err := identity.Replace(dir, instanceID, force)
			if errors.Is(err, identity.ErrOwn) {
				return cli.WithExitCode(errors.New("identity new: this identity is already this state directory's own; "+
					"use `lever identity rotate` for a new key, or pass --force for a new id as well"), 1)
			}
			if err != nil {
				return identityErrFor(app, "new", err)
			}
			w := cmd.OutOrStdout()
			printCard(w, instanceCard(id, app), true)
			if hadServer {
				fmt.Fprintln(w, "The hub's chat server key was replaced too: every instance it serves must pin the new server card "+
					"(lever identity show --server) before it can reach this hub's chat again.")
			}
			fmt.Fprintln(w, identityRestartFor(app))
			return nil
		},
	}
	c.Flags().BoolVar(&force, "force", false, "replace an identity that is already this state directory's own")
	return c
}

func newIdentityKeepCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "keep [config]",
		Args:  cobra.MaximumNArgs(1),
		Short: "Keep the identity of a moved or restored state directory",
		Long: "Bind the identity to this state directory after a move or a restore, so chat comes back on. A hub's chat server\n" +
			"key is kept with it: the instances it serves pin nothing new.\n\n" +
			"Do not use it on a copy: two instances would then sign as one. Use `lever identity new` for a copy.",
		RunE: func(cmd *cobra.Command, args []string) error {
			app, st, dir, err := identityEnv("keep", args)
			if err != nil {
				return err
			}
			instanceID, err := st.EnsureInstanceID()
			if err != nil {
				return cli.WithExitCode(fmt.Errorf("identity keep: %w", err), 1)
			}
			id, err := identity.Keep(dir, instanceID)
			if errors.Is(err, identity.ErrNone) {
				return cli.WithExitCode(errors.New("identity keep: this state directory has no identity to keep"), 1)
			}
			if err != nil {
				return identityErrFor(app, "keep", err)
			}
			w := cmd.OutOrStdout()
			printCard(w, instanceCard(id, app), true)
			if identity.HasServerKey(dir) {
				fmt.Fprintln(w, "The hub's chat server key is kept as well.")
			}
			fmt.Fprintln(w, identityRestartFor(app))
			return nil
		},
	}
}
