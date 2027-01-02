package host

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/proc"
)

func TestCheckSpawnedAgents(t *testing.T) {
	app := &config.App{Templates: []config.Template{{Name: "session"}}}
	if r := checkSpawnedAgents(app, broker.AgentsState{}, nil); !r.ok || r.fix != "" {
		t.Fatalf("%+v", r)
	}
	st := broker.AgentsState{Agents: []broker.AgentRecord{
		{Name: "s-aaaaaa", Template: "session", State: broker.AgentActive},
		{Name: "s-bbbbbb", Template: "session", State: broker.AgentDestroying},
		{Name: "x-cccccc", Template: "gone", State: broker.AgentActive},
		{Name: "s-dddddd", Template: "session", State: broker.AgentDestroyed},
	}}
	r := checkSpawnedAgents(app, st, nil)
	if !r.ok || !strings.Contains(r.detail, "3 spawned agent(s)") || !strings.Contains(r.detail, "s-bbbbbb (destroying)") || !strings.Contains(r.detail, "x-cccccc") || r.fix == "" {
		t.Fatalf("%+v", r)
	}
	if strings.Contains(r.detail, "closed") {
		t.Fatalf("no template is closed: %q", r.detail)
	}
	app.Templates[0].Egress = config.EgressClosed
	if r := checkSpawnedAgents(app, st, nil); !strings.Contains(r.detail, "closed egress: session") {
		t.Fatalf("%+v", r)
	}
	if r := checkSpawnedAgents(app, broker.AgentsState{}, nil); !strings.Contains(r.detail, "closed egress: session") {
		t.Fatalf("%+v", r)
	}
	if got := liveSpawned(st); len(got) != 3 {
		t.Fatalf("%v", got)
	}
	if r := checkSpawnedAgents(app, st, errors.New("parse")); r.ok {
		t.Fatal("an unreadable registry passed")
	}
}

func TestCheckWorkerEgress(t *testing.T) {
	app := &config.App{Workers: []config.Worker{{Name: "a"}, {Name: "b"}}}
	sealed := false
	check := func() checkResult {
		return checkWorkerEgress(context.Background(), "p", app,
			func(context.Context, string) ([]agentrt.Agent, error) {
				return []agentrt.Agent{{Slug: "a", ContainerID: "ca", ContainerStatus: "Up 1 minute"}, {Slug: "b", ContainerID: "cb", ContainerStatus: "Up 1 minute"}}, nil
			},
			func(agent, id string) (bool, bool, error) { return true, sealed && agent == "b" && id == "cb", nil })
	}
	if r := check(); r.name != "" {
		t.Fatalf("%+v", r)
	}
	app.Workers[1].Egress = config.EgressClosed
	if r := check(); !strings.Contains(r.detail, "not known to be closed: b") || r.fix == "" {
		t.Fatalf("running open: %+v", r)
	}
	sealed = true
	if r := check(); !r.ok || r.fix != "" || !strings.HasSuffix(r.detail, "closed egress: b") {
		t.Fatalf("sealed: %+v", r)
	}
	if r := checkWorkerEgress(context.Background(), "p", app, nil, nil); !strings.Contains(r.detail, "not checked") {
		t.Fatalf("%+v", r)
	}
}

func TestCheckAgentNestedVirt(t *testing.T) {
	app := &config.App{Backend: config.BackendLima, Templates: []config.Template{{Name: "plain"}, {Name: "vm", NestedVirt: true}}}
	st := broker.AgentsState{Agents: []broker.AgentRecord{
		{Name: "p-aaaaaa", Template: "plain", State: broker.AgentActive},
		{Name: "v-aaaaaa", Template: "vm", State: broker.AgentActive},
		{Name: "v-bbbbbb", Template: "vm", State: broker.AgentActive}, // not running
		{Name: "v-cccccc", Template: "vm", State: broker.AgentDestroyed},
	}}
	holds := map[string]bool{"v-aaaaaa": true}
	var probeErr, loadErr error
	mode := "666"
	check := func() checkResult {
		jr := proc.NewFakeRunner()
		jr.Script("stat -c %F %a /dev/kvm", proc.Result{Stdout: "character special file " + mode + "\n"})
		return checkAgentNestedVirt(context.Background(), "p", app, jr, st, loadErr,
			func(context.Context, string) ([]agentrt.Agent, error) {
				return []agentrt.Agent{{Slug: "p-aaaaaa", ContainerStatus: "Up 1 minute"}, {Slug: "v-aaaaaa", ContainerStatus: "Up 1 minute"}, {Slug: "v-bbbbbb"}}, nil
			},
			func(_ context.Context, ref, _ string) (bool, error) {
				return holds[strings.TrimPrefix(ref, "p--")], probeErr
			})
	}
	if r := check(); !r.ok || r.fix != "" || !strings.Contains(r.detail, "nested_virt: vm") || !strings.HasSuffix(r.detail, "have /dev/kvm: v-aaaaaa") {
		t.Fatalf("%+v", r)
	}
	holds["v-aaaaaa"] = false
	if r := check(); !r.ok || !strings.Contains(r.detail, "started without it: v-aaaaaa") || !strings.Contains(r.fix, "lever worker suspend") {
		t.Fatalf("lacks it: %+v", r)
	}
	holds["p-aaaaaa"] = true
	if r := check(); r.ok || !strings.Contains(r.detail, "no longer gives: p-aaaaaa") {
		t.Fatalf("a plain agent holds it: %+v", r)
	}
	probeErr = errors.New("x")
	if r := check(); !r.ok || !strings.Contains(r.detail, "not checked: p-aaaaaa, v-aaaaaa") {
		t.Fatalf("no answer: %+v", r)
	}
	// The guest's device is not usable: the agents are still named.
	probeErr, mode = nil, "660"
	if r := check(); r.ok || !strings.Contains(r.detail, "660") || !strings.Contains(r.detail, "p-aaaaaa") {
		t.Fatalf("mode: %+v", r)
	}
	mode, loadErr = "666", errors.New("parse")
	if r := check(); r.fix == "" || !strings.Contains(r.detail, "not checked: parse") {
		t.Fatalf("an unreadable registry: %+v", r)
	}
	loadErr = nil
	// No template has it: no row, unless an agent still holds it.
	app.Templates[1].NestedVirt = false
	if r := check(); r.ok || !strings.Contains(r.detail, "no template has nested_virt") || !strings.Contains(r.detail, "p-aaaaaa") {
		t.Fatalf("off, still held: %+v", r)
	}
	app.Templates = app.Templates[1:]
	if r := check(); r.ok || !strings.Contains(r.fix, "lever agent destroy NAME --stop") {
		t.Fatalf("its template is gone: %+v", r)
	}
	holds = nil
	if r := check(); r.name != "" {
		t.Fatalf("off: %+v", r)
	}
}
