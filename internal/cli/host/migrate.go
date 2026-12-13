package host

import (
	"context"
	"fmt"
	"slices"

	"github.com/stevegeek/lever/internal/apply"
	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/brokerctl"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/state"
	"github.com/stevegeek/lever/internal/termsafe"
)

// migrateAgents is apply's migrate-agents step: it asks the running broker,
// on its operator socket, to move every worker and spawned agent off scion,
// the ones moveWithoutBackup names without a backup of their conversation
// (`lever up --move-without-backup`). With the state directory inside the
// tree the broker runs no worker at all (and serves no operator socket), so
// there is nothing to move.
func migrateAgents(ctx context.Context, app *config.App, st state.State, moveWithoutBackup []string) (apply.MigrateReport, error) {
	if brokerctl.StateInsideTree(app, st) {
		return apply.MigrateReport{Done: true}, nil
	}
	sock, err := operatorSocket(app, st)
	if err != nil {
		return apply.MigrateReport{}, err
	}
	var resp broker.MigrateReport
	err = operatorPost(ctx, sock, broker.PathOperatorMigrateAgents, broker.MigrateRequest{MoveWithoutBackup: moveWithoutBackup}, &resp)
	if ref, ok := operatorFailure(err, broker.PathOperatorMigrateAgents); ok {
		if ref.Reason != "" {
			return apply.MigrateReport{}, fmt.Errorf("%w (reason %s)", ref, ref.Reason)
		}
		return apply.MigrateReport{}, ref
	}
	if err != nil {
		return apply.MigrateReport{}, err
	}
	return migrateReportOf(resp), nil
}

// migrateReportOf is the broker's report for apply. Every text in it is
// made terminal-safe here as well: apply prints it.
func migrateReportOf(r broker.MigrateReport) apply.MigrateReport {
	out := apply.MigrateReport{Done: r.Done}
	for _, m := range r.Migrated {
		out.Migrated = append(out.Migrated, apply.MigratedAgent{Name: termsafe.Sanitize(m.Name),
			Backup: termsafe.Sanitize(m.Backup), NextStart: termsafe.Sanitize(m.NextStart), BackupSkipped: m.BackupSkipped})
	}
	for _, n := range r.Left {
		out.Left = append(out.Left, termsafe.Sanitize(n))
	}
	for _, f := range r.Failed {
		out.Failed = append(out.Failed, apply.MigrateFailure{Name: termsafe.Sanitize(f.Name),
			Step: termsafe.Sanitize(f.Step), Error: termsafe.Sanitize(f.Error)})
	}
	return out
}

// checkMoveWithoutBackup refuses a --move-without-backup value that is not
// an agent name, before anything runs.
func checkMoveWithoutBackup(names []string) error {
	for _, n := range names {
		if !broker.IsAgentName(n) {
			return fmt.Errorf("--move-without-backup %q: not an agent name", termsafe.Sanitize(n))
		}
	}
	return nil
}

// skipManagerBackup makes the manager's move off scion take no backup of
// its conversation when --move-without-backup names the manager: the way
// past a backup that keeps failing (no registration of the tree, say) once
// its record is adopted and held, which would otherwise fail every
// bring-up before the hub delete and never release the hold. The delete
// and its confirmation still run.
func skipManagerBackup(m *apply.ManagerMigration, manager string, moveWithoutBackup []string) {
	if m != nil && slices.Contains(moveWithoutBackup, manager) {
		m.SkipBackup = true
	}
}
