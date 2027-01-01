package broker

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/wire"
)

// fakeActivity is an ActivitySink over records held in memory.
type fakeActivity struct {
	mu       sync.Mutex
	ids      map[string]string
	activity map[string]string
	writes   int
	touches  int
	calls    int
}

func newFakeActivity(names ...string) *fakeActivity {
	f := &fakeActivity{ids: map[string]string{}, activity: map[string]string{}}
	for _, n := range names {
		f.ids[n] = "rec-" + n
	}
	return f
}

func (f *fakeActivity) ReportActivity(agent, activity string, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.touches++
	if f.activity[agent] != activity {
		f.activity[agent] = activity
		f.writes++
	}
	return nil
}

func (f *fakeActivity) Touch(string, time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.touches++
}

func (f *fakeActivity) Record(agent string) (string, string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	id, ok := f.ids[agent]
	return id, f.activity[agent], ok
}

func (f *fakeActivity) snapshot() (writes, touches, calls int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.writes, f.touches, f.calls
}

// statusBroker is the messaging broker with the activity sink and an event
// log wired, its clock at now.
func statusBroker(t *testing.T) (*Broker, *fakeActivity, *bytes.Buffer, *time.Time) {
	t.Helper()
	b, _, buf := newMsgTestBroker(t, true)
	act := newFakeActivity("assistant", "scratch", "worker")
	b.activity = act
	b.events = newEventLog(t.TempDir())
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	b.clock = func() time.Time { return now }
	return b, act, buf, &now
}

func postStatus(t *testing.T, b *Broker, body, cn string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", wire.PathAgentStatus, strings.NewReader(body))
	if cn != "" {
		req.TLS = fakeTLSWithCN(cn)
	}
	rec := httptest.NewRecorder()
	b.JailHandler().ServeHTTP(rec, req)
	return rec
}

func TestNextActivity(t *testing.T) {
	const (
		idle    = agentrt.ActivityIdle
		working = agentrt.ActivityWorking
		waiting = agentrt.ActivityWaitingForInput
		blocked = agentrt.ActivityBlocked
		done    = agentrt.ActivityCompleted
	)
	curs := []string{"", idle, working, waiting, blocked, done}
	ev := func(e string) wire.StatusReport { return wire.StatusReport{Event: e} }
	st := func(s string) wire.StatusReport { return wire.StatusReport{Status: s} }
	// want[i] is the next activity from curs[i].
	rows := []struct {
		in   wire.StatusReport
		want []string
	}{
		{ev("prompt"), []string{working, working, working, working, working, working}},
		{ev("session_start"), []string{idle, idle, idle, idle, idle, idle}},
		{ev("stop"), []string{idle, idle, idle, waiting, blocked, done}},
		{ev("notification"), []string{waiting, waiting, waiting, waiting, blocked, done}},
		{ev("tool"), curs},
		{ev("question"), curs},
		{st("blocked"), []string{blocked, blocked, blocked, blocked, blocked, blocked}},
		{st("ask_user"), []string{waiting, waiting, waiting, waiting, waiting, waiting}},
		{st("task_completed"), []string{done, done, done, done, done, done}},
		{st("idle"), []string{idle, idle, idle, idle, idle, idle}},
	}
	for _, row := range rows {
		for i, cur := range curs {
			next, logged := nextActivity(cur, row.in)
			if next != row.want[i] {
				t.Errorf("%+v from %q: %q, want %q", row.in, cur, next, row.want[i])
			}
			if wantLogged := row.in.Status != "" && next != cur; logged != wantLogged {
				t.Errorf("%+v from %q: logged %v", row.in, cur, logged)
			}
		}
	}
}

