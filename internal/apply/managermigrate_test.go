package apply

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/podmanrt"
)

// fakeMove is the world the manager's move sees: the hub's record, the
// container, scion's home and the podman home, the record, the ticket.
type fakeMove struct {
	hubPhase   string // "" for no hub record
	running    bool   // podman shows the container running
	scionHome  bool
	newHome    bool
	recorded   bool
	held       bool // the record's hold for the hub delete
	desired    string
	next       string
	ticket     bool
	backups    int
	keepOnStop bool // the container does not go after the suspend
	keepHub    bool // the hub's delete reports success but keeps the record
	failAt     string
	calls      []string
}

var errInjected = errors.New("injected")

func (f *fakeMove) step(name string) error {
	f.calls = append(f.calls, name)
	if f.failAt == name {
		return errInjected
	}
	return nil
}

func (f *fakeMove) List(context.Context, string) ([]agentrt.Agent, error) {
	if err := f.step("list"); err != nil {
		return nil, err
	}
	if f.hubPhase == "" {
		return []agentrt.Agent{{Slug: "worker", Phase: "running"}}, nil
	}
	return []agentrt.Agent{{Slug: "mgr", Phase: f.hubPhase}}, nil
}

func (f *fakeMove) Suspend(context.Context, string, string) error {
	if err := f.step("suspend"); err != nil {
		return err
	}
	if !f.keepOnStop {
		f.running = false
	}
	f.hubPhase = agentrt.PhaseSuspended
	return nil
}

func (f *fakeMove) Delete(context.Context, string, string) error {
	if err := f.step("delete"); err != nil {
		return err
	}
	if !f.keepHub {
		f.hubPhase = ""
	}
	return nil
}

func (f *fakeMove) migration() *ManagerMigration {
	return &ManagerMigration{
		Legacy: f,
		Backup: func(context.Context) (string, error) {
			if err := f.step("backup"); err != nil {
				return "", err
			}
			if !f.scionHome {
				return "", nil
			}
			f.backups++
			return "b1", nil
		},
		MoveHome: func(context.Context) (bool, error) {
			if err := f.step("move"); err != nil {
				return false, err
			}
			switch {
			case f.scionHome:
				f.scionHome, f.newHome = false, true
				return false, nil
			case f.newHome:
				return false, nil
			}
			f.newHome = true
			return true, nil
		},
		Adopt: func(o ManagerSpec, desired, next string) error {
			if err := f.step("adopt"); err != nil {
				return err
			}
			if o.Name != "mgr" || o.Image == "" {
				return errors.New("bad spec")
			}
			f.recorded, f.held, f.desired, f.next = true, true, desired, next
			return nil
		},
		Release: func() error {
			if err := f.step("release"); err != nil {
				return err
			}
			f.held = false
			return nil
		},
		Adopted: func() (bool, error) { return f.recorded, f.step("adopted") },
		Down:    func(context.Context) (bool, error) { return !f.running, f.step("down") },
		ClearTicket: func() error {
			if err := f.step("clear"); err != nil {
				return err
			}
			f.ticket = false
			return nil
		},
	}
}

func moveRun(f *fakeMove) (*run, *[]string) {
	var logs []string
	app := &config.App{Name: "mgr", Tree: "/t", Manager: config.Manager{Image: "img"}}
	r := &run{app: app, d: Deps{
		JailMount:        "/lever",
		ManagerMigration: f.migration(),
		Log:              func(format string, a ...any) { logs = append(logs, fmt.Sprintf(format, a...)) },
	}}
	return r, &logs
}

func migrate(t *testing.T, f *fakeMove) (ManagerMoved, error) {
	t.Helper()
	old := managerMoveStopWait
	managerMoveStopWait = RetryBudget{Attempts: 3, Interval: time.Millisecond}
	t.Cleanup(func() { managerMoveStopWait = old })
	r, _ := moveRun(f)
	return r.migrateManager(context.Background(), managerSpec(r.app, "/lever", ""))
}

