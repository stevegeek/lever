package host

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/agentrt"
)

// The doctor row fails while the hub holds anything but the manager, or
// while the move off scion is pending; a hub it cannot read is "not checked".
func TestCheckLegacyAgents(t *testing.T) {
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

	if r := checkLegacyAgents(ctx, "/lever", "mgr", hub("mgr"), done, nil); !r.ok || r.fix != "" {
		t.Fatalf("clean: %+v", r)
	}
	if r := checkLegacyAgents(ctx, "/lever", "mgr", hub("mgr", "w1"), done, nil); r.ok || !strings.Contains(r.detail, "w1") || !strings.Contains(r.fix, "lever up") {
		t.Fatalf("a worker left on the hub: %+v", r)
	}
	if r := checkLegacyAgents(ctx, "/lever", "mgr", hub("mgr"), pending, nil); r.ok || !strings.Contains(r.fix, "lever up") {
		t.Fatalf("pending: %+v", r)
	}
	if r := checkLegacyAgents(ctx, "/lever", "mgr", hub("mgr"), func() (bool, error) { return false, errors.New("bad file") }, nil); r.ok {
		t.Fatalf("an unreadable gate passed: %+v", r)
	}
	if r := checkLegacyAgents(ctx, "/lever", "mgr", failingLister(errors.New("hub down")), done, nil); !r.ok || !strings.Contains(r.detail, "not checked") {
		t.Fatalf("hub down: %+v", r)
	}
	// An agent the move could not finish is named, with the way to finish
	// one whose backup keeps failing.
	stuck := func() ([]string, error) { return []string{"w2"}, nil }
	if r := checkLegacyAgents(ctx, "/lever", "mgr", hub("mgr", "w2"), pending, stuck); r.ok || !strings.Contains(r.detail, "w2") ||
		!strings.Contains(r.detail, "not yet moved") || !strings.Contains(r.fix, "--move-without-backup") {
		t.Fatalf("an unmoved agent: %+v", r)
	}
	none := func() ([]string, error) { return nil, nil }
	if r := checkLegacyAgents(ctx, "/lever", "mgr", hub("mgr"), done, none); !r.ok {
		t.Fatalf("nothing unmoved: %+v", r)
	}
	// No podman side yet (before the first `lever up`): only the hub is read.
	if r := checkLegacyAgents(ctx, "/lever", "mgr", hub("mgr"), nil, nil); !r.ok {
		t.Fatalf("no podman side: %+v", r)
	}
}