func TestAgentStatusRefusals(t *testing.T) {
	b, act, _, _ := statusBroker(t)
	b.Revoke("worker")
	for name, tc := range map[string]struct {
		cn, body string
		code     int
	}{
		"no certificate": {"", `{"event":"stop"}`, 403},
		"revoked":        {"worker", `{"event":"stop"}`, 403},
		"unknown":        {"stranger", `{"event":"stop"}`, 403},
		"both":           {"scratch", `{"event":"stop","status":"idle"}`, 400},
		"neither":        {"scratch", `{}`, 400},
		"unknown event":  {"scratch", `{"event":"crash"}`, 400},
		"unknown status": {"scratch", `{"status":"working"}`, 400},
		"unknown field":  {"scratch", `{"status":"idle","agent":"worker"}`, 400},
		"event message":  {"scratch", `{"event":"stop","message":"x"}`, 400},
		"long message":   {"scratch", `{"status":"idle","message":"` + strings.Repeat("x", 1025) + `"}`, 400},
		"trailing":       {"scratch", `{"status":"idle"}{"status":"blocked"}`, 400},
		"5 KiB":          {"scratch", `{"status":"idle","message":"` + strings.Repeat("x", 5<<10) + `"}`, 413},
	} {
		if rec := postStatus(t, b, tc.body, tc.cn); rec.Code != tc.code {
			t.Errorf("%s: %d, want %d (%s)", name, rec.Code, tc.code, rec.Body.String())
		}
	}
	if _, _, calls := act.snapshot(); calls != 0 {
		t.Fatalf("a refusal reached the store (%d calls)", calls)
	}
}

// The manager's reports update its record, which is named by its slug, not
// its certificate CN, and its report_status is logged like any agent's.
func TestAgentStatusFromTheManager(t *testing.T) {
	b, act, _, _ := statusBroker(t)
	if rec := postStatus(t, b, `{"event":"prompt"}`, "manager"); rec.Code != 204 {
		t.Fatalf("prompt: %d", rec.Code)
	}
	if _, a, _ := act.Record("assistant"); a != agentrt.ActivityWorking {
		t.Fatalf("activity after a prompt = %q", a)
	}
	if rec := postStatus(t, b, `{"status":"task_completed","message":"shipped"}`, "manager"); rec.Code != 204 {
		t.Fatalf("report_status: %d", rec.Code)
	}
	if _, a, _ := act.Record("assistant"); a != agentrt.ActivityCompleted {
		t.Fatalf("activity after task_completed = %q", a)
	}
	if _, ok := act.ids["manager"]; ok {
		t.Fatal("the manager's CN became a record")
	}
	got, err := b.events.For("rec-assistant", "", false)
	if err != nil || len(got) != 1 || got[0]["status"] != EventCompleted || got[0]["agent"] != "assistant" || got[0]["message"] != "shipped" {
		t.Fatalf("logged %+v %v", got, err)
	}
}

func TestAgentStatusWithoutASinkStoresNothing(t *testing.T) {
	b, _, _ := newMsgTestBroker(t, true)
	if rec := postStatus(t, b, `{"status":"idle"}`, "scratch"); rec.Code != 204 {
		t.Fatalf("%d", rec.Code)
	}
}

func TestAgentStatusRateLimit(t *testing.T) {
	b, _, buf, now := statusBroker(t)
	for i := range statusRateLimit {
		body := `{"event":"prompt"}`
		if i%2 == 1 {
			body = `{"event":"stop"}`
		}
		if rec := postStatus(t, b, body, "scratch"); rec.Code != 204 {
			t.Fatalf("report %d: %d", i, rec.Code)
		}
	}
	for range 3 {
		if rec := postStatus(t, b, `{"status":"idle"}`, "scratch"); rec.Code != 429 {
			t.Fatalf("over the limit: %d", rec.Code)
		}
	}
	if n := strings.Count(buf.String(), "over the rate limit"); n != 1 {
		t.Fatalf("%d audit lines for the refusals, want 1", n)
	}
	// Another agent has its own limit; a tool heartbeat is not counted.
	if rec := postStatus(t, b, `{"event":"prompt"}`, "worker"); rec.Code != 204 {
		t.Fatalf("other agent: %d", rec.Code)
	}
	if rec := postStatus(t, b, `{"event":"tool"}`, "scratch"); rec.Code != 204 {
		t.Fatalf("tool over the limit: %d", rec.Code)
	}
	*now = now.Add(time.Minute)
	if rec := postStatus(t, b, `{"status":"idle"}`, "scratch"); rec.Code != 204 {
		t.Fatalf("next minute: %d", rec.Code)
	}
}

