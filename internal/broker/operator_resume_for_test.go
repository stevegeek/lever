package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
)

// postWake posts the remote chat page's resume: body names the worker and
// the login, which go in the request's For.
func postWake(t *testing.T, b *Broker, body string) *httptest.ResponseRecorder {
	t.Helper()
	var old struct{ Worker, Login string }
	if json.Unmarshal([]byte(body), &old) == nil {
		raw, _ := json.Marshal(WorkerResumeRequest{For: &ResumeFor{Worker: old.Worker, Login: old.Login}})
		body = string(raw)
	}
	req := httptest.NewRequest(http.MethodPost, PathOperatorWorkerResume, strings.NewReader(body))
	rec := httptest.NewRecorder()
	b.OperatorHandler().ServeHTTP(rec, req)
	return rec
}

var wakeSpec = WorkerSpec{Name: "worker", WorkspaceSubdir: "workers/worker", TicketDir: "/run/user/501/lever/tickets/worker"}

// wakeBroker is newTestBroker with the remote logins of lever.yaml: op@x
// an operator, c@x a contact that may reach the worker, c2@x a contact that
// may reach only the manager. A contact's agents: list decides wake.
func wakeBroker(t *testing.T, rt WorkerRuntime) *Broker {
	t.Helper()
	return New(testConfig(t, withManager("test-manager", ""), withRuntime(rt, wakeSpec), func(c *Config) {
		c.Dispatch.Rooms.Operators = []string{"op@x"}
		c.Dispatch.Rooms.Contacts = map[string][]string{"c@x": {"worker"}, "c2@x": {"test-manager"}}
	}))
}

// The tier is read as rooms reads a login, without regard to case: the
// proxy has already required the exact login of allowed_users.
func TestOperatorWakeLoginCase(t *testing.T) {
	rt := &fakeRuntime{agents: map[string][]agentrt.Agent{testInstanceProject: {{Slug: "worker", Phase: "stopped"}}}}
	b := wakeBroker(t, rt)
	if rec := postWake(t, b, `{"worker":"worker","login":"C@X"}`); rec.Code != http.StatusConflict || len(rt.resumed) != 0 {
		t.Fatalf("a contact in another case woke a stopped worker: %d resumed=%d", rec.Code, len(rt.resumed))
	}
	if rec := postWake(t, b, `{"worker":"worker","login":"OP@X"}`); rec.Code != http.StatusOK || len(rt.resumed) != 1 {
		t.Fatalf("the operator in another case: %d %s", rec.Code, rec.Body)
	}
}

// The remote chat page's wake runs the resume verb's path: a fresh ticket,
// the resume, the wait, and an audit line that names the remote login.
func TestOperatorWakeResumesASuspendedWorker(t *testing.T) {
	for _, phase := range []string{"suspended", "stopped"} {
		rt := &fakeRuntime{agents: map[string][]agentrt.Agent{testInstanceProject: {{Slug: "worker", Phase: phase}}}}
		b := wakeBroker(t, rt)
		var buf bytes.Buffer
		b.log = slog.New(slog.NewTextHandler(&buf, nil))
		rec := postWake(t, b, `{"worker":"worker","login":"op@x"}`)
		if rec.Code != http.StatusOK || len(rt.resumed) != 1 {
			t.Fatalf("%s: %d %s resumed=%d", phase, rec.Code, rec.Body.String(), len(rt.resumed))
		}
		if bs := rt.lastStaged(t, "worker"); bs.AgentCN != "worker" {
			t.Fatalf("%s: no fresh ticket staged", phase)
		}
		if !strings.Contains(buf.String(), "remote:op@x") || !strings.Contains(buf.String(), "decision=allow") {
			t.Fatalf("%s: audit must name the remote login:\n%s", phase, buf.String())
		}
	}
}

