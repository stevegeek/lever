package brokerctl

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/backend/registry"
	"github.com/stevegeek/lever/internal/podmanrt"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/state"
)

// sideFake records every call a split runtime routes to it.
type sideFake struct {
	name    string
	agents  []agentrt.Agent
	listErr error
	calls   []string
}

func (f *sideFake) rec(c string) error { f.calls = append(f.calls, c); return nil }

func (f *sideFake) List(context.Context, string) ([]agentrt.Agent, error) {
	f.calls = append(f.calls, "list")
	return f.agents, f.listErr
}
func (f *sideFake) Start(_ context.Context, o agentrt.StartOpts) error {
	return f.rec("start " + o.Worker)
}
func (f *sideFake) StartKind(_ context.Context, o agentrt.StartOpts, kind string) error {
	return f.rec("start-" + kind + " " + o.Worker)
}
func (f *sideFake) Resume(_ context.Context, a, _ string) error { return f.rec("resume " + a) }
func (f *sideFake) ResumeTask(_ context.Context, a, _, task string) error {
	return f.rec("resume-task " + a + " " + task)
}
func (f *sideFake) ResumeForce(_ context.Context, a, _ string) error {
	return f.rec("resume-force " + a)
}
func (f *sideFake) Stop(_ context.Context, a, _ string) error    { return f.rec("stop " + a) }
func (f *sideFake) Suspend(_ context.Context, a, _ string) error { return f.rec("suspend " + a) }
func (f *sideFake) Message(_ context.Context, o agentrt.MsgOpts) error {
	return f.rec("message " + o.To)
}
func (f *sideFake) Inbox(context.Context, bool, string) ([]agentrt.Event, error) {
	return nil, f.rec("inbox")
}

func newSplit() (*splitRuntime, *sideFake, *sideFake) {
	hub := &sideFake{name: "scion"}
	pod := &sideFake{name: "podman"}
	return &splitRuntime{manager: hub, managerSlug: "mgr", agents: pod}, hub, pod
}

// Every verb goes to scion for the manager and to podman for any other name,
// a worker or a name neither side knows.
func TestSplitRuntimeRoutesByName(t *testing.T) {
	ctx := context.Background()
	verbs := map[string]func(s *splitRuntime, name string) error{
		"resume":       func(s *splitRuntime, n string) error { return s.Resume(ctx, n, "/lever") },
		"resume-task":  func(s *splitRuntime, n string) error { return s.ResumeTask(ctx, n, "/lever", "t") },
		"resume-force": func(s *splitRuntime, n string) error { return s.ResumeForce(ctx, n, "/lever") },
		"stop":         func(s *splitRuntime, n string) error { return s.Stop(ctx, n, "/lever") },
		"suspend":      func(s *splitRuntime, n string) error { return s.Suspend(ctx, n, "/lever") },
	}
	for verb, call := range verbs {
		for _, tc := range []struct{ name, side string }{{"mgr", "scion"}, {"worker", "podman"}, {"nobody", "podman"}} {
			s, hub, pod := newSplit()
			if err := call(s, tc.name); err != nil {
				t.Fatalf("%s %s: %v", verb, tc.name, err)
			}
			got, other := pod, hub
			if tc.side == "scion" {
				got, other = hub, pod
			}
			if len(got.calls) != 1 || !strings.HasPrefix(got.calls[0], verb+" "+tc.name) || len(other.calls) != 0 {
				t.Fatalf("%s %s: scion %v podman %v, want it on %s", verb, tc.name, hub.calls, pod.calls, tc.side)
			}
		}
	}
}

