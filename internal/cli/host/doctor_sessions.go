package host

import (
	"fmt"
	"strings"

	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/state"
	"github.com/stevegeek/lever/internal/workersession"
)

// checkWorkerSessions reports the workers' stored sessions, and fails when
// the store cannot be read or is not private (another user could rewrite a
// conversation the worker will continue).
func checkWorkerSessions(app *config.App, st state.State) checkResult {
	const name = "worker sessions"
	if inside, what, _ := stateInTree(app, st); inside {
		return checkResult{name, true, "off: " + what + " (agents mount the tree), so lever keeps no worker sessions", ""}
	}
	store := workersession.Store{Dir: st.WorkerSessions()}
	var parts []string
	for _, w := range app.Workers {
		list, err := store.List(w.Name)
		if err != nil {
			return checkResult{name, false, "worker " + w.Name + ": " + err.Error(), "chmod 700 the directories and 600 the files under " + stateRel(st, st.WorkerSessions()) + ", or move it aside"}
		}
		stored, bytes, active := 0, int64(0), workersession.DefaultSession
		for _, i := range list {
			if !i.Saved.IsZero() {
				stored++
				bytes += i.Bytes
			}
			if i.Active {
				active = i.Name
			}
		}
		if stored == 0 && active == workersession.DefaultSession {
			continue
		}
		maxN, _, _, _ := w.SessionLimits()
		parts = append(parts, fmt.Sprintf("%s on %s, %d of %d stored (%s)", w.Name, active, stored, maxN, archiveSize(bytes)))
	}
	if len(parts) == 0 {
		return checkResult{name, true, "no worker has switched sessions (" + stateRel(st, st.WorkerSessions()) + "/)", ""}
	}
	return checkResult{name, true, strings.Join(parts, "; "), ""}
}
