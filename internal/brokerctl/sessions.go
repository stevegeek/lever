package brokerctl

import (
	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/proc"
	"github.com/stevegeek/lever/v2/internal/state"
	"github.com/stevegeek/lever/v2/internal/workersession"
)

// WorkerSessions wires `lever worker session`: the host store, the workers'
// homes in the jail over jr (homeOf: podmanrt.Runtime.HomeDir), and each
// worker's limits (a spawned agent, which has no sessions block, takes the
// defaults).
func WorkerSessions(app *config.App, st state.State, jr proc.Runner, homeOf func(agent string) string, version string) broker.WorkerSessionsConfig {
	return broker.WorkerSessionsConfig{
		Store: workersession.Store{Dir: st.WorkerSessions()},
		Home: func(agent string) broker.SessionHome {
			return podmanGuest(jr, homeOf, agent)
		},
		Limits: func(worker string) workersession.Limits {
			for _, w := range app.Workers {
				if w.Name == worker {
					if l, err := w.SessionLimits(); err == nil {
						return l
					}
				}
			}
			l, _ := config.Worker{}.SessionLimits()
			return l
		},
		Version: version,
	}
}
