package brokerctl

import (
	"time"

	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/convbackup"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/state"
	"github.com/stevegeek/lever/internal/workersession"
)

// WorkerSessions wires `lever worker session`: the host store, the workers'
// homes in the jail over jr, and each worker's limits (a spawned agent,
// which has no sessions block, takes the defaults).
func WorkerSessions(app *config.App, st state.State, jr proc.Runner, jailMount, version string) broker.WorkerSessionsConfig {
	return broker.WorkerSessionsConfig{
		Store: workersession.Store{Dir: st.WorkerSessions()},
		Home: func(agent string) broker.SessionHome {
			return convbackup.Guest{R: jr, Workspace: jailMount, Agent: agent}
		},
		Limits: func(worker string) (int, int64, time.Duration) {
			for _, w := range app.Workers {
				if w.Name == worker {
					if n, size, exp, err := w.SessionLimits(); err == nil {
						return n, size, exp
					}
				}
			}
			n, size, exp, _ := config.Worker{}.SessionLimits()
			return n, size, exp
		},
		Version: version,
	}
}
