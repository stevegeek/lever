package host

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/brokerctl"
	"github.com/stevegeek/lever/v2/internal/cli"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/termsafe"
)

// recordsCallWait bounds the calls to a central chat server.
const recordsCallWait = 2 * time.Minute

// recordsOpts is the choice of lever identity records.
type recordsOpts struct {
	accept, keep, force, all, yes bool
	rooms                         []string
}

func newIdentityRecordsCmd() *cobra.Command {
	var diff bool
	var o recordsOpts
	c := &cobra.Command{
		Use:   "records [config]",
		Args:  cobra.MaximumNArgs(1),
		Short: "Show where the chat server's room records differ from the local ones, and choose",
		Long: "Show each room of this instance whose record on the chat server is ahead of the local record\n" +
			"(after a restore or a rollback of the state directory): a higher rev, the same rev with other content,\n" +
			"or a room the server holds with no local record. For each it prints both revs, the members\n" +
			"(instances, agents, logins) taking the server's record would add or remove, and what each choice does.\n\n" +
			"A choice names its rooms: --room <id> (repeatable), or --all, which asks for confirmation\n" +
			"(--yes answers it; without a terminal --all needs --yes).\n\n" +
			"With --accept-server the server's record becomes the local record (only one that verifies as this\n" +
			"instance's own, at or above the local rev). A live room the server holds with no local record also needs\n" +
			"--force: it may be a room deleted here long ago, and taking it brings the room and its messages back.\n" +
			"With --keep-local the local record is signed again above the server's rev (only a rev this instance\n" +
			"signed counts). For a live room the server holds with no local record, keep-local deletes the room and\n" +
			"its messages on the server, and needs --force; an id whose server record does not verify is left as it\n" +
			"is. At most 16 rooms are deleted in one run and 64 in 24 hours. The broker puts the local records on the\n" +
			"chat server at its next start.\n\n" +
			"Run it with the broker stopped (lever stop; on a hub, stop its service).",
		RunE: func(cmd *cobra.Command, args []string) error {
			choice := o.accept || o.keep
			switch {
			case o.force && !choice:
				return cli.WithExitCode(errors.New("identity records: --force goes with --accept-server or --keep-local"), 2)
			case (o.all || len(o.rooms) > 0 || o.yes) && !choice:
				return cli.WithExitCode(errors.New("identity records: --room, --all and --yes go with --accept-server or --keep-local"), 2)
			case choice && !o.all && len(o.rooms) == 0:
				return cli.WithExitCode(errors.New("identity records: name the rooms: --room <id> (repeatable) or --all"), 2)
			case o.all && len(o.rooms) > 0:
				return cli.WithExitCode(errors.New("identity records: --room and --all are exclusive"), 2)
			}
			for _, r := range o.rooms {
				if !ids.ValidRoom(r) {
					return cli.WithExitCode(fmt.Errorf("identity records: %q is not a room id", r), 2)
				}
			}
			return runIdentityRecords(cmd, args, o)
		},
	}
	c.Flags().BoolVar(&diff, "diff", false, "print the difference only (the default)")
	c.Flags().BoolVar(&o.accept, "accept-server", false, "take the server's record as the local record")
	c.Flags().BoolVar(&o.keep, "keep-local", false, "sign the local record above the server's rev")
	c.Flags().BoolVar(&o.force, "force", false, "also act on live rooms that have no local record (accept: take them; keep-local: delete them)")
	c.Flags().StringArrayVar(&o.rooms, "room", nil, "a room to act on (repeatable)")
	c.Flags().BoolVar(&o.all, "all", false, "act on every room that differs (asks for confirmation)")
	c.Flags().BoolVar(&o.yes, "yes", false, "with --all: do not ask")
	c.MarkFlagsMutuallyExclusive("accept-server", "keep-local")
	return c
}

