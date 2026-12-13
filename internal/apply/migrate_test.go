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

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/config"
)

// migrate-agents runs after register-project, before start-manager, and
// waits for the broker; a broker-only plan has none.
func TestPlanMigrateAgentsPlace(t *testing.T) {
	app := &config.App{Name: "demo", Backend: "orbstack", Tree: "/t", Manager: config.Manager{Image: "img"}}
	idx := map[StepKind]int{}
	for i, s := range Plan(app, PlanOpts{}) {
		idx[s.Kind] = i
	}
	m, ok := idx[KindMigrateAgents]
	if !ok || m < idx[KindRegisterProject] || m > idx[KindStartManager] {
		t.Fatalf("migrate-agents at %d (register-project %d, start-manager %d)", m, idx[KindRegisterProject], idx[KindStartManager])
	}
	if !slices.Contains(waitsFor(KindMigrateAgents), "broker") {
		t.Fatal("migrate-agents must wait for the broker")
	}
	for _, s := range Plan(app, PlanOpts{BrokerOnly: true}) {
		if s.Kind == KindMigrateAgents {
			t.Fatal("a broker-only plan migrates")
		}
	}
}

func migrateRun(t *testing.T, rep MigrateReport, err error) (*run, *[]string) {
	var logs []string
	r := &run{app: &config.App{Tree: t.TempDir()}, d: Deps{
		Log: func(format string, a ...any) { logs = append(logs, fmt.Sprintf(format, a...)) },
		MigrateAgents: func(context.Context) (MigrateReport, error) {
			return rep, err
		},
	}}
	return r, &logs
}