func legacyManager() *fakeMove {
	return &fakeMove{hubPhase: agentrt.PhaseRunning, running: true, scionHome: true, ticket: true}
}

// The whole move: suspended first, backed up, moved, recorded suspended
// and continued, the hub record deleted, the ticket removed.
func TestMigrateManagerMoves(t *testing.T) {
	f := legacyManager()
	got, err := migrate(t, f)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Moved || got.Backup != "b1" || got.NextStart != podmanrt.NextContinue {
		t.Fatalf("moved %+v", got)
	}
	if f.running || f.scionHome || !f.newHome || !f.recorded || f.held || f.desired != podmanrt.DesiredSuspended || f.hubPhase != "" || f.ticket {
		t.Fatalf("end state %+v", f)
	}
	want := []string{"adopted", "list", "down", "suspend", "down", "backup", "down", "move", "adopt", "delete", "list", "release", "clear"}
	if !slices.Equal(f.calls, want) {
		t.Fatalf("calls %v, want %v", f.calls, want)
	}
}

// A run stopped at any step is finished by the next, to the same end.
func TestMigrateManagerEveryPrefix(t *testing.T) {
	for _, at := range []string{"adopted", "list", "down", "suspend", "backup", "move", "adopt", "delete", "release", "clear"} {
		t.Run(at, func(t *testing.T) {
			f := legacyManager()
			f.failAt = at
			if _, err := migrate(t, f); err == nil {
				t.Fatalf("a failure at %s was not reported", at)
			}
			f.failAt = ""
			if _, err := migrate(t, f); err != nil {
				t.Fatalf("the second run: %v", err)
			}
			if f.running || f.scionHome || !f.newHome || !f.recorded || f.held || f.hubPhase != "" || f.ticket {
				t.Fatalf("end state %+v", f)
			}
			// A move that failed is retried from a home still at scion's
			// path, so its backup is taken again.
			want := 1
			if at == "move" {
				want = 2
			}
			if f.backups != want {
				t.Fatalf("backed up %d times, want %d", f.backups, want)
			}
			if f.desired != podmanrt.DesiredSuspended || f.next != podmanrt.NextContinue {
				t.Fatalf("record %s/%s", f.desired, f.next)
			}
		})
	}
}

// A hub phase of stopped, or a home made empty, adopts stopped with a fresh
// next start.
func TestMigrateManagerFresh(t *testing.T) {
	f := legacyManager()
	f.hubPhase, f.running = agentrt.PhaseStopped, false
	got, err := migrate(t, f)
	if err != nil || got.NextStart != podmanrt.NextFresh || f.desired != podmanrt.DesiredStopped {
		t.Fatalf("stopped: %+v %v (%s)", got, err, f.desired)
	}
	if slices.Contains(f.calls, "suspend") {
		t.Fatal("a manager podman shows down was suspended")
	}
	f = legacyManager()
	f.scionHome = false
	got, err = migrate(t, f)
	if err != nil || got.NextStart != podmanrt.NextFresh || f.desired != podmanrt.DesiredStopped || got.Backup != "" {
		t.Fatalf("empty home: %+v %v", got, err)
	}
}

// The move waits for the container to go, and fails without a change when
// it does not.
func TestMigrateManagerWaitsForTheContainer(t *testing.T) {
	f := legacyManager()
	f.keepOnStop = true
	if _, err := migrate(t, f); err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("err = %v", err)
	}
	if f.backups != 0 || !f.scionHome || f.recorded {
		t.Fatalf("changed %+v", f)
	}
}

// A failed backup changes nothing.
func TestMigrateManagerBackupFailure(t *testing.T) {
	f := legacyManager()
	f.failAt = "backup"
	if _, err := migrate(t, f); err == nil {
		t.Fatal("no error")
	}
	if !f.scionHome || f.newHome || f.recorded || f.hubPhase == "" || !f.ticket {
		t.Fatalf("changed %+v", f)
	}
}