func TestOperatorWakeRefuses(t *testing.T) {
	asleep := []agentrt.Agent{{Slug: "worker", Phase: "suspended"}}
	for name, tc := range map[string]struct {
		agents []agentrt.Agent
		body   string
		code   int
	}{
		"manager":   {asleep, `{"worker":"test-manager","login":"c@x"}`, http.StatusForbidden},
		"unknown":   {asleep, `{"worker":"zz","login":"c@x"}`, http.StatusForbidden},
		"empty":     {asleep, `{"login":"c@x"}`, http.StatusForbidden},
		"error":     {[]agentrt.Agent{{Slug: "worker", Phase: "error"}}, `{"worker":"worker","login":"c@x"}`, http.StatusConflict},
		"starting":  {[]agentrt.Agent{{Slug: "worker", Phase: "starting"}}, `{"worker":"worker","login":"c@x"}`, http.StatusConflict},
		"resumed":   {[]agentrt.Agent{{Slug: "worker", Phase: "resumed"}}, `{"worker":"worker","login":"c@x"}`, http.StatusConflict},
		"no record": {nil, `{"worker":"worker","login":"c@x"}`, http.StatusConflict},
		"bad body":  {nil, `{`, http.StatusBadRequest},
		// The broker reads the tier from lever.yaml: a login it does not
		// know, an empty one, and a contact that shares no room with the
		// worker are refused whatever the worker's state.
		"unknown login":     {asleep, `{"worker":"worker","login":"stranger@x"}`, http.StatusForbidden},
		"no login":          {asleep, `{"worker":"worker"}`, http.StatusForbidden},
		"another case":      {asleep, `{"worker":"worker","login":"C2@X "}`, http.StatusForbidden},
		"contact, no room":  {asleep, `{"worker":"worker","login":"c2@x"}`, http.StatusForbidden},
		"operator, manager": {asleep, `{"worker":"test-manager","login":"op@x"}`, http.StatusForbidden},
	} {
		rt := &fakeRuntime{agents: map[string][]agentrt.Agent{testInstanceProject: tc.agents}}
		b := wakeBroker(t, rt)
		rec := postWake(t, b, tc.body)
		if rec.Code != tc.code || len(rt.resumed) != 0 || len(rt.staged) != 0 {
			t.Errorf("%s: %d (want %d) resumed=%d staged=%d", name, rec.Code, tc.code, len(rt.resumed), len(rt.staged))
		}
	}
	// The manager's agent name is refused as well: only a declared worker wakes.
	rt := &fakeRuntime{agents: map[string][]agentrt.Agent{testInstanceProject: {{Slug: "appname", Phase: "suspended"}}}}
	b := New(testConfig(t, withManager("test-manager", "appname"), withRuntime(rt, wakeSpec), func(c *Config) {
		c.Dispatch.Rooms.Operators = []string{"op@x"}
	}))
	if rec := postWake(t, b, `{"worker":"appname","login":"op@x"}`); rec.Code != http.StatusForbidden || len(rt.resumed) != 0 {
		t.Errorf("manager slug: %d resumed=%d", rec.Code, len(rt.resumed))
	}
}

// A login is caller text: the audit keeps it to one bounded token.
func TestOperatorWakeBoundsTheLogin(t *testing.T) {
	if got := boundedLogin("a b\nc\x00" + strings.Repeat("x", 300)); len(got) != 120 || strings.ContainsAny(got, " \n\x00") {
		t.Fatalf("%q", got)
	}
}

// The old wake route is gone from every listener.
func TestOperatorWakeRouteIsGone(t *testing.T) {
	rt := &fakeRuntime{agents: map[string][]agentrt.Agent{testInstanceProject: {{Slug: "worker", Phase: "suspended"}}}}
	b := newTestBroker(t, rt, wakeSpec)
	for name, h := range map[string]http.Handler{"operator": b.OperatorHandler(), "admin": b.AdminHandler(), "jail": b.JailHandler()} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/operator/wake", strings.NewReader(`{"worker":"worker","login":"c@x","tier":"operator"}`)))
		if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s handler answers /operator/wake: %d", name, rec.Code)
		}
	}
	if len(rt.resumed) != 0 {
		t.Fatal("resumed through the removed route")
	}
}

