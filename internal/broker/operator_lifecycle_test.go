package broker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/convbackup"
	"github.com/stevegeek/lever/v2/internal/msgstore"
	"github.com/stevegeek/lever/v2/internal/rooms"
	"github.com/stevegeek/lever/v2/internal/sentledger"
	"github.com/stevegeek/lever/v2/internal/usageledger"
	"github.com/stevegeek/lever/v2/internal/workersession"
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
	settle(b) // the first call's system line reads the clock in the background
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
	b, rt, home, store, _ := sessionsBroker(t, agentrt.PhaseRunning, func() workersession.Limits {
		return workersession.Limits{MaxSessions: 500, MaxSize: 16, MaxTotal: 20 << 30, Expiry: time.Hour}
	})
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
	if r := pageCall(t, b, PageStart, `{"worker":"worker","login":"op@x","new_conversation":true}`); r.code != http.StatusOK {
		t.Fatalf("stopped: %+v", r)
	}
	if has, _ := store.Has("worker", workersession.DefaultSession); !has || home.transcript != "" || n[1] != 1 || len(rt.resumeTasks) != 1 {
		t.Fatalf("stopped: saved %v home %q records %v tasks %v", has, home.transcript, *n, rt.resumeTasks)
	}
	if a, _ := store.Active("worker"); !strings.HasPrefix(a, "web-") {
		t.Fatalf("active %q", a)
	}

	b, rt, _, _, _ = sessionsBroker(t, agentrt.PhaseRunning, nil)
	if r := pageCall(t, b, PageStart, `{"worker":"worker","login":"op@x"}`); r.code != http.StatusConflict || r.reason != ReasonAlreadyRunning || !untouched(rt) {
		t.Fatalf("running: %+v", r)
	}
}