// A record and a hub record left over: only the delete runs, after a
// backup of whatever scion's home still holds (nothing here).
func TestMigrateManagerOnlyDeleteLeft(t *testing.T) {
	f := &fakeMove{hubPhase: agentrt.PhaseSuspended, recorded: true, newHome: true}
	got, err := migrate(t, f)
	if err != nil || got.Moved {
		t.Fatalf("%+v %v", got, err)
	}
	for _, c := range []string{"suspend", "move", "adopt"} {
		if slices.Contains(f.calls, c) {
			t.Fatalf("%s ran: %v", c, f.calls)
		}
	}
	if f.hubPhase != "" || !slices.Contains(f.calls, "delete") {
		t.Fatalf("not deleted: %v", f.calls)
	}
}

// No hub record and no record (a fresh install): only the stale ticket goes.
func TestMigrateManagerFreshInstall(t *testing.T) {
	f := &fakeMove{ticket: true}
	got, err := migrate(t, f)
	if err != nil || got.Moved {
		t.Fatalf("%+v %v", got, err)
	}
	if !slices.Equal(f.calls, []string{"adopted", "list", "clear"}) || f.ticket {
		t.Fatalf("calls %v ticket %v", f.calls, f.ticket)
	}
}

// A hub delete the list does not confirm fails the step.
func TestMigrateManagerUnconfirmedDelete(t *testing.T) {
	f := legacyManager()
	f.keepHub = true
	if _, err := migrate(t, f); err == nil || !strings.Contains(err.Error(), "still holds") {
		t.Fatalf("err = %v", err)
	}
	if !f.recorded {
		t.Fatal("the record was not written before the delete")
	}
	if !f.held || slices.Contains(f.calls, "release") {
		t.Fatal("the record's hold was released while the hub still holds the manager's record")
	}
	if !f.ticket {
		t.Fatal("the ticket went before the move finished")
	}
}

