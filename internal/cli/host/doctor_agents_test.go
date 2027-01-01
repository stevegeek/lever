package host

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/config"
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