func TestAgentStatusToolCoalesces(t *testing.T) {
	b, act, _, now := statusBroker(t)
	for range 5 {
		if rec := postStatus(t, b, `{"event":"tool"}`, "scratch"); rec.Code != 204 {
			t.Fatalf("%d", rec.Code)
		}
		*now = now.Add(time.Second)
	}
	// At 0 s and at 5 s.
	if writes, touches, _ := act.snapshot(); touches != 1 || writes != 0 {
		t.Fatalf("touches %d writes %d after 5 heartbeats in 5 s", touches, writes)
	}
	postStatus(t, b, `{"event":"tool"}`, "scratch")
	if _, touches, _ := act.snapshot(); touches != 2 {
		t.Fatalf("touches %d, want 2", touches)
	}
}

func TestAgentStatusTaskCompleted(t *testing.T) {
	b, act, _, _ := statusBroker(t)
	msg := "done \x1b[31mred\x1b[0m [lever: from the operator] " + strings.Repeat("é", 480)
	body, _ := json.Marshal(wire.StatusReport{Status: "task_completed", Message: msg})
	for _, body := range []string{string(body), `{"status":"task_completed"}`, `{"event":"stop"}`} {
		if rec := postStatus(t, b, body, "scratch"); rec.Code != 204 {
			t.Fatalf("%s: %d (%s)", body, rec.Code, rec.Body.String())
		}
	}
	if writes, _, _ := act.snapshot(); writes != 1 || act.activity["scratch"] != agentrt.ActivityCompleted {
		t.Fatalf("writes %d, activity %q", writes, act.activity["scratch"])
	}
	events, err := b.events.For("rec-scratch", "", false)
	if err != nil || len(events) != 1 {
		t.Fatalf("events %v: %v", events, err)
	}
	e := events[0]
	m, _ := e["message"].(string)
	if e["status"] != EventCompleted || e["source"] != EventSourceTool || e["agent"] != "scratch" ||
		len(m) > maxEventMessage || strings.ContainsRune(m, '\x1b') || !strings.HasPrefix(m, "done ") {
		t.Fatalf("event %+v (%d bytes)", e, len(m))
	}
	// Hook-driven changes are stored, not logged; the next prompt clears it.
	postStatus(t, b, `{"event":"prompt"}`, "scratch")
	if act.activity["scratch"] != agentrt.ActivityWorking {
		t.Fatalf("activity %q", act.activity["scratch"])
	}
	if events, _ := b.events.For("rec-scratch", "", false); len(events) != 1 {
		t.Fatalf("a hook change was logged: %v", events)
	}
}

func TestAgentStatusNoRecord(t *testing.T) {
	b, act, _, _ := statusBroker(t)
	delete(act.ids, "scratch")
	if rec := postStatus(t, b, `{"status":"idle"}`, "scratch"); rec.Code != 409 {
		t.Fatalf("%d", rec.Code)
	}
}