func runIdentityRecords(cmd *cobra.Command, args []string, o recordsOpts) error {
	const verb = "records"
	app, st, dir, err := identityEnv(verb, args)
	if err != nil {
		return err
	}
	instanceID, err := identityInstanceID(verb, st, dir)
	if err != nil {
		return err
	}
	held, err := identity.Lock(dir)
	if err != nil {
		return identityErrFor(app, verb, err)
	}
	defer held.Unlock()
	id, err := identity.Load(dir, instanceID)
	if err != nil {
		return identityErrFor(app, verb, err)
	}
	retired, err := identity.ReadRetired(dir)
	if err != nil {
		return cli.WithExitCode(fmt.Errorf("identity records: retired.json: %w", err), 1)
	}
	var src broker.RecordSource
	switch {
	case app.Chat.Central():
		client, err := brokerctl.CentralChatClient(app, id)
		if err != nil {
			return cli.WithExitCode(fmt.Errorf("identity records: the central chat server: %w", err), 1)
		}
		defer client.Close()
		src = broker.ClientRecordSource{Server: client}
	case app.IsHub() && !app.ServesChat():
		return cli.WithExitCode(errors.New("identity records: this hub has no chat"), 1)
	default:
		src = broker.StoreRecordSource{Dir: st.ChatStore()}
	}
	in := broker.RecordsInput{RecordsDir: st.ChatRecords(), Identity: id, Retired: retired, Source: src, Now: time.Now(), Force: o.force}
	ctx, cancel := context.WithTimeout(cmd.Context(), recordsCallWait)
	defer cancel()
	diffs, err := broker.RecordsDiff(ctx, in)
	if err != nil {
		// A central server's answer is in it: printed safe.
		return cli.WithExitCode(fmt.Errorf("identity records: %s", termsafe.Sanitize(err.Error())), 1)
	}
	w := cmd.OutOrStdout()
	if len(diffs) == 0 {
		fmt.Fprintln(w, "No difference: the chat server holds no room record of this instance ahead of the local records.")
		return nil
	}
	if !o.accept && !o.keep {
		printRecordDiffs(w, diffs, o.force)
		fmt.Fprintln(w, "Choose with --accept-server (take the server's records) or --keep-local (sign the local records above them),")
		fmt.Fprintln(w, "naming the rooms with --room <id> or --all.")
		return nil
	}
	chosen, err := chosenDiffs(diffs, o)
	if err != nil {
		return err
	}
	printRecordDiffs(w, chosen, o.force)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Plan:")
	for i := range chosen {
		fmt.Fprintf(w, "  %s: %s\n", chosen[i].ID, chosen[i].Plan(o.keep, o.force))
	}
	if o.all && !o.yes {
		which := "--accept-server"
		if o.keep {
			which = "--keep-local"
		}
		fmt.Fprintf(w, "apply %s to %d room(s)? [y/N] ", which, len(chosen))
		line, _ := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			return cli.WithExitCode(errors.New("identity records: not confirmed (without a terminal, --all needs --yes); nothing written"), 1)
		}
	}
	fmt.Fprintln(w)
	var res []broker.RecordResult
	if o.accept {
		res, err = broker.AcceptServer(in, chosen)
	} else {
		res, err = broker.KeepLocal(in, chosen)
	}
	if err != nil {
		return cli.WithExitCode(fmt.Errorf("identity records: %w", err), 1)
	}
	failed := 0
	for _, r := range res {
		if r.Err == nil && r.Note != "" {
			fmt.Fprintf(w, "%s: warning: %s\n", r.ID, termsafe.Sanitize(r.Note))
		}
		switch {
		case r.Err != nil:
			failed++
			fmt.Fprintf(w, "%s: not done: %s\n", r.ID, termsafe.Sanitize(r.Err.Error()))
		case o.accept:
			fmt.Fprintf(w, "%s: the local record is now the server's (rev %d)\n", r.ID, r.Rev)
		default:
			fmt.Fprintf(w, "%s: the local record is signed at rev %d; the broker puts it on the chat server at its next start\n", r.ID, r.Rev)
		}
	}
	if failed > 0 {
		return cli.WithExitCode(fmt.Errorf("identity records: %d of %d rooms not done", failed, len(res)), 1)
	}
	return nil
}

// chosenDiffs is the differences o names: every one with --all, else the
// --room ids, each of which must differ.
func chosenDiffs(diffs []broker.RecordDiff, o recordsOpts) ([]broker.RecordDiff, error) {
	if o.all {
		return diffs, nil
	}
	byID := map[string]broker.RecordDiff{}
	for _, d := range diffs {
		byID[d.ID] = d
	}
	var out []broker.RecordDiff
	seen := map[string]bool{}
	for _, r := range o.rooms {
		d, ok := byID[r]
		if !ok {
			return nil, cli.WithExitCode(fmt.Errorf("identity records: %s does not differ; nothing written", r), 2)
		}
		if !seen[r] {
			seen[r] = true
			out = append(out, d)
		}
	}
	return out, nil
}

