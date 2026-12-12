package remoteproxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/msgstore"
)

func TestAgentState(t *testing.T) {
	for _, tc := range []struct {
		rec         AgentRecord
		found, down bool
		state, act  string
	}{
		{AgentRecord{}, false, true, "unknown", ""},
		{AgentRecord{}, false, false, "no-record", ""},
		{AgentRecord{Phase: "running", Activity: "thinking"}, true, false, "running", "working"},
		{AgentRecord{Phase: "running", Activity: "working"}, true, false, "running", "working"},
		{AgentRecord{Phase: "running", Activity: "waiting_for_input"}, true, false, "running", "waiting"},
		{AgentRecord{Phase: "running", Activity: "blocked"}, true, false, "running", "waiting"},
		{AgentRecord{Phase: "running", Activity: "stalled"}, true, false, "running", "idle"},
		{AgentRecord{Phase: "running", Activity: "completed"}, true, false, "running", "idle"},
		{AgentRecord{Phase: "running", Activity: "idle"}, true, false, "running", "idle"},
		{AgentRecord{Phase: "running", Activity: "harness_error"}, true, false, "running", "waiting"},
		{AgentRecord{Phase: "running", Activity: "quota_exhausted"}, true, false, "running", "waiting"},
		{AgentRecord{Phase: "running", Activity: "degenerate_output"}, true, false, "running", "waiting"},
		{AgentRecord{Phase: "running", Activity: "initializing"}, true, false, "running", ""},
		{AgentRecord{Phase: "running", Activity: "crashed"}, true, false, "running", ""},
		{AgentRecord{Phase: "running", Activity: "unrecognised"}, true, false, "running", ""},
		{AgentRecord{Phase: "running", ContainerDown: true}, true, false, "error", ""},
		{AgentRecord{Phase: "resumed"}, true, false, "starting", ""},
		{AgentRecord{Phase: "provisioning"}, true, false, "starting", ""},
		{AgentRecord{Phase: "suspended"}, true, false, "suspended", ""},
		{AgentRecord{Phase: "stopping"}, true, false, "stopped", ""},
		{AgentRecord{Phase: "stopped"}, true, false, "stopped", ""},
		{AgentRecord{Phase: "error"}, true, false, "error", ""},
		{AgentRecord{Phase: "unrecognised"}, true, false, "unknown", ""},
		{AgentRecord{Phase: ""}, true, false, "unknown", ""},
		{AgentRecord{Phase: "suspended"}, true, true, "unknown", ""},
	} {
		s, a := agentState(tc.rec, tc.found, tc.down)
		if s != tc.state || a != tc.act {
			t.Errorf("%+v found=%v down=%v: %s/%s, want %s/%s", tc.rec, tc.found, tc.down, s, a, tc.state, tc.act)
		}
	}
}

func TestBuildAgentsOperator(t *testing.T) {
	v := viewer{login: "op@x", tier: config.TierOperator, message: []string{"boss", "w1", "w2"}}
	recs := map[string]AgentRecord{"boss": {ID: "id-mgr", Phase: "running", Activity: "working"}, "w1": {ID: "id-w1", Phase: "suspended"}}
	chats := map[string]ChatAgentSummary{"boss": {}, "w1": {Unread: 3}}
	got := buildAgents(v, "boss", recs, false, map[string]string{"w1": "Via Roma 12", "zz": "x"}, nil, chats)
	zero, three := 0, 3
	want := []agentEntry{
		{Name: "boss", Role: "manager", Access: "message", State: "running", Activity: "working", CanMessage: true, Unread: &zero,
			Terminal: "/agents/id-mgr/terminal"},
		{Name: "w1", Role: "worker", Label: "Via Roma 12", Access: "message", State: "suspended", CanMessage: true, Unread: &three,
			Terminal: "/agents/id-w1/terminal"},
		{Name: "w2", Role: "worker", Access: "message", State: "no-record"},
	}
	if !reflect.DeepEqual(got.Agents, want) || got.Console != "/agents" || got.Tier != "operator" || got.Login != "op@x" {
		t.Fatalf("got %+v", got)
	}
}

