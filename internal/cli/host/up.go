package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"
	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/apply"
	"github.com/stevegeek/lever/internal/convbackup"
	"github.com/stevegeek/lever/internal/termsafe"
)

func newUpCmd(bf BackendFactory) *cobra.Command {
	var fresh, noAttach, detachOthers, noBackup, keepConv, resetHubIdentity, skipChatImport bool
	var progressMode string
	var moveWithoutBackup []string
	var lockWait time.Duration
	c := &cobra.Command{
		Use:   "up [CONFIG]",
		Args:  cobra.MaximumNArgs(1),
		Short: "Converge an application on its config, as apply does, and attach the manager",
		RunE: func(cmd *cobra.Command, args []string) (err error) {
			if err := checkFreshFlags(fresh, noBackup, keepConv); err != nil {
				return err
			}
			if err := checkMoveWithoutBackup(moveWithoutBackup); err != nil {
				return err
			}
			path, app, err := loadAppPath(args)
			if err != nil {
				return err
			}
			unlock, err := lockLifecycle(cmd.Context(), app, stateFor(path), "lever up", lockWait, lockNotice(cmd))
			if err != nil {
				return err
			}
			release := sync.OnceFunc(unlock)
			defer release()
			// The first line of every up, before the jail is touched: what runs, on which
			// backend. A VM boot can take a minute and is never silent.
			run, pctx, err := startBringup(cmd, app, stateFor(path), "up", progressMode)
			if err != nil {
				return err
			}
			defer run.finishOnReturn(&err)
			rep := run.rep
			if err := preBringupChecks(cmd, app, stateFor(path)); err != nil {
				return err
			}
			if msg := convergeNotice(app, stateFor(path)); msg != "" {
				rep.Log(msg)
			}
			if msg := stage1StoreNotice(stateFor(path)); msg != "" {
				rep.Log(msg)
			}
			if msg := hiddenPageRoomsNotice(app, stateFor(path)); msg != "" {
				rep.Log(msg)
			}
			// The bring-up runs under a signal-aware context; the attach does not, so the
			// operator's keys go to the manager.
			ctx, stop := applySignalContext(pctx)
			defer stop()
			rep.Group("jail", 0)
			w, err := buildApplyDeps(ctx, app, path, bf, applyOpts{Cmd: cmd, Rep: rep, ResetHubIdentity: resetHubIdentity, Locked: true, SkipChatImport: skipChatImport})
			if err != nil {
				return err
			}
			deps, b := w.deps, w.b
			project := b.MountDest() // in-jail project path == mount root
			if len(moveWithoutBackup) > 0 && deps.MigrateAgents != nil {
				deps.MigrateAgents = func(ctx context.Context) (apply.MigrateReport, error) {
					return migrateAgents(ctx, w.app, stateFor(path), moveWithoutBackup)
				}
			}
			skipManagerBackup(deps.ManagerMigration, app.Name, moveWithoutBackup)

			// On a terminal the operator attaches to a manager the run created as soon
			// as claude runs, and the manager is checked after the detach. A resume
			// waits for claude's session start first. --no-attach and a
			// non-terminal stdin wait on every path.
			attachTTY := !noAttach && isTerminal(os.Stdin)
			// --fresh: start-manager deletes the record, its container and its home,
			// and creates anew; a failed delete is fatal, so the old session is never
			// resumed silently. Unless --no-backup the conversation is backed up
			// first, and a failed backup keeps the record.
			var saved *convbackup.Meta
			conv := newConvOps(w, app, stateFor(path))
			deps.BackupManagerConversation = upBackup(conv, fresh, noBackup, &saved)
			// The whole plan, as apply runs it: each step converges on the config as
			// it is now, and skips only what its own check finds done.
			if err := apply.Run(ctx, app, deps, apply.PlanOpts{Fresh: fresh, Attach: attachTTY}); err != nil {
				if saved != nil {
					rep.Log(fmt.Sprintf("lever: the previous conversation is backed up as %s; once the manager is up, `lever conversation restore %s` brings it back", saved.ID, saved.ID))
				}
				return err
			}
			recordConverge(app, stateFor(path), "up", w.log)
			if keepConv {
				rep.Group("conversation", 0)
				step := rep.Start("restore conversation")
				if saved == nil {
					step.Skip("there was no conversation to keep")
				} else {
					err := conv.restore(ctx, saved.ID, false)
					step.Done(err)
					if err != nil {
						return fmt.Errorf("%w. The previous conversation is backed up as %s: `lever conversation restore %s` tries again", err, saved.ID, saved.ID)
					}
				}
			}
			// Other terminals are detached while the lock is held; the attach
			// itself holds nothing.
			var attachArgs []string
			if !noAttach {
				if attachArgs, err = prepareAttach(cmd.Context(), cmd.ErrOrStderr(), b, app.Name, detachOthers, w.pr.LiveContainer); err != nil {
					return err
				}
			}
			stop()
			// The list ends before the attach: from here the terminal is the manager's.
			run.finish(nil)
			// An attach can last all day; a new conversation must not wait on it.
			release()
			if noAttach {
				cmd.Printf("application %q is up.\n", app.Name)
				return nil
			}
			if !attachTTY {
				return attachChild(attachArgs, os.Stdin, os.Stdout, os.Stderr)
			}
			attachErr := attachChild(attachArgs, os.Stdin, os.Stdout, os.Stderr)
			if holder := managerLockHolder(app, stateFor(path)); holder != "" {
				// Its stop ended the attach; the manager is down by design.
				cmd.PrintErrf("lever: the attach ended because %s is changing the manager; `lever up` attaches again once it has finished.\n", holder)
				return attachErr
			}
			if err := apply.CheckManagerAfterDetach(cmd.Context(), deps, app.Name, project); err != nil {
				return err
			}
			return attachErr
		},
	}
	c.Flags().BoolVar(&fresh, "fresh", false, "start a fresh manager thread (the old conversation is backed up first)")
	c.Flags().BoolVar(&resetHubIdentity, "reset-hub-identity", false, resetHubIdentityUsage)
	c.Flags().BoolVar(&noBackup, "no-backup", false, "with --fresh: discard the old conversation without backing it up")
	c.Flags().BoolVar(&keepConv, "keep-conversation", false, "with --fresh: recreate the manager and resume it on the old conversation")
	c.Flags().BoolVar(&noAttach, "no-attach", false, "bring up but do not attach")
	c.Flags().BoolVar(&detachOthers, "detach-others", false, detachOthersFlagUsage)
	c.Flags().StringArrayVar(&moveWithoutBackup, "move-without-backup", nil, "move NAME (a worker, a spawned agent or the manager) off scion without a backup of its conversation, for an agent whose backup keeps failing (repeatable)")
	c.Flags().BoolVar(&skipChatImport, "skip-chat-import", false, skipChatImportUsage)
	c.Flags().StringVar(&progressMode, "progress", "", progressFlagUsage)
	addLockWaitFlag(c, &lockWait, 0)
	return c
}

// upBackup is the conversation backup `lever up` hands start-manager before
// a delete: only --fresh deletes, and --no-backup skips it. A plain up takes
// none: a resume continues the conversation, and never discards it.
func upBackup(conv convOps, fresh, noBackup bool, saved **convbackup.Meta) func(ctx context.Context, rec *agentrt.Agent) error {
	if !fresh || noBackup {
		return nil
	}
	return conv.backupBeforeDelete(saved)
}

// checkFreshFlags: --no-backup and --keep-conversation act on the record
// --fresh deletes, and keeping a conversation needs its backup.
func checkFreshFlags(fresh, noBackup, keepConv bool) error {
	switch {
	case (noBackup || keepConv) && !fresh:
		return usageError{errors.New("--no-backup and --keep-conversation go with --fresh")}
	case noBackup && keepConv:
		return usageError{errors.New("--keep-conversation needs the backup that --no-backup skips")}
	}
	return nil
}

// firstLine returns s's first line, trimmed and sanitized: scion's errors can
// carry a usage dump and jail-controlled escape sequences.
func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return termsafe.Sanitize(strings.TrimSpace(s))
}
