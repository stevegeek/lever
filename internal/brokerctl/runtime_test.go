package brokerctl

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/backend/registry"
	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/podmanrt"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/state"
)

// HostRuntime: a state directory inside the tree is refused with
// ErrStateInTree; before the first lever up (no instance id) there is no
// runtime and no error; otherwise the runtime is built.
func TestHostRuntime(t *testing.T) {
	stubGuestHome(t)
	jr := proc.NewFakeRunner()

	app := wiringApp(t.TempDir(), "")
	st := state.ForConfig(t.TempDir())
	id, err := st.EnsureInstanceID()
	if err != nil {
		t.Fatal(err)
	}
	pr, err := HostRuntime(app, st, jr, "1000", id, "192.168.5.2")
	if err != nil || pr == nil {
		t.Fatalf("outside the tree: pr=%v err=%v", pr, err)
	}
	if pending, err := pr.MigrationPending(); err != nil || !pending {
		t.Fatalf("a new records file must be pending: %v %v", pending, err)
	}
	if got := pr.HomeDir("w1"); got != "/home/jail.linux/.lever/agents/lever/w1/home" {
		t.Fatalf("home %q", got)
	}

	if pr, err := HostRuntime(app, st, jr, "1000", "", ""); err != nil || pr != nil {
		t.Fatalf("no instance id: pr=%v err=%v", pr, err)
	}

	inTree := wiringApp(t.TempDir(), "")
	inTreeState := state.ForConfig(inTree.Tree)
	for _, id := range []string{id, ""} {
		if pr, err := HostRuntime(inTree, inTreeState, jr, "1000", id, "192.168.5.2"); !errors.Is(err, ErrStateInTree) || pr != nil {
			t.Fatalf("inside the tree (id %q): pr=%v err=%v", id, pr, err)
		}
	}
	if !strings.Contains(ErrStateInTree.Error(), "keep lever.yaml outside the tree") {
		t.Fatal("the refusal must say how to fix it")
	}
}

func TestBrokerAddr(t *testing.T) {
	if got := brokerAddr("192.168.5.2", 8443).String(); got != "192.168.5.2:8443" {
		t.Fatal(got)
	}
	for _, a := range []string{"", "host.lima.internal", "fd07::fe", "192.168.5.2/32"} {
		if got := brokerAddr(a, 8443); got.IsValid() {
			t.Errorf("%q: %v", a, got)
		}
	}
}

// The broker's runtime tells a spawned agent from a worker, and its
// interface names no verb beyond the worker verbs: no hub inbox, no forced
// resume.
func TestBrokerRuntimeShape(t *testing.T) {
	rt := BrokerRuntime(testPodmanRuntime(t))
	if _, ok := rt.(broker.ShapedRuntime); !ok {
		t.Fatal("the broker's runtime cannot start a closed agent")
	}
	if _, ok := rt.(broker.SpawnedStarter); !ok {
		t.Fatal("the broker's runtime does not tell a spawned agent from a worker")
	}
	if n := reflect.TypeOf((*broker.WorkerRuntime)(nil)).Elem().NumMethod(); n != 7 {
		t.Fatalf("broker.WorkerRuntime has %d methods: want List, Start, Resume, ResumeTask, Stop, Suspend and Message", n)
	}
}

// A message to a person has no route: the runtime delivers only to agents.
func TestBrokerRuntimeHasNoUserRoute(t *testing.T) {
	rt := BrokerRuntime(testPodmanRuntime(t))
	err := rt.Message(context.Background(), agentrt.MsgOpts{To: "user:op@example.com", Body: "x"})
	if !errors.Is(err, agentrt.ErrNotDelivered) {
		t.Fatalf("user: target: %v, want ErrNotDelivered", err)
	}
}