func TestBuildAgentsContact(t *testing.T) {
	v := viewer{login: "c@x", tier: config.TierContact, message: []string{"w1", "w3"}, see: []string{"w2"}}
	recs := map[string]AgentRecord{"boss": {ID: "id-mgr", Phase: "running"}, "w1": {ID: "id-w1", Phase: "running"},
		"w2": {ID: "id-w2", Phase: "running", Activity: "working"}, "w3": {ID: "id-w3", Phase: "suspended"}, "w9": {ID: "id-w9", Phase: "running"}}
	fresh := func(n string) error {
		if n == "w3" {
			return errors.New("not fresh")
		}
		return nil
	}
	// The summary names w2 and w9 too: a see-only or hidden agent stays so.
	chats := map[string]ChatAgentSummary{"w1": {Unread: 1}, "w2": {Unread: 5}, "w9": {}}
	got := buildAgents(v, "boss", recs, false, nil, fresh, chats)
	one := 1
	want := []agentEntry{
		{Name: "w1", Role: "worker", Access: "message", State: "running", CanMessage: true, Unread: &one},
		{Name: "w3", Role: "worker", Access: "message", State: "not-fresh"},
		{Name: "w2", Role: "worker", Access: "see", State: "running"}, // no activity, no count
	}
	if !reflect.DeepEqual(got.Agents, want) || got.Console != "" {
		t.Fatalf("got %+v", got)
	}
	// No session check wired: every contact post would be refused, so not
	// fresh.
	if got := buildAgents(v, "boss", recs, false, nil, nil, chats); got.Agents[0].State != "not-fresh" {
		t.Fatalf("nil fresh: %+v", got.Agents[0])
	}
}

// The manager comes first even when a contact may only see it.
func TestBuildAgentsManagerFirst(t *testing.T) {
	v := viewer{login: "c@x", tier: config.TierContact, message: []string{"w1"}, see: []string{"boss", "w2"}}
	got := buildAgents(v, "boss", nil, false, nil, func(string) error { return nil }, nil)
	var names []string
	for _, a := range got.Agents {
		names = append(names, a.Name+"/"+a.Access)
	}
	if strings.Join(names, ",") != "boss/see,w1/message,w2/see" {
		t.Fatalf("order %v", names)
	}
}

func TestBuildAgentsRefusesABadHubID(t *testing.T) {
	v := viewer{login: "op@x", tier: config.TierOperator, message: []string{"boss"}}
	got := buildAgents(v, "boss", map[string]AgentRecord{"boss": {ID: "../x", Phase: "running"}}, false, nil, nil, nil)
	if a := got.Agents[0]; a.Terminal != "" || a.State != "unknown" {
		t.Fatalf("a hub id that cannot be a path segment must not be used: %+v", a)
	}
}

func TestBuildAgentsUnreadIsBounded(t *testing.T) {
	v := viewer{login: "op@x", tier: config.TierOperator, message: []string{"boss", "w1"}}
	got := buildAgents(v, "boss", nil, false, nil, nil, map[string]ChatAgentSummary{"boss": {Unread: 500}, "w1": {Unread: -2}})
	if *got.Agents[0].Unread != msgstore.MaxUnread || *got.Agents[1].Unread != 0 {
		t.Fatalf("counts %d %d", *got.Agents[0].Unread, *got.Agents[1].Unread)
	}
}

func agentsAs(t *testing.T, h http.Handler, login string) (*httptest.ResponseRecorder, agentsAnswer) {
	t.Helper()
	rw := chatDo(h, login, "GET", chatAgentsPath)
	var ans agentsAnswer
	if rw.Code == http.StatusOK {
		if err := json.Unmarshal(rw.Body.Bytes(), &ans); err != nil {
			t.Fatalf("answer %s: %v", rw.Body, err)
		}
	}
	return rw, ans
}

