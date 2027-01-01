package podmanrt

import (
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
)

func TestDerivePhase(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	rec := testRecord("worker")
	row := func(state string) *psRow {
		return &psRow{ID: "x", State: state, Labels: map[string]string{LabelRecord: rec.ID}}
	}
	at := func(ago time.Duration) time.Time { return now.Add(-ago) }
	for _, tc := range []struct {
		name    string
		desired string
		started time.Time
		row     *psRow
		want    string
	}{
		{"running, running", DesiredRunning, at(time.Hour), row("running"), agentrt.PhaseRunning},
		{"running, created, recent", DesiredRunning, at(10 * time.Second), row("created"), phaseStarting},
		{"running, initialized, recent", DesiredRunning, at(10 * time.Second), row("initialized"), phaseStarting},
		{"running, none, recent", DesiredRunning, at(10 * time.Second), nil, phaseStarting},
		{"running, none, 119 s", DesiredRunning, at(119 * time.Second), nil, phaseStarting},
		{"running, none, 121 s", DesiredRunning, at(121 * time.Second), nil, agentrt.PhaseError},
		{"running, created, 119 s", DesiredRunning, at(119 * time.Second), row("created"), phaseStarting},
		{"running, created, 121 s", DesiredRunning, at(121 * time.Second), row("created"), agentrt.PhaseError},
		{"running, none, never started", DesiredRunning, time.Time{}, nil, agentrt.PhaseError},
		{"running, start far in the future", DesiredRunning, now.Add(time.Hour), nil, agentrt.PhaseError},
		{"running, exited, recent", DesiredRunning, at(10 * time.Second), row("exited"), agentrt.PhaseError},
		{"running, exited", DesiredRunning, at(time.Hour), row("exited"), agentrt.PhaseError},
		{"running, dead", DesiredRunning, at(time.Hour), row("dead"), agentrt.PhaseError},
		{"running, paused", DesiredRunning, at(time.Hour), row("paused"), agentrt.PhaseError},
		{"running, none", DesiredRunning, at(time.Hour), nil, agentrt.PhaseError},
		{"running, unknown state", DesiredRunning, at(10 * time.Second), row("frobbed"), agentrt.PhaseError},
		{"suspended, none", DesiredSuspended, at(time.Hour), nil, agentrt.PhaseSuspended},
		{"suspended, exited", DesiredSuspended, at(time.Hour), row("exited"), agentrt.PhaseSuspended},
		{"suspended, unknown state", DesiredSuspended, at(time.Hour), row("frobbed"), agentrt.PhaseSuspended},
		{"suspended, running", DesiredSuspended, at(time.Hour), row("running"), agentrt.PhaseRunning},
		{"stopped, none", DesiredStopped, at(time.Hour), nil, agentrt.PhaseStopped},
		{"stopped, created", DesiredStopped, at(time.Hour), row("created"), agentrt.PhaseStopped},
		{"stopped, running", DesiredStopped, at(time.Hour), row("running"), agentrt.PhaseRunning},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := rec
			r.Desired, r.StartedAt = tc.desired, tc.started
			if got := derivePhase(r, tc.row, now); got != tc.want {
				t.Fatalf("phase = %q, want %q", got, tc.want)
			}
		})
	}
}

// A container of another record (an earlier create of the same name) is
// no container: it can neither make the agent read running nor stop it
// reading starting.
func TestDerivePhaseOtherRecordIsNoContainer(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	rec := testRecord("worker")
	other := &psRow{ID: "x", State: "running", Labels: map[string]string{LabelRecord: "ffffffffffffffffffffffffffffffff"}}
	rec.StartedAt = now.Add(-time.Hour)
	if got := derivePhase(rec, ownRow(rec, other), now); got != agentrt.PhaseError {
		t.Fatalf("running, other record's container = %q", got)
	}
	rec.StartedAt = now.Add(-5 * time.Second)
	if got := derivePhase(rec, ownRow(rec, other), now); got != phaseStarting {
		t.Fatalf("running, recent, other record's container = %q", got)
	}
	rec.Desired = DesiredStopped
	if got := derivePhase(rec, ownRow(rec, other), now); got != agentrt.PhaseStopped {
		t.Fatalf("stopped, other record's running container = %q", got)
	}
	if got := derivePhase(rec, ownRow(rec, &psRow{ID: "x", State: "running"}), now); got != agentrt.PhaseStopped {
		t.Fatalf("stopped, unlabelled running container = %q", got)
	}
}

func TestDeriveActivity(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	rec := testRecord("worker")
	rec.Activity, rec.ActivityAt = agentrt.ActivityWorking, now.Add(-20*time.Minute)
	if got := deriveActivity(rec, agentrt.PhaseError, time.Time{}, now, 15*time.Minute); got != "" {
		t.Fatalf("not running: %q", got)
	}
	if got := deriveActivity(rec, agentrt.PhaseRunning, time.Time{}, now, 15*time.Minute); got != agentrt.ActivityStalled {
		t.Fatalf("working, unheard 20 m: %q", got)
	}
	if got := deriveActivity(rec, agentrt.PhaseRunning, now.Add(-time.Minute), now, 15*time.Minute); got != agentrt.ActivityWorking {
		t.Fatalf("working, heartbeat 1 m ago: %q", got)
	}
	rec.Activity = agentrt.ActivityIdle
	if got := deriveActivity(rec, agentrt.PhaseRunning, time.Time{}, now, 15*time.Minute); got != agentrt.ActivityIdle {
		t.Fatalf("idle stays idle: %q", got)
	}
}