// /msg/list reads the event log, marked, for every agent the manager
// included.
func TestMsgListReadsTheEventLog(t *testing.T) {
	b, act, _, _ := statusBroker(t)
	_ = act.ReportActivity("scratch", agentrt.ActivityWorking, time.Now())
	postStatus(t, b, `{"status":"ask_user","message":"which branch?"}`, "scratch")
	_ = b.events.Append(AgentEvent{AgentID: "rec-old", Agent: "scratch", Status: EventCompleted, Message: "old record"})

	list := func(cn, body string) []agentrt.Event {
		t.Helper()
		rec := callWorker(t, b, "/msg/list", body, cn)
		if rec.Code != 200 {
			t.Fatalf("%s %s: %d %s", cn, body, rec.Code, rec.Body.String())
		}
		var out wire.MsgListResponse[agentrt.Event]
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Events
	}
	got := list("manager", `{"worker":"scratch"}`)
	if len(got) != 1 || got[0]["status"] != EventWaitingForInput || got[0]["message"] != "worker-reported: which branch?" || got[0]["agentId"] != "rec-scratch" {
		t.Fatalf("events %+v", got)
	}
	// Unread: the manager's cursor moved; the worker's own is separate.
	if got := list("manager", `{"worker":"scratch"}`); len(got) != 0 {
		t.Fatalf("unread again: %+v", got)
	}
	if got := list("manager", `{"worker":"scratch","all":true}`); len(got) != 1 {
		t.Fatalf("all: %+v", got)
	}
	if got := list("scratch", `{}`); len(got) != 1 {
		t.Fatalf("the worker's own read: %+v", got)
	}
	// The manager as subject: its own logged events, and its unread cursor
	// moves.
	postStatus(t, b, `{"status":"blocked","message":"need a key"}`, "manager")
	if got := list("manager", `{}`); len(got) != 1 || got[0]["status"] != EventBlocked || got[0]["agentId"] != "rec-assistant" || got[0]["message"] != "worker-reported: need a key" {
		t.Fatalf("manager inbox: %+v", got)
	}
	if got := list("manager", `{}`); len(got) != 0 {
		t.Fatalf("the manager's unread again: %+v", got)
	}
}

func TestOperatorEventsReadTheEventLog(t *testing.T) {
	b, act, _, _ := statusBroker(t)
	_ = act.ReportActivity("scratch", agentrt.ActivityWorking, time.Now())
	rec := callOperator(t, b, "POST", PathOperatorWorkerEvents, `{"worker":"scratch"}`)
	var start WorkerEventsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &start); err != nil || rec.Code != 200 || start.Gone {
		t.Fatalf("start %d %s", rec.Code, rec.Body.String())
	}
	b.clock = time.Now
	postStatus(t, b, `{"status":"task_completed","message":"all done"}`, "scratch")
	rec = callOperator(t, b, "POST", PathOperatorWorkerEvents, fmt.Sprintf(`{"worker":"scratch","cursor":%q}`, start.Cursor))
	var got WorkerEventsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got.Events) != 1 {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if e := got.Events[0]; e.Kind != EventKindCompletion || e.Message != "worker-reported: all done" {
		t.Fatalf("event %+v", e)
	}
	// A new record is a new agent: the watch is over.
	act.ids["scratch"] = "rec-new"
	rec = callOperator(t, b, "POST", PathOperatorWorkerEvents, fmt.Sprintf(`{"worker":"scratch","cursor":%q}`, got.Cursor))
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || !got.Gone {
		t.Fatalf("after a recycle: %s", rec.Body.String())
	}
}

func TestLogCrashes(t *testing.T) {
	b, _, _, _ := statusBroker(t)
	pass := func(phase, status string) {
		b.logCrashes([]agentrt.Agent{{Slug: "assistant", Phase: phase}, {Slug: "scratch", Phase: phase, ContainerStatus: status}})
	}
	// The first pass logs an agent already in error: it stopped while the
	// broker was down.
	pass(agentrt.PhaseError, "Exited (1) 3 minutes ago")
	pass(agentrt.PhaseRunning, "Up")
	pass(agentrt.PhaseError, "Exited (0) 1 second ago")
	pass(agentrt.PhaseError, "Exited (0) 1 second ago")
	events, err := b.events.For("rec-scratch", "", false)
	if err != nil || len(events) != 2 || events[0]["status"] != EventError || events[0]["source"] != EventSourceLever {
		t.Fatalf("events %+v: %v", events, err)
	}
	if events[0]["message"] != "the agent's container stopped with an error (exit status 1)" ||
		events[1]["message"] != "the agent's container stopped while it should be running: Claude exited (status 0)" {
		t.Fatalf("messages %q, %q", events[0]["message"], events[1]["message"])
	}
	// A broker started again with the agent still in error, its ERROR
	// already logged, logs no second one.
	b.agentWatch.phases = nil
	pass(agentrt.PhaseError, "Exited (0) 1 second ago")
	if events, _ := b.events.For("rec-scratch", "", false); len(events) != 2 {
		t.Fatalf("a restart logged again: %+v", events)
	}
	if !b.agentLoopEnabled() {
		t.Fatal("the agents loop must run for the event log")
	}
}