// The migrate-agents step runs scion suspend and delete, so content in the
// tree's scion project tier stops it before it asks the broker to migrate.
func TestMigrateAgentsStepRefusesAProjectTier(t *testing.T) {
	migrated := false
	tree := t.TempDir()
	r := &run{app: &config.App{Tree: tree}, d: Deps{
		Log: func(string, ...any) {},
		MigrateAgents: func(context.Context) (MigrateReport, error) {
			migrated = true
			return MigrateReport{Done: true}, nil
		},
	}}
	if err := os.MkdirAll(filepath.Join(tree, ".scion", "harness-configs", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	err := r.step(context.Background(), Step{Kind: KindMigrateAgents})
	if err == nil || !strings.Contains(err.Error(), "harness-configs") {
		t.Fatalf("err = %v, want the project tier refusal", err)
	}
	if migrated {
		t.Fatal("the migration ran over a project tier")
	}
}

func TestMigrateAgentsStepOutput(t *testing.T) {
	r, logs := migrateRun(t, MigrateReport{
		Migrated: []MigratedAgent{{Name: "worker", Backup: "20261212-abc", NextStart: "continue"}, {Name: "s-1", NextStart: "fresh"}},
		Left:     []string{"stranger"},
		Done:     true,
	}, nil)
	if err := r.step(context.Background(), Step{Kind: KindMigrateAgents}); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(*logs, "\n")
	for _, want := range []string{
		"moved worker off scion (conversation backed up as 20261212-abc); it is not running, and its next start is continue",
		"moved s-1 off scion (nothing to back up)",
		"lever does not know (stranger)",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("output lacks %q:\n%s", want, all)
		}
	}
	// Done with nothing to move prints nothing.
	r, logs = migrateRun(t, MigrateReport{Done: true}, nil)
	if err := r.migrateAgents(context.Background()); err != nil || len(*logs) != 0 {
		t.Fatalf("no-op: %v, %v", err, *logs)
	}
}

// An agent that could not be moved is a warning naming the agent, the
// step, and how to finish it (--move-without-backup for a failing backup);
// the manager's move still runs. (The hub's final list, which then fails the
// step, is TestMigrateAgentsFailsOnAHubRecordLeft's.)
func TestMigrateAgentsStepFails(t *testing.T) {
	r, logs := migrateRun(t, MigrateReport{
		Migrated: []MigratedAgent{{Name: "worker", NextStart: "continue"}, {Name: "w3", NextStart: "fresh", BackupSkipped: true}},
		Failed:   []MigrateFailure{{Name: "a1", Step: "backup", Error: "disk full"}, {Name: "a2", Step: "move-home", Error: "both exist"}},
	}, nil)
	if err := r.migrateAgents(context.Background()); err != nil {
		t.Fatalf("an agent's failure failed the step: %v", err)
	}
	all := strings.Join(*logs, "\n")
	for _, want := range []string{"warning: a1 was not moved off scion (at backup: disk full)", "lever up --move-without-backup a1",
		"warning: a2 was not moved off scion (at move-home: both exist)", "moved w3 off scion (its conversation was not backed up, as asked)"} {
		if !strings.Contains(all, want) {
			t.Errorf("output lacks %q:\n%s", want, all)
		}
	}
	if strings.Contains(all, "--move-without-backup a2") {
		t.Errorf("a move failure offered --move-without-backup:\n%s", all)
	}
	// The gate itself not written fails the step.
	r, _ = migrateRun(t, MigrateReport{Failed: []MigrateFailure{{Step: "gate", Error: "disk full"}}}, nil)
	if err := r.migrateAgents(context.Background()); err == nil || !strings.Contains(err.Error(), "gate") {
		t.Fatalf("a gate failure: %v", err)
	}
	r, _ = migrateRun(t, MigrateReport{}, errors.New("no socket"))
	if err := r.migrateAgents(context.Background()); err == nil || !strings.Contains(err.Error(), "no socket") {
		t.Fatalf("a broker error: %v", err)
	}
	r, _ = migrateRun(t, MigrateReport{}, nil)
	if err := r.migrateAgents(context.Background()); err == nil {
		t.Fatal("an unfinished migration passed")
	}
	// Not wired: skipped, never a failure.
	var unwired []string
	r = &run{d: Deps{Log: func(format string, a ...any) { unwired = append(unwired, fmt.Sprintf(format, a...)) }}}
	if err := r.migrateAgents(context.Background()); err != nil || len(unwired) != 0 {
		t.Fatalf("unwired: %v, %v", err, unwired)
	}
}

// listHub is a hub whose list answers agents, or err.
type listHub struct {
	noLegacyHub
	agents []agentrt.Agent
	err    error
}

func (h *listHub) List(context.Context, string) ([]agentrt.Agent, error) { return h.agents, h.err }

// Any agent record the hub still holds once the workers and the manager are
// moved fails the step, naming it, so the manager does not start; and so
// does a final list that fails.
func TestMigrateAgentsFailsOnAHubRecordLeft(t *testing.T) {
	run := func(hub *listHub, rep MigrateReport) error {
		r, _ := migrateRun(t, rep, nil)
		r.app = &config.App{Name: "mgr", Tree: "/t", Manager: config.Manager{Image: "img"}}
		r.d.JailMount = "/lever"
		m := noMigration()
		m.Legacy = hub
		m.HubAgents = func(ctx context.Context) ([]agentrt.Agent, error) { return hub.List(ctx, "") }
		r.d.ManagerMigration = m
		return r.migrateAgents(context.Background())
	}
	failed := MigrateReport{Failed: []MigrateFailure{{Name: "a1", Step: "backup", Error: "disk full"}}}
	err := run(&listHub{agents: []agentrt.Agent{{Slug: "a1"}}}, failed)
	if err == nil || !strings.Contains(err.Error(), `"a1"`) || !strings.Contains(err.Error(), "manager is not started") {
		t.Fatalf("a worker left on the hub: %v", err)
	}
	left := MigrateReport{Left: []string{"stranger"}, Done: true}
	if err := run(&listHub{agents: []agentrt.Agent{{Slug: "stranger"}}}, left); err == nil || !strings.Contains(err.Error(), "--orphan") {
		t.Fatalf("an unknown record left on the hub: %v", err)
	}
	if err := run(&listHub{err: errors.New("hub down")}, MigrateReport{Done: true}); err == nil || !strings.Contains(err.Error(), "hub down") {
		t.Fatalf("a final list that failed: %v", err)
	}
	if err := run(&listHub{}, MigrateReport{Done: true}); err != nil {
		t.Fatalf("an empty hub: %v", err)
	}
}
