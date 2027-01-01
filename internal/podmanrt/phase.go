package podmanrt

import (
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
)

// startingWindow is how long after a podman run a container that is not
// running yet still reads as starting rather than as an error.
const startingWindow = 2 * time.Minute

// Phase values only the podman runtime produces, beside agentrt's.
const phaseStarting = "starting"

// ownRow is row, the podman row for rec's container name, when it is rec's
// own container, else nil: a row whose record label is not rec's is a
// container of an earlier record (a recycle) or not Lever's, and counts as
// no container.
func ownRow(rec Record, row *psRow) *psRow {
	if row == nil || row.Labels[LabelRecord] != rec.ID {
		return nil
	}
	return row
}

// derivePhase computes rec's phase from the record and its own container's
// podman row (ownRow); row is nil when there is none. Phases are never
// stored.
func derivePhase(rec Record, row *psRow, now time.Time) string {
	running := row != nil && row.State == "running"
	switch rec.Desired {
	case DesiredRunning:
		if running {
			return agentrt.PhaseRunning
		}
		if (row == nil || row.State == "created" || row.State == "initialized") && recentStart(rec, now) {
			return phaseStarting
		}
		// Exited, dead, paused, stopping, an unknown state, or no container
		// long after the start: the agent should run and does not.
		return agentrt.PhaseError
	case DesiredSuspended, DesiredStopped:
		if running {
			// A stop that did not finish: the caller can stop again, and
			// the agent still counts against the caps.
			return agentrt.PhaseRunning
		}
		return rec.Desired // agentrt.PhaseSuspended or PhaseStopped
	}
	return agentrt.PhaseError
}

// recentStart reports a start under startingWindow ago. A start time far in
// the future (a clock that jumped back by more than the window) is not
// recent, so it cannot hold an agent in starting.
func recentStart(rec Record, now time.Time) bool {
	if rec.StartedAt.IsZero() {
		return false
	}
	age := now.Sub(rec.StartedAt)
	return age < startingWindow && age > -startingWindow
}

// deriveActivity is the activity List reports: blank unless the phase is
// running, and stalled for a working agent not heard from in stallAfter.
// heard is the last time anything was heard (a heartbeat included); the
// record's activity time counts as heard too.
func deriveActivity(rec Record, phase string, heard, now time.Time, stallAfter time.Duration) string {
	if phase != agentrt.PhaseRunning {
		return ""
	}
	if rec.ActivityAt.After(heard) {
		heard = rec.ActivityAt
	}
	if rec.Activity == agentrt.ActivityWorking && now.Sub(heard) >= stallAfter {
		return agentrt.ActivityStalled
	}
	return rec.Activity
}
