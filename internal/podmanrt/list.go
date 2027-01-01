package podmanrt

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/jail"
	"github.com/stevegeek/lever/v2/internal/proc"
)

// psOutputLimit and psTimeout bound the one podman ps a List makes. Nothing
// in its output is agent-written (the names and labels are Lever's, the
// status text podman's), so the cap only guards against a broken podman.
const (
	psOutputLimit = 1 << 20
	psTimeout     = 15 * time.Second
)

// psRow is the part of one podman ps --format json element List reads.
type psRow struct {
	ID       string            `json:"Id"`
	Names    []string          `json:"Names"`
	State    string            `json:"State"`
	Status   string            `json:"Status"`
	ExitCode int               `json:"ExitCode"`
	Labels   map[string]string `json:"Labels"`
}

var containerIDRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// psArgv lists every container of this instance, in every state, with full
// ids. The filter's value is the checked instance id.
func psArgv(instanceID string) []string {
	return []string{"ps", "-a", "--no-trunc", "--filter", "label=" + LabelInstance + "=" + instanceID, "--format", "json"}
}

// parsePS reads podman's JSON array. An empty answer or "null" is no
// containers. A row whose id is not a full container id is an error: every
// later verb acts on that id.
func parsePS(out string) ([]psRow, error) {
	out = strings.TrimSpace(out)
	if out == "" || out == "null" {
		return nil, nil
	}
	var rows []psRow
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		return nil, fmt.Errorf("podmanrt: parse podman ps: %w", err)
	}
	for i := range rows {
		if !containerIDRE.MatchString(rows[i].ID) {
			return nil, fmt.Errorf("podmanrt: podman ps row %d has no valid container id", i)
		}
		rows[i].State = strings.ToLower(rows[i].State)
	}
	return rows, nil
}

// ps runs psArgv in the guest, under the guest's timeout and a host
// deadline, and keeps only rows that carry this instance's label (podman
// filtered already; this is the second layer).
func (r *Runtime) ps(ctx context.Context) ([]psRow, error) {
	ctx, cancel := context.WithTimeout(proc.WithOutputLimit(ctx, psOutputLimit), psTimeout)
	defer cancel()
	res, err := jail.RunGuestBounded(ctx, r.c.Runner, "podman", psArgv(r.c.InstanceID)...)
	if err != nil {
		return nil, fmt.Errorf("podmanrt: podman ps: %w", err)
	}
	if len(res.Stdout) > psOutputLimit {
		return nil, fmt.Errorf("podmanrt: podman ps: %w", proc.ErrOutputLimit)
	}
	rows, err := parsePS(res.Stdout)
	if err != nil {
		return nil, err
	}
	out := rows[:0]
	for _, row := range rows {
		if row.Labels[LabelInstance] == r.c.InstanceID {
			out = append(out, row)
		}
	}
	return out, nil
}

// rowFor is the row whose names include the agent's container name.
func rowFor(rows []psRow, name string) *psRow {
	for i := range rows {
		for _, n := range rows[i].Names {
			if n == name {
				return &rows[i]
			}
		}
	}
	return nil
}

// List is every record, with its phase from the record and one podman ps.
// The runtime serves one project, Config.Project; the argument is the
// caller's project key and is not used. Containers without a record are not
// agents and are not listed.
func (r *Runtime) List(ctx context.Context, _ string) ([]agentrt.Agent, error) {
	f, err := r.c.Store.Load()
	if err != nil {
		return nil, err
	}
	rows, err := r.ps(ctx)
	if err != nil {
		return nil, err
	}
	now := r.c.Now()
	out := make([]agentrt.Agent, 0, len(f.Agents))
	killed := map[string]int64{}
	defer func() {
		r.mu.Lock()
		r.oomEnded = killed
		// Containers gone from podman are forgotten.
		for id := range r.oom {
			if !slices.ContainsFunc(rows, func(row psRow) bool { return row.ID == id }) {
				delete(r.oom, id)
			}
		}
		for id := range r.oomFailed {
			if !slices.ContainsFunc(rows, func(row psRow) bool { return row.ID == id }) {
				delete(r.oomFailed, id)
			}
		}
		r.mu.Unlock()
	}()
	for _, rec := range f.Agents {
		row := ownRow(rec, rowFor(rows, ContainerName(r.c.Project, rec.Name)))
		phase := derivePhase(rec, row, now)
		if rec.Kind == KindCommand {
			phase = commandPhase(rec, row, now)
		}
		a := agentrt.Agent{
			Slug:              rec.Name,
			Phase:             phase,
			Activity:          deriveActivity(rec, phase, r.lastHeard(rec.Name), now, r.c.StallAfter),
			Image:             rec.Image,
			LastActivityEvent: rec.ActivityAt,
			StartedAt:         rec.StartedAt,
		}
		if row != nil {
			a.ContainerStatus = row.Status
			if row.State == "running" {
				a.ContainerID = row.ID
			} else if row.State == "exited" && row.ExitCode == oomExitCode && r.oomKilled(ctx, rec.Name, row.ID) {
				// Killed for memory, as podman records it: only a SIGKILL exit
				// is asked about, and each container once.
				killed[rec.Name] = rec.MemoryBytes
			}
		}
		out = append(out, a)
	}
	return out, nil
}

// oomRetryAfter is how long a container whose inspect failed is left alone.
const oomRetryAfter = time.Minute

// oomExitCode is what an exited container shows when a signal 9 killed its
// first process, as the memory limit's OOM kill does (128 + 9).
const oomExitCode = 137

// oomKilled is podman's State.OOMKilled for the exited container id: false
// when podman cannot say now (the next list asks again) or says no (kept).
func (r *Runtime) oomKilled(ctx context.Context, agent, id string) bool {
	r.mu.Lock()
	known, ok := r.oom[id]
	r.mu.Unlock()
	if ok {
		return known
	}
	r.mu.Lock()
	wait := r.c.Now().Sub(r.oomFailed[id]) < oomRetryAfter
	r.mu.Unlock()
	if wait {
		return false // podman failed to answer a moment ago: not asked on every list
	}
	res, err := r.podman(ctx, psTimeout, agent, "inspect", "--type", "container", "--format", "{{.State.OOMKilled}}", id)
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		if r.oomFailed == nil {
			r.oomFailed = map[string]time.Time{}
		}
		r.oomFailed[id] = r.c.Now()
		return false
	}
	v := strings.TrimSpace(res.Stdout) == "true"
	if r.oom == nil {
		r.oom = map[string]bool{}
	}
	r.oom[id] = v
	return v
}

// OOMEnded is the agents whose container the last List saw end because the
// memory limit killed it, with each one's limit in bytes (0: no limit
// recorded). The caller must not change it.
func (r *Runtime) OOMEnded() map[string]int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.oomEnded
}
