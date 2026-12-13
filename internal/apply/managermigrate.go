package apply

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/fsutil"
	"github.com/stevegeek/lever/internal/podmanrt"
	"github.com/stevegeek/lever/internal/progress"
	"github.com/stevegeek/lever/internal/termsafe"
	"github.com/stevegeek/lever/internal/wait"
)

// The manager's one-time move off scion. It runs in the migrate-agents
// step, after the broker has moved the workers, in apply's own process:
// apply holds the lifecycle lock the manager's verbs need. Each step tests
// its own result first, so a run that stopped anywhere is finished by the
// next. There is no way back.

// ManagerMigration is what the manager's one-time move off scion needs.
// Every func field is required.
type ManagerMigration struct {
	// Legacy is the hub, under the controller token.
	Legacy LegacyManager
	// HubAgents lists the hub's agent records of the hub project lever
	// recorded, by that project's id: never through the tree's
	// .scion/project-id, which the manager can write. With no recorded
	// project id it fails.
	HubAgents func(ctx context.Context) ([]agentrt.Agent, error)
	// SkipBackup: the operator asked to move the manager without a backup
	// of its conversation (`lever up --move-without-backup NAME`), for a
	// backup that keeps failing. The move, the hub delete and its
	// confirmation run as ever.
	SkipBackup bool
	// Backup saves the manager's conversation from scion's home; "" when
	// there was none (or the home is no longer there, an earlier run having
	// moved it).
	Backup func(ctx context.Context) (id string, err error)
	// MoveHome moves the home from scion's path to the podman home
	// (jail.AdoptScionHome); empty when neither existed and an empty home
	// was made.
	MoveHome func(ctx context.Context) (empty bool, err error)
	// Adopt writes the manager's record (podmanrt.AdoptManager), held: no
	// start is made until Release.
	Adopt func(o ManagerSpec, desired, next string) error
	// Release clears the hold Adopt put on the record
	// (podmanrt.ReleaseManagerHold). It is called only while the hub holds
	// no record of the manager; a record not held is left as it is.
	Release func() error
	// Adopted reports whether the manager has a record.
	Adopted func() (bool, error)
	// Down reports whether podman shows no running container of the
	// manager's name.
	Down func(ctx context.Context) (bool, error)
	// ClearTicket removes the enrolment ticket scion's start staged in the
	// tree (ClearTreeTicket).
	ClearTicket func() error
}

func (m *ManagerMigration) wired() bool {
	return m.Legacy != nil && m.HubAgents != nil && m.Backup != nil && m.MoveHome != nil && m.Adopt != nil &&
		m.Release != nil && m.Adopted != nil && m.Down != nil && m.ClearTicket != nil
}

// LegacyManager is the part of the scion client the move uses. It lists
// nothing: scion resolves the project through the tree, and the move's
// list must not (HubAgents).
type LegacyManager interface {
	Suspend(ctx context.Context, agent, project string) error
	Delete(ctx context.Context, agent, project string) error
}

// ManagerMoved says what the move did, for apply's output.
type ManagerMoved struct {
	Moved         bool   // a hub record was found and adopted in this run
	Backup        string // the conversation backup's id, "" for none
	BackupSkipped bool   // no backup was taken, as the operator asked
	NextStart     string // "continue" or "fresh"
}

// managerMoveStopWait bounds the wait for the manager's container to go
// after the suspend.
var managerMoveStopWait = RetryBudget{Attempts: 60, Interval: time.Second}

// moveManager runs the move in the migrate-agents step (migrateManager
// logs the move). Any failure fails the step; the next apply continues.
func (r *run) moveManager(ctx context.Context) error {
	if r.d.ManagerMigration == nil {
		return nil
	}
	instructions, err := r.managerInstructions()
	if err != nil {
		return err
	}
	jp := JailPath(r.app.Tree, r.app.Tree, r.d.JailMount)
	if _, err := r.migrateManager(ctx, managerSpec(r.app, jp, instructions)); err != nil {
		return fmt.Errorf("moving manager %q off scion: %w. Every step done so far is kept and the next `lever up` continues from there; the manager does not start until the hub has accepted the delete of its record", r.app.Name, err)
	}
	return nil
}

// logManagerMoved logs the move, with the backup's id, as soon as the
// record is written: a run stopped before the hub delete is confirmed
// still names the backup, and the run that finishes the delete has no
// backup of its own to name.
func (r *run) logManagerMoved(ctx context.Context, moved ManagerMoved) {
	backup := "nothing to back up"
	switch {
	case moved.BackupSkipped:
		backup = "its conversation was not backed up, as asked"
	case moved.Backup != "":
		backup = "conversation backed up as " + moved.Backup
	}
	r.d.Log("lever: moved manager %q off scion (%s); its next start is %s", r.app.Name, backup, moved.NextStart)
	progress.From(ctx).Note("manager moved")
}

