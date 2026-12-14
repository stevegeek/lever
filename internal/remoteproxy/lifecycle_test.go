package remoteproxy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// verbRec records the runs the lifecycle routes start.
type verbRec struct {
	mu    sync.Mutex
	calls []string // "login agent verb [force]"
	err   error
	block chan struct{}
}

func (v *verbRec) agent(_ context.Context, login, agent, verb string, newConv bool) error {
	v.mu.Lock()
	c := login + " " + agent + " " + verb
	if newConv {
		c += " new"
	}
	v.calls = append(v.calls, c)
	v.mu.Unlock()
	if v.block != nil {
		<-v.block
	}
	return v.err
}

func (v *verbRec) manager(_ context.Context, login, verb string, force bool) error {
	v.mu.Lock()
	c := login + " manager " + verb
	if force {
		c += " force"
	}
	v.calls = append(v.calls, c)
	v.mu.Unlock()
	if v.block != nil {
		<-v.block
	}
	return v.err
}

func (v *verbRec) got() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.calls)
}

// chatOp2 is a second operator.
const chatOp2 = "op2@x"

func lifeConfig(t *testing.T, v *verbRec, recs map[string]AgentRecord) Config {
	cfg := chatConfig(t, newPageHub(t)) // boss manager; w1..w3; contact c@x (w1)
	cfg.AllowedUsers = append(cfg.AllowedUsers, chatOp2)
	if recs != nil {
		cfg.AgentRecords = func(context.Context) (map[string]AgentRecord, error) { return recs, nil }
	}
	cfg.AgentVerb = v.agent
	cfg.ManagerVerb = v.manager
	cfg.NewConversation = func(_ context.Context, login string, force bool) (string, error) {
		return "", v.manager(context.Background(), login, VerbNewConversation, force)
	}
	return cfg
}

func lifePost(h http.Handler, login, agent, verb, body string, hdr ...string) *httpResult {
	rw := newConvPostTo(h, "/lever/api/agents/"+agent+"/"+verb, login, body, hdr...)
	return &httpResult{rw.Code, strings.TrimSpace(rw.Body.String()), rw.Header()}
}

type httpResult struct {
	code int
	body string
	hdr  http.Header
}

// Every verb is the operator's, from the page: a contact, a cross-site or
// originless request, a non-JSON body, an unknown or see-only agent, and
// the manager's Stop are refused before anything runs.
func TestLifecycleRefusals(t *testing.T) {
	v := &verbRec{}
	h := newTestHandler(lifeConfig(t, v, nil))
	for _, verb := range []string{VerbStart, VerbSuspend, VerbRestart, VerbStop, VerbNewConversation} {
		for _, agent := range []string{"boss", "w1"} {
			if r := lifePost(h, "c@x", agent, verb, ""); r.code != http.StatusForbidden || r.body != `{"error":"not-allowed"}` {
				t.Errorf("contact %s %s: %+v", agent, verb, r)
			}
			for name, hdr := range map[string][]string{
				"no origin":    {"Origin", ""},
				"cross origin": {"Origin", "https://evil.test"},
				"cross site":   {"Sec-Fetch-Site", "cross-site"},
				"form":         {"Content-Type", "application/x-www-form-urlencoded"},
			} {
				if r := lifePost(h, chatOp, agent, verb, "{}", hdr...); r.code != http.StatusForbidden && r.code != http.StatusUnsupportedMediaType {
					t.Errorf("%s %s %s: %+v", name, agent, verb, r)
				}
			}
			if rw := chatDo(h, chatOp, "GET", "/lever/api/agents/"+agent+"/"+verb, "Origin", "https://"+testServeHost); rw.Code != http.StatusMethodNotAllowed {
				t.Errorf("GET %s %s: %d", agent, verb, rw.Code)
			}
		}
		for _, agent := range []string{"ghost", "w9"} {
			if r := lifePost(h, chatOp, agent, verb, ""); r.code != http.StatusForbidden || r.body != `{"error":"not-allowed"}` {
				t.Errorf("unknown %s %s: %+v", agent, verb, r)
			}
		}
	}
	if r := lifePost(h, chatOp, "boss", VerbStop, ""); r.code != http.StatusForbidden || r.body != `{"error":"not-allowed"}` {
		t.Errorf("the manager's stop: %+v", r)
	}
	if r := lifePost(h, chatOp, "w1", VerbSuspend, "{"); r.code != http.StatusBadRequest {
		t.Errorf("bad body: %+v", r)
	}
	if got := v.got(); len(got) != 0 {
		t.Fatalf("a refused call ran: %v", got)
	}
	// Not wired: 503, nothing runs.
	cfg := lifeConfig(t, v, nil)
	cfg.AgentVerb, cfg.ManagerVerb = nil, nil
	h = newTestHandler(cfg)
	for _, agent := range []string{"boss", "w1"} {
		if r := lifePost(h, chatOp, agent, VerbSuspend, ""); r.code != http.StatusServiceUnavailable {
			t.Errorf("unwired %s: %+v", agent, r)
		}
	}
}

