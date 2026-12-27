package host

import (
	"errors"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/config"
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
	if r := checkWorkerEgress(app); r.name != "" {
		t.Fatalf("%+v", r)
	}
	app.Workers[1].Egress = config.EgressClosed
	if r := checkWorkerEgress(app); !r.ok || !strings.Contains(r.detail, "closed egress: b ") {
		t.Fatalf("%+v", r)
	}
}