// A request For a login is narrow even when the login is empty: the For
// object, not its contents, selects the remote rules, and an empty login
// has no tier, so it is refused. Naming the worker both ways is refused.
func TestOperatorResumeForAnEmptyLoginIsStillNarrow(t *testing.T) {
	rt := &fakeRuntime{agents: map[string][]agentrt.Agent{testInstanceProject: {{Slug: "worker", Phase: "stopped"}}}}
	b := wakeBroker(t, rt)
	rec := callOperator(t, b, http.MethodPost, PathOperatorWorkerResume, `{"for":{"worker":"worker"}}`)
	if rec.Code != http.StatusForbidden || rec.Header().Get(ReasonHeader) != ReasonNotAWorker || len(rt.resumed) != 0 {
		t.Fatalf("%d %q resumed=%v", rec.Code, rec.Header().Get(ReasonHeader), rt.resumed)
	}
	rec = callOperator(t, b, http.MethodPost, PathOperatorWorkerResume, `{"worker":"worker","for":{"worker":"worker","login":"op@x"}}`)
	if rec.Code != http.StatusBadRequest || len(rt.resumed) != 0 {
		t.Fatalf("both: %d resumed=%v", rec.Code, rt.resumed)
	}
	// A broker that predates For decodes the chat page's request with no
	// worker, which every resume refuses.
	var older struct{ Worker string }
	raw, _ := json.Marshal(WorkerResumeRequest{For: &ResumeFor{Worker: "worker", Login: "c@x"}})
	if json.Unmarshal(raw, &older) != nil || older.Worker != "" {
		t.Fatalf("the chat page's request names a worker at the top: %s", raw)
	}
	// Without For the operator's own resume takes the stopped record.
	if rec := callOperator(t, b, http.MethodPost, PathOperatorWorkerResume, `{"worker":"worker"}`); rec.Code != http.StatusOK || len(rt.resumed) != 1 {
		t.Fatalf("operator: %d %s", rec.Code, rec.Body)
	}
}

// slowResumeRuntime is fakeRuntime made safe for concurrent calls, with a
// resume that takes until gate closes. While a resume is under way the
// hub still reports the record suspended, as the real one does.
type slowResumeRuntime struct {
	*fakeRuntime
	mu        sync.Mutex
	resuming  bool
	gate      chan struct{}
	entered   chan struct{}
	enterOnce sync.Once
}

func (s *slowResumeRuntime) List(ctx context.Context, project string) ([]agentrt.Agent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.resuming {
		return []agentrt.Agent{{Slug: "worker", Phase: "suspended"}}, nil
	}
	return s.fakeRuntime.List(ctx, project)
}

func (s *slowResumeRuntime) Resume(ctx context.Context, worker, project string) error {
	s.mu.Lock()
	s.resuming = true
	err := s.fakeRuntime.Resume(ctx, worker, project)
	s.mu.Unlock()
	s.enterOnce.Do(func() { close(s.entered) })
	<-s.gate
	s.mu.Lock()
	s.resuming = false
	s.mu.Unlock()
	return err
}

func (s *slowResumeRuntime) StageWorkerTicket(ctx context.Context, worker string, payload []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fakeRuntime.StageWorkerTicket(ctx, worker, payload)
}