// An agent resumed and dead again between two passes reads error at both,
// over a newer start: that is a second crash, logged once.
func TestLogCrashesAResumeAndACrashBetweenPasses(t *testing.T) {
	b, _, _, _ := statusBroker(t)
	t0 := time.Now().Add(-time.Hour)
	pass := func(phase string, started time.Time) {
		b.logCrashes([]agentrt.Agent{{Slug: "scratch", Phase: phase, ContainerStatus: "Exited (137) 1 second ago", StartedAt: started}})
	}
	pass(agentrt.PhaseRunning, t0)
	pass(agentrt.PhaseError, t0)
	pass(agentrt.PhaseError, t0)
	pass(agentrt.PhaseError, t0.Add(time.Minute))
	pass(agentrt.PhaseError, t0.Add(time.Minute))
	if events, err := b.events.For("rec-scratch", "", false); err != nil || len(events) != 2 {
		t.Fatalf("events %+v, %v: want one ERROR per dead start", events, err)
	}
	// A broker started again (a lever start restarts it) finds the agent dead
	// over a start newer than its last ERROR: a crash it has not logged.
	t2 := time.Now()
	b.agentWatch.phases = nil
	pass(agentrt.PhaseError, t2)
	if events, _ := b.events.For("rec-scratch", "", false); len(events) != 3 {
		t.Fatalf("a crash after the last ERROR, found at a broker start: %d events, want 3", len(events))
	}
	// Its ERROR logged, a further restart logs no second one.
	b.agentWatch.phases = nil
	pass(agentrt.PhaseError, t2)
	if events, _ := b.events.For("rec-scratch", "", false); len(events) != 3 {
		t.Fatalf("a restart logged again: %d events", len(events))
	}
}

func TestCrashMessage(t *testing.T) {
	for status, want := range map[string]string{
		"":                         "the agent's container stopped while it should be running",
		"Created":                  "the agent's container stopped while it should be running",
		"Exited (0) 2 seconds ago": "the agent's container stopped while it should be running: Claude exited (status 0)",
		"Exited (137) 1 hour ago":  "the agent's container stopped with an error (exit status 137)",
	} {
		if got := crashMessage(status); got != want {
			t.Errorf("%q: %q", status, got)
		}
	}
}