// A worker is created as a worker, a spawned agent as one; the manager is
// never created through the worker runtime.
func TestSplitRuntimeStart(t *testing.T) {
	ctx := context.Background()
	s, hub, pod := newSplit()
	if err := s.Start(ctx, agentrt.StartOpts{Worker: "w1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.StartSpawned(ctx, agentrt.StartOpts{Worker: "s-abc"}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"start-" + podmanrt.KindWorker + " w1", "start-" + podmanrt.KindSpawned + " s-abc"}; !slices.Equal(pod.calls, want) {
		t.Fatalf("podman calls %v, want %v", pod.calls, want)
	}
	if err := s.Start(ctx, agentrt.StartOpts{Worker: "mgr"}); err == nil {
		t.Fatal("the manager was started through the worker runtime")
	}
	if err := s.StartSpawned(ctx, agentrt.StartOpts{Worker: "mgr"}); err == nil {
		t.Fatal("the manager was spawned through the worker runtime")
	}
	if len(hub.calls) != 0 {
		t.Fatalf("scion calls %v", hub.calls)
	}
}

// List keeps only the manager from scion, drops a podman record that names
// the manager, and fails when either side fails.
func TestSplitRuntimeList(t *testing.T) {
	ctx := context.Background()
	s, hub, pod := newSplit()
	hub.agents = []agentrt.Agent{{Slug: "mgr", Phase: "running"}, {Slug: "old-worker", Phase: "suspended"}}
	pod.agents = []agentrt.Agent{{Slug: "w1", Phase: "running"}, {Slug: "mgr", Phase: "running"}}
	got, err := s.List(ctx, "/lever")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, a := range got {
		names = append(names, a.Slug)
	}
	if !slices.Equal(names, []string{"mgr", "w1"}) {
		t.Fatalf("list %v, want [mgr w1]", names)
	}
	hub.listErr = errors.New("hub down")
	if _, err := s.List(ctx, "/lever"); err == nil {
		t.Fatal("a scion failure was not an error")
	}
	hub.listErr, pod.listErr = nil, errors.New("podman down")
	if _, err := s.List(ctx, "/lever"); err == nil {
		t.Fatal("a podman failure was not an error")
	}
}

// Message parses To: the manager and every user: address go to scion, an
// agent: address or a bare name to podman. The inbox is scion's.
func TestSplitRuntimeMessage(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ to, side string }{
		{"agent:mgr", "scion"}, {"mgr", "scion"}, {"user:op@example.com", "scion"},
		{"agent:w1", "podman"}, {"w1", "podman"}, {"agent:nobody", "podman"},
	} {
		s, hub, pod := newSplit()
		if err := s.Message(ctx, agentrt.MsgOpts{To: tc.to, Body: "x"}); err != nil {
			t.Fatal(err)
		}
		got := pod
		if tc.side == "scion" {
			got = hub
		}
		if len(got.calls) != 1 || got.calls[0] != "message "+tc.to || len(hub.calls)+len(pod.calls) != 1 {
			t.Fatalf("%s: scion %v podman %v, want it on %s", tc.to, hub.calls, pod.calls, tc.side)
		}
	}
	s, hub, pod := newSplit()
	if _, err := s.Inbox(ctx, true, "/lever"); err != nil || len(hub.calls) != 1 || len(pod.calls) != 0 {
		t.Fatalf("inbox: %v scion %v podman %v", err, hub.calls, pod.calls)
	}
}

// With no podman side every worker verb fails closed with the reason, the
// manager still works, and List shows only the manager.
func TestSplitRuntimeWorkersOff(t *testing.T) {
	ctx := context.Background()
	hub := &sideFake{agents: []agentrt.Agent{{Slug: "mgr"}, {Slug: "w1"}}}
	s := &splitRuntime{manager: hub, managerSlug: "mgr", off: ErrWorkersOff}
	if err := s.Resume(ctx, "w1", "/lever"); !errors.Is(err, ErrWorkersOff) {
		t.Fatalf("resume: %v", err)
	}
	if err := s.Start(ctx, agentrt.StartOpts{Worker: "w1"}); !errors.Is(err, ErrWorkersOff) {
		t.Fatalf("start: %v", err)
	}
	if err := s.Message(ctx, agentrt.MsgOpts{To: "agent:w1"}); !errors.Is(err, agentrt.ErrNotDelivered) || !errors.Is(err, ErrWorkersOff) {
		t.Fatalf("message: %v", err)
	}
	if err := s.Resume(ctx, "mgr", "/lever"); err != nil {
		t.Fatalf("manager resume: %v", err)
	}
	got, err := s.List(ctx, "/lever")
	if err != nil || len(got) != 1 || got[0].Slug != "mgr" {
		t.Fatalf("list %v %v", got, err)
	}
}

