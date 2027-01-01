package apply

import (
	"errors"
	"testing"

	"github.com/stevegeek/lever/v2/internal/agentrt"
)

// A manager the operator suspended from the page stays suspended: nothing
// but the operator's own command wakes it. The daily reset is a new
// session with RunningOnly, and the broker's certificate heal is
// ManagerReenrol; both refuse a suspended (or stopped) manager without a
// plan to change it.
func TestNothingWakesASuspendedManager(t *testing.T) {
	for _, phase := range []string{agentrt.PhaseSuspended, agentrt.PhaseStopped} {
		o := managerObservation{present: true, phase: phase, nextFresh: phase == agentrt.PhaseStopped}
		if p, err := planManager(ManagerRequest{Intent: ManagerNewSession, RunningOnly: true}, "mgr", o); !errors.Is(err, ErrManagerNotRunning) || p.verb != verbNone {
			t.Errorf("daily reset over %s: plan %+v, err %v", phase, p, err)
		}
		if p, err := planManager(ManagerRequest{Intent: ManagerReenrol}, "mgr", o); err == nil || p.verb != verbNone || p.suspend {
			t.Errorf("heal over %s: plan %+v, err %v", phase, p, err)
		}
	}
}
