package brokerctl

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/podmanrt"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/state"
)

func testPodmanRuntime(t *testing.T) *podmanrt.Runtime {
	t.Helper()
	dir := t.TempDir()
	store, err := podmanrt.OpenStore(filepath.Join(dir, "agents.json"), filepath.Join(dir, "agents.lock"))
	if err != nil {
		t.Fatal(err)
	}
	pr, err := podmanrt.New(podmanrt.Config{
		Runner: &proc.FakeRunner{}, Store: store, InstanceID: strings.Repeat("a", 32),
		Project: "lever", Tree: "/lever", UID: "501", GuestHome: "/home/lever",
		LockDir: filepath.Join(dir, "locks"), InstructionsDir: filepath.Join(dir, "instructions"),
	})
	if err != nil {
		t.Fatal(err)
	}
	return pr
}

func adoptionOpts(name string) agentrt.StartOpts {
	return agentrt.StartOpts{
		Worker: name, Harness: "claude", Image: "lever.local/agent:1", APIKey: true,
		WorkspaceSubdir: "workers/" + name, Instructions: "be good",
		Volumes: []agentrt.VolumeMount{{Source: "/run/user/501/lever/tickets/" + name, Target: "/run/lever", ReadOnly: true}},
		Env:     map[string]string{agentrt.SkipPermissionsEnv: "0", "LEVER_BOOTSTRAP": "/run/lever/bootstrap.json"},
	}
}

// The migration's record writes go to the podman runtime: checked first
// with nothing written, then adopted suspended or stopped with the next
// start the migration chose; the gate opens only through SetDone.
func TestMigrationConfigOnPodmanRuntime(t *testing.T) {
	pr := testPodmanRuntime(t)
	m := migrationConfig(&config.App{}, state.State{Dir: t.TempDir()}, &proc.FakeRunner{}, nil, nil, pr, "/lever", "test")
	if err := m.Begin([]string{"worker", "stuck"}); err != nil {
		t.Fatal(err)
	}
	if ok, _ := pr.AgentMigrated("worker"); ok {
		t.Fatal("worker is migrated before its adoption")
	}
	w := broker.AgentAdoption{Opts: adoptionOpts("worker")}
	if err := m.CheckAdopt(w); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := m.Adopted("worker"); ok {
		t.Fatal("CheckAdopt wrote a record")
	}
	if err := m.Adopt(w); err != nil {
		t.Fatal(err)
	}
	s := broker.AgentAdoption{Opts: adoptionOpts("s-1"), Spawned: true, Stopped: true, Fresh: true}
	if err := m.Adopt(s); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string][3]string{
		"worker": {podmanrt.KindWorker, podmanrt.DesiredSuspended, podmanrt.NextContinue},
		"s-1":    {podmanrt.KindSpawned, podmanrt.DesiredStopped, podmanrt.NextFresh},
	} {
		rec, ok, err := pr.Record(name)
		if err != nil || !ok || [3]string{rec.Kind, rec.Desired, rec.NextStart} != want {
			t.Fatalf("%s: %+v %v %v; want %v", name, rec, ok, err, want)
		}
		if next, ok, err := m.Adopted(name); err != nil || !ok || next != want[2] {
			t.Fatalf("%s: Adopted = %q %v %v", name, next, ok, err)
		}
	}
	bad := broker.AgentAdoption{Opts: adoptionOpts("bad")}
	bad.Opts.Image = ""
	if err := m.CheckAdopt(bad); err == nil {
		t.Fatal("a record with no image passed the check")
	}
	if pending, _ := pr.MigrationPending(); !pending {
		t.Fatal("adopting opened the gate")
	}
	// Adopted, but its hub record is not confirmed gone: it waits until
	// Release.
	if ok, _ := pr.AgentMigrated("worker"); ok {
		t.Fatal("the adopted worker no longer waits before its release")
	}
	if err := m.Release("worker"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := pr.AgentMigrated("worker"); !ok {
		t.Fatal("the released worker still waits")
	}
	if ok, _ := pr.AgentMigrated("stuck"); ok {
		t.Fatal("stuck no longer waits")
	}
	if err := m.SetDone(); err != nil {
		t.Fatal(err)
	}
	if pending, _ := pr.MigrationPending(); pending {
		t.Fatal("SetDone left the gate pending")
	}
}