// managerRecord reports whether the manager's record exists and whether
// its next start is fresh; a record of another kind under its name is an
// error, never the manager.
func TestManagerRecord(t *testing.T) {
	pr := testPodmanRuntime(t)
	read := ManagerRecord(pr, "assistant")
	if ok, fresh, err := read(); err != nil || ok || fresh {
		t.Fatalf("no record: %v %v %v", ok, fresh, err)
	}
	o := podmanrt.ManagerOpts{Name: "assistant", Image: "lever.local/agent:1", APIKey: true}
	if err := pr.AdoptManager(o, podmanrt.DesiredStopped, podmanrt.NextFresh); err != nil {
		t.Fatal(err)
	}
	if ok, fresh, err := read(); err != nil || !ok || !fresh {
		t.Fatalf("stopped manager: %v %v %v", ok, fresh, err)
	}

	pr = testPodmanRuntime(t)
	if err := pr.BeginMigration([]string{"assistant"}); err != nil {
		t.Fatal(err)
	}
	rec, err := pr.AdoptRecord(adoptionOpts("assistant"), podmanrt.KindWorker, podmanrt.DesiredSuspended, podmanrt.NextContinue)
	if err != nil {
		t.Fatal(err)
	}
	if err := pr.Adopt(rec, ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ManagerRecord(pr, "assistant")(); err == nil || !strings.Contains(err.Error(), "not the manager's") {
		t.Fatalf("a worker's record under the manager's name: %v", err)
	}
}

// The broker's wiring: every agent verb, the purge, the backups and the
// manager's lifecycle come from the one podman runtime. Inside the tree no
// runtime is built, the manager's lifecycle is not wired, and the reason is
// logged.
func TestDispatchConfigWiresOneRuntime(t *testing.T) {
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
	if d.Runtime == nil || d.Tickets == nil || d.AgentMigrated == nil || d.Purge == nil ||
		d.BackupConversation == nil || d.DailyBackup == nil || d.Sessions.Home == nil || d.Activity == nil || d.EventDir == "" ||
		d.EnsureManager == nil || d.CapturePane == nil {
		t.Fatalf("the runtime is not wired: %+v", d)
	}
	if _, ok := d.Runtime.(broker.SpawnedStarter); !ok {
		t.Fatal("the broker's runtime cannot start a spawned agent")
	}
	if ok, err := d.AgentMigrated("w1"); err != nil || ok {
		t.Fatalf("gate: %v %v", ok, err)
	}

	var logged bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	inTree := wiringApp(t.TempDir(), "")
	d, err = dispatchConfig(inTree, state.ForConfig(inTree.Tree), be, env, "test")
	if err != nil {
		t.Fatal(err)
	}
	if d.Runtime != nil || d.EnsureManager != nil || d.Tickets != nil || d.AgentMigrated != nil || d.Purge != nil ||
		d.BackupConversation != nil || d.Sessions.Home != nil || d.Activity != nil {
		t.Fatal("inside the tree nothing that drives an agent may be wired")
	}
	if !strings.Contains(logged.String(), "the manager's lifecycle is not wired") || !strings.Contains(logged.String(), "keep lever.yaml outside the tree") {
		t.Fatalf("the reason is not logged:\n%s", logged.String())
	}
}

// The broker has no hub dependency for agents: no hub token watch, no role
// check, no hub agent id. A field that brings one back fails here.
func TestDispatchConfigHasNoHubAgentHooks(t *testing.T) {
	typ := reflect.TypeOf(broker.DispatchConfig{})
	for _, name := range []string{"HubTokens", "VerifyAgentRole", "ResolveAgentID", "ManagerBootstrapDir"} {
		if _, ok := typ.FieldByName(name); ok {
			t.Errorf("broker.DispatchConfig has %s again", name)
		}
	}
	if _, ok := reflect.TypeOf(broker.ManagerOutcome{}).FieldByName("MountsUnverified"); ok {
		t.Error("broker.ManagerOutcome has MountsUnverified again")
	}
}

// The broker's runtime and its purger never start, halt or delete the
// manager's record: only the manager's own lifecycle does.
func TestBrokerRuntimeRefusesTheManager(t *testing.T) {
	pr := testPodmanRuntime(t)
	o := podmanrt.ManagerOpts{Name: "assistant", Image: "lever.local/agent:1", APIKey: true}
	if err := pr.AdoptManager(o, podmanrt.DesiredStopped, podmanrt.NextFresh); err != nil {
		t.Fatal(err)
	}
	rt := BrokerRuntime(pr)
	ctx := context.Background()
	verbs := map[string]func(string) error{
		"resume":      func(a string) error { return rt.Resume(ctx, a, "") },
		"resume-task": func(a string) error { return rt.ResumeTask(ctx, a, "", "task") },
		"stop":        func(a string) error { return rt.Stop(ctx, a, "") },
		"suspend":     func(a string) error { return rt.Suspend(ctx, a, "") },
		"delete":      func(a string) error { return brokerRuntime{pr}.Delete(ctx, a, "") },
		"purge":       func(a string) error { return jailWorkerPurger{rt: brokerRuntime{pr}}.PurgeWorker(ctx, a) },
	}
	for name, verb := range verbs {
		if err := verb("assistant"); !errors.Is(err, ErrManagerVerb) {
			t.Errorf("%s of the manager: %v, want ErrManagerVerb", name, err)
		}
		if err := verb("w1"); errors.Is(err, ErrManagerVerb) {
			t.Errorf("%s of a worker refused as the manager: %v", name, err)
		}
	}
	if _, ok, err := pr.Record("assistant"); err != nil || !ok {
		t.Fatalf("the manager's record is gone: %v %v", ok, err)
	}
}