func TestAgentsListOperatorOrderAndLinks(t *testing.T) {
	hub := newPageHub(t)
	cfg := chatConfig(t, hub)
	cfg.Labels = func() map[string]string { return map[string]string{"w2": "Via Roma 12", "nobody": "x"} }
	rw, ans := agentsAs(t, NewHandler(cfg), chatOp)
	if rw.Code != 200 {
		t.Fatalf("%d %s", rw.Code, rw.Body)
	}
	for k, v := range map[string]string{"Content-Type": "application/json", "Cache-Control": "no-store",
		"Content-Security-Policy": "sandbox", "X-Content-Type-Options": "nosniff"} {
		if got := rw.Header().Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	var got []string
	for _, a := range ans.Agents {
		got = append(got, a.Name+"/"+a.Role+"/"+a.Access+"/"+a.State+"/"+a.Label+"/"+a.Terminal)
	}
	want := []string{"boss/manager/message/running//" + "/agents/" + chatMgrID + "/terminal",
		"w1/worker/message/running//" + "/agents/" + agentW1 + "/terminal",
		"w2/worker/message/running/Via Roma 12//agents/id-w2/terminal",
		"w3/worker/message/suspended//" + "/agents/id-w3/terminal"}
	if !reflect.DeepEqual(got, want) || ans.Console != chatConsolePath || ans.Login != chatOp || ans.Tier != "operator" {
		t.Fatalf("got %v\nwant %v\n%+v", got, want, ans)
	}
	if head := chatDo(NewHandler(cfg), chatOp, "HEAD", chatAgentsPath); head.Code != 200 || head.Body.Len() != 0 {
		t.Errorf("HEAD: %d with %d bytes", head.Code, head.Body.Len())
	}
}

func TestAgentsListHidesWhatALoginMayNotSee(t *testing.T) {
	hub := newPageHub(t)
	cfg := chatConfig(t, hub) // contact c@x: agents [w1]; see [w2]; hidden w3; manager boss
	g := NewHandler(cfg).(*gate)
	rw := httptest.NewRecorder()
	line := AuditLine{}
	g.serveAgents(rw, proxyRequest("GET", chatAgentsPath, nil), &line, g.viewerFor(context.Background(), "c@x"))
	if rw.Code != 200 || rw.Header().Get("Cache-Control") != "no-store" || rw.Header().Get("Content-Security-Policy") != "sandbox" {
		t.Fatalf("%d %v", rw.Code, rw.Header())
	}
	for _, leak := range []string{"w3", "id-w3", "boss", chatMgrID, "id-w2", "terminal", "console", "/agents"} {
		if strings.Contains(rw.Body.String(), leak) {
			t.Errorf("contact answer leaks %q: %s", leak, rw.Body.String())
		}
	}
	var ans agentsAnswer
	_ = json.Unmarshal(rw.Body.Bytes(), &ans)
	if len(ans.Agents) != 2 || ans.Agents[0].Name != "w1" || ans.Agents[1].Name != "w2" || ans.Agents[1].Access != "see" || ans.Tier != "contact" {
		t.Fatalf("%s", rw.Body)
	}
}

func TestAgentsListHubDown(t *testing.T) {
	hub := newPageHub(t)
	cfg := chatConfig(t, hub)
	cfg.AgentRecords = func(context.Context) (map[string]AgentRecord, error) { return nil, errors.New("down") }
	rw, ans := agentsAs(t, NewHandler(cfg), chatOp)
	if rw.Code != 200 || len(ans.Agents) == 0 {
		t.Fatalf("%d %s", rw.Code, rw.Body.String())
	}
	for _, a := range ans.Agents {
		if a.State != "unknown" || a.Terminal != "" {
			t.Errorf("hub down: %+v", a)
		}
	}
	cfg.AgentRecords = nil
	if _, ans := agentsAs(t, NewHandler(cfg), chatOp); len(ans.Agents) == 0 || ans.Agents[0].State != "unknown" {
		t.Errorf("no records source: %+v", ans)
	}
}

// canMessage and the counts come from the broker's summary alone: an agent
// in it is messageable, any other is not, and a fault makes none so.
func TestAgentsListCanMessageFromTheSummary(t *testing.T) {
	fc := newFakeChat()
	cfg := chatAPIConfig(t, newPageHub(t), fc)
	g := NewHandler(cfg).(*gate)
	rw, ans := agentsAs(t, g, chatOp)
	if rw.Code != http.StatusOK {
		t.Fatalf("%d %s", rw.Code, rw.Body)
	}
	got := map[string]string{}
	for _, a := range ans.Agents {
		n := "-"
		if a.Unread != nil {
			n = fmt.Sprint(*a.Unread)
		}
		got[a.Name] = fmt.Sprintf("%v/%s", a.CanMessage, n)
	}
	want := map[string]string{"boss": "true/0", "w1": "true/2", "w2": "true/0", "w3": "false/-"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for _, leak := range []string{"userId", `"id"`, "conversation", "dm:agent"} {
		if strings.Contains(rw.Body.String(), leak) {
			t.Errorf("the list carries %q: %s", leak, rw.Body)
		}
	}
	if calls := fc.got(); len(calls) != 1 || calls[0] != "summary "+chatOp {
		t.Fatalf("backend calls %v", calls)
	}
	// A fault: no agent is messageable and no count is shown.
	fc.sumErr = errors.New("broker down")
	g.chat.nowFn = func() time.Time { return time.Now().Add(time.Minute) } // past the cache
	_, ans = agentsAs(t, g, chatOp)
	for _, a := range ans.Agents {
		if a.CanMessage || a.Unread != nil {
			t.Errorf("broker down: %+v", a)
		}
	}
	// No backend: the same.
	_, ans = agentsAs(t, NewHandler(chatConfig(t, newPageHub(t))), "c@x")
	for _, a := range ans.Agents {
		if a.CanMessage || a.Unread != nil {
			t.Errorf("no backend: %+v", a)
		}
	}
}

func TestAgentsListIsCachedPerLogin(t *testing.T) {
	fc := newFakeChat()
	cfg := chatAPIConfig(t, newPageHub(t), fc)
	var recCalls atomic.Int32
	inner := cfg.AgentRecords
	cfg.AgentRecords = func(ctx context.Context) (map[string]AgentRecord, error) { recCalls.Add(1); return inner(ctx) }
	g := NewHandler(cfg).(*gate)
	now := time.Unix(1000, 0)
	g.chat.nowFn = func() time.Time { return now }
	_, a1 := agentsAs(t, g, chatOp)
	_, a2 := agentsAs(t, g, chatOp)
	if recCalls.Load() != 1 || len(fc.got()) != 1 || !reflect.DeepEqual(a1, a2) {
		t.Fatalf("a quick second list asked again: records %d, summaries %v", recCalls.Load(), fc.got())
	}
	_, c := agentsAs(t, g, "c@x")
	if c.Login != "c@x" || c.Tier != "contact" || recCalls.Load() != 2 {
		t.Fatalf("contact got %+v (records %d)", c, recCalls.Load())
	}
	if _, o := agentsAs(t, g, chatOp); o.Login != chatOp {
		t.Fatalf("operator after the contact: %+v", o)
	}
	now = now.Add(3 * time.Second)
	agentsAs(t, g, chatOp)
	if recCalls.Load() != 3 {
		t.Fatalf("after the cache window: records %d", recCalls.Load())
	}
}

// Only the manager has a hub id: a worker without one reads its state and
// gets no terminal link; a bad hub id still reads unknown.
func TestBuildAgentsWithoutHubIDs(t *testing.T) {
	v := viewer{login: "op@x", tier: config.TierOperator, message: []string{"boss", "w1", "w2"}}
	recs := map[string]AgentRecord{"boss": {ID: "id-mgr", Phase: "running"}, "w1": {Phase: "running", Activity: "working"}, "w2": {ID: "a/b", Phase: "running"}}
	got := buildAgents(v, "boss", recs, false, nil, nil, nil)
	want := []agentEntry{
		{Name: "boss", Role: "manager", Access: "message", State: "running", Terminal: "/agents/id-mgr/terminal"},
		{Name: "w1", Role: "worker", Access: "message", State: "running", Activity: "working"},
		{Name: "w2", Role: "worker", Access: "message", State: "unknown"},
	}
	if !reflect.DeepEqual(got.Agents, want) {
		t.Fatalf("got %+v", got.Agents)
	}
}

// unreadOf is the agent's unread count in login's list, -1 for none.
func unreadOf(t *testing.T, h http.Handler, login, agent string) int {
	t.Helper()
	_, ans := agentsAs(t, h, login)
	for _, a := range ans.Agents {
		if a.Name == agent && a.Unread != nil {
			return *a.Unread
		}
	}
	return -1
}

// The stack e2e's failure: a read mark answered 204, and the list read at
// once after it still counted the message unread from the cached answer.
// A login's own read mark or post drops its cached list; another login's
// stays cached.
func TestAgentsListForgetsTheLoginsReadMarkAndPost(t *testing.T) {
	fc := newFakeChat()
	g := NewHandler(chatAPIConfig(t, newPageHub(t), fc)).(*gate)
	now := time.Unix(1000, 0)
	g.chat.nowFn = func() time.Time { return now } // the cache never ages
	if n := unreadOf(t, g, chatOp, "w1"); n != 2 {
		t.Fatalf("before the mark: %d", n)
	}
	if n := unreadOf(t, g, "c@x", "w1"); n != 1 {
		t.Fatalf("contact before: %d", n)
	}
	fc.setSummary(chatOp, "w1", ChatAgentSummary{})
	fc.setSummary("c@x", "w1", ChatAgentSummary{})
	if rw := chatPost(g, chatOp, "/lever/api/conversations/w1/read", `{"id":"m-op"}`); rw.Code != http.StatusNoContent {
		t.Fatalf("read mark: %d %s", rw.Code, rw.Body)
	}
	if n := unreadOf(t, g, chatOp, "w1"); n != 0 {
		t.Fatalf("after the read mark (204) the count is %d, want 0", n)
	}
	if n := unreadOf(t, g, "c@x", "w1"); n != 1 {
		t.Fatalf("the contact's list was dropped by the operator's mark: %d", n)
	}
	fc.setSummary(chatOp, "w1", ChatAgentSummary{Unread: 5})
	if rw := chatPost(g, chatOp, "/lever/api/conversations/w1/messages", `{"text":"hi","key":"k1"}`); rw.Code != http.StatusCreated {
		t.Fatalf("post: %d %s", rw.Code, rw.Body)
	}
	if n := unreadOf(t, g, chatOp, "w1"); n != 5 {
		t.Fatalf("after a post the count is %d, want 5", n)
	}
	// A refused mark changes nothing, so the list stays cached.
	fc.readErr = &ChatError{Status: http.StatusBadRequest, Word: "bad-id"}
	fc.setSummary(chatOp, "w1", ChatAgentSummary{Unread: 7})
	chatPost(g, chatOp, "/lever/api/conversations/w1/read", `{"id":"m-x"}`)
	if n := unreadOf(t, g, chatOp, "w1"); n != 5 {
		t.Fatalf("a refused mark dropped the cache: %d", n)
	}
}

// A list read before a change is not stored after it: a forget in between
// moves the epoch.
func TestAgentsListNotStoredAcrossAForget(t *testing.T) {
	g := NewHandler(chatAPIConfig(t, newPageHub(t), newFakeChat())).(*gate)
	_, _, epoch := g.chat.cachedAgents(chatOp)
	g.chat.forgetAgents("c@x")
	g.chat.storeAgents(chatOp, []byte("{}"), epoch)
	if _, ok, _ := g.chat.cachedAgents(chatOp); ok {
		t.Fatal("a list read before the forget was stored")
	}
}

// A broker chat event for a login (an agent's message, a read on another
// tab) drops that login's cached list before the browser hears of it, and
// the stream's return drops every login's.
func TestAgentsListForgetsOnChatEvents(t *testing.T) {
	e := startChatEvents(t)
	now := time.Unix(1000, 0)
	e.g.chat.nowFn = func() time.Time { return now }
	if n := unreadOf(t, e.g, chatOp, "w1"); n != 2 {
		t.Fatalf("before: %d", n)
	}
	if n := unreadOf(t, e.g, "c@x", "w1"); n != 1 {
		t.Fatalf("contact before: %d", n)
	}
	e.fc.setSummary(chatOp, "w1", ChatAgentSummary{Unread: 3})
	e.fc.setSummary("c@x", "w1", ChatAgentSummary{Unread: 4})
	e.fc.events <- ChatEvent{Kind: ChatEventMessage, Login: "OP@X", Agent: "w1", ID: "m9", FromAgent: true}
	eventually(t, "the operator's list after the event", func() bool { return unreadOf(t, e.g, chatOp, "w1") == 3 })
	if n := unreadOf(t, e.g, "c@x", "w1"); n != 1 {
		t.Fatalf("another login's event dropped the contact's list: %d", n)
	}
	e.fc.end <- struct{}{}
	eventually(t, "the contact's list after the stream's end", func() bool { return unreadOf(t, e.g, "c@x", "w1") == 4 })
}