// The state the page sees decides what a verb may do before it runs: a
// worker's Start of a running one and Restart of one that is not running;
// the manager's Start without a record or while running, Suspend and
// Restart while it is not running, or in a turn without force.
func TestLifecycleStateRefusals(t *testing.T) {
	v := &verbRec{}
	recs := map[string]AgentRecord{"boss": {Phase: "running", Activity: "working"}, "w1": {Phase: "running"}, "w2": {Phase: "suspended"}}
	h := newTestHandler(lifeConfig(t, v, recs))
	for _, tc := range []struct{ agent, verb, word string }{
		{"w1", VerbStart, "running"},
		{"w2", VerbRestart, "not-running"},
		{"boss", VerbStart, "running"},
		{"boss", VerbSuspend, "busy"},
		{"boss", VerbRestart, "busy"},
		{"boss", VerbNewConversation, "busy"},
	} {
		if r := lifePost(h, chatOp, tc.agent, tc.verb, ""); r.code != http.StatusConflict || !strings.Contains(r.body, `"error":"`+tc.word+`"`) {
			t.Errorf("%s %s: %+v", tc.agent, tc.verb, r)
		}
	}
	recs["boss"] = AgentRecord{Phase: "suspended"}
	for _, verb := range []string{VerbSuspend, VerbRestart} {
		if r := lifePost(h, chatOp, "boss", verb, ""); r.code != http.StatusConflict || !strings.Contains(r.body, `"not-running"`) {
			t.Errorf("suspended manager %s: %+v", verb, r)
		}
	}
	delete(recs, "boss")
	if r := lifePost(h, chatOp, "boss", VerbStart, ""); r.code != http.StatusConflict || !strings.Contains(r.body, `"no-record"`) {
		t.Errorf("no record: %+v", r)
	}
	if got := v.got(); len(got) != 0 {
		t.Fatalf("a refused call ran: %v", got)
	}
	// force lets the manager's turn be interrupted, and says so.
	recs["boss"] = AgentRecord{Phase: "running", Activity: "working"}
	if r := lifePost(h, chatOp, "boss", VerbRestart, `{"force":true}`); !done(r) {
		t.Fatalf("forced restart: %+v", r)
	}
	if got := v.got(); !slices.Equal(got, []string{chatOp + " manager restart force"}) {
		t.Fatalf("calls %v", got)
	}
}

