package remoteproxy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/config"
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
		{AgentRecord{Phase: "running", Activity: "idle", Question: true}, true, false, "running", "question"},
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
		{AgentRecord{Phase: "running", Question: true, Refused: true}, true, false, "running", "refused"},
		{AgentRecord{Phase: "suspended", Refused: true}, true, false, "suspended", ""},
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
	recs := map[string]AgentRecord{"boss": {Phase: "running", Activity: "working"}, "w1": {Phase: "suspended"}}
	got := buildAgents(v, "boss", recs, false, map[string]string{"w1": "Via Roma 12", "zz": "x"}, nil)
	want := []agentEntry{
		{Name: "boss", Role: "manager", Access: "message", State: "running", Activity: "working"},
		{Name: "w1", Role: "worker", Label: "Via Roma 12", Access: "message", State: "suspended"},
		{Name: "w2", Role: "worker", Access: "message", State: "no-record"},
	}
	if !reflect.DeepEqual(got.Agents, want) || got.Tier != "operator" || got.Login != "op@x" {
		t.Fatalf("got %+v", got)
	}
}

func TestBuildAgentsContact(t *testing.T) {
	v := viewer{login: "c@x", tier: config.TierContact, message: []string{"w1", "w3"}, see: []string{"w2"}}
	recs := map[string]AgentRecord{"boss": {Phase: "running"}, "w1": {Phase: "running"},
		"w2": {Phase: "running", Activity: "working"}, "w3": {Phase: "suspended"}, "w9": {Phase: "running"}}
	fresh := func(n string) error {
		if n == "w3" {
			return errors.New("not fresh")
		}
		return nil
	}
	got := buildAgents(v, "boss", recs, false, nil, fresh)
	want := []agentEntry{
		{Name: "w1", Role: "worker", Access: "message", State: "running"},
		{Name: "w3", Role: "worker", Access: "message", State: "not-fresh"},
		{Name: "w2", Role: "worker", Access: "see", State: "running"}, // no activity, no count
	}
	if !reflect.DeepEqual(got.Agents, want) {
		t.Fatalf("got %+v", got)
	}
	// No session check wired: every contact post would be refused, so not
	// fresh.
	if got := buildAgents(v, "boss", recs, false, nil, nil); got.Agents[0].State != "not-fresh" {
		t.Fatalf("nil fresh: %+v", got.Agents[0])
	}
}

// The manager comes first even when a contact may only see it.
func TestBuildAgentsManagerFirst(t *testing.T) {
	v := viewer{login: "c@x", tier: config.TierContact, message: []string{"w1"}, see: []string{"boss", "w2"}}
	got := buildAgents(v, "boss", nil, false, nil, func(string) error { return nil })
	var names []string
	for _, a := range got.Agents {
		names = append(names, a.Name+"/"+a.Access)
	}
	if strings.Join(names, ",") != "boss/see,w1/message,w2/see" {
		t.Fatalf("order %v", names)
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
	rw, ans := agentsAs(t, newTestHandler(cfg), chatOp)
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
		got = append(got, a.Name+"/"+a.Role+"/"+a.Access+"/"+a.State+"/"+a.Label)
	}
	want := []string{"boss/manager/message/running/",
		"w1/worker/message/running/",
		"w2/worker/message/running/Via Roma 12",
		"w3/worker/message/suspended/"}
	if strings.Contains(rw.Body.String(), "terminal") {
		t.Fatalf("an agent has a terminal link: %s", rw.Body)
	}
	if !reflect.DeepEqual(got, want) || ans.Login != chatOp || ans.Tier != "operator" {
		t.Fatalf("got %v\nwant %v\n%+v", got, want, ans)
	}
	if head := chatDo(newTestHandler(cfg), chatOp, "HEAD", chatAgentsPath); head.Code != 200 || head.Body.Len() != 0 {
		t.Errorf("HEAD: %d with %d bytes", head.Code, head.Body.Len())
	}
}