// The manager's resume verb and a remote wake of the same worker at once:
// one resume, and neither caller fails. Without a per-worker lock both read
// "suspended" and both resume; the second resume fails on a live record.
func TestResumeAndWakeOfOneWorkerDoNotRace(t *testing.T) {
	rt := &slowResumeRuntime{fakeRuntime: &fakeRuntime{agents: map[string][]agentrt.Agent{testInstanceProject: {{Slug: "worker", Phase: "suspended"}}}},
		gate: make(chan struct{}), entered: make(chan struct{})}
	b := wakeBroker(t, rt)
	waiting := make(chan struct{})
	var waitOnce sync.Once
	b.onWorkerLockWait = func(string) { waitOnce.Do(func() { close(waiting) }) }
	verb := make(chan int, 1)
	go func() { verb <- callWorker(t, b, "/worker/resume", `{"worker":"worker"}`, "test-manager").Code }()
	<-rt.entered
	wake := make(chan *httptest.ResponseRecorder, 1)
	go func() { wake <- postWake(t, b, `{"worker":"worker","login":"c@x"}`) }()
	// The wake is queued on the worker's lock before the first resume ends.
	// (Without the lock it never waits: this times out, and the second
	// resume below shows the race.)
	select {
	case <-waiting:
	case <-time.After(2 * time.Second):
	}
	close(rt.gate)
	if code := <-verb; code != http.StatusOK {
		t.Fatalf("verb: %d", code)
	}
	if rec := <-wake; rec.Code != http.StatusOK {
		t.Fatalf("wake: %d %s", rec.Code, rec.Body)
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if len(rt.resumed) != 1 {
		t.Fatalf("resumed %d times, want once", len(rt.resumed))
	}
}

// A wake that finds the worker running (another resume won the lock) is a
// no-op success: the caller wanted it live, and it is.
func TestOperatorWakeOfARunningWorkerIsANoOp(t *testing.T) {
	rt := &fakeRuntime{agents: map[string][]agentrt.Agent{testInstanceProject: {{Slug: "worker", Phase: "running"}}}}
	b := wakeBroker(t, rt)
	if rec := postWake(t, b, `{"worker":"worker","login":"c@x"}`); rec.Code != http.StatusOK || len(rt.resumed) != 0 || len(rt.staged) != 0 {
		t.Fatalf("%d resumed=%d staged=%d", rec.Code, len(rt.resumed), len(rt.staged))
	}
}

// A revoked worker is not woken: its identity is withdrawn, and a wake
// would stage it a fresh ticket.
func TestOperatorWakeRefusesARevokedWorker(t *testing.T) {
	rt := &fakeRuntime{agents: map[string][]agentrt.Agent{testInstanceProject: {{Slug: "worker", Phase: "suspended"}}}}
	b := wakeBroker(t, rt)
	b.Revoke("worker")
	var buf bytes.Buffer
	b.log = slog.New(slog.NewTextHandler(&buf, nil))
	rec := postWake(t, b, `{"worker":"worker","login":"c@x"}`)
	if rec.Code != http.StatusForbidden || strings.TrimSpace(rec.Body.String()) != "revoked" || len(rt.resumed) != 0 || len(rt.staged) != 0 {
		t.Fatalf("%d %q resumed=%d staged=%d", rec.Code, rec.Body, len(rt.resumed), len(rt.staged))
	}
	if !strings.Contains(buf.String(), "decision=deny") || !strings.Contains(buf.String(), "revoked") {
		t.Fatalf("audit:\n%s", buf.String())
	}
}

// A contact wakes only a suspended worker: stopped is the operator's own
// decision. The operator's login may wake either. The tier is the broker's
// own reading of lever.yaml: a tier the request carries counts for nothing.
func TestOperatorWakeStoppedOnlyForTheOperator(t *testing.T) {
	for _, tc := range []struct {
		phase, body string
		code        int
	}{
		{"stopped", `{"for":{"worker":"worker","login":"c@x"}}`, http.StatusConflict},
		{"stopped", `{"for":{"worker":"worker","login":"c@x","tier":"operator"}}`, http.StatusConflict},
		{"stopped", `{"for":{"worker":"worker","login":"op@x"}}`, http.StatusOK},
		{"suspended", `{"for":{"worker":"worker","login":"c@x"}}`, http.StatusOK},
		{"suspended", `{"for":{"worker":"worker","login":"op@x"}}`, http.StatusOK},
		{"suspended", `{"for":{"worker":"worker","login":"stranger@x","tier":"operator"}}`, http.StatusForbidden},
	} {
		rt := &fakeRuntime{agents: map[string][]agentrt.Agent{testInstanceProject: {{Slug: "worker", Phase: tc.phase}}}}
		b := wakeBroker(t, rt)
		rec := callOperator(t, b, http.MethodPost, PathOperatorWorkerResume, tc.body)
		if rec.Code != tc.code || (tc.code == http.StatusOK) != (len(rt.resumed) == 1) {
			t.Errorf("%s %s: %d %s resumed=%d", tc.phase, tc.body, rec.Code, rec.Body, len(rt.resumed))
		}
	}
}