// A worker's verb runs on the broker with the login; the manager's on its
// host run. The answer is the outcome within the wait, else 202 with the
// run's id, which the status route follows.
func TestLifecycleRunsAndStatus(t *testing.T) {
	v := &verbRec{}
	var lines lockedLines
	recs := map[string]AgentRecord{"boss": {Phase: "suspended"}, "w1": {Phase: "running"}, "w3": {Phase: "suspended"}}
	cfg := lifeConfig(t, v, recs)
	cfg.Audit = lines.add
	g := newTestHandler(cfg).(*gate)
	g.newConvWaitFor = 2 * time.Second
	// A run that ends within the wait answers its outcome.
	if r := lifePost(g, chatOp, "w2", VerbSuspend, ""); !done(r) {
		t.Fatalf("done within the wait: %+v", r)
	}
	v.mu.Lock()
	v.calls = nil
	v.mu.Unlock()
	g.newConvWaitFor = 10 * time.Millisecond
	for _, tc := range []struct{ agent, verb string }{
		{"w1", VerbRestart}, {"w3", VerbStart}, {"boss", VerbStart},
	} {
		v.block = make(chan struct{})
		r := lifePost(g, chatOp, tc.agent, tc.verb, "")
		close(v.block)
		waitIdle(t, g, tc.agent)
		var ans map[string]string
		if r.code != http.StatusAccepted || json.Unmarshal([]byte(r.body), &ans) != nil || ans["state"] != "starting" || len(ans["id"]) != 32 {
			t.Fatalf("%s %s: %+v", tc.agent, tc.verb, r)
		}
		st := newConvPostTo(g, "/lever/api/agents/"+tc.agent+"/status", chatOp, `{"id":"`+ans["id"]+`"}`)
		if st.Code != http.StatusOK || strings.TrimSpace(st.Body.String()) != `{"state":"ok"}` {
			t.Fatalf("status %s: %d %s", tc.agent, st.Code, st.Body)
		}
		// Another agent's status route does not know the id.
		if st := newConvPostTo(g, "/lever/api/agents/w2/status", chatOp, `{"id":"`+ans["id"]+`"}`); st.Code != http.StatusNotFound {
			t.Fatalf("other agent's status: %d", st.Code)
		}
		if st := newConvPostTo(g, "/lever/api/agents/"+tc.agent+"/status", "c@x", `{"id":"`+ans["id"]+`"}`); st.Code != http.StatusForbidden {
			t.Fatalf("contact's status: %d", st.Code)
		}
	}
	if got := v.got(); !slices.Equal(got, []string{chatOp + " w1 restart", chatOp + " w3 start", chatOp + " manager start"}) {
		t.Fatalf("calls %v", got)
	}
	for _, l := range lines.all() {
		if l.TSLogin != chatOp && l.TSLogin != "c@x" {
			t.Fatalf("audit line without the login: %+v", l)
		}
	}

	// A broker refusal is a fixed word and its reason token; its text never
	// reaches the page.
	v2 := &verbRec{err: &WakeError{Status: http.StatusConflict, Reason: "session-too-large", Err: errors.New("SECRET path /home/x")}}
	g = newTestHandler(lifeConfig(t, v2, recs)).(*gate)
	r := lifePost(g, chatOp, "w1", VerbNewConversation, "")
	if r.code != http.StatusConflict || r.body != `{"error":"refused","reason":"session-too-large"}` {
		t.Fatalf("refused: %+v", r)
	}
	v3 := &verbRec{err: &WakeError{Status: http.StatusConflict, Reason: "<b>x</b>", Err: errors.New("SECRET")}}
	g = newTestHandler(lifeConfig(t, v3, recs)).(*gate)
	if r := lifePost(g, chatOp, "w1", VerbStop, ""); r.body != `{"error":"refused"}` {
		t.Fatalf("an unsafe reason passed: %+v", r)
	}
	v4 := &verbRec{err: &WakeError{Status: http.StatusForbidden, Reason: "not-a-worker", Err: errors.New("x")}}
	g = newTestHandler(lifeConfig(t, v4, recs)).(*gate)
	if r := lifePost(g, chatOp, "w1", VerbStop, ""); r.code != http.StatusForbidden || r.body != `{"error":"not-allowed"}` {
		t.Fatalf("broker 403: %+v", r)
	}
	v5 := &verbRec{err: ErrConfigChanged}
	g = newTestHandler(lifeConfig(t, v5, recs)).(*gate)
	if r := lifePost(g, chatOp, "boss", VerbStart, ""); r.code != http.StatusConflict || r.body != `{"error":"config-changed"}` {
		t.Fatalf("config changed: %+v", r)
	}
	// A restart that suspended the manager and failed to start it says so.
	v6 := &verbRec{err: ErrManagerSuspendedStartFailed}
	recs["boss"] = AgentRecord{Phase: "running"}
	g = newTestHandler(lifeConfig(t, v6, recs)).(*gate)
	if r := lifePost(g, chatOp, "boss", VerbRestart, ""); r.code != http.StatusBadGateway || r.body != `{"error":"suspended-start-failed"}` {
		t.Fatalf("suspended, start failed: %+v", r)
	}
	if r := lifePost(g, chatOp, "boss", VerbRestart, ""); r.code != http.StatusTooManyRequests {
		t.Fatalf("suspended, start failed gave its slot back: %+v", r)
	}
}

