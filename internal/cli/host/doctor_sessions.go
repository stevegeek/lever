package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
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
	left, leftBytes := leftoverSessionStores(app, st, store)
	if len(left) > 0 {
		detail := fmt.Sprintf("%d stored session director%s belong%s to no worker or agent: %s (%s)",
			len(left), plural(len(left), "y", "ies"), plural(len(left), "s", ""), strings.Join(left, ", "), archiveSize(leftBytes))
		if len(parts) > 0 {
			detail = strings.Join(parts, "; ") + "; " + detail
		}
		return warnResult(name, detail, "they are left from a worker removed from the config while sessions were off, or from before lever removed them: delete "+
			stateRel(st, st.WorkerSessions())+"/<name> by hand (the broker removes a destroyed agent's with `lever agent gc`, and a removed worker's at its next start)")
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
