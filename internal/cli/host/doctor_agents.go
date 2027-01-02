package host

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/jail"
	"github.com/stevegeek/lever/v2/internal/podmanrt"
	"github.com/stevegeek/lever/v2/internal/proc"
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

// checkAgentNestedVirt names the templates with nested_virt and the running
// spawned agents that hold /dev/kvm, and finds one that holds it against its
// template, or lacks it. No row when no template has it and no agent holds
// it; off Lima no agent can.
func checkAgentNestedVirt(ctx context.Context, project string, app *config.App, jr proc.Runner, st broker.AgentsState, loadErr error, list agentLister, probe func(context.Context, string, string) (bool, error)) checkResult {
	const check = "agents' nested virt"
	if app.Backend != config.BackendLima {
		return checkResult{}
	}
	on := app.NestedVirtTemplates()
	detail, bad := "templates with nested_virt: "+strings.Join(on, ", "), ""
	if len(on) == 0 {
		detail = "no template has nested_virt"
	} else if bad = guestKVMProblem(ctx, jr); bad != "" {
		detail += "; " + bad
	}
	recs, err := list(ctx, project)
	if loadErr != nil {
		err = loadErr
	}
	if err != nil {
		if len(on) == 0 {
			return checkResult{}
		}
		detail += "; the running agents are not checked: " + firstLine(err.Error())
		if bad != "" {
			return checkResult{check, false, detail, guestKVMFix}
		}
		return warnResult(check, detail, "see the other rows for why the agents could not be read")
	}
	var gone bool
	var with, extra, without, unread []string
	for _, r := range st.Agents {
		if r.State == broker.AgentDestroyed || !broker.IsAgentName(r.Name) {
			continue
		}
		rec := agentrt.FindAgent(recs, r.Name)
		if rec == nil || !agentrt.ContainerLive(rec.ContainerStatus) {
			continue
		}
		has, err := probe(ctx, jail.ContainerName(projectKey(project), r.Name), podmanrt.KVMDevice)
		want := slices.Contains(on, r.Template)
		switch {
		case err != nil:
			unread = append(unread, r.Name)
		case has && want:
			with = append(with, r.Name)
		case has:
			extra = append(extra, r.Name)
			if _, ok := app.TemplateByName(r.Template); !ok {
				gone = true
			}
		case want:
			without = append(without, r.Name)
		}
	}
	if len(on) == 0 && len(extra) == 0 {
		return checkResult{}
	}
	for _, p := range []struct {
		what  string
		names []string
	}{
		{"running agents that have /dev/kvm: ", with},
		{"running agents that still have it, which their template no longer gives: ", extra},
		{"running agents started without it: ", without},
		{"not checked: ", unread},
	} {
		if len(p.names) > 0 {
			detail += "; " + p.what + strings.Join(p.names, ", ")
		}
	}
	fix := "an agent gains or loses it at its next start, on the same conversation: `lever worker suspend NAME`, then `lever worker resume NAME`"
	if gone {
		fix += "; one whose template is no longer configured cannot be resumed: `lever agent destroy NAME --stop`, or declare the template again"
	}
	switch {
	case bad != "":
		return checkResult{check, false, detail, guestKVMFix}
	case len(extra) > 0:
		return checkResult{check, false, detail, fix}
	case len(without) > 0:
		return warnResult(check, detail, fix)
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
