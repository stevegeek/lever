package host

import (
	"context"
	"errors"
	"io"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/apply"
	"github.com/stevegeek/lever/v2/internal/backend"
	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/cli"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/remoteproxy"
	"github.com/stevegeek/lever/v2/internal/state"
)

// mgrVerbs is the manager's record for managerVerb: a phase and activity,
// and the verbs called on it.
type mgrVerbs struct {
	mu       sync.Mutex
	present  bool
	phase    string
	activity string
	calls    []string
}

func (m *mgrVerbs) List(context.Context, string) ([]agentrt.Agent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.present {
		return nil, nil
	}
	return []agentrt.Agent{{Slug: "mgr", Phase: m.phase, Activity: m.activity}}, nil
}
func (m *mgrVerbs) call(v string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, v)
	return nil
}
func (m *mgrVerbs) StartManager(context.Context, apply.ManagerSpec, string) error {
	return m.call("start")
}
func (m *mgrVerbs) Reshape(context.Context, apply.ManagerSpec) error { return m.call("reshape") }
func (m *mgrVerbs) Resume(context.Context, string, string) error     { return m.call("resume") }
func (m *mgrVerbs) ResumeTask(context.Context, string, string, string) error {
	return m.call("resume-task")
}
func (m *mgrVerbs) Stop(context.Context, string, string) error { return m.call("stop") }
func (m *mgrVerbs) Suspend(context.Context, string, string) error {
	m.mu.Lock()
	m.phase = agentrt.PhaseSuspended
	m.mu.Unlock()
	return m.call("suspend")
}
func (m *mgrVerbs) Delete(context.Context, string, string) error { return m.call("delete") }
func (m *mgrVerbs) LastExit(context.Context, string) (int, bool, error) {
	return 0, false, nil
}

// recordEnsure replaces EnsureManager with a recorder of each intent that
// runs the request's check under the lock, as EnsureManager does.
func recordEnsure(t *testing.T) *[]apply.ManagerIntent {
	t.Helper()
	var got []apply.ManagerIntent
	old := ensureManager
	ensureManager = func(_ context.Context, _ *config.App, _ apply.Deps, q apply.ManagerRequest) (apply.ManagerResult, error) {
		got = append(got, q.Intent)
		if q.UnderLock != nil {
			if err := q.UnderLock(); err != nil {
				return apply.ManagerResult{}, err
			}
		}
		return apply.ManagerResult{}, nil
	}
	t.Cleanup(func() { ensureManager = old })
	return &got
}

func exitCode(err error) int {
	var ee *cli.ExitError
	if errors.As(err, &ee) {
		return ee.Code
	}
	return -1
}

// Each manager verb is its EnsureManager intent and nothing else: Start is
// Keep over a record that exists, Suspend is Park, Restart is Park then Keep.
// Suspend and Restart need it running and, without force, not in a turn.
func TestManagerVerbIntents(t *testing.T) {
	app := &config.App{Name: "mgr", Tree: "/tree"}
	for _, tc := range []struct {
		verb            string
		present         bool
		phase, activity string
		force           bool
		want            []apply.ManagerIntent
		code            int
	}{
		{"start", true, agentrt.PhaseSuspended, "", false, []apply.ManagerIntent{apply.ManagerKeep}, 0},
		{"start", false, "", "", false, []apply.ManagerIntent{apply.ManagerKeep}, exitManagerNoRecord},
		{"suspend", true, agentrt.PhaseRunning, "idle", false, []apply.ManagerIntent{apply.ManagerPark}, 0},
		{"suspend", true, agentrt.PhaseRunning, "working", false, []apply.ManagerIntent{apply.ManagerPark}, exitConversationBusy},
		{"suspend", true, agentrt.PhaseRunning, "working", true, []apply.ManagerIntent{apply.ManagerPark}, 0},
		{"suspend", true, agentrt.PhaseSuspended, "", false, []apply.ManagerIntent{apply.ManagerPark}, exitConversationNotRunning},
		{"suspend", false, "", "", false, []apply.ManagerIntent{apply.ManagerPark}, exitManagerNoRecord},
		{"restart", true, agentrt.PhaseRunning, "", false, []apply.ManagerIntent{apply.ManagerPark, apply.ManagerKeep}, 0},
		{"restart", true, agentrt.PhaseRunning, "working", false, []apply.ManagerIntent{apply.ManagerPark}, exitConversationBusy},
		{"restart", true, agentrt.PhaseStopped, "", false, []apply.ManagerIntent{apply.ManagerPark}, exitConversationNotRunning},
	} {
		got := recordEnsure(t)
		m := &mgrVerbs{present: tc.present, phase: tc.phase, activity: tc.activity}
		err := managerVerb(context.Background(), app, apply.Deps{ManagerVerbs: m}, tc.verb, tc.force)
		if (tc.code == 0) != (err == nil) || tc.code != 0 && exitCode(err) != tc.code {
			t.Errorf("%+v: err %v", tc, err)
		}
		if !slices.Equal(*got, tc.want) {
			t.Errorf("%+v: intents %v", tc, *got)
		}
		if len(m.calls) != 0 {
			t.Errorf("%+v: a verb outside EnsureManager: %v", tc, m.calls)
		}
	}
	if err := managerVerb(context.Background(), app, apply.Deps{ManagerVerbs: &mgrVerbs{}}, "stop", false); err == nil {
		t.Fatal("the manager has no stop")
	}
}

