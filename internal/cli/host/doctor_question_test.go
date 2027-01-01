package host

import (
	"context"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/jail"
)

func TestCheckQuestions(t *testing.T) {
	fleet := func(context.Context, string) ([]agentrt.Agent, error) {
		return []agentrt.Agent{
			{Slug: "assistant", Phase: "running", ContainerStatus: "Up 4 days"},
			{Slug: "scratch", Phase: "running", ContainerStatus: "Up 1 hour"},
			{Slug: "idle", Phase: "suspended", ContainerStatus: "stopped"},
		}, nil
	}
	agents := []string{"assistant", "scratch", "idle"}
	reader := func(m map[string]bool) questionReader {
		return func(_ context.Context, ref string) (bool, error) {
			q, ok := m[ref]
			if !ok {
				return false, jail.ErrQuestionShape
			}
			return q, nil
		}
	}
	ctx := context.Background()
	if r := checkQuestions(ctx, "/lever", agents, fleet, reader(map[string]bool{"lever--assistant": false, "lever--scratch": false})); !r.ok || r.fix != "" || r.detail != "none" {
		t.Fatalf("clean: %+v", r)
	}
	r := checkQuestions(ctx, "/lever", agents, fleet, reader(map[string]bool{"lever--assistant": true}))
	if !r.ok || !strings.Contains(r.fix, "lever attach") || !strings.Contains(r.detail, "terminal of assistant;") || !strings.Contains(r.detail, "scratch (") {
		t.Fatalf("a question: %+v", r)
	}
	if r := checkQuestions(ctx, "/lever", agents, fleet, nil); r.detail != "not checked" {
		t.Fatalf("no reader: %+v", r)
	}
	none := func(context.Context, string) ([]agentrt.Agent, error) { return nil, nil }
	if r := checkQuestions(ctx, "/lever", agents, none, reader(nil)); r.detail != "no running agent" {
		t.Fatalf("none running: %+v", r)
	}
}