// migrateManager moves the manager off scion:
//
//  1. A record exists: an earlier run adopted it; only the hub delete (6)
//     may be left.
//  2. No hub record for the manager: a fresh install, or a move finished
//     earlier. A hold left on the record is released and the stale ticket
//     in the tree removed (a failure there only warns: the tree is the
//     manager's to break), and nothing else.
//  3. A manager podman shows running is suspended through scion, and its
//     container must go within managerMoveStopWait.
//  4. Its conversation is backed up from scion's home, unless the operator
//     asked for none (SkipBackup). A failure stops the move with nothing
//     changed, and names `lever up --move-without-backup NAME`.
//  5. Its home is moved (it loses .scion, which holds its hub token), then
//     its record is written, held so nothing starts it: suspended with a
//     continued next start, or stopped with a fresh one for a home made
//     empty. A hub phase of stopped continues too: it is what scion records
//     when the jail powers off under the manager, which the upgrade asks for
//     (`lever stop`, then `lever up`, while agents run with the old pasta
//     drop-in). The one lever verb that left a manager stopped on scion is an
//     older version's `lever conversation new` interrupted between its stop
//     and its fresh start; continuing that conversation keeps the session the
//     manager already had (and its session record), and the operator runs
//     `lever conversation new` again for the new one.
//  6. Its hub record is deleted (after a backup of whatever conversation
//     scion's home still holds, unless SkipBackup), and the delete
//     confirmed by a fresh list. An unconfirmed delete fails; the next run
//     retries it. Only then is the hold released.
//  7. The ticket scion's start staged in the tree is removed. In the run
//     that deleted the hub record a failure fails the step; in every later
//     run (2) it only warns.
//
// Every list is HubAgents, by the recorded hub project id.
func (r *run) migrateManager(ctx context.Context, spec ManagerSpec) (ManagerMoved, error) {
	m := r.d.ManagerMigration
	if m == nil || !m.wired() {
		return ManagerMoved{}, errors.New("internal error: the manager's move off scion is not wired")
	}
	name := r.app.Name
	jp := JailPath(r.app.Tree, r.app.Tree, r.d.JailMount)
	adopted, err := m.Adopted()
	if err != nil {
		return ManagerMoved{}, fmt.Errorf("reading its record: %w", err)
	}
	agents, err := m.HubAgents(ctx)
	if err != nil {
		return ManagerMoved{}, fmt.Errorf("listing the hub's agents: %s", termsafe.Sanitize(err.Error()))
	}
	hub := agentrt.FindAgent(agents, name)
	var out ManagerMoved
	if hub == nil {
		// The steady state of every later bring-up.
		if adopted {
			if err := m.Release(); err != nil {
				return out, fmt.Errorf("releasing its record's hold: %w", err)
			}
		}
		if err := clearTicket(m); err != nil {
			r.d.Log("lever: warning: %v; it is left there, and nothing of lever's reads it", err)
		}
		return out, nil
	}
	if !adopted {
		if err := r.suspendForMove(ctx, m, jp); err != nil {
			return out, err
		}
		if out.Backup, out.BackupSkipped, err = r.backupForMove(ctx, m); err != nil {
			return out, fmt.Errorf("backing up its conversation: %w%s", err, r.skipBackupHint())
		}
		// A start between the suspend and the move would run on the home
		// being moved: look once more.
		if down, err := m.Down(ctx); err != nil {
			return out, fmt.Errorf("reading its container's state: %w", err)
		} else if !down {
			return out, errors.New("it is running again (something resumed it after the suspend); its home was not moved")
		}
		empty, err := m.MoveHome(ctx)
		if err != nil {
			return out, fmt.Errorf("moving its home: %w", err)
		}
		desired, next := podmanrt.DesiredSuspended, podmanrt.NextContinue
		if empty {
			desired, next = podmanrt.DesiredStopped, podmanrt.NextFresh
		}
		if err := m.Adopt(spec, desired, next); err != nil {
			return out, fmt.Errorf("writing its record: %w", err)
		}
		out.Moved, out.NextStart = true, next
		r.logManagerMoved(ctx, out)
	} else {
		// The hub's delete removes scion's home of the manager with its
		// record. A record that exists does not prove that home was moved
		// (an earlier run may have read no hub record and created the
		// manager fresh), so whatever conversation it holds is saved first;
		// "" once it is gone.
		if out.Backup, out.BackupSkipped, err = r.backupForMove(ctx, m); err != nil {
			return out, fmt.Errorf("backing up its conversation before the hub delete: %w%s", err, r.skipBackupHint())
		}
	}
	derr := m.Legacy.Delete(ctx, name, jp)
	// The list decides, never the delete's answer alone.
	agents, err = m.HubAgents(ctx)
	switch {
	case err != nil && derr != nil:
		return out, fmt.Errorf("deleting its hub record: %s", termsafe.Sanitize(derr.Error()))
	case err != nil:
		return out, fmt.Errorf("confirming the delete of its hub record: %s", termsafe.Sanitize(err.Error()))
	case agentrt.FindAgent(agents, name) != nil && derr != nil:
		return out, fmt.Errorf("deleting its hub record: %s", termsafe.Sanitize(derr.Error()))
	case agentrt.FindAgent(agents, name) != nil:
		return out, errors.New("the hub still holds its record after the delete")
	}
	if err := m.Release(); err != nil {
		return out, fmt.Errorf("releasing its record's hold after the hub delete: %w", err)
	}
	// This run made the move, so the ticket scion's start staged must go
	// now: a failure fails the step.
	return out, clearTicket(m)
}