// printRecordDiffs writes each difference: the id, both revs, why, what
// each side is, the members taking the server's record would add or
// remove, and what each choice does. Nothing taken from a record that did
// not verify is printed but the reason.
func printRecordDiffs(w io.Writer, diffs []broker.RecordDiff, force bool) {
	for i := range diffs {
		d := &diffs[i]
		local := "none"
		if d.HasLocal {
			local = fmt.Sprintf("rev %d", d.Local)
		}
		if d.Refused != "" {
			fmt.Fprintf(w, "%s: local %s; the chat server holds a record this instance cannot take\n", d.ID, local)
		} else {
			fmt.Fprintf(w, "%s: local %s, chat server rev %d (%s)\n", d.ID, local, d.Server, d.Why)
		}
		if d.HasLocal {
			fmt.Fprintf(w, "  local:  %s\n", recordKind(d.LocalDeleted, d.LocalName))
		}
		if d.Refused == "" {
			fmt.Fprintf(w, "  server: %s\n", recordKind(d.ServerDeleted, d.ServerName))
			fmt.Fprintf(w, "  taking the server's record adds:    %s\n", listOrNone(d.Adds))
			fmt.Fprintf(w, "  taking the server's record removes: %s\n", listOrNone(d.Removes))
		} else {
			fmt.Fprintf(w, "  the server's record cannot be taken: %s\n", termsafe.Sanitize(d.Refused))
		}
		fmt.Fprintf(w, "  --accept-server: %s\n", d.Plan(false, force))
		fmt.Fprintf(w, "  --keep-local:    %s\n", d.Plan(true, force))
	}
	fmt.Fprintf(w, "%d room(s) differ.\n", len(diffs))
}

func recordKind(deleted bool, name string) string {
	switch {
	case deleted:
		return "deleted"
	case name != "":
		return "a room made on the page, named " + name
	}
	return "a standing room"
}

func listOrNone(l []string) string {
	if len(l) == 0 {
		return "(none)"
	}
	return strings.Join(l, ", ")
}

func newIdentityPinsCmd() *cobra.Command {
	var forget string
	c := &cobra.Command{
		Use:   "pins [config]",
		Args:  cobra.MaximumNArgs(1),
		Short: "Print the pin history (pins.json); --forget an instance's old keys",
		Long: "Print every key config ever pinned for another instance (.lever-state/identity/pins.json): the instance,\n" +
			"the key's fingerprint, and since when and until when it was the pin (\"current\" for the pin now).\n" +
			"Messages signed by an old pin's key stay readable on the page as past messages; no agent reads them.\n\n" +
			"With --forget <instance>, the old keys of that instance are removed from the history: their messages are\n" +
			"still shown on the page, marked as from a sender not pinned here (unverified); no agent reads them,\n" +
			"and they neither push nor count as unread.\n" +
			"Its current pin stays (config pins it). Run it with the broker stopped.",
		RunE: func(cmd *cobra.Command, args []string) error {
			app, _, dir, err := identityEnv("pins", args)
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			if forget == "" {
				h, err := identity.ReadPins(dir)
				if err != nil {
					return cli.WithExitCode(fmt.Errorf("identity pins: %w", err), 1)
				}
				printPins(w, h)
				return nil
			}
			if !ids.ValidInstance(forget) {
				return cli.WithExitCode(fmt.Errorf("identity pins: %q is not an instance id", forget), 2)
			}
			held, err := identity.Lock(dir)
			if err != nil {
				return identityErrFor(app, "pins", err)
			}
			defer held.Unlock()
			h, err := identity.ReadPins(dir)
			if err != nil {
				return cli.WithExitCode(fmt.Errorf("identity pins: %w", err), 1)
			}
			closed, current := 0, false
			for _, p := range h.Pins {
				if p.Instance == forget {
					if p.Open() {
						current = true
					} else {
						closed++
					}
				}
			}
			if closed > 0 {
				if err := identity.WritePins(dir, h.Forget(forget)); err != nil {
					return cli.WithExitCode(fmt.Errorf("identity pins: %w", err), 1)
				}
			}
			fmt.Fprintf(w, "Forgot %d old key(s) of %s.\n", closed, forget)
			if closed > 0 {
				fmt.Fprintln(w, "Their messages are now shown as unverified (sender not pinned here).")
			}
			if current {
				fmt.Fprintln(w, "Its current pin stays: config pins it.")
			}
			return nil
		},
	}
	c.Flags().StringVar(&forget, "forget", "", "remove the old (no longer pinned) keys of this instance")
	return c
}

// printPins writes one line per pin span: instance, fingerprint, since,
// until or "current".
func printPins(w io.Writer, h identity.PinHistory) {
	if len(h.Pins) == 0 {
		fmt.Fprintln(w, "No pins recorded.")
		return
	}
	for _, p := range h.Pins {
		until := "current"
		if !p.Open() {
			until = identity.FormatSignedTime(p.Until)
		}
		fmt.Fprintf(w, "%s  %s  since %s  until %s\n", p.Instance, identity.Fingerprint(p.Instance, p.Key),
			identity.FormatSignedTime(p.Since), until)
	}
}