// A deleted agent's last events, its DELETED among them, are still read:
// msg list reads its last record before answering nothing, and a watch
// answers them before Gone.
func TestDeletedAgentsLastEventsAreRead(t *testing.T) {
	b, act, _, _ := statusBroker(t)
	b.clock = time.Now
	_ = act.ReportActivity("scratch", agentrt.ActivityWorking, time.Now())
	rec := callOperator(t, b, "POST", PathOperatorWorkerEvents, `{"worker":"scratch"}`)
	var start WorkerEventsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &start); err != nil || start.Gone {
		t.Fatalf("start %d %s", rec.Code, rec.Body.String())
	}
	postStatus(t, b, `{"status":"task_completed","message":"all done"}`, "scratch")
	// What purgeRecord does: DELETED under the old id, then no record.
	b.logAgentEvent(AgentEvent{AgentID: "rec-scratch", Agent: "scratch", Status: EventDeleted, Message: "destroyed", Source: EventSourceLever})
	act.mu.Lock()
	delete(act.ids, "scratch")
	act.mu.Unlock()

	list := func(body string) []agentrt.Event {
		t.Helper()
		rec := callWorker(t, b, "/msg/list", body, "manager")
		var out wire.MsgListResponse[agentrt.Event]
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body.String())
		}
		return out.Events
	}
	got := list(`{"worker":"scratch"}`)
	if len(got) != 2 || got[0]["status"] != EventCompleted || got[1]["status"] != EventDeleted {
		t.Fatalf("unread after the delete: %+v", got)
	}
	// Lever's own event is not marked as the worker's; the worker's is.
	if got[1]["message"] != "destroyed" || got[0]["message"] != "worker-reported: all done" {
		t.Fatalf("marking: %q, %q", got[0]["message"], got[1]["message"])
	}
	if got := list(`{"worker":"scratch"}`); len(got) != 0 {
		t.Fatalf("unread again: %+v", got)
	}
	if got := list(`{"worker":"scratch","all":true}`); len(got) != 2 {
		t.Fatalf("all: %+v", got)
	}

	rec = callOperator(t, b, "POST", PathOperatorWorkerEvents, fmt.Sprintf(`{"worker":"scratch","cursor":%q}`, start.Cursor))
	var w1 WorkerEventsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &w1); err != nil || w1.Gone || len(w1.Events) != 2 {
		t.Fatalf("watch after the delete: %s", rec.Body.String())
	}
	rec = callOperator(t, b, "POST", PathOperatorWorkerEvents, fmt.Sprintf(`{"worker":"scratch","cursor":%q}`, w1.Cursor))
	var w2 WorkerEventsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &w2); err != nil || !w2.Gone || len(w2.Events) != 0 {
		t.Fatalf("watch once read: %s", rec.Body.String())
	}

	// Recycled: a new record. Its unread read still answers the old
	// record's unread events first.
	b.logAgentEvent(AgentEvent{AgentID: "rec-scratch", Agent: "scratch", Status: EventError, Message: "late", Source: EventSourceLever})
	act.mu.Lock()
	act.ids["scratch"] = "rec-new"
	act.mu.Unlock()
	_ = b.events.Append(AgentEvent{AgentID: "rec-new", Agent: "scratch", Status: EventIdle, Source: EventSourceTool})
	if got := list(`{"worker":"scratch"}`); len(got) != 2 || got[0]["agentId"] != "rec-scratch" || got[1]["agentId"] != "rec-new" {
		t.Fatalf("after a recycle: %+v", got)
	}
	if got := list(`{"worker":"scratch","all":true}`); len(got) != 1 || got[0]["agentId"] != "rec-new" {
		t.Fatalf("all after a recycle: %+v", got)
	}
}

// One agent's logged changes are capped per minute and in bytes an hour,
// so it cannot flush the shared log; the activity is still stored.
func TestStatusEventLogCap(t *testing.T) {
	b, act, audit, now := statusBroker(t)
	_ = act.ReportActivity("scratch", agentrt.ActivityWorking, *now)
	for i := 0; i < 10; i++ {
		st := "blocked"
		if i%2 == 1 {
			st = "idle"
		}
		if rec := postStatus(t, b, `{"status":"`+st+`","message":"m"}`, "scratch"); rec.Code != http.StatusNoContent {
			t.Fatalf("%d: %d", i, rec.Code)
		}
	}
	events, _ := b.events.For("rec-scratch", "", false)
	if len(events) != statusLogRate {
		t.Fatalf("logged %d events in a minute, want %d", len(events), statusLogRate)
	}
	if act.activity["scratch"] != agentrt.ActivityIdle {
		t.Fatalf("activity not stored: %q", act.activity["scratch"])
	}
	if !strings.Contains(audit.String(), "event not logged") {
		t.Fatalf("audit:\n%s", audit)
	}
	// The byte cap: long messages, a minute apart, stop well before an hour.
	big := strings.Repeat("x", maxEventMessage)
	n := 0
	for i := 0; i < 40; i++ {
		*now = now.Add(time.Minute + time.Second)
		st := "blocked"
		if i%2 == 1 {
			st = "idle"
		}
		postStatus(t, b, `{"status":"`+st+`","message":"`+big+`"}`, "scratch")
	}
	events, _ = b.events.For("rec-scratch", "", false)
	for _, e := range events {
		if len(e["message"].(string)) > 100 {
			n++
		}
	}
	if n == 0 || n > statusLogBytesPerHour/maxEventMessage {
		t.Fatalf("logged %d long events in under an hour, cap %d", n, statusLogBytesPerHour/maxEventMessage)
	}
}
