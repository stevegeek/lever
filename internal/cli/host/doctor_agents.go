package host

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/config"
)

// liveSpawned is the spawned agents the registry holds that are not
// destroyed: lever drives them, so their records are no orphans.
func liveSpawned(st broker.AgentsState) []string {
	var out []string
	for _, r := range st.Agents {
		if r.State != broker.AgentDestroyed && broker.IsAgentName(r.Name) {
			out = append(out, r.Name)
		}
	}
	return out
}

// egressStateReader is podmanrt.Runtime.EgressState.
type egressStateReader func(agent, containerID string) (closed, sealed bool, err error)

// checkWorkerEgress names the workers configured closed, and those that run
// in a container not known to be; no row when none is configured. The
// instance's own closed egress needs no proof per container.
func checkWorkerEgress(ctx context.Context, project string, app *config.App, list agentLister, state egressStateReader) checkResult {
	const check = "worker egress"
	var closed, own []string
	for _, g := range app.Workers {
		if app.WorkerEgressClosed(g) {
			closed = append(closed, g.Name)
			if !app.ClosedInternetEgress() {
				own = append(own, g.Name)
			}
		}
	}
	if len(closed) == 0 {
		return checkResult{}
	}
	detail := "workers with closed egress: " + strings.Join(closed, ", ")
	if len(own) == 0 {
		return checkResult{check, true, detail, ""}
	}
	if list == nil || state == nil {
		return checkResult{check, true, detail + "; the running ones are not checked", ""}
	}
	recs, err := list(ctx, project)
	if err != nil {
		return checkResult{check, true, detail + "; the running ones are not checked: " + firstLine(err.Error()), ""}
	}
	var open []string
	for _, n := range own {
		rec := agentrt.FindAgent(recs, n)
		if rec == nil || !agentrt.ContainerLive(rec.ContainerStatus) {
			continue
		}
		if _, sealed, err := state(n, rec.ContainerID); err != nil || !sealed {
			open = append(open, n)
		}
	}
	if len(open) > 0 {
		return warnResult(check, detail+"; running but not known to be closed: "+strings.Join(open, ", "),
			"`lever worker resume NAME` starts it again closed")
	}
	return checkResult{check, true, detail, ""}
}

// checkSpawnedAgents reports the registry of spawned agents: a spawn or
// destroy a restart left unfinished, and agents whose template is gone.
func checkSpawnedAgents(app *config.App, st broker.AgentsState, loadErr error) checkResult {
	const check = "spawned agents"
	if loadErr != nil {
		return checkResult{check, false, "the registry cannot be read: " + firstLine(loadErr.Error()),
			"the broker refuses to start without it; restore agents.json from a backup of the state directory"}
	}
	var live, unsettled, orphaned []string
	for _, r := range st.Agents {
		if r.State == broker.AgentDestroyed || !broker.IsAgentName(r.Name) {
			continue
		}
		live = append(live, r.Name)
		switch {
		case r.State == broker.AgentSpawning || r.State == broker.AgentDestroying:
			unsettled = append(unsettled, fmt.Sprintf("%s (%s)", r.Name, r.State))
		default:
			if _, ok := app.TemplateByName(r.Template); !ok {
				orphaned = append(orphaned, r.Name)
			}
		}
	}
	var closed []string
	for _, t := range app.Templates {
		if app.TemplateEgressClosed(t) {
			closed = append(closed, t.Name)
		}
	}
	posture := ""
	if len(closed) > 0 {
		posture = "; templates with closed egress: " + strings.Join(closed, ", ")
	}
	if len(live) == 0 {
		return checkResult{check, true, fmt.Sprintf("none (%d template(s))", len(app.Templates)) + posture, ""}
	}
	slices.Sort(unsettled)
	slices.Sort(orphaned)
	detail := fmt.Sprintf("%d spawned agent(s) not destroyed", len(live)) + posture
	var fixes []string
	if len(unsettled) > 0 {
		detail += "; unfinished after a restart: " + strings.Join(unsettled, ", ")
		fixes = append(fixes, "the broker settles these at start; if one stays, run `lever agent destroy NAME --force`")
	}
	if len(orphaned) > 0 {
		detail += "; template no longer configured: " + strings.Join(orphaned, ", ")
		fixes = append(fixes, "they cannot be started or resumed: destroy each with `lever agent destroy NAME --force`, or declare the template again")
	}
	return checkResult{check, true, detail, strings.Join(fixes, "; ")}
}
