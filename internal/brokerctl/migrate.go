package brokerctl

import (
	"context"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/convbackup"
	"github.com/stevegeek/lever/internal/jail"
	"github.com/stevegeek/lever/internal/podmanrt"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/state"
)

// migrationBackupReason is the reason the migration's conversation backups
// carry.
const migrationBackupReason = "scion-migration"

// podmanActivity is the broker's ActivitySink on the podman runtime: agents'
// reported status reaches their records.
type podmanActivity struct{ rt *podmanrt.Runtime }

var _ broker.ActivitySink = podmanActivity{}

func (a podmanActivity) ReportActivity(agent, activity string, at time.Time) error {
	return a.rt.ReportActivity(agent, activity, at)
}

func (a podmanActivity) Touch(agent string, at time.Time) { a.rt.Touch(agent, at) }

// Record is agent's record id and stored activity. A record that cannot be
// read counts as none: the status route then refuses the report.
func (a podmanActivity) Record(agent string) (string, string, bool) {
	rec, ok, err := a.rt.Record(agent)
	if err != nil || !ok {
		return "", "", false
	}
	return rec.ID, rec.Activity, true
}

// legacyAgents is what the migration changes on scion: suspend and delete
// (*scion.Client). The hub's records are read by the recorded project id
// (RecordedHubAgents).
type legacyAgents = broker.LegacyAgents

// tierCheckedLegacy refuses every scion verb while the tree's scion project
// tier holds anything (config.App.CheckScionProjectTier), as apply does
// before its scion steps: scion would read the project's settings there in
// the migration's suspend and delete, and in an orphan purge's delete, which
// run outside apply.
type tierCheckedLegacy struct {
	legacy legacyAgents
	check  func() error
}

func (l tierCheckedLegacy) Suspend(ctx context.Context, agent, project string) error {
	if err := l.check(); err != nil {
		return err
	}
	return l.legacy.Suspend(ctx, agent, project)
}

func (l tierCheckedLegacy) Delete(ctx context.Context, agent, project string) error {
	if err := l.check(); err != nil {
		return err
	}
	return l.legacy.Delete(ctx, agent, project)
}

// checkedLegacy wraps legacy in the tier check; nil stays nil (no scion
// client wired).
func checkedLegacy(app *config.App, legacy legacyAgents) legacyAgents {
	if legacy == nil {
		return nil
	}
	return tierCheckedLegacy{legacy: legacy, check: func() error {
		_, err := app.CheckScionProjectTier()
		return err
	}}
}

// adoptArgs maps an adoption to the podman record's kind, desired state and
// next start.
func adoptArgs(a broker.AgentAdoption) (kind, desired, next string) {
	kind, desired, next = podmanrt.KindWorker, podmanrt.DesiredSuspended, podmanrt.NextContinue
	if a.Spawned {
		kind = podmanrt.KindSpawned
	}
	if a.Stopped {
		desired = podmanrt.DesiredStopped
	}
	if a.Fresh {
		next = podmanrt.NextFresh
	}
	return kind, desired, next
}

// migrationConfig wires the one-time move of the agents off scion: the
// hub's records by the recorded project id (hubAgents), scion's suspend and
// delete (behind the scion project tier check); the conversation backup
// from scion's home; the home move in the guest; and the podman records.
func migrationConfig(app *config.App, st state.State, jr proc.Runner, legacy legacyAgents, hubAgents func(context.Context) ([]agentrt.Agent, error), pr *podmanrt.Runtime, jailMount, version string) *broker.MigrationConfig {
	return &broker.MigrationConfig{
		Legacy:    checkedLegacy(app, legacy),
		HubAgents: hubAgents,
		Backup: func(ctx context.Context, agent string) (string, error) {
			// No Home: the Guest finds scion's home of agent.
			g := convbackup.Guest{R: jr, Workspace: jailMount, Agent: agent}
			return saveAgentConversation(ctx, app, st, g, version, agent, migrationBackupReason)
		},
		CheckAdopt: func(a broker.AgentAdoption) error {
			kind, desired, next := adoptArgs(a)
			_, err := pr.AdoptRecord(a.Opts, kind, desired, next)
			return err
		},
		MoveHome: func(ctx context.Context, agent string) (bool, error) {
			res, err := jail.AdoptScionHome(ctx, jr, jailMount, agent, pr.HomeDir(agent))
			return res == jail.HomeCreatedEmpty, err
		},
		Adopt: func(a broker.AgentAdoption) error {
			kind, desired, next := adoptArgs(a)
			rec, err := pr.AdoptRecord(a.Opts, kind, desired, next)
			if err != nil {
				return err
			}
			return pr.Adopt(rec, a.Opts.Instructions)
		},
		Adopted: func(agent string) (string, bool, error) {
			rec, ok, err := pr.Record(agent)
			return rec.NextStart, ok, err
		},
		Begin:   pr.BeginMigration,
		Release: pr.ReleaseMigrated,
		SetDone: pr.SetMigrationDone,
		// What a worker with no image of its own runs; never the hub
		// record's image.
		DefaultImage: app.ManagerAgentImage(),
	}
}