// waitIdle waits until agent's run has ended.
func waitIdle(t *testing.T, g *gate, agent string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for g.ops.of(agent).busy() {
		if time.Now().After(deadline) {
			t.Fatalf("%s's run did not end", agent)
		}
		time.Sleep(time.Millisecond)
	}
}

// One run at a time for each agent: a second press while one runs answers
// in-progress and runs nothing.
func TestLifecycleOneRunAtATime(t *testing.T) {
	v := &verbRec{block: make(chan struct{})}
	g := newTestHandler(lifeConfig(t, v, nil)).(*gate)
	g.newConvWaitFor = 10 * time.Millisecond
	if r := lifePost(g, chatOp, "w1", VerbSuspend, ""); r.code != http.StatusAccepted {
		t.Fatalf("%+v", r)
	}
	g.lifeAgent.give("w1")
	if r := lifePost(g, chatOp, "w1", VerbStop, ""); r.code != http.StatusConflict || !strings.Contains(r.body, `"in-progress"`) {
		t.Fatalf("second: %+v", r)
	}
	// Another agent is not held up.
	if r := lifePost(g, chatOp, "w2", VerbSuspend, ""); r.code != http.StatusAccepted {
		t.Fatalf("other agent: %+v", r)
	}
	close(v.block)
	if got := v.got(); len(got) != 2 {
		t.Fatalf("calls %v", got)
	}
}

// done is the answer of a run that finished within the wait.
func done(r *httpResult) bool { return r.code == http.StatusOK && r.body == `{"state":"ok"}` }

// The limits: one call for each agent every 5 seconds, 30 an hour for each
// login, 6 new conversations an hour for each agent. A refusal that changed
// nothing gives its slots back; one after a change does not.
func TestLifecycleLimits(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	v := &verbRec{}
	g := newTestHandler(lifeConfig(t, v, nil)).(*gate)
	g.lifeAgent.now, g.lifeLogin.now, g.newConvs.now = clock, clock, clock
	if r := lifePost(g, chatOp, "w1", VerbSuspend, ""); !done(r) {
		t.Fatalf("%+v", r)
	}
	if r := lifePost(g, chatOp, "w1", VerbStop, ""); r.code != http.StatusTooManyRequests || r.hdr.Get("Retry-After") != "5" {
		t.Fatalf("within 5 s: %+v", r)
	}
	now = now.Add(5 * time.Second)
	if r := lifePost(g, chatOp, "w1", VerbStop, ""); !done(r) {
		t.Fatalf("after 5 s: %+v", r)
	}

	// 30 an hour for the login: the clock moves 2 s a call across three
	// agents, so each agent's 5 s always passes; every call runs, and the
	// 31st is refused.
	now = now.Add(time.Hour)
	agents := []string{"w1", "w2", "w3"}
	for i := range 30 {
		now = now.Add(2 * time.Second)
		if r := lifePost(g, chatOp, agents[i%3], VerbSuspend, ""); !done(r) {
			t.Fatalf("call %d: %+v", i+1, r)
		}
	}
	now = now.Add(2 * time.Second)
	if r := lifePost(g, chatOp, agents[30%3], VerbSuspend, ""); r.code != http.StatusTooManyRequests {
		t.Fatalf("31st: %+v", r)
	}
	// Another login has its own 30.
	now = now.Add(5 * time.Second)
	if r := lifePost(g, chatOp2, "w1", VerbSuspend, ""); !done(r) {
		t.Fatalf("other login: %+v", r)
	}

	// Six new conversations an hour for an agent.
	now = now.Add(time.Hour)
	for i := range 6 {
		now = now.Add(6 * time.Second)
		if r := lifePost(g, chatOp, "w2", VerbNewConversation, ""); !done(r) {
			t.Fatalf("new conversation %d: %+v", i, r)
		}
	}
	now = now.Add(6 * time.Second)
	if r := lifePost(g, chatOp, "w2", VerbNewConversation, ""); r.code != http.StatusTooManyRequests {
		t.Fatalf("seventh: %+v", r)
	}
	now = now.Add(time.Hour)

	// A broker refusal before it acted gives the slots back.
	for _, reason := range []string{"not-running", "phase-changed", "already-running"} {
		v.err = &WakeError{Status: http.StatusConflict, Reason: reason, Err: errors.New("x")}
		for i := range 2 {
			if r := lifePost(g, chatOp, "w1", VerbRestart, ""); r.code != http.StatusConflict {
				t.Fatalf("%s %d: %+v (the slot was spent)", reason, i, r)
			}
		}
	}
	// A refusal the broker marks changed keeps them, whatever its reason,
	// and so does a cap refusal (it may follow a suspend).
	for _, we := range []*WakeError{
		{Status: http.StatusForbidden, Reason: "revoked", Changed: true, Err: errors.New("x")},
		{Status: http.StatusConflict, Reason: "worker-cap", Err: errors.New("x")},
	} {
		v.err = we
		now = now.Add(5 * time.Second)
		if r := lifePost(g, chatOp, "w1", VerbRestart, ""); r.code == http.StatusTooManyRequests {
			t.Fatalf("%+v: %+v", we, r)
		}
		if r := lifePost(g, chatOp, "w1", VerbRestart, ""); r.code != http.StatusTooManyRequests {
			t.Fatalf("%+v gave its slot back: %+v", we, r)
		}
	}
	// A failure after the broker acted keeps it.
	v.err = &WakeError{Status: http.StatusBadGateway, Err: errors.New("x")}
	now = now.Add(5 * time.Second)
	if r := lifePost(g, chatOp, "w1", VerbRestart, ""); r.code != http.StatusBadGateway || r.body != `{"error":"failed"}` {
		t.Fatalf("failed: %+v", r)
	}
	if r := lifePost(g, chatOp, "w1", VerbRestart, ""); r.code != http.StatusTooManyRequests {
		t.Fatalf("after a failure: %+v", r)
	}
}

