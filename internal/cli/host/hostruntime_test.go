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

	if r := checkLegacyAgents(ctx, "/lever", "mgr", hub("mgr"), done); !r.ok || r.fix != "" {
		t.Fatalf("clean: %+v", r)
	}
	if r := checkLegacyAgents(ctx, "/lever", "mgr", hub("mgr", "w1"), done); r.ok || !strings.Contains(r.detail, "w1") || !strings.Contains(r.fix, "lever up") {
		t.Fatalf("a worker left on the hub: %+v", r)
	}
	if r := checkLegacyAgents(ctx, "/lever", "mgr", hub("mgr"), pending); r.ok || !strings.Contains(r.fix, "lever up") {
		t.Fatalf("pending: %+v", r)
	}
	if r := checkLegacyAgents(ctx, "/lever", "mgr", hub("mgr"), func() (bool, error) { return false, errors.New("bad file") }); r.ok {
		t.Fatalf("an unreadable gate passed: %+v", r)
	}
	if r := checkLegacyAgents(ctx, "/lever", "mgr", failingLister(errors.New("hub down")), done); !r.ok || !strings.Contains(r.detail, "not checked") {
		t.Fatalf("hub down: %+v", r)
	}
	// No podman side yet (before the first `lever up`): only the hub is read.
	if r := checkLegacyAgents(ctx, "/lever", "mgr", hub("mgr"), nil); !r.ok {
		t.Fatalf("no podman side: %+v", r)
	}
}