// Reported status reaches the record through the broker's ActivitySink.
func TestPodmanActivity(t *testing.T) {
	pr := testPodmanRuntime(t)
	m := migrationConfig(&config.App{}, state.State{Dir: t.TempDir()}, &proc.FakeRunner{}, nil, nil, pr, "/lever", "test")
	if err := m.Adopt(broker.AgentAdoption{Opts: adoptionOpts("worker")}); err != nil {
		t.Fatal(err)
	}
	act := podmanActivity{rt: pr}
	if _, _, ok := act.Record("nobody"); ok {
		t.Fatal("a record for an unknown agent")
	}
	if err := act.ReportActivity("worker", agentrt.ActivityCompleted, time.Now()); err != nil {
		t.Fatal(err)
	}
	rec, _, _ := pr.Record("worker")
	id, activity, ok := act.Record("worker")
	if !ok || id != rec.ID || activity != agentrt.ActivityCompleted {
		t.Fatalf("Record = %q %q %v; want %q completed", id, activity, ok, rec.ID)
	}
	if _, _, ok := act.Record("../x"); ok {
		t.Fatal("a bad name read a record")
	}
}

type countingLegacy struct{ suspends, deletes int }

func (l *countingLegacy) Suspend(context.Context, string, string) error { l.suspends++; return nil }
func (l *countingLegacy) Delete(context.Context, string, string) error  { l.deletes++; return nil }

// The migration's scion suspend and delete, and the orphan purge's delete
// (the same Legacy), run only while the tree's scion project tier is empty:
// scion would read the project's settings there.
func TestMigrationLegacyChecksScionProjectTier(t *testing.T) {
	if m := migrationConfig(&config.App{Tree: t.TempDir()}, state.State{Dir: t.TempDir()}, &proc.FakeRunner{}, nil, nil, testPodmanRuntime(t), "/lever", "test"); m.Legacy != nil {
		t.Fatal("no scion client wired, yet Legacy is set")
	}
	tree := t.TempDir()
	app := &config.App{Tree: tree}
	legacy := &countingLegacy{}
	m := migrationConfig(app, state.State{Dir: t.TempDir()}, &proc.FakeRunner{}, legacy, nil, testPodmanRuntime(t), "/lever", "test")
	ctx := context.Background()
	if err := m.Legacy.Suspend(ctx, "w", "lever"); err != nil {
		t.Fatal(err)
	}
	if err := m.Legacy.Delete(ctx, "w", "lever"); err != nil {
		t.Fatal(err)
	}
	if legacy.suspends != 1 || legacy.deletes != 1 {
		t.Fatalf("suspends=%d deletes=%d, want 1 and 1", legacy.suspends, legacy.deletes)
	}
	if err := os.MkdirAll(filepath.Join(tree, ".scion"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree, ".scion", "settings.yaml"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.Legacy.Suspend(ctx, "w", "lever"); err == nil || !strings.Contains(err.Error(), "settings.yaml") {
		t.Fatalf("suspend with a planted settings file: %v", err)
	}
	if err := m.Legacy.Delete(ctx, "w", "lever"); err == nil || !strings.Contains(err.Error(), "settings.yaml") {
		t.Fatalf("delete with a planted settings file: %v", err)
	}
	if legacy.suspends != 1 || legacy.deletes != 1 {
		t.Fatalf("scion ran with a planted tier: suspends=%d deletes=%d", legacy.suspends, legacy.deletes)
	}
}
