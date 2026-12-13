package broker

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/convbackup"
	"github.com/stevegeek/lever/internal/rooms"
	"github.com/stevegeek/lever/internal/usageledger"
	"github.com/stevegeek/lever/internal/workersession"
)

// pagePaths are the routes each page verb comes on.
var pagePaths = map[string]string{
	PageStart:           PathOperatorWorkerStart,
	PageSuspend:         PathOperatorWorkerSuspend,
	PageStop:            PathOperatorWorkerStop,
	PageRestart:         PathOperatorWorkerRestart,
	PageNewConversation: PathOperatorWorkerSessionSwitch,
}

func pageCall(t *testing.T, b *Broker, verb, body string) *httpRecorder {
	t.Helper()
	rec := callOperator(t, b, http.MethodPost, pagePaths[verb], body)
	return &httpRecorder{rec.Code, rec.Header().Get(ReasonHeader), rec.Body.String()}
}

// countSessions counts the fresh starts recorded (BeginSession) and the
// records committed.
func countSessions(b *Broker) *[2]int {
	var n [2]int
	b.beginSession = func(string) func() error {
		n[0]++
		return func() error { n[1]++; return nil }
	}
	return &n
}

// untouched reports whether the runtime was asked nothing that changes.
func untouched(rt phaseRuntime) bool {
	return len(rt.suspend) == 0 && len(rt.stopped) == 0 && len(rt.resumed) == 0 && len(rt.started) == 0 && len(rt.purged) == 0
}

// Every page verb is the operator's: a contact, a login lever.yaml does
// not know, an empty login, the manager, an unknown agent get the same
// 403, and a body with anything but the worker and the login is refused.
// None reaches the runtime.
func TestPageVerbRefusals(t *testing.T) {
	for verb := range pagePaths {
		t.Run(verb, func(t *testing.T) {
			b, rt, _, _, _ := sessionsBroker(t, agentrt.PhaseRunning, nil)
			for _, body := range []string{
				`{"worker":"worker","login":"c@x"}`,
				`{"worker":"worker","login":"nobody@x"}`,
				`{"worker":"worker","login":""}`,
				`{"worker":"appname","login":"op@x"}`,
				`{"worker":"test-manager","login":"op@x"}`,
				`{"worker":"ghost","login":"op@x"}`,
			} {
				if r := pageCall(t, b, verb, body); r.code != http.StatusForbidden || r.reason != ReasonNotAWorker || r.body != "not a worker\n" {
					t.Errorf("%s: %+v", body, r)
				}
			}
			for _, body := range []string{
				`{"worker":"worker","login":"op@x","task":"rm -rf"}`,
				`{"worker":"worker","login":"op@x","session":"default"}`,
				`{"worker":"worker","login":"op@x"}{}`,
				`{"worker":"worker","login":7}`,
				`{"worker":"worker","LOGIN":"op@x","x":1}`,
				`{"worker":"worker"}{"login":"op@x"}`,
				`{"worker":"worker","login":"op@x"`,
			} {
				if r := pageCall(t, b, verb, body); r.code != http.StatusBadRequest {
					t.Errorf("%s: %+v", body, r)
				}
			}
			if !untouched(rt) {
				t.Fatalf("a refused call reached the runtime: suspend %v stop %v resume %v", rt.suspend, rt.stopped, rt.resumed)
			}
		})
	}
}

// Restart suspends, waits for the container to be gone and resumes: one
// suspend and one resume, never a stop, a new session, a purge or a
// recorded fresh start. The home is not touched.
func TestPageRestartKeepsTheConversation(t *testing.T) {
	b, rt, home, _, _ := sessionsBroker(t, agentrt.PhaseRunning, nil)
	home.transcript = "{\"conv\":\"kept\"}\n"
	n := countSessions(b)
	if r := pageCall(t, b, PageRestart, `{"worker":"worker","login":"op@x"}`); r.code != http.StatusOK {
		t.Fatalf("%+v", r)
	}
	if len(rt.suspend) != 1 || len(rt.resumed) != 1 || len(rt.resumeTasks) != 0 || len(rt.stopped) != 0 || len(rt.purged) != 0 || len(rt.started) != 0 {
		t.Fatalf("suspend %v resume %v tasks %v stop %v purge %v start %d", rt.suspend, rt.resumed, rt.resumeTasks, rt.stopped, rt.purged, len(rt.started))
	}
	if n[0] != 0 || home.captures != 0 || home.replaces != 0 || home.transcript != "{\"conv\":\"kept\"}\n" {
		t.Fatalf("restart touched the session: begins %d captures %d replaces %d", n[0], home.captures, home.replaces)
	}
	// The host's own call (no login) restarts the same way.
	if r := pageCall(t, b, PageRestart, `{"worker":"worker"}`); r.code != http.StatusOK || len(rt.suspend) != 2 || len(rt.stopped) != 0 {
		t.Fatalf("host restart: %+v", r)
	}
}