// The step logs the move once, with the backup.
func TestMoveManagerLogs(t *testing.T) {
	f := legacyManager()
	r, logs := moveRun(f)
	if err := r.moveManager(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(*logs) != 1 || !strings.Contains((*logs)[0], `moved manager "mgr" off scion (conversation backed up as b1)`) {
		t.Fatalf("logs %q", *logs)
	}
	*logs = nil
	if err := r.moveManager(context.Background()); err != nil || len(*logs) != 0 {
		t.Fatalf("a second run: %v %q", err, *logs)
	}
	f.failAt = "list"
	if err := r.moveManager(context.Background()); err == nil || !strings.Contains(err.Error(), "the next `lever up` continues") ||
		!strings.Contains(err.Error(), "does not start until the hub has accepted the delete") {
		t.Fatalf("err = %v", err)
	}
}

func TestClearTreeTicket(t *testing.T) {
	tree := t.TempDir()
	if err := ClearTreeTicket(tree); err != nil {
		t.Fatalf("nothing there: %v", err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(tree, ".lever"), 0o700))
	must(os.WriteFile(filepath.Join(tree, ".lever", "bootstrap.json"), []byte("{}"), 0o600))
	must(ClearTreeTicket(tree))
	if _, err := os.Lstat(filepath.Join(tree, ".lever")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty .lever left: %v", err)
	}
	// Another file keeps .lever.
	must(os.MkdirAll(filepath.Join(tree, ".lever"), 0o700))
	must(os.WriteFile(filepath.Join(tree, ".lever", "bootstrap.json"), []byte("{}"), 0o600))
	must(os.WriteFile(filepath.Join(tree, ".lever", "other"), []byte("x"), 0o600))
	must(ClearTreeTicket(tree))
	if _, err := os.Stat(filepath.Join(tree, ".lever", "other")); err != nil {
		t.Fatal(err)
	}
	// A .lever link is not followed.
	outside := t.TempDir()
	must(os.WriteFile(filepath.Join(outside, "bootstrap.json"), []byte("{}"), 0o600))
	must(os.RemoveAll(filepath.Join(tree, ".lever")))
	must(os.Symlink(outside, filepath.Join(tree, ".lever")))
	must(ClearTreeTicket(tree))
	if _, err := os.Stat(filepath.Join(outside, "bootstrap.json")); err != nil {
		t.Fatalf("the link's target was removed: %v", err)
	}
}

// A record created while the hub listing missed the manager, then the hub
// record seen again: scion's home, which the hub delete removes, is backed
// up first.
func TestMigrateManagerBacksUpBeforeALateDelete(t *testing.T) {
	f := &fakeMove{hubPhase: agentrt.PhaseStopped, recorded: true, scionHome: true}
	got, err := migrate(t, f)
	if err != nil || got.Backup != "b1" || f.backups != 1 {
		t.Fatalf("%+v %v backups %d", got, err, f.backups)
	}
	if i, j := slices.Index(f.calls, "backup"), slices.Index(f.calls, "delete"); i < 0 || i > j {
		t.Fatalf("calls %v: the backup must come before the delete", f.calls)
	}
	// A failed backup deletes nothing.
	f = &fakeMove{hubPhase: agentrt.PhaseStopped, recorded: true, scionHome: true, failAt: "backup"}
	if _, err := migrate(t, f); err == nil || slices.Contains(f.calls, "delete") {
		t.Fatalf("err %v calls %v", err, f.calls)
	}
}

// A bootstrap.json an agent made a directory is left alone, not an error.
func TestClearTreeTicketLeavesADirectory(t *testing.T) {
	tree := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tree, ".lever", "bootstrap.json", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := ClearTreeTicket(tree); err != nil {
		t.Fatal(err)
	}
}

// The hold is released only once the hub's delete is confirmed, and a
// hold a run left (stopped between the confirmed delete and the release)
// is released by the next.
func TestMigrateManagerReleasesTheHoldAfterTheDelete(t *testing.T) {
	f := legacyManager()
	f.failAt = "release"
	if _, err := migrate(t, f); err == nil {
		t.Fatal("a failed release was not reported")
	}
	if !f.held || f.hubPhase != "" {
		t.Fatalf("state %+v", f)
	}
	if i, j := slices.Index(f.calls, "delete"), slices.Index(f.calls, "release"); i < 0 || j < i {
		t.Fatalf("calls %v: the release must follow the delete", f.calls)
	}
	f.failAt, f.calls = "", nil
	if _, err := migrate(t, f); err != nil || f.held {
		t.Fatalf("the next run: %v, held %v", err, f.held)
	}
	if !slices.Equal(f.calls, []string{"adopted", "list", "release", "clear"}) {
		t.Fatalf("calls %v", f.calls)
	}
}

// The ticket in the tree is the manager's to break once the move is done:
// a removal that fails only warns on a later bring-up, and fails only the
// run that made the move.
func TestMigrateManagerTicketFailureAfterTheMove(t *testing.T) {
	f := &fakeMove{recorded: true, newHome: true, ticket: true, failAt: "clear"}
	r, logs := moveRun(f)
	if _, err := r.migrateManager(context.Background(), managerSpec(r.app, "/lever", "")); err != nil {
		t.Fatalf("a steady-state bring-up failed on the tree's ticket: %v", err)
	}
	if len(*logs) != 1 || !strings.Contains((*logs)[0], "warning") {
		t.Fatalf("logs %q", *logs)
	}
	f = &fakeMove{ticket: true, failAt: "clear"}
	if _, err := migrate(t, f); err != nil {
		t.Fatalf("a fresh install failed on the tree's ticket: %v", err)
	}
	f = legacyManager()
	f.failAt = "clear"
	if _, err := migrate(t, f); err == nil {
		t.Fatal("the run that made the move did not report the ticket it could not remove")
	}
}
