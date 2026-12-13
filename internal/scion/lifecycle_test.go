package scion

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/proc"
)

func TestListParsesAgents(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("scion list --format json -g /g/a --non-interactive", proc.Result{Stdout: `[{"slug":"a","phase":"running","activity":"building"}]`})
	c := New(f, Options{})
	agents, err := c.List(context.Background(), "/g/a")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(agents) != 1 || agents[0].Slug != "a" || agents[0].Phase != "running" || agents[0].Activity != "building" {
		t.Fatalf("agents=%+v", agents)
	}
}

// scion's stderr settings warning contains brackets and would break the JSON
// parse, so List reads stdout alone.
func TestListIgnoresStderrWarnings(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("scion list --format json -g /lever --non-interactive", proc.Result{
		Stdout: `[{"slug":"a","phase":"running"}]`,
		Stderr: "2026/09/22 21:39:27 WARN settings file contains unrecognized keys (these will be ignored) keys=\"[hub.project_id server]\"\n",
	})
	c := New(f, Options{})
	agents, err := c.List(context.Background(), "/lever")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(agents) != 1 || agents[0].Slug != "a" {
		t.Fatalf("agents=%+v", agents)
	}
}

func TestListParsesContainerStatusAndIgnoresUnknownFields(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("scion list --format json -g /lever --non-interactive", proc.Result{Stdout: `[
		{"slug":"assistant","phase":"running","containerStatus":"running","other":"ignored"},
		{"slug":"scratch","phase":"suspended","containerStatus":"stopped"}
	]`})
	c := New(f, Options{})
	agents, err := c.List(context.Background(), "/lever")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	got := strings.Join(f.Calls[0].Args, " ")
	if want := "list --format json -g /lever --non-interactive"; got != want {
		t.Fatalf("argv = %q, want exactly %q", got, want)
	}
	if len(agents) != 2 {
		t.Fatalf("agents=%+v", agents)
	}
	if agents[0].Slug != "assistant" || agents[0].Phase != "running" || agents[0].ContainerStatus != "running" {
		t.Fatalf("agents[0]=%+v", agents[0])
	}
	if agents[1].Slug != "scratch" || agents[1].Phase != "suspended" || agents[1].ContainerStatus != "stopped" {
		t.Fatalf("agents[1]=%+v", agents[1])
	}
}

func TestListEmptyStdoutIsEmptySlice(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("scion list --format json -g /lever --non-interactive", proc.Result{Stdout: "   \n"})
	c := New(f, Options{})
	agents, err := c.List(context.Background(), "/lever")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(agents) != 0 {
		t.Fatalf("agents=%+v, want empty slice", agents)
	}
}

func TestListMalformedJSONErrors(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("scion list --format json -g /lever --non-interactive", proc.Result{Stdout: `[{"slug": "a", `})
	c := New(f, Options{})
	if _, err := c.List(context.Background(), "/lever"); err == nil {
		t.Fatal("expected error parsing malformed JSON")
	}
}

func TestDeleteArgv(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("scion", proc.Result{})
	c := New(f, Options{})
	if err := c.Delete(context.Background(), "scratch", "/lever"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	got := strings.Join(f.Calls[len(f.Calls)-1].Args, " ")
	if want := "delete scratch -g /lever --non-interactive"; got != want {
		t.Fatalf("argv = %q, want exactly %q", got, want)
	}
}

// scion delete exits 0 for a delete the hub accepted (202) but whose
// completion its own wait did not see; lever does not report that as done.
func TestDeleteAcceptedButUnconfirmed(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("scion delete", proc.Result{Stdout: "Using hub: http://127.0.0.1:8080\nDeleting agent 'scratch'...\n" +
		"Agent 'scratch': delete accepted; cannot observe completion; local worktree kept (still running when the wait ended).\n"})
	c := New(f, Options{})
	err := c.Delete(context.Background(), "scratch", "/lever")
	if !errors.Is(err, agentrt.ErrDeleteUnconfirmed) {
		t.Fatalf("Delete err = %v, want ErrDeleteUnconfirmed", err)
	}
	if !strings.Contains(err.Error(), "still running when the wait ended") || !strings.Contains(err.Error(), "scratch") {
		t.Fatalf("error lacks scion's reason or the agent: %v", err)
	}
	f = proc.NewFakeRunner()
	f.Script("scion delete", proc.Result{Stdout: "Deleting agent 'scratch'...\nCleaned up locally: scratch\nAgent 'scratch' deleted via Hub.\n"})
	if err := New(f, Options{}).Delete(context.Background(), "scratch", "/lever"); err != nil {
		t.Fatalf("confirmed delete: %v", err)
	}
}

// TestListDecodesImage: List must carry the image the record was created with.
func TestListDecodesImage(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("scion", proc.Result{Stdout: `[{"slug":"assistant","phase":"running","containerStatus":"Up 1 day","image":"scionlocal/lever-claude:arm64"}]`})
	agents, err := New(f, Options{}).List(context.Background(), "/lever")
	if err != nil {
		t.Fatal(err)
	}
	if a := agentrt.FindAgent(agents, "assistant"); a == nil || a.Image != "scionlocal/lever-claude:arm64" {
		t.Fatalf("image not decoded: %+v", agents)
	}
}

func TestListParsesContainerID(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("scion", proc.Result{Stdout: `[{"slug":"w","phase":"running","containerStatus":"Up 1 second","containerId":"abc123"}]`})
	c := New(f, Options{})
	agents, err := c.List(context.Background(), "/lever")
	if err != nil {
		t.Fatal(err)
	}
	if len(agents) != 1 || agents[0].ContainerID != "abc123" {
		t.Fatalf("agents = %+v", agents)
	}
}

// resumedJSON is scion's --json answer to a resume that started the record.
const resumedJSON = `{
  "status": "success",
  "command": "start",
  "agent": "m",
  "message": "Agent 'm' resumed via Hub.",
  "details": {"slug": "m", "phase": "running"}
}
`

func TestListOversizedIsAgentListTooLarge(t *testing.T) {
	r := &cappedRunner{}
	_, err := New(r, Options{}).List(context.Background(), "proj")
	if !errors.Is(err, agentrt.ErrAgentListTooLarge) || !errors.Is(err, proc.ErrOutputLimit) {
		t.Fatalf("err = %v, want ErrAgentListTooLarge wrapping proc.ErrOutputLimit", err)
	}
	for _, want := range []string{"agent list is too large", "lever up --fresh --keep-conversation", "lever worker purge NAME --force", "troubleshooting quick table"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q: %v", want, err)
		}
	}
	// The capped output is agent-written: none of it reaches the error.
	for _, bad := range []string{"AGENT-WRITTEN", "/api/v1"} {
		if strings.Contains(err.Error(), bad) {
			t.Errorf("error carries %q: %v", bad, err)
		}
	}
}