// The info modal: the operator's, every value as the broker gave it plus
// the network; a contact, an unknown agent and a broker 403 answer the same.
func TestLifecycleInfo(t *testing.T) {
	cfg := lifeConfig(t, &verbRec{}, nil)
	var asked []string
	cfg.AgentInfo = func(_ context.Context, login, agent string) (AgentInfo, error) {
		asked = append(asked, login+" "+agent)
		if agent == "w2" {
			return AgentInfo{}, &WakeError{Status: http.StatusForbidden, Err: errors.New("x")}
		}
		three := 3
		return AgentInfo{Name: agent, Role: "worker", State: "running", Doing: "<img src=x>", Network: "closed", StartedBy: "op", FolderWritable: true, Queued: &three}, nil
	}
	h := newTestHandler(cfg)
	rw := chatDo(h, chatOp, "GET", "/lever/api/agents/w1/info")
	if rw.Code != http.StatusOK || !strings.HasPrefix(rw.Header().Get("Content-Type"), "application/json") ||
		!strings.Contains(rw.Body.String(), `"doing":"\u003cimg src=x\u003e"`) || !strings.Contains(rw.Body.String(), `"rooms":[]`) || !strings.Contains(rw.Body.String(), `"network":"closed"`) ||
		!strings.Contains(rw.Body.String(), `"startedBy":"op"`) || !strings.Contains(rw.Body.String(), `"folderWritable":true`) || !strings.Contains(rw.Body.String(), `"queued":3`) || strings.Contains(rw.Body.String(), "_") {
		t.Fatalf("%d %s", rw.Code, rw.Body)
	}
	for _, tc := range []struct{ login, agent string }{{"c@x", "w1"}, {chatOp, "ghost"}, {chatOp, "w2"}} {
		if rw := chatDo(h, tc.login, "GET", "/lever/api/agents/"+tc.agent+"/info"); rw.Code != http.StatusForbidden || strings.TrimSpace(rw.Body.String()) != `{"error":"not-allowed"}` {
			t.Errorf("%v: %d %s", tc, rw.Code, rw.Body)
		}
	}
	if !slices.Equal(asked, []string{chatOp + " w1", chatOp + " w2"}) {
		t.Fatalf("asked %v", asked)
	}
}