func TestAgentsListHidesWhatALoginMayNotSee(t *testing.T) {
	hub := newPageHub(t)
	cfg := chatConfig(t, hub) // contact c@x: agents [w1]; see [w2]; hidden w3; manager boss
	rw := chatDo(newTestHandler(cfg), "c@x", "GET", chatAgentsPath)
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

// With chat on a central server, an operator's answer names its host (the
// page shows where chat is kept); a contact's never does, and local chat
// names none.
func TestAgentsListNamesTheCentralServer(t *testing.T) {
	cfg := chatConfig(t, newPageHub(t))
	if _, ans := agentsAs(t, newTestHandler(cfg), chatOp); ans.ChatServer != "" {
		t.Fatalf("local chat: %q", ans.ChatServer)
	}
	cfg.ChatCentral = "relay.example.com:8443"
	if _, ans := agentsAs(t, newTestHandler(cfg), chatOp); ans.ChatServer != "relay.example.com:8443" {
		t.Fatalf("operator: %q", ans.ChatServer)
	}
	g := newTestHandler(cfg).(*gate)
	rw := httptest.NewRecorder()
	g.serveAgents(rw, proxyRequest("GET", chatAgentsPath, nil), &AuditLine{}, g.viewerFor(context.Background(), "c@x"))
	if rw.Code != 200 || strings.Contains(rw.Body.String(), "relay") {
		t.Fatalf("contact: %d %s", rw.Code, rw.Body)
	}
}

// The pinned instances' page addresses go to an operator only, and
// only what config gives: id, label, url. A contact's answer has none.
func TestAgentsListPeersOperatorOnly(t *testing.T) {
	cfg := chatConfig(t, newPageHub(t))
	if _, ans := agentsAs(t, newTestHandler(cfg), chatOp); ans.Peers != nil {
		t.Fatalf("no peers configured: %+v", ans.Peers)
	}
	cfg.Peers = []Peer{{Instance: "22222222-2222-4222-8222-222222222222", Name: "lab", URL: "https://lab.example.com"}}
	rw, ans := agentsAs(t, newTestHandler(cfg), chatOp)
	if len(ans.Peers) != 1 || ans.Peers[0] != cfg.Peers[0] {
		t.Fatalf("operator: %s", rw.Body)
	}
	if !strings.Contains(rw.Body.String(), `"peers":[{"instance":"22222222-2222-4222-8222-222222222222","name":"lab","url":"https://lab.example.com"}]`) {
		t.Fatalf("operator answer: %s", rw.Body)
	}
	g := newTestHandler(cfg).(*gate)
	for _, login := range []string{"c@x", "nobody@example.com"} {
		rw := httptest.NewRecorder()
		g.serveAgents(rw, proxyRequest("GET", chatAgentsPath, nil), &AuditLine{}, g.viewerFor(context.Background(), login))
		if rw.Code != 200 || strings.Contains(rw.Body.String(), "peers") || strings.Contains(rw.Body.String(), "lab.example.com") {
			t.Fatalf("%s: %d %s", login, rw.Code, rw.Body)
		}
	}
}

func TestAgentsListHubDown(t *testing.T) {
	hub := newPageHub(t)
	cfg := chatConfig(t, hub)
	cfg.AgentRecords = func(context.Context) (map[string]AgentRecord, error) { return nil, errors.New("down") }
	rw, ans := agentsAs(t, newTestHandler(cfg), chatOp)
	if rw.Code != 200 || len(ans.Agents) == 0 {
		t.Fatalf("%d %s", rw.Code, rw.Body.String())
	}
	for _, a := range ans.Agents {
		if a.State != "unknown" {
			t.Errorf("hub down: %+v", a)
		}
	}
	cfg.AgentRecords = nil
	if _, ans := agentsAs(t, newTestHandler(cfg), chatOp); len(ans.Agents) == 0 || ans.Agents[0].State != "unknown" {
		t.Errorf("no records source: %+v", ans)
	}
}

// The list carries states, labels and the login's handle; who may
// message whom and the counts are the rooms', not the list's.
func TestAgentsListHasNoChatState(t *testing.T) {
	fc := newFakeChat()
	g := newTestHandler(chatAPIConfig(t, newPageHub(t), fc)).(*gate)
	rw, ans := agentsAs(t, g, chatOp)
	if rw.Code != http.StatusOK || ans.Handle != "op" {
		t.Fatalf("%d %s", rw.Code, rw.Body)
	}
	for _, leak := range []string{"canMessage", "unread", "userId", `"id"`, "conversation", "dm:agent"} {
		if strings.Contains(rw.Body.String(), leak) {
			t.Errorf("the list carries %q: %s", leak, rw.Body)
		}
	}
	if calls := fc.got(); len(calls) != 0 || fc.roomsCalls.Load() != 0 {
		t.Fatalf("backend calls %v", calls)
	}
	if _, c := agentsAs(t, g, "c@x"); c.Handle != "client" {
		t.Fatalf("contact %+v", c)
	}
}

func TestAgentsListIsCachedPerLogin(t *testing.T) {
	fc := newFakeChat()
	cfg := chatAPIConfig(t, newPageHub(t), fc)
	var recCalls atomic.Int32
	inner := cfg.AgentRecords
	cfg.AgentRecords = func(ctx context.Context) (map[string]AgentRecord, error) { recCalls.Add(1); return inner(ctx) }
	g := newTestHandler(cfg).(*gate)
	now := time.Unix(1000, 0)
	g.chat.nowFn = func() time.Time { return now }
	_, a1 := agentsAs(t, g, chatOp)
	_, a2 := agentsAs(t, g, chatOp)
	if recCalls.Load() != 1 || !reflect.DeepEqual(a1, a2) {
		t.Fatalf("a quick second list asked again: records %d", recCalls.Load())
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