func TestListOtherErrorIsNotAgentListTooLarge(t *testing.T) {
	r := &refusingRunner{stderr: "Error: hub is not responding\n"}
	_, err := New(r, Options{}).List(context.Background(), "proj")
	if err == nil || errors.Is(err, agentrt.ErrAgentListTooLarge) || errors.Is(err, proc.ErrOutputLimit) {
		t.Fatalf("err = %v, want a plain list error", err)
	}
}

// The live waits and ObserveAgent poll List; an oversized list ends each at
// the first call instead of after its whole budget.
func TestAgentWaitsFailAtOnceOnOversizedList(t *testing.T) {
	ctx := context.Background()
	calls := 0
	tooLarge := func(context.Context) ([]agentrt.Agent, error) {
		calls++
		return nil, listErr(fmt.Errorf("scion list: %w", proc.ErrOutputLimit))
	}
	check := func(name string, err error) {
		t.Helper()
		if !errors.Is(err, agentrt.ErrAgentListTooLarge) || calls != 1 {
			t.Errorf("%s: err = %v after %d calls, want ErrAgentListTooLarge after 1", name, err, calls)
		}
		calls = 0
	}
	check("WaitAgentLive", agentrt.WaitAgentLive(ctx, tooLarge, "w", agentrt.LiveBudget{Attempts: 100, Interval: time.Millisecond}))
	_, err := agentrt.ObserveAgent(ctx, tooLarge, "w", 100, time.Millisecond)
	check("ObserveAgent", err)

	live := []agentrt.Agent{{Slug: "w", Phase: "running", ContainerStatus: "Up 1 second"}}
	first := true
	liveThenTooLarge := func(ctx context.Context) ([]agentrt.Agent, error) {
		if first {
			first = false
			return live, nil
		}
		return tooLarge(ctx)
	}
	check("WaitAgentLive settle", agentrt.WaitAgentLive(ctx, liveThenTooLarge, "w", agentrt.LiveBudget{Attempts: 1, Interval: time.Millisecond, Settle: time.Hour}))
}

// Suspend is the one agent verb kept besides List and Delete: the migration
// off scion suspends before it deletes.
func TestSuspendArgv(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("scion", proc.Result{})
	if err := New(f, Options{}).Suspend(context.Background(), "w1", "/lever/workers/w1"); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(f.Calls[0].Args, " ")
	if !strings.HasPrefix(got, "suspend w1 ") || !strings.Contains(got, "/lever/workers/w1") {
		t.Fatalf("argv %q", got)
	}
}

// No agent starts, resumes, stops or messages through scion from stage 3:
// the Client keeps only what the migration off scion (List, Suspend, Delete)
// and the hub steps use. A method named here coming back fails the build of
// nothing, so this test is the guard.
func TestClientHasNoAgentLifecycle(t *testing.T) {
	ct := reflect.TypeOf(&Client{})
	for _, name := range []string{"Start", "Resume", "ResumeTask", "ResumeForce", "Stop", "ResetAuth", "Message", "Inbox", "EnvSet"} {
		if _, ok := ct.MethodByName(name); ok {
			t.Errorf("scion.Client has %s again", name)
		}
	}
	for _, name := range []string{"List", "Suspend", "Delete"} {
		if _, ok := ct.MethodByName(name); !ok {
			t.Errorf("scion.Client lost %s, which the migration needs", name)
		}
	}
}
