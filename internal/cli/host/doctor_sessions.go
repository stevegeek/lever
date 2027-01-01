package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/state"
	"github.com/stevegeek/lever/v2/internal/workersession"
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
	var parts, full []string
	for _, w := range app.Workers {
		list, err := store.List(w.Name)
		if err != nil {
			return checkResult{name, false, "worker " + w.Name + ": " + err.Error(), "chmod 700 the directories and 600 the files under " + stateRel(st, st.WorkerSessions()) + ", or move it aside"}
		}
		stored, active := 0, workersession.DefaultSession
		for _, i := range list {
			if !i.Saved.IsZero() {
				stored++
			}
			if i.Active {
				active = i.Name
			}
		}
		if stored == 0 && active == workersession.DefaultSession {
			continue
		}
		used, err := store.Usage(w.Name)
		if err != nil {
			return checkResult{name, false, "worker " + w.Name + ": " + err.Error(), "see " + stateRel(st, st.WorkerSessions())}
		}
		lim, _ := w.SessionLimits()
		parts = append(parts, fmt.Sprintf("%s on %s, %d of %d stored, using %s of %s", w.Name, active, stored, lim.MaxSessions, archiveSize(used), archiveSize(lim.MaxTotal)))
		if used >= lim.MaxTotal/10*9 {
			full = append(full, w.Name)
		}
	}
	const roomFix = "a switch is refused once its save would pass max_total: delete sessions (`lever worker session delete NAME SESSION`) or raise workers[].sessions.max_total"
	if len(full) > 0 {
		parts = append(parts, "nearly at max_total: "+strings.Join(full, ", "))
	}
	left, leftBytes := leftoverSessionStores(app, st, store)
	if len(left) > 0 {
		detail := fmt.Sprintf("%d stored session director%s belong%s to no worker or agent: %s (%s)",
			len(left), plural(len(left), "y", "ies"), plural(len(left), "s", ""), strings.Join(left, ", "), archiveSize(leftBytes))
		if len(parts) > 0 {
			detail = strings.Join(parts, "; ") + "; " + detail
		}
		fix := ""
		if len(full) > 0 {
			fix = roomFix + "; the directories of no worker: "
		}
		return warnResult(name, detail, fix+"they are left from a worker removed from the config while sessions were off, or from before lever removed them: delete "+
			stateRel(st, st.WorkerSessions())+"/<name> by hand (the broker removes a destroyed agent's with `lever agent gc`, and a removed worker's at its next start)")
	}
	if len(full) > 0 {
		return warnResult(name, strings.Join(parts, "; "), roomFix)
	}
	if len(parts) == 0 {
		return checkResult{name, true, "no worker has switched sessions (" + stateRel(st, st.WorkerSessions()) + "/)", ""}
	}
	return checkResult{name, true, strings.Join(parts, "; "), ""}
}

// leftoverSessionStores is the stores in the sessions directory that no
// declared worker owns and no agent record (spawned, any state) names, and
// their size. An unreadable store or registry is not a leftover.
func leftoverSessionStores(app *config.App, st state.State, store workersession.Store) ([]string, int64) {
	dirs, err := store.Workers()
	if err != nil || len(dirs) == 0 {
		return nil, 0
	}
	known := map[string]bool{}
	for _, w := range app.Workers {
		known[w.Name] = true
	}
	raw, err := os.ReadFile(st.Agents())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, 0
	}
	var reg struct {
		Agents []struct {
			Name string `json:"name"`
		} `json:"agents"`
	}
	if len(raw) > 0 && json.Unmarshal(raw, &reg) != nil {
		return nil, 0
	}
	for _, a := range reg.Agents {
		known[a.Name] = true
	}
	var left []string
	var size int64
	for _, d := range dirs {
		if known[d] {
			continue
		}
		n, err := store.Remove(d, true)
		if err != nil {
			continue
		}
		left = append(left, d)
		size += n
	}
	return left, size
}