// A restart whose suspend held and whose start failed says so, with its
// own exit code: the manager is suspended, not in an unknown state.
func TestManagerRestartSuspendedStartFailed(t *testing.T) {
	var got []apply.ManagerIntent
	old := ensureManager
	ensureManager = func(_ context.Context, _ *config.App, _ apply.Deps, q apply.ManagerRequest) (apply.ManagerResult, error) {
		got = append(got, q.Intent)
		if q.Intent == apply.ManagerKeep {
			return apply.ManagerResult{}, errors.New("image pull failed")
		}
		return apply.ManagerResult{}, nil
	}
	t.Cleanup(func() { ensureManager = old })
	m := &mgrVerbs{present: true, phase: agentrt.PhaseRunning}
	err := managerVerb(context.Background(), &config.App{Name: "mgr", Tree: "/tree"}, apply.Deps{ManagerVerbs: m}, "restart", false)
	if exitCode(err) != exitManagerSuspendedStartFailed || !strings.Contains(err.Error(), "suspended") {
		t.Fatalf("%v", err)
	}
	if !slices.Equal(got, []apply.ManagerIntent{apply.ManagerPark, apply.ManagerKeep}) {
		t.Fatalf("intents %v", got)
	}
}

// Through the real EnsureManager, Suspend is one suspend of the record.
func TestManagerSuspendIsOnePark(t *testing.T) {
	m := &mgrVerbs{present: true, phase: agentrt.PhaseRunning}
	d := apply.Deps{ManagerVerbs: m, JailMount: "/lever", ManagerLock: apply.HeldManagerLock, Log: func(string, ...any) {}}
	if err := managerVerb(context.Background(), &config.App{Name: "mgr", Tree: "/tree"}, d, "suspend", false); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(m.calls, []string{"suspend"}) {
		t.Fatalf("calls %v", m.calls)
	}
}

// The page's manager run: only an operator login starts it; the exit codes
// become the proxy's refusals; the run is `lever manager VERB --by chat`.
func TestRemoteManagerVerb(t *testing.T) {
	app := &config.App{Name: "mgr", Tree: t.TempDir()}
	app.Remote.AllowedUsers = []config.RemoteUser{{Login: "op@x"}, {Login: "c@x", Tier: config.TierContact}}
	st := state.State{Dir: t.TempDir()}
	var args [][]string
	code := 0
	old := startManagerRun
	startManagerRun = func(_ context.Context, _ state.State, _ string, a []string) (int, error) {
		args = append(args, a)
		return code, nil
	}
	t.Cleanup(func() { startManagerRun = old })
	run := remoteManagerVerb(app, st, "/cfg/lever.yaml")
	if run == nil {
		t.Fatal("not wired")
	}
	if err := run(context.Background(), "c@x", "suspend", false); !errors.Is(err, remoteproxy.ErrConversationNotAllowed) {
		t.Fatalf("contact: %v", err)
	}
	if err := run(context.Background(), "op@x", "stop", false); err == nil {
		t.Fatal("stop ran")
	}
	if len(args) != 0 {
		t.Fatalf("started for a refusal: %v", args)
	}
	if err := run(context.Background(), "op@x", "restart", true); err != nil {
		t.Fatal(err)
	}
	if a := strings.Join(args[0], " "); !strings.HasPrefix(a, "manager restart --by chat ") || !strings.HasSuffix(a, " --force") {
		t.Fatalf("args %q", a)
	}
	for c, want := range map[int]error{
		exitConversationBusy:            remoteproxy.ErrConversationBusy,
		exitConversationLocked:          remoteproxy.ErrConversationLocked,
		exitConfigChanged:               remoteproxy.ErrConfigChanged,
		exitManagerNoRecord:             remoteproxy.ErrManagerNoRecord,
		exitManagerSuspendedStartFailed: remoteproxy.ErrManagerSuspendedStartFailed,
	} {
		code = c
		if err := run(context.Background(), "op@x", "start", false); !errors.Is(err, want) {
			t.Errorf("exit %d: %v", c, err)
		}
	}
	code = 1
	if err := run(context.Background(), "op@x", "start", false); err == nil || errors.Is(err, remoteproxy.ErrConfigChanged) {
		t.Fatalf("exit 1: %v", err)
	}
}

