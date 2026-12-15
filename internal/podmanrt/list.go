package podmanrt

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/jail"
	"github.com/stevegeek/lever/internal/proc"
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
			}
		}
		out = append(out, a)
	}
	return out, nil
}