// backupForMove backs up the manager's conversation, or takes none when
// the operator asked for that (skipped true).
func (r *run) backupForMove(ctx context.Context, m *ManagerMigration) (id string, skipped bool, err error) {
	if m.SkipBackup {
		r.d.Log("lever: warning: manager %q is moved off scion without a backup of its conversation, as asked (--move-without-backup); the hub's delete removes scion's home of it", r.app.Name)
		return "", true, nil
	}
	id, err = m.Backup(ctx)
	return id, false, err
}

// skipBackupHint names the operator's way past a backup that keeps
// failing.
func (r *run) skipBackupHint() string {
	return fmt.Sprintf(". If the backup keeps failing, `lever up --move-without-backup %s` moves the manager without it (whatever conversation scion's home still holds is then lost)", r.app.Name)
}

// suspendForMove suspends a manager whose container podman shows running,
// and waits for the container to go. Podman decides, not the hub's phase:
// the phase is the agent's to set.
func (r *run) suspendForMove(ctx context.Context, m *ManagerMigration, jp string) error {
	down, err := m.Down(ctx)
	if err != nil {
		return fmt.Errorf("reading its container's state: %w", err)
	}
	if down {
		return nil
	}
	if err := m.Legacy.Suspend(ctx, r.app.Name, jp); err != nil {
		return fmt.Errorf("suspending it through scion: %s", termsafe.Sanitize(err.Error()))
	}
	b := managerMoveStopWait
	werr := wait.For(ctx, b.spec("the manager's container to go"), func(ctx context.Context) wait.Result {
		down, err := m.Down(ctx)
		switch {
		case err != nil:
			return wait.NotYetErr(err)
		case !down:
			return wait.NotYet("running")
		}
		return wait.Ready()
	})
	if werr != nil {
		return fmt.Errorf("its container is still running %s after the suspend: %w", time.Duration(b.Attempts)*b.Interval, werr)
	}
	return nil
}

func clearTicket(m *ManagerMigration) error {
	if err := m.ClearTicket(); err != nil {
		return fmt.Errorf("removing the enrolment ticket scion's start left in the tree: %w", err)
	}
	return nil
}

// ClearTreeTicket removes the enrolment ticket scion's manager start staged
// in the tree (<tree>/.lever/bootstrap.json), and .lever when it is then
// empty. The tree is agent-writable, so no link on the way is followed: a
// .lever that is a link is left alone, and a bootstrap.json that is a link
// is removed itself, never its target. Nothing there is not an error, and
// neither is a bootstrap.json that is a directory: no ticket of lever's is
// there, and an agent must not be able to fail every bring-up with one.
func ClearTreeTicket(tree string) error {
	if fi, err := os.Lstat(filepath.Join(tree, ".lever", "bootstrap.json")); err == nil && fi.IsDir() {
		return nil
	}
	err := fsutil.RemoveInTreeNoLinks(tree, ".lever/bootstrap.json")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		if fi, lerr := os.Lstat(filepath.Join(tree, ".lever")); lerr == nil && !fi.IsDir() {
			// A link or a file at .lever: no ticket of lever's is there.
			return nil
		}
		return err
	}
	// Only an empty directory goes; anything else in it stays.
	if fi, lerr := os.Lstat(filepath.Join(tree, ".lever")); lerr == nil && fi.IsDir() {
		_ = fsutil.RemoveInTreeNoLinks(tree, ".lever")
	}
	return nil
}