// Start's path is the proxy's choice (new_conversation, from the state it
// read): when the broker's read disagrees, the start is refused
// phase-changed with nothing changed and no line, never silently the
// other verb. new_conversation on any other verb is a bad request.
func TestPageStartPathChosenByTheProxy(t *testing.T) {
	for _, tc := range []struct {
		phase string
		body  string
	}{
		{agentrt.PhaseStopped, `{"worker":"worker","login":"op@x"}`},
		{agentrt.PhaseSuspended, `{"worker":"worker","login":"op@x","new_conversation":true}`},
		{agentrt.PhaseRunning, `{"worker":"worker","login":"op@x","new_conversation":true}`},
	} {
		b, rt, home, _, _ := sessionsBroker(t, tc.phase, nil)
		home.transcript = "{\"conv\":\"kept\"}\n"
		f := chatOf(t, b)
		n := countSessions(b)
		r := pageCall(t, b, PageStart, tc.body)
		if r.code != http.StatusConflict || r.reason != ReasonPhaseChanged {
			t.Fatalf("%s %s: %+v", tc.phase, tc.body, r)
		}
		if !untouched(rt) || home.captures != 0 || n[0] != 0 {
			t.Fatalf("%s: changed", tc.phase)
		}
		settle(b)
		if msgs := f.all(t, b.roomID(rooms.DirectKey("worker", "c@x"))); len(msgs) != 0 {
			t.Fatalf("%s: a line for a refused start: %+v", tc.phase, msgs)
		}
	}
	b, rt, _, _, _ := sessionsBroker(t, agentrt.PhaseRunning, nil)
	for _, verb := range []string{PageSuspend, PageStop, PageRestart, PageNewConversation} {
		if r := pageCall(t, b, verb, `{"worker":"worker","login":"op@x","new_conversation":true}`); r.code != http.StatusBadRequest {
			t.Errorf("%s with new_conversation: %+v", verb, r)
		}
	}
	if !untouched(rt) {
		t.Fatal("a bad request reached the runtime")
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

// Suspend of a suspended or stopped agent, and Stop of a stopped one,
// answer already-halted, change nothing and post no line. A suspended
// agent can still be stopped. The host's own calls keep their no-op.
func TestPageHaltAlreadyHalted(t *testing.T) {
	for _, tc := range []struct{ phase, verb string }{
		{agentrt.PhaseSuspended, PageSuspend}, {agentrt.PhaseStopped, PageSuspend}, {agentrt.PhaseStopped, PageStop},
	} {
		b, rt, _, _, _ := sessionsBroker(t, tc.phase, nil)
		f := chatOf(t, b)
		r := pageCall(t, b, tc.verb, `{"worker":"worker","login":"op@x"}`)
		if r.code != http.StatusConflict || r.reason != ReasonAlreadyHalted || !untouched(rt) {
			t.Fatalf("%s on %s: %+v", tc.verb, tc.phase, r)
		}
		settle(b)
		if msgs := f.all(t, b.roomID(rooms.DirectKey("worker", "c@x"))); len(msgs) != 0 {
			t.Fatalf("%s on %s: a line: %+v", tc.verb, tc.phase, msgs)
		}
		if r := pageCall(t, b, tc.verb, `{"worker":"worker"}`); r.code != http.StatusOK {
			t.Fatalf("host %s on %s: %+v", tc.verb, tc.phase, r)
		}
	}
	b, rt, _, _, _ := sessionsBroker(t, agentrt.PhaseSuspended, nil)
	if r := pageCall(t, b, PageStop, `{"worker":"worker","login":"op@x"}`); r.code != http.StatusOK || len(rt.stopped) != 1 {
		t.Fatalf("stop of a suspended agent: %+v", r)
	}
}

// slowChat holds every post until release closes.
type slowChat struct {
	*fakeChat
	release chan struct{}
}

func (s slowChat) Post(ctx context.Context, m msgstore.Message) (uint64, error) {
	select {
	case <-s.release:
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	return s.fakeChat.Post(ctx, m)
}

// The system line is posted in the background: a chat server that does
// not answer does not hold the verb's answer, and the line lands once it
// does.
func TestPageVerbLineDoesNotHoldTheAnswer(t *testing.T) {
	b, _, _, _, _ := sessionsBroker(t, agentrt.PhaseRunning, nil)
	b.sweepJob.Wait()
	recordSince(t, b, rooms.DirectKey("worker", "c@x"), time.Now().Add(-time.Minute))
	f := chatOf(t, b)
	release := make(chan struct{})
	b.chat = slowChat{fakeChat: f, release: release}
	answered := make(chan *httpRecorder, 1)
	go func() { answered <- pageCall(t, b, PageSuspend, `{"worker":"worker","login":"op@x"}`) }()
	select {
	case r := <-answered:
		if r.code != http.StatusOK {
			t.Fatalf("%+v", r)
		}
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("the answer waited for the chat server")
	}
	close(release)
	settle(b)
	if msgs := f.all(t, b.roomID(rooms.DirectKey("worker", "c@x"))); len(msgs) != 1 || msgs[0].Text != "worker was suspended by an operator" {
		t.Fatalf("%+v", msgs)
	}
}

// The manager's buttons run on the host; the proxy then asks for their
// line. An operator's call writes it into the manager's rooms with the
// person's handle; a contact, an unknown login, a bad verb (stop: the
// manager has none) or a bad body write nothing.
func TestOperatorManagerLine(t *testing.T) {
	f := chatBroker(t)
	room := rooms.DirectKey("assistant", opLogin)
	recordSince(t, f.b, room, time.Now().Add(-time.Minute))
	call := func(body string) int {
		return callOperator(t, f.b, http.MethodPost, PathOperatorManagerLine, body).Code
	}
	for body, want := range map[string]int{
		`{"login":"` + contactLogin + `","verb":"start"}`:  http.StatusForbidden,
		`{"login":"nobody@x","verb":"start"}`:              http.StatusForbidden,
		`{"login":"","verb":"start"}`:                      http.StatusForbidden,
		`{"login":"` + opLogin + `","verb":"stop"}`:        http.StatusBadRequest,
		`{"login":"` + opLogin + `","verb":"start","x":1}`: http.StatusBadRequest,
		`{"login":"` + opLogin + `","verb":"start"}{}`:     http.StatusBadRequest,
	} {
		if got := call(body); got != want {
			t.Errorf("%s: %d, want %d", body, got, want)
		}
	}
	settle(f.b)
	if n := f.roomLen(t, room); n != 0 {
		t.Fatalf("a refused call wrote %d lines", n)
	}
	if got := call(`{"login":"` + opLogin + `","verb":"restart"}`); got != http.StatusOK {
		t.Fatalf("operator: %d", got)
	}
	settle(f.b)
	msgs := f.all(t, room)
	if len(msgs) != 1 || msgs[0].Kind != "system" || !strings.HasPrefix(msgs[0].Text, "assistant was restarted by ") || strings.Contains(msgs[0].Text, opLogin) {
		t.Fatalf("%+v", msgs)
	}
}

// A page verb that changed the agent writes a system line into each room
// it is in, with the person's handle and never the login; a refused one
// writes none.
func TestPageVerbSystemLine(t *testing.T) {
	b, _, _, _, _ := sessionsBroker(t, agentrt.PhaseRunning, nil)
	room := b.roomID(rooms.DirectKey("worker", "c@x"))
	// A system line goes only where the room has its record (lazy).
	recordSince(t, b, rooms.DirectKey("worker", "c@x"), time.Now().Add(-time.Minute))
	f := chatOf(t, b)
	if r := pageCall(t, b, PageSuspend, `{"worker":"worker","login":"op@x"}`); r.code != http.StatusOK {
		t.Fatalf("%+v", r)
	}
	settle(b)
	msgs := f.all(t, room)
	if len(msgs) != 1 || msgs[0].Kind != "system" || msgs[0].Text != "worker was suspended by an operator" {
		t.Fatalf("%+v", msgs)
	}
	setRoomsConfig(t, b, rooms.Config{Manager: "appname", Workers: []string{"worker"}, Operators: []string{"op@x"},
		Contacts: map[string][]string{"c@x": {"worker"}}, Handles: map[string]string{"op@x": "op"}})
	if r := pageCall(t, b, PageStop, `{"worker":"worker","login":"op@x"}`); r.code != http.StatusOK {
		t.Fatalf("%+v", r)
	}
	if r := pageCall(t, b, PageRestart, `{"worker":"worker","login":"op@x"}`); r.code != http.StatusConflict {
		t.Fatalf("refused restart: %+v", r)
	}
	settle(b)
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
	if info.Queued != nil || strings.Contains(body, "queued") {
		t.Fatalf("a queue count with no queue: %s", body)
	}

	// The messages waiting in the agent's disk queue.
	b.queue = newMsgQueue(MessageQueueConfig{Dir: filepath.Join(t.TempDir(), "q")})
	if _, info, body = get("login=op@x&agent=worker"); info.Queued == nil || *info.Queued != 0 {
		t.Fatalf("empty queue: %s", body)
	}
	for _, id := range []string{"00000000000000a1", "00000000000000a2"} {
		if _, err := b.queue.add(context.Background(), queuedMsg{ID: id, Recipient: "worker", Slug: "worker", Sender: "appname", Kind: sentledger.WorkerKind("appname"), Body: "x", QueuedAt: time.Now()}, "appname"); err != nil {
			t.Fatal(err)
		}
	}
	if _, info, body = get("login=op@x&agent=worker"); info.Queued == nil || *info.Queued != 2 {
		t.Fatalf("two queued: %s", body)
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
	if r := pageCall(t, b, PageStart, `{"worker":"worker","login":"op@x","new_conversation":true}`); r.code != http.StatusOK || len(rt.resumed) != 1 {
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

// flipRuntime changes the worker's phase right after the first List: the
// page's Start reads the phase outside the worker's lock, and the agent
// moves before the verb it picked takes the lock.
type flipRuntime struct {
	phaseRuntime
	once       sync.Once
	to, status string
}

func (f *flipRuntime) List(ctx context.Context, project string) ([]agentrt.Agent, error) {
	agents, err := f.phaseRuntime.List(ctx, project)
	f.once.Do(func() { f.set(f.to, f.status) })
	return agents, err
}

// pageCallRaw is pageCall with the whole answer.
func pageCallRaw(t *testing.T, b *Broker, verb, body string) *httptest.ResponseRecorder {
	t.Helper()
	return callOperator(t, b, http.MethodPost, pagePaths[verb], body)
}

// The page's Start picks its verb from a phase read outside the lock, and
// the verb reads it again under the lock: a stopped worker that started
// meanwhile is not switched, and a suspended one that was stopped meanwhile
// is not resumed (which would start a fresh session with nothing saved).
// Both answer 409 phase-changed, change nothing and post no line.
func TestPageStartPhaseChangedMeanwhile(t *testing.T) {
	for _, tc := range []struct{ name, from, to, status, body string }{
		{"stopped, then running", agentrt.PhaseStopped, agentrt.PhaseRunning, "Up 1 second", `{"worker":"worker","login":"op@x","new_conversation":true}`},
		{"suspended, then stopped", agentrt.PhaseSuspended, agentrt.PhaseStopped, stoppedDown, `{"worker":"worker","login":"op@x"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, rt, home, store, _ := sessionsBroker(t, tc.from, nil)
			home.transcript = "{\"conv\":\"kept\"}\n"
			b.runtime = &flipRuntime{phaseRuntime: rt, to: tc.to, status: tc.status}
			f := chatOf(t, b)
			n := countSessions(b)
			r := pageCall(t, b, PageStart, tc.body)
			if r.code != http.StatusConflict || r.reason != ReasonPhaseChanged {
				t.Fatalf("%+v", r)
			}
			if !untouched(rt) || home.captures != 0 || home.replaces != 0 || n[0] != 0 {
				t.Fatalf("changed: suspend %v stop %v resume %v captures %d", rt.suspend, rt.stopped, rt.resumed, home.captures)
			}
			if list, _ := store.List("worker"); slices.ContainsFunc(list, func(i workersession.Info) bool { return !i.Active }) {
				t.Fatalf("a session was stored: %+v", list)
			}
			if msgs := f.all(t, b.roomID(rooms.DirectKey("worker", "c@x"))); len(msgs) != 0 {
				t.Fatalf("a system line for a refused start: %+v", msgs)
			}
		})
	}
}

// A Start that finds the worker already running under the lock answers
// already-running and posts no system line: nothing was started.
func TestPageStartAlreadyRunningUnderTheLock(t *testing.T) {
	b, rt, _, _, _ := sessionsBroker(t, agentrt.PhaseSuspended, nil)
	b.runtime = &flipRuntime{phaseRuntime: rt, to: agentrt.PhaseRunning, status: "Up 1 second"}
	f := chatOf(t, b)
	if r := pageCall(t, b, PageStart, `{"worker":"worker","login":"op@x"}`); r.code != http.StatusConflict || r.reason != ReasonAlreadyRunning || !untouched(rt) {
		t.Fatalf("%+v", r)
	}
	if msgs := f.all(t, b.roomID(rooms.DirectKey("worker", "c@x"))); len(msgs) != 0 {
		t.Fatalf("a system line for a start that did nothing: %+v", msgs)
	}
	// The host's own start keeps its no-op.
	if r := pageCall(t, b, PageStart, `{"worker":"worker"}`); r.code != http.StatusOK || !untouched(rt) {
		t.Fatalf("host start: %+v", r)
	}
}

// Restart asks admission before the suspend: a cap that refuses leaves the
// worker running, untouched, and the refusal is not marked changed.
func TestPageRestartAdmitsBeforeTheSuspend(t *testing.T) {
	b, rt, _, _, _ := sessionsBroker(t, agentrt.PhaseRunning, nil)
	b.maxRunningWorkers = 1
	rt.mu.Lock()
	rt.agents[testInstanceProject] = []agentrt.Agent{
		{Slug: "worker", Phase: agentrt.PhaseRunning, ContainerStatus: "Up 1 minute"},
		{Slug: "other", Phase: agentrt.PhaseRunning, ContainerStatus: "Up 1 minute"},
	}
	rt.mu.Unlock()
	rec := pageCallRaw(t, b, PageRestart, `{"worker":"worker","login":"op@x"}`)
	if rec.Code != http.StatusConflict || rec.Header().Get(ReasonHeader) != ReasonWorkerCap || !untouched(rt) {
		t.Fatalf("%d %s suspend %v", rec.Code, rec.Header().Get(ReasonHeader), rt.suspend)
	}
	if rec.Header().Get(ChangedHeader) != "" {
		t.Fatal("a refusal before the suspend is marked changed")
	}
}

// A refusal after the verb changed the agent is marked: the switch whose
// session cannot be saved after the suspend, and the restart whose worker is
// revoked meanwhile. One before any change is not.
func TestPageRefusalAfterAChangeIsMarked(t *testing.T) {
	b, rt, home, _, _ := sessionsBroker(t, agentrt.PhaseRunning, func() workersession.Limits {
		return workersession.Limits{MaxSessions: 500, MaxSize: 16, MaxTotal: 20 << 30, Expiry: time.Hour}
	})
	home.transcript = strings.Repeat("{\"conv\":\"big\"}\n", 100)
	rec := pageCallRaw(t, b, PageNewConversation, `{"worker":"worker","login":"op@x"}`)
	if rec.Code != http.StatusConflict || rec.Header().Get(ReasonHeader) != ReasonSessionTooLarge || rec.Header().Get(ChangedHeader) != "true" || len(rt.suspend) != 1 {
		t.Fatalf("after the suspend: %d %s %q suspend %v", rec.Code, rec.Header().Get(ReasonHeader), rec.Header().Get(ChangedHeader), rt.suspend)
	}

	b, rt, _, _, _ = sessionsBroker(t, agentrt.PhaseSuspended, nil)
	rec = pageCallRaw(t, b, PageRestart, `{"worker":"worker","login":"op@x"}`)
	if rec.Code != http.StatusConflict || rec.Header().Get(ChangedHeader) != "" || !untouched(rt) {
		t.Fatalf("before any change: %d %q", rec.Code, rec.Header().Get(ChangedHeader))
	}
}

// Every audit line of a page call names the login, the switch's own lines
// included; a failed call ends with a line that has the verb and the
// result word.
func TestPageVerbAuditNamesTheLogin(t *testing.T) {
	b, _, home, _, audit := sessionsBroker(t, agentrt.PhaseRunning, nil)
	home.transcript = "{\"conv\":\"old\"}\n"
	audit.Reset()
	if r := pageCall(t, b, PageNewConversation, `{"worker":"worker","login":"op@x"}`); r.code != http.StatusOK {
		t.Fatalf("%+v", r)
	}
	lines := strings.Split(strings.TrimSpace(audit.String()), "\n")
	switchLines := 0
	for _, l := range lines {
		if !strings.Contains(l, "op=worker") {
			continue
		}
		if !strings.Contains(l, "caller=remote:op@x") {
			t.Errorf("a line without the login: %s", l)
		}
		if strings.Contains(l, "session switch") {
			switchLines++
		}
	}
	if switchLines == 0 {
		t.Fatalf("no line from the switch: %s", audit)
	}

	b, _, _, _, audit = sessionsBroker(t, agentrt.PhaseSuspended, nil)
	audit.Reset()
	if r := pageCall(t, b, PageRestart, `{"worker":"worker","login":"op@x"}`); r.code != http.StatusConflict {
		t.Fatalf("%+v", r)
	}
	if !strings.Contains(audit.String(), `detail="page restart worker: not-running"`) || !strings.Contains(audit.String(), "caller=remote:op@x decision=deny") {
		t.Fatalf("no closing line for the refused call: %s", audit)
	}
}

// Info: the manager's model and folder come from the config, a worker's model
// from its runtime record, a known model gives its context window and an
// unknown one none, and the crashes lever logged for the record are counted.
func TestOperatorAgentsInfoWindowRestartsManager(t *testing.T) {
	b, rt, _, _, _ := sessionsBroker(t, agentrt.PhaseRunning, nil)
	rt.mu.Lock()
	rt.agents[testInstanceProject] = []agentrt.Agent{{Slug: "worker", Phase: "running", ContainerStatus: "Up 1 minute"}}
	rt.mu.Unlock()
	b.managerModel = "claude-opus-5[1m]"
	get := func(agent string) (AgentInfo, string) {
		rec := callOperator(t, b, http.MethodGet, PathOperatorAgentsInfo+"?login=op@x&agent="+agent, "")
		var info AgentInfo
		_ = json.Unmarshal(rec.Body.Bytes(), &info)
		return info, rec.Body.String()
	}
	info, body := get("appname")
	if info.Model != "claude-opus-5[1m]" || info.Folder != "." || !info.FolderWritable || info.ContextWindow == nil || *info.ContextWindow != 1_000_000 {
		t.Fatalf("manager: %s", body)
	}
	if info, body := get("worker"); info.Restarts != nil || strings.Contains(body, "restarts") {
		t.Fatalf("restarts with no event log: %s", body)
	}
	// A worker's model is its record's, not the spec's: a record from before
	// the default model names none, so the page shows no model and no share.
	spec, _ := b.workerSpec("worker")
	spec.Model = "claude-opus-5-6"
	b.workers.put(spec)
	if info, body := get("worker"); info.Model != "" || info.ContextWindow != nil {
		t.Fatalf("old worker record with no model: %s", body)
	}
	rt.mu.Lock()
	rt.models = map[string]string{"worker": "claude-sonnet-4-5"}
	rt.mu.Unlock()
	if info, body := get("worker"); info.Model != "claude-sonnet-4-5" || info.ContextWindow == nil || *info.ContextWindow != 200_000 {
		t.Fatalf("worker record's model: %s", body)
	}
	b.activity = newFakeActivity("worker")
	b.events = newEventLog(t.TempDir())
	for _, e := range []AgentEvent{
		{AgentID: "rec-worker", Agent: "worker", Status: EventError, Source: EventSourceLever, Message: "exited 1"},
		{AgentID: "rec-worker", Agent: "worker", Status: EventError, Source: EventSourceTool, Message: "said so"},
		{AgentID: "rec-worker", Agent: "worker", Status: EventError, Source: EventSourceLever, Message: "exited 137"},
		{AgentID: "rec-old", Agent: "worker", Status: EventError, Source: EventSourceLever, Message: "an older record"},
		{AgentID: "rec-worker", Agent: "worker", Status: EventIdle, Source: EventSourceTool},
	} {
		b.logAgentEvent(e)
	}
	if info, body := get("worker"); info.Restarts == nil || *info.Restarts != 2 {
		t.Fatalf("restarts: %s", body)
	}
	for model, want := range map[string]int64{"opus": 200_000, "claude-sonnet-4-5": 200_000, "haiku": 200_000, "sonnet[1m]": 1_000_000, "claude-opus-5-6": 200_000, "claude-opus-5-5": 200_000, "claude-opus-5-6[1m]": 1_000_000, "claude-opus-5": 200_000, "": 0, "gpt-9": 0, "claude-unknown-1": 0} {
		got := contextWindow(model)
		if want == 0 && got != nil || want != 0 && (got == nil || *got != want) {
			t.Errorf("%q: %v", model, got)
		}
	}
}
