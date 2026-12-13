package host

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/apply"
	"github.com/stevegeek/lever/internal/hubapi"
	"github.com/stevegeek/lever/internal/state"
)

// The doctor row fails while the hub holds any agent, the manager's
// record included, or while the move off scion is pending; a hub it cannot
// read is "not checked".
func TestCheckHubAgents(t *testing.T) {
	ctx := context.Background()
	hub := func(slugs ...string) func(context.Context) ([]agentrt.Agent, error) {
		return func(context.Context) ([]agentrt.Agent, error) {
			var out []agentrt.Agent
			for _, s := range slugs {
				out = append(out, agentrt.Agent{Slug: s})
			}
			return out, nil
		}
	}
	done := func() (bool, error) { return false, nil }
	pending := func() (bool, error) { return true, nil }

	if r := checkHubAgents(ctx, hub(), done, nil); !r.ok || r.fix != "" || r.name != "the hub holds no agent" {
		t.Fatalf("clean: %+v", r)
	}
	if r := checkHubAgents(ctx, hub("mgr"), done, nil); r.ok || !strings.Contains(r.detail, "mgr") || !strings.Contains(r.fix, "lever up") {
		t.Fatalf("the manager left on the hub: %+v", r)
	}
	if r := checkHubAgents(ctx, hub("w1"), done, nil); r.ok || !strings.Contains(r.detail, "w1") {
		t.Fatalf("a worker left on the hub: %+v", r)
	}
	if r := checkHubAgents(ctx, hub(), pending, nil); r.ok || !strings.Contains(r.fix, "lever up") {
		t.Fatalf("pending: %+v", r)
	}
	if r := checkHubAgents(ctx, hub(), func() (bool, error) { return false, errors.New("bad file") }, nil); r.ok {
		t.Fatalf("an unreadable gate passed: %+v", r)
	}
	// A hub that cannot be listed does not pass: it may still hold an agent.
	if r := checkHubAgents(ctx, func(context.Context) ([]agentrt.Agent, error) { return nil, errors.New("hub down") }, done, nil); r.ok || !strings.Contains(r.detail, "hub down") || r.fix == "" {
		t.Fatalf("hub down: %+v", r)
	}
	if r := checkHubAgents(ctx, nil, done, nil); r.ok {
		t.Fatalf("no hub client: %+v", r)
	}
	// Nothing else to fail on (no podman side, nothing unmoved): the hub
	// list alone still decides, and a missing or failing one does not pass.
	none0 := func() ([]string, error) { return nil, nil }
	if r := checkHubAgents(ctx, nil, nil, none0); r.ok || !strings.Contains(r.detail, "no hub client") || r.fix == "" {
		t.Fatalf("no hub client, nothing else: %+v", r)
	}
	if r := checkHubAgents(ctx, func(context.Context) ([]agentrt.Agent, error) { return nil, errors.New("hub down") }, nil, none0); r.ok || !strings.Contains(r.detail, "hub down") {
		t.Fatalf("a list that errors, nothing else: %+v", r)
	}
	// An agent the move could not finish is named, with the way to finish
	// one whose backup keeps failing.
	stuck := func() ([]string, error) { return []string{"w2"}, nil }
	if r := checkHubAgents(ctx, hub("w2"), pending, stuck); r.ok || !strings.Contains(r.detail, "w2") ||
		!strings.Contains(r.detail, "not yet moved") || !strings.Contains(r.fix, "--move-without-backup") {
		t.Fatalf("an unmoved agent: %+v", r)
	}
	none := func() ([]string, error) { return nil, nil }
	if r := checkHubAgents(ctx, hub(), done, none); !r.ok {
		t.Fatalf("nothing unmoved: %+v", r)
	}
	// No podman side yet (before the first `lever up`): only the hub is read.
	if r := checkHubAgents(ctx, hub(), nil, nil); !r.ok {
		t.Fatalf("no podman side: %+v", r)
	}
}

// idDoer answers the agent list of one project id, and records every call.
type idDoer struct{ calls []string }

func (d *idDoer) Do(_ context.Context, method, path string) (int, []byte, error) {
	d.calls = append(d.calls, method+" "+path)
	if method == "GET" && path == "/api/v1/agents?limit=50&projectId=proj-recorded" {
		return 200, []byte(`{"agents":[{"slug":"mgr","phase":"suspended"}]}`), nil
	}
	return 404, []byte(`{}`), nil
}

// The hub's agents are listed by the hub project id lever recorded, never
// by a name the tree resolves; with no recorded id the list fails, and
// doctor's row with it.
func TestRecordedHubAgentsListsByTheRecordedID(t *testing.T) {
	ctx := context.Background()
	st := state.State{Dir: t.TempDir()}
	d := &idDoer{}
	list := recordedHubAgents(st, &hubapi.Client{T: d})
	if _, err := list(ctx); !errors.Is(err, errNoRecordedHubProject) || len(d.calls) != 0 {
		t.Fatalf("no record: %v, calls %v", err, d.calls)
	}
	if r := checkHubAgents(ctx, list, nil, nil); r.ok {
		t.Fatalf("doctor passed with no recorded project: %+v", r)
	}
	if err := st.SaveHubIdentity(state.HubIdentity{Version: state.HubIdentityVersion, Mode: state.HubModeFresh}); err != nil {
		t.Fatal(err)
	}
	if _, err := list(ctx); !errors.Is(err, errNoRecordedHubProject) || len(d.calls) != 0 {
		t.Fatalf("a record with no project id: %v, calls %v", err, d.calls)
	}
	if err := st.SaveHubIdentity(state.HubIdentity{Version: state.HubIdentityVersion, Mode: state.HubModeFresh, ProjectID: "proj-recorded"}); err != nil {
		t.Fatal(err)
	}
	got, err := list(ctx)
	if err != nil || len(got) != 1 || got[0].Slug != "mgr" || got[0].Phase != "suspended" {
		t.Fatalf("list: %+v, %v", got, err)
	}
	if len(d.calls) != 1 || !strings.Contains(d.calls[0], "projectId=proj-recorded") {
		t.Fatalf("calls = %v, want one list by the recorded id", d.calls)
	}
}

// --move-without-backup takes the manager's name too: its move then takes
// no backup. Any other name leaves the manager's backup on.
func TestSkipManagerBackup(t *testing.T) {
	m := &apply.ManagerMigration{}
	skipManagerBackup(m, "mgr", []string{"w1"})
	if m.SkipBackup {
		t.Fatal("a worker's name skipped the manager's backup")
	}
	skipManagerBackup(m, "mgr", []string{"w1", "mgr"})
	if !m.SkipBackup {
		t.Fatal("the manager's name did not skip its backup")
	}
	skipManagerBackup(nil, "mgr", []string{"mgr"}) // no migration wired: nothing to do
}