// Start on a stopped worker is a new conversation in the broker and spends
// a new-conversation slot; a broker refusal after it suspended (a session
// that cannot be saved) keeps its slots.
func TestLifecycleStartOnStoppedCountsAsNewConversation(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	v := &verbRec{}
	recs := map[string]AgentRecord{"boss": {Phase: "running"}, "w1": {Phase: "stopped"}}
	g := newTestHandler(lifeConfig(t, v, recs)).(*gate)
	g.lifeAgent.now, g.lifeLogin.now, g.newConvs.now = clock, clock, clock
	for i := range 6 {
		now = now.Add(6 * time.Second)
		if r := lifePost(g, chatOp, "w1", VerbStart, ""); !done(r) {
			t.Fatalf("start %d: %+v", i, r)
		}
	}
	// The broker is told the path the proxy chose.
	if got := v.got(); len(got) != 6 || got[0] != chatOp+" w1 start new" {
		t.Fatalf("calls %v", got)
	}
	now = now.Add(6 * time.Second)
	if r := lifePost(g, chatOp, "w1", VerbNewConversation, ""); r.code != http.StatusTooManyRequests {
		t.Fatalf("seventh: %+v", r)
	}
	recs["w2"] = AgentRecord{Phase: "running"}
	v.err = &WakeError{Status: http.StatusConflict, Reason: "session-too-large", Err: errors.New("x")}
	if r := lifePost(g, chatOp, "w2", VerbNewConversation, ""); r.code != http.StatusConflict {
		t.Fatalf("too large: %+v", r)
	}
	if r := lifePost(g, chatOp, "w2", VerbNewConversation, ""); r.code != http.StatusTooManyRequests {
		t.Fatalf("a refusal after a suspend gave its slot back: %+v", r)
	}
}

// The info answer is cached for each agent for 5 seconds: the broker is
// asked once in that time, whoever asks; the tier is checked every time.
func TestLifecycleInfoCached(t *testing.T) {
	cfg := lifeConfig(t, &verbRec{}, nil)
	asked := 0
	cfg.AgentInfo = func(_ context.Context, login, agent string) (AgentInfo, error) {
		asked++
		return AgentInfo{Name: agent, Role: "worker", State: "running", Rooms: []string{"r"}}, nil
	}
	g := newTestHandler(cfg).(*gate)
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	g.infos.now = func() time.Time { return now }
	get := func(login, agent string) int { return chatDo(g, login, "GET", "/lever/api/agents/"+agent+"/info").Code }
	if get(chatOp, "w1") != http.StatusOK || get(chatOp2, "w1") != http.StatusOK || asked != 1 {
		t.Fatalf("asked %d", asked)
	}
	if get("c@x", "w1") != http.StatusForbidden {
		t.Fatal("a contact read the cached info")
	}
	if get(chatOp, "w2") != http.StatusOK || asked != 2 {
		t.Fatalf("another agent: asked %d", asked)
	}
	now = now.Add(infoFor)
	if get(chatOp, "w1") != http.StatusOK || asked != 3 {
		t.Fatalf("after 5 s: asked %d", asked)
	}
}

// A manager button that ran asks the broker for its system line, with the
// login and the verb; one that failed, and a worker's verb (whose line the
// broker writes itself), ask for none.
func TestLifecycleManagerLine(t *testing.T) {
	v := &verbRec{}
	recs := map[string]AgentRecord{"boss": {Phase: "suspended"}, "w1": {Phase: "running"}}
	cfg := lifeConfig(t, v, recs)
	var mu sync.Mutex
	var lines []string
	called := make(chan struct{}, 4)
	cfg.ManagerLine = func(_ context.Context, login, verb string) error {
		mu.Lock()
		lines = append(lines, login+" "+verb)
		mu.Unlock()
		called <- struct{}{}
		return nil
	}
	g := newTestHandler(cfg).(*gate)
	if r := lifePost(g, chatOp, "boss", VerbStart, ""); !done(r) {
		t.Fatalf("start: %+v", r)
	}
	select {
	case <-called:
	case <-time.After(5 * time.Second):
		t.Fatal("no manager line asked for")
	}
	waitIdle(t, g, "boss")
	if r := lifePost(g, chatOp, "w1", VerbSuspend, ""); !done(r) {
		t.Fatalf("worker suspend: %+v", r)
	}
	waitIdle(t, g, "w1")
	g.lifeAgent.hits = nil
	v.err = ErrManagerNoRecord
	if r := lifePost(g, chatOp, "boss", VerbStart, ""); r.code != http.StatusConflict {
		t.Fatalf("failed start: %+v", r)
	}
	waitIdle(t, g, "boss")
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(lines, []string{chatOp + " start"}) {
		t.Fatalf("lines %v", lines)
	}
}