// configApplied: the config on disk is the one the last bring-up converged
// on; no record, or an edit since, is not.
func TestConfigApplied(t *testing.T) {
	app := &config.App{Name: "mgr", Tree: "/tree"}
	st := state.State{Dir: t.TempDir()}
	if configApplied(app, st) {
		t.Fatal("no record, yet applied")
	}
	// Converged by another lever binary: not applied by this one.
	if err := st.RecordConverge("apply", convergeDigest(app), "v-other", time.Now()); err != nil {
		t.Fatal(err)
	}
	if configApplied(app, st) {
		t.Fatal("another binary's bring-up reads applied")
	}
	// A record with no digest is not applied.
	if err := st.RecordConverge("apply", "", cli.VersionString(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if configApplied(app, st) {
		t.Fatal("a record with no digest reads applied")
	}
	if err := st.RecordConverge("apply", convergeDigest(app), cli.VersionString(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if !configApplied(app, st) {
		t.Fatal("the applied config reads changed")
	}
	app.Manager.ReadOnly = []string{"kb"}
	if configApplied(app, st) {
		t.Fatal("an edit reads applied")
	}
}

// A page run refuses a lever.yaml that was not applied, before the jail is
// brought up: the manager's three runs and its new conversation.
func TestPageRunsRefuseAChangedConfig(t *testing.T) {
	for name, mk := range map[string]func(BackendFactory) *cobra.Command{
		"manager start":    func(bf BackendFactory) *cobra.Command { return newManagerVerbCmd(bf, "start") },
		"manager suspend":  func(bf BackendFactory) *cobra.Command { return newManagerVerbCmd(bf, "suspend") },
		"manager restart":  func(bf BackendFactory) *cobra.Command { return newManagerVerbCmd(bf, "restart") },
		"conversation new": newConversationNewCmd,
	} {
		p := writeTmpConfig(t)
		sb := &stubBackend{}
		c := mk(func(string, string) (backend.Backend, error) { return sb, nil })
		c.SetArgs([]string{"--by", "chat", "--", p})
		c.SetOut(io.Discard)
		c.SetErr(io.Discard)
		err := c.Execute()
		if exitCode(err) != exitConfigChanged || !strings.Contains(err.Error(), "lever apply") {
			t.Errorf("%s: %v", name, err)
		}
		if sb.up {
			t.Errorf("%s: the jail was brought up", name)
		}
		_ = os.RemoveAll(stateFor(p).Dir)
	}
}

// The proxy's AgentInfo has the broker's fields, apart from its network,
// and pageAgentInfo copies every one of them.
func TestPageAgentInfoCopiesEveryField(t *testing.T) {
	bt, pt := reflect.TypeFor[broker.AgentInfo](), reflect.TypeFor[remoteproxy.AgentInfo]()
	var b broker.AgentInfo
	bv := reflect.ValueOf(&b).Elem()
	for i := range bt.NumField() {
		f := bt.Field(i)
		if pf, ok := pt.FieldByName(f.Name); !ok || pf.Type != f.Type {
			t.Fatalf("the proxy's AgentInfo lacks %s %s", f.Name, f.Type)
		}
		// A value that is not the zero one, of each kind the struct holds.
		v := bv.Field(i)
		switch v.Kind() {
		case reflect.String:
			v.SetString("x")
		case reflect.Bool:
			v.SetBool(true)
		case reflect.Pointer:
			v.Set(reflect.New(f.Type.Elem()))
		case reflect.Slice:
			v.Set(reflect.MakeSlice(f.Type, 1, 1))
		case reflect.Struct:
			v.Set(reflect.ValueOf(time.Unix(1, 0)))
		default:
			t.Fatalf("%s: kind %s", f.Name, v.Kind())
		}
	}
	if pt.NumField() != bt.NumField()+1 {
		t.Fatalf("the proxy's AgentInfo has %d fields, the broker's %d and network", pt.NumField(), bt.NumField())
	}
	pv := reflect.ValueOf(pageAgentInfo(b))
	for i := range bt.NumField() {
		if pv.FieldByName(bt.Field(i).Name).IsZero() {
			t.Errorf("pageAgentInfo does not copy %s", bt.Field(i).Name)
		}
	}
	for i := range pt.NumField() {
		if tag := pt.Field(i).Tag.Get("json"); strings.Contains(tag, "_") {
			t.Errorf("the page's %s is %q: camelCase", pt.Field(i).Name, tag)
		}
	}
}

// A run of the page outlives the request for as long as the longest run
// can take: a manager run's wait for the lifecycle lock and its own
// deadline, with a margin.
func TestLifeBudgetCoversTheManagerRuns(t *testing.T) {
	if need := unattendedLockWait["chat"] + conversationNewDeadline + time.Minute; remoteproxy.LifeBudget < need {
		t.Fatalf("LifeBudget %v < %v", remoteproxy.LifeBudget, need)
	}
}
