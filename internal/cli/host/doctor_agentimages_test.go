package host

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/jailabi"
)

func TestCheckAgentImages(t *testing.T) {
	const now, old, older = "lever.local/web:2", "lever.local/web:1", "lever.local/web:0"
	want := strconv.Itoa(jailabi.JailABI)
	app := &config.App{Templates: []config.Template{
		{Name: "web", Image: now},
		{Name: "built", Image: now, ImageBuild: &config.ImageBuild{}},
		{Name: "stale", Image: old},
	}}
	label := func(_ context.Context, image, _ string) (string, error) {
		switch image {
		case now, "lever.local/other:1":
			return want, nil
		case old:
			return "7", nil
		}
		return "", errors.New("no such image")
	}
	check := func(template, phase, image string) checkResult {
		t.Helper()
		list := func(context.Context, string) ([]agentrt.Agent, error) {
			return []agentrt.Agent{{Slug: "web-a1", Phase: phase, Image: image}, {Slug: "manager", Phase: "running", Image: old}}, nil
		}
		spawned := broker.AgentsState{Agents: []broker.AgentRecord{{Name: "web-a1", Template: template, State: broker.AgentActive}}}
		return checkAgentImages(context.Background(), "/lever", app, spawned, list, label)
	}
	for _, c := range []struct {
		what, template, phase, image string
		ok                           bool
		detail, fix                  string
	}{
		{"as configured", "web", "running", now, true, "1 agent(s)", ""},
		{"running on an old one", "web", "running", old, false, "web-a1 (" + old + ", jail ABI 7)", "lever worker suspend NAME"},
		{"suspended on an old one", "web", "suspended", old, true, "at their next start", ""},
		{"config's is old too", "stale", "suspended", old, false, "so is the one config names", "rebuild"},
		{"its template is gone", "gone", "suspended", old, false, "no longer in config", "lever agent destroy NAME"},
		{"another image, the same ABI", "web", "running", "lever.local/other:1", true, "now " + now, "lever agent update NAME"},
		{"the same, of a template that builds", "built", "running", "lever.local/other:1", true, "1 agent(s)", ""},
		{"no label to read", "built", "running", older, true, "1 agent(s)", ""},
	} {
		r := check(c.template, c.phase, c.image)
		if r.ok != c.ok || !strings.Contains(r.detail, c.detail) || !strings.Contains(r.fix, c.fix) || (c.fix == "") != (r.fix == "") || strings.Contains(r.detail, "manager") {
			t.Errorf("%s: %+v", c.what, r)
		}
	}
	none := func(context.Context, string) ([]agentrt.Agent, error) { return nil, nil }
	if r := checkAgentImages(context.Background(), "/lever", app, broker.AgentsState{}, none, label); r.name != "" {
		t.Errorf("with no agents: %+v", r)
	}
}