// HostRuntime: a state directory inside the tree turns workers off with no
// error; before the first `lever up` (no instance id) there is no podman
// side either; otherwise the podman side is built.
func TestHostRuntimeSides(t *testing.T) {
	stubGuestHome(t)
	jr := proc.NewFakeRunner()
	sc := HostScionClient(jr, state.ForConfig(t.TempDir()), "")

	app := wiringApp(t.TempDir(), "")
	st := state.ForConfig(t.TempDir())
	id, err := st.EnsureInstanceID()
	if err != nil {
		t.Fatal(err)
	}
	rt, pr, err := HostRuntime(app, st, jr, "1000", sc, id)
	if err != nil || rt == nil || pr == nil {
		t.Fatalf("outside the tree: rt=%v pr=%v err=%v", rt, pr, err)
	}
	if pending, err := pr.MigrationPending(); err != nil || !pending {
		t.Fatalf("a new records file must be pending: %v %v", pending, err)
	}
	if got := pr.HomeDir("w1"); got != "/home/jail.linux/.lever/agents/lever/w1/home" {
		t.Fatalf("home %q", got)
	}

	rt, pr, err = HostRuntime(app, st, jr, "1000", sc, "")
	if err != nil || pr != nil {
		t.Fatalf("no instance id: pr=%v err=%v", pr, err)
	}
	if err := rt.Resume(context.Background(), "w1", "/lever"); err == nil || !strings.Contains(err.Error(), "lever up") {
		t.Fatalf("no instance id: resume %v", err)
	}

	inTree := wiringApp(t.TempDir(), "")
	inTreeState := state.ForConfig(inTree.Tree)
	rt, pr, err = HostRuntime(inTree, inTreeState, jr, "1000", sc, id)
	if err != nil || pr != nil {
		t.Fatalf("inside the tree: pr=%v err=%v", pr, err)
	}
	if err := rt.Resume(context.Background(), "w1", "/lever"); !errors.Is(err, ErrWorkersOff) {
		t.Fatalf("inside the tree: resume %v", err)
	}
}

// The broker's wiring: the migration gate, the purge and the backups come
// from the podman runtime; inside the tree they stay unwired (fail closed).
func TestDispatchConfigWiresThePodmanSide(t *testing.T) {
	stubGuestHome(t)
	be, err := registry.Select("orbstack", proc.RealRunner{}, "lever-demo")
	if err != nil {
		t.Fatal(err)
	}
	env := ServeEnv{JailUser: "jail", JailUID: "501"}
	app := wiringApp(t.TempDir(), "")
	d, err := dispatchConfig(app, state.ForConfig(t.TempDir()), be, env, "test")
	if err != nil {
		t.Fatal(err)
	}
	if d.Runtime == nil || d.MigrationPending == nil || d.AgentMigrated == nil || d.Purge == nil || d.BackupConversation == nil || d.DailyBackup == nil || d.Sessions.Home == nil {
		t.Fatalf("podman side not wired: %+v", d)
	}
	if pending, err := d.MigrationPending(); err != nil || !pending {
		t.Fatalf("gate: %v %v", pending, err)
	}
	if err := d.VerifyAgentRole(context.Background(), "w1"); err != nil {
		t.Fatalf("a podman agent has no hub role to check: %v", err)
	}

	inTree := wiringApp(t.TempDir(), "")
	d, err = dispatchConfig(inTree, state.ForConfig(inTree.Tree), be, env, "test")
	if err != nil {
		t.Fatal(err)
	}
	if d.Runtime == nil || d.MigrationPending != nil || d.AgentMigrated != nil || d.Purge != nil || d.BackupConversation != nil || d.Sessions.Home != nil {
		t.Fatal("inside the tree the podman hooks must stay unwired")
	}
}