// A worker that is not running, or has no record, is not restarted.
func TestPageRestartRefusesAWorkerNotRunning(t *testing.T) {
	for _, phase := range []string{agentrt.PhaseSuspended, agentrt.PhaseStopped} {
		b, rt, _, _, _ := sessionsBroker(t, phase, nil)
		if r := pageCall(t, b, PageRestart, `{"worker":"worker","login":"op@x"}`); r.code != http.StatusConflict || r.reason != ReasonNotRunning || !untouched(rt) {
			t.Fatalf("%s: %+v", phase, r)
		}
	}
	b, rt, _, _, _ := sessionsBroker(t, agentrt.PhaseRunning, nil)
	rt.mu.Lock()
	rt.agents[testInstanceProject] = nil
	rt.mu.Unlock()
	if r := pageCall(t, b, PageRestart, `{"worker":"worker","login":"op@x"}`); r.code != http.StatusNotFound || r.reason != ReasonNoRecord || !untouched(rt) {
		t.Fatalf("no record: %+v", r)
	}
}

// New conversation saves the session the worker is on to the host's store
// before the home is emptied, then starts a new one named web-<time> on its
// task, and records that fresh start (the contact fence).
func TestPageNewConversationSavesThenRecords(t *testing.T) {
	b, rt, home, store, _ := sessionsBroker(t, agentrt.PhaseRunning, nil)
	b.clock = func() time.Time { return time.Date(2026, 12, 13, 15, 4, 5, 0, time.UTC) }
	home.transcript = "{\"conv\":\"old\"}\n"
	n := countSessions(b)
	if r := pageCall(t, b, PageNewConversation, `{"worker":"worker","login":"op@x"}`); r.code != http.StatusOK {
		t.Fatalf("%+v", r)
	}
	if has, _ := store.Has("worker", workersession.DefaultSession); !has {
		t.Fatal("the old conversation was not saved")
	}
	if a, _ := store.Active("worker"); a != "web-20261213-150405" {
		t.Fatalf("active %q", a)
	}
	if home.transcript != "" || len(rt.stopped) != 1 || len(rt.resumeTasks) != 1 || rt.resumeTasks[0] != "start task" {
		t.Fatalf("home %q stop %v tasks %q", home.transcript, rt.stopped, rt.resumeTasks)
	}
	if n[0] != 1 || n[1] != 1 {
		t.Fatalf("the fresh start was not recorded: %v", *n)
	}
	// The same second again: a stored name is never installed, the next
	// name is used.
	home.transcript = "{\"conv\":\"web\"}\n"
	b.clock = func() time.Time { return time.Date(2026, 12, 13, 15, 4, 5, 0, time.UTC) }
	if _, err := store.Save("worker", "web-20261213-150405", strings.NewReader(string(tarGzT(map[string]string{"-workspace/s.jsonl": "x\n"}))), convbackup.Meta{Created: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if r := pageCall(t, b, PageNewConversation, `{"worker":"worker","login":"op@x"}`); r.code != http.StatusOK {
		t.Fatalf("again: %+v", r)
	}
	if a, _ := store.Active("worker"); a != "web-20261213-150405-2" {
		t.Fatalf("active %q", a)
	}
}

// When the session cannot be saved, the switch refuses: the home keeps the
// conversation, no new session starts and nothing is recorded. With
// sessions off it refuses before the worker is touched.
func TestPageNewConversationRefusedChangesNothing(t *testing.T) {
	b, rt, home, store, _ := sessionsBroker(t, agentrt.PhaseRunning, func() (int, int64, time.Duration) { return 500, 16, time.Hour })
	home.transcript = strings.Repeat("{\"conv\":\"big\"}\n", 100)
	n := countSessions(b)
	r := pageCall(t, b, PageNewConversation, `{"worker":"worker","login":"op@x"}`)
	if r.code != http.StatusConflict || r.reason != ReasonSessionTooLarge {
		t.Fatalf("%+v", r)
	}
	if home.replaces != 0 || !strings.Contains(home.transcript, "big") || len(rt.stopped) != 0 || len(rt.resumed) != 0 || n[0] != 0 {
		t.Fatalf("a refused switch changed something: replaces %d stop %v resume %v begins %d", home.replaces, rt.stopped, rt.resumed, n[0])
	}
	if list, _ := store.List("worker"); slices.ContainsFunc(list, func(i workersession.Info) bool { return !i.Active }) {
		t.Fatalf("a session was stored: %+v", list)
	}

	b, rt, _, _, _ = sessionsBroker(t, agentrt.PhaseRunning, nil)
	b.sessions = nil
	if r := pageCall(t, b, PageNewConversation, `{"worker":"worker","login":"op@x"}`); r.code != http.StatusConflict || r.reason != ReasonSessionsOff || !untouched(rt) {
		t.Fatalf("sessions off: %+v", r)
	}
}

// Start: a suspended worker is resumed on its conversation and nothing is
// recorded; a stopped one takes the new conversation's path (saved, then
// recorded); a running one is refused.
func TestPageStart(t *testing.T) {
	b, rt, home, _, _ := sessionsBroker(t, agentrt.PhaseSuspended, nil)
	home.transcript = "{\"conv\":\"kept\"}\n"
	n := countSessions(b)
	if r := pageCall(t, b, PageStart, `{"worker":"worker","login":"op@x"}`); r.code != http.StatusOK {
		t.Fatalf("suspended: %+v", r)
	}
	if len(rt.resumed) != 1 || len(rt.resumeTasks) != 0 || len(rt.stopped) != 0 || n[0] != 0 || home.captures != 0 {
		t.Fatalf("suspended: resume %v tasks %v stop %v begins %d", rt.resumed, rt.resumeTasks, rt.stopped, n[0])
	}

	b, rt, home, store, _ := sessionsBroker(t, agentrt.PhaseStopped, nil)
	home.transcript = "{\"conv\":\"left by the stop\"}\n"
	n = countSessions(b)
	if r := pageCall(t, b, PageStart, `{"worker":"worker","login":"op@x"}`); r.code != http.StatusOK {
		t.Fatalf("stopped: %+v", r)
	}
	if has, _ := store.Has("worker", workersession.DefaultSession); !has || home.transcript != "" || n[1] != 1 || len(rt.resumeTasks) != 1 {
		t.Fatalf("stopped: saved %v home %q records %v tasks %v", has, home.transcript, *n, rt.resumeTasks)
	}
	if a, _ := store.Active("worker"); !strings.HasPrefix(a, "web-") {
		t.Fatalf("active %q", a)
	}

	b, rt, _, _, _ = sessionsBroker(t, agentrt.PhaseRunning, nil)
	if r := pageCall(t, b, PageStart, `{"worker":"worker","login":"op@x"}`); r.code != http.StatusConflict || r.reason != ReasonNotAsleep || !untouched(rt) {
		t.Fatalf("running: %+v", r)
	}
}

// Suspend and stop are the operator's verbs as they are on the host.
func TestPageSuspendAndStop(t *testing.T) {
	b, rt, _, _, _ := sessionsBroker(t, agentrt.PhaseRunning, nil)
	if r := pageCall(t, b, PageSuspend, `{"worker":"worker","login":"op@x"}`); r.code != http.StatusOK || len(rt.suspend) != 1 || len(rt.stopped) != 0 {
		t.Fatalf("suspend: %+v", r)
	}
	if r := pageCall(t, b, PageStop, `{"worker":"worker","login":"op@x"}`); r.code != http.StatusOK || len(rt.stopped) != 1 {
		t.Fatalf("stop: %+v", r)
	}
}

// A page verb that changed the agent writes a system line into each room
// it is in, with the person's handle and never the login; a refused one
// writes none.
func TestPageVerbSystemLine(t *testing.T) {
	b, _, _, _, _ := sessionsBroker(t, agentrt.PhaseRunning, nil)
	room := b.roomID(rooms.DM("worker", "c@x"))
	f := chatOf(t, b)
	if r := pageCall(t, b, PageSuspend, `{"worker":"worker","login":"op@x"}`); r.code != http.StatusOK {
		t.Fatalf("%+v", r)
	}
	msgs := f.all(t, room)
	if len(msgs) != 1 || msgs[0].Kind != "system" || msgs[0].Text != "worker was suspended by an operator" {
		t.Fatalf("%+v", msgs)
	}
	tbl, err := rooms.New(rooms.Config{Manager: "appname", Workers: []string{"worker"}, Operators: []string{"op@x"},
		Contacts: map[string][]string{"c@x": {"worker"}}, Handles: map[string]string{"op@x": "op"}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	b.rooms = tbl
	if r := pageCall(t, b, PageStop, `{"worker":"worker","login":"op@x"}`); r.code != http.StatusOK {
		t.Fatalf("%+v", r)
	}
	if r := pageCall(t, b, PageRestart, `{"worker":"worker","login":"op@x"}`); r.code != http.StatusConflict {
		t.Fatalf("refused restart: %+v", r)
	}
	msgs = f.all(t, room)
	if len(msgs) != 2 || msgs[1].Text != "worker was stopped by op" {
		t.Fatalf("%+v", msgs)
	}
	for _, m := range msgs {
		if strings.Contains(m.Text, "op@x") {
			t.Fatalf("a login in a system line: %q", m.Text)
		}
	}
	for verb, want := range map[string]string{
		PageStart: "w was started by op", PageRestart: "w was restarted by op",
		PageNewConversation: "w started a new conversation (op)",
	} {
		if got := lifecycleText("w", verb, "op"); got != want {
			t.Errorf("%s: %q", verb, got)
		}
	}
}

// Info is the operator's: one 403 for a contact, an unknown login and an
// unknown agent. The usage values come from the ledger, and are left out
// without one.
func TestOperatorAgentsInfo(t *testing.T) {
	b, rt, _, _, _ := sessionsBroker(t, agentrt.PhaseRunning, nil)
	rt.mu.Lock()
	rt.agents[testInstanceProject] = []agentrt.Agent{{Slug: "worker", Phase: "running", Activity: "working", ContainerStatus: "Up 1 minute", StartedAt: time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)}}
	rt.mu.Unlock()
	get := func(q string) (int, AgentInfo, string) {
		rec := callOperator(t, b, http.MethodGet, PathOperatorAgentsInfo+"?"+q, "")
		var info AgentInfo
		_ = json.Unmarshal(rec.Body.Bytes(), &info)
		return rec.Code, info, rec.Body.String()
	}
	for _, q := range []string{"login=c@x&agent=worker", "login=nobody@x&agent=worker", "agent=worker", "login=op@x&agent=ghost", "login=op@x"} {
		if code, _, body := get(q); code != http.StatusForbidden || strings.Contains(body, "running") {
			t.Errorf("%s: %d %s", q, code, body)
		}
	}
	code, info, body := get("login=op@x&agent=worker")
	if code != http.StatusOK || info.Role != "worker" || info.State != "running" || info.Activity != "working" || info.UpSince.IsZero() ||
		info.Folder != "workers/worker" || !info.FolderWritable || info.ContextTokens != nil || info.TodayTokens != nil ||
		!slices.Contains(info.Rooms, "manager room") {
		t.Fatalf("%d %s", code, body)
	}
	if strings.Contains(body, "c@x") {
		t.Fatalf("a login in the info: %s", body)
	}

	// With a usage ledger.
	dir := filepath.Join(t.TempDir(), "usage")
	l, err := usageledger.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, r := range []usageledger.Record{
		{At: now.Add(-2 * time.Second), Agent: "worker", Status: 200, Complete: true, Input: 10, CacheRead: 1000, Output: 5},
		{At: now.Add(-time.Second), Agent: "worker", Status: 200, Complete: true, Input: 20, CacheRead: 2000, CacheWrite: 30, Output: 7},
		{At: now.Add(-time.Second), Agent: "worker", Status: 529},
		{At: now, Agent: "other", Status: 200, Complete: true, Input: 99999},
	} {
		if err := l.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	b.usage = &usageMeter{ledger: l}
	_, info, body = get("login=op@x&agent=worker")
	if info.ContextTokens == nil || *info.ContextTokens != 2050 || info.TodayTokens == nil || *info.TodayTokens != 10+1000+5+20+2000+30+7 {
		t.Fatalf("usage: %s", body)
	}

	// The manager's info has its role; agent-written text is cleaned.
	_, info, _ = get("login=op@x&agent=appname")
	if info.Role != "manager" {
		t.Fatalf("manager: %+v", info)
	}
	if got := cleanDoing("fixing\x1b[31m the‮\n\tbuild  " + strings.Repeat("x", 300)); got != "fixing[31m the build "+strings.Repeat("x", 200-len("fixing[31m the build ")) {
		t.Fatalf("cleanDoing: %q", got)
	}
}

// With sessions off there is nothing to save to: Start on a stopped worker
// resumes it as the host's start does.
func TestPageStartStoppedSessionsOff(t *testing.T) {
	b, rt, _, _, _ := sessionsBroker(t, agentrt.PhaseStopped, nil)
	b.sessions = nil
	if r := pageCall(t, b, PageStart, `{"worker":"worker","login":"op@x"}`); r.code != http.StatusOK || len(rt.resumed) != 1 {
		t.Fatalf("%+v resumed %v", r, rt.resumed)
	}
}

// The generated name never equals the session the worker is on, which is
// not stored until it is left.
func TestWebSessionNameSkipsTheActiveSession(t *testing.T) {
	b, _, _, store, _ := sessionsBroker(t, agentrt.PhaseRunning, nil)
	b.clock = func() time.Time { return time.Date(2026, 12, 13, 15, 4, 5, 0, time.UTC) }
	if err := store.SetActive("worker", "web-20261213-150405", time.Now()); err != nil {
		t.Fatal(err)
	}
	if name, err := b.webSessionName("worker"); err != nil || name != "web-20261213-150405-2" {
		t.Fatalf("%q %v", name, err)
	}
}
