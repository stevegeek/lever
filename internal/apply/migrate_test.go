package apply

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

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

func migrateRun(rep MigrateReport, err error) (*run, *[]string) {
	var logs []string
	r := &run{d: Deps{
		Log: func(format string, a ...any) { logs = append(logs, fmt.Sprintf(format, a...)) },
		MigrateAgents: func(context.Context) (MigrateReport, error) {
			return rep, err
		},
	}}
	return r, &logs
}

func TestMigrateAgentsStepOutput(t *testing.T) {
	r, logs := migrateRun(MigrateReport{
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
	r, logs = migrateRun(MigrateReport{Done: true}, nil)
	if err := r.migrateAgents(context.Background()); err != nil || len(*logs) != 0 {
		t.Fatalf("no-op: %v, %v", err, *logs)
	}
}

// An agent that could not be moved is a warning: the bring-up goes on to
// start the manager, and the warning names the agent, the step, and how to
// finish it (--move-without-backup for a failing backup).
func TestMigrateAgentsStepFails(t *testing.T) {
	r, logs := migrateRun(MigrateReport{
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
	r, _ = migrateRun(MigrateReport{Failed: []MigrateFailure{{Step: "gate", Error: "disk full"}}}, nil)
	if err := r.migrateAgents(context.Background()); err == nil || !strings.Contains(err.Error(), "gate") {
		t.Fatalf("a gate failure: %v", err)
	}
	r, _ = migrateRun(MigrateReport{}, errors.New("no socket"))
	if err := r.migrateAgents(context.Background()); err == nil || !strings.Contains(err.Error(), "no socket") {
		t.Fatalf("a broker error: %v", err)
	}
	r, _ = migrateRun(MigrateReport{}, nil)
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
