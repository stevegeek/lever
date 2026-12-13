package host

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/agentrt"
)

// The doctor row fails while the hub holds any agent, the manager's
// record included, or while the move off scion is pending; a hub it cannot
// read is "not checked".
func TestCheckHubAgents(t *testing.T) {
	ctx := context.Background()
	hub := func(slugs ...string) func(context.Context, string) ([]agentrt.Agent, error) {
		return func(context.Context, string) ([]agentrt.Agent, error) {
			var out []agentrt.Agent
			for _, s := range slugs {
				out = append(out, agentrt.Agent{Slug: s})
			}
			return out, nil
		}
	}
	done := func() (bool, error) { return false, nil }
	pending := func() (bool, error) { return true, nil }

	if r := checkHubAgents(ctx, "/lever", hub(), done, nil); !r.ok || r.fix != "" || r.name != "the hub holds no agent" {
		t.Fatalf("clean: %+v", r)
	}
	if r := checkHubAgents(ctx, "/lever", hub("mgr"), done, nil); r.ok || !strings.Contains(r.detail, "mgr") || !strings.Contains(r.fix, "lever up") {
		t.Fatalf("the manager left on the hub: %+v", r)
	}
	if r := checkHubAgents(ctx, "/lever", hub("w1"), done, nil); r.ok || !strings.Contains(r.detail, "w1") {
		t.Fatalf("a worker left on the hub: %+v", r)
	}
	if r := checkHubAgents(ctx, "/lever", hub(), pending, nil); r.ok || !strings.Contains(r.fix, "lever up") {
		t.Fatalf("pending: %+v", r)
	}
	if r := checkHubAgents(ctx, "/lever", hub(), func() (bool, error) { return false, errors.New("bad file") }, nil); r.ok {
		t.Fatalf("an unreadable gate passed: %+v", r)
	}
	// A hub that cannot be listed does not pass: it may still hold an agent.
	if r := checkHubAgents(ctx, "/lever", failingLister(errors.New("hub down")), done, nil); r.ok || !strings.Contains(r.detail, "hub down") || r.fix == "" {
		t.Fatalf("hub down: %+v", r)
	}
	if r := checkHubAgents(ctx, "/lever", nil, done, nil); r.ok {
		t.Fatalf("no hub client: %+v", r)
	}
	// An agent the move could not finish is named, with the way to finish
	// one whose backup keeps failing.
	stuck := func() ([]string, error) { return []string{"w2"}, nil }
	if r := checkHubAgents(ctx, "/lever", hub("w2"), pending, stuck); r.ok || !strings.Contains(r.detail, "w2") ||
		!strings.Contains(r.detail, "not yet moved") || !strings.Contains(r.fix, "--move-without-backup") {
		t.Fatalf("an unmoved agent: %+v", r)
	}
	none := func() ([]string, error) { return nil, nil }
	if r := checkHubAgents(ctx, "/lever", hub(), done, none); !r.ok {
		t.Fatalf("nothing unmoved: %+v", r)
	}
	// No podman side yet (before the first `lever up`): only the hub is read.
	if r := checkHubAgents(ctx, "/lever", hub(), nil, nil); !r.ok {
		t.Fatalf("no podman side: %+v", r)
	}
}
