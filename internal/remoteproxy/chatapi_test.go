package remoteproxy

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeChat is a ChatBackend that records each call with the login it was
// given.
type fakeChat struct {
	mu    sync.Mutex
	calls []string
	// sendErr, histErr, readErr and sumErr, when set, are the answers.
	sendErr, histErr, readErr, sumErr error
	replay                            bool // Send answers created false
	page                              ChatPage
	summary                           map[string]map[string]ChatAgentSummary // by login

	events  chan ChatEvent
	end     chan struct{} // a send ends the open Events stream
	streams atomic.Int32
}

func newFakeChat() *fakeChat {
	return &fakeChat{events: make(chan ChatEvent, 16), end: make(chan struct{}),
		summary: map[string]map[string]ChatAgentSummary{
			chatOp: {"boss": {}, "w1": {Unread: 2, LastOther: t0, LastID: "m-op"}, "w2": {}},
			"c@x":  {"w1": {Unread: 1, LastOther: t0, LastID: "m-c"}},
		}}
}

func (f *fakeChat) record(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, s)
}

func (f *fakeChat) got() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeChat) Send(_ context.Context, login, agent, key, text string) (ChatMessage, bool, error) {
	f.record(fmt.Sprintf("send %s %s %s %s", login, agent, key, text))
	if f.sendErr != nil {
		return ChatMessage{}, false, f.sendErr
	}
	return ChatMessage{ID: "m-" + key, Dir: "in", Text: text, Time: t0, Delivery: "pending"}, !f.replay, nil
}

func (f *fakeChat) History(_ context.Context, reader, login, agent, before string, limit int) (ChatPage, error) {
	f.record(fmt.Sprintf("history %s %s %s %s %d", reader, login, agent, before, limit))
	if f.histErr != nil {
		return ChatPage{}, f.histErr
	}
	return f.page, nil
}

func (f *fakeChat) MarkRead(_ context.Context, login, agent, id string) error {
	f.record(fmt.Sprintf("read %s %s %s", login, agent, id))
	return f.readErr
}

func (f *fakeChat) Summary(_ context.Context, login string) (map[string]ChatAgentSummary, error) {
	f.record("summary " + login)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sumErr != nil {
		return nil, f.sumErr
	}
	out := map[string]ChatAgentSummary{}
	for k, v := range f.summary[login] {
		out[k] = v
	}
	return out, nil
}

func (f *fakeChat) setSummary(login, agent string, s ChatAgentSummary) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.summary[login] == nil {
		f.summary[login] = map[string]ChatAgentSummary{}
	}
	f.summary[login][agent] = s
}

func (f *fakeChat) Events(ctx context.Context, each func(ChatEvent)) error {
	f.streams.Add(1)
	each(ChatEvent{Kind: ChatEventOpen})
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-f.end:
			return io.EOF
		case ev := <-f.events:
			each(ev)
		}
	}
}

func chatAPIConfig(t *testing.T, hub *pageHub, fc *fakeChat) Config {
	t.Helper()
	cfg := chatConfig(t, hub)
	cfg.Chat = fc
	return cfg
}

// chatPost is a browser's same-origin JSON post.
func chatPost(h http.Handler, login, target, body string, hdr ...string) *httptest.ResponseRecorder {
	req := proxyRequest("POST", target, strings.NewReader(body))
	req.Header.Set("Tailscale-User-Login", login)
	for k, v := range map[string]string{"Origin": "https://" + testServeHost, "Sec-Fetch-Site": "same-origin", "Content-Type": "application/json"} {
		req.Header.Set(k, v)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		if hdr[i+1] == "" {
			req.Header.Del(hdr[i])
		} else {
			req.Header.Set(hdr[i], hdr[i+1])
		}
	}
	rw := httptest.NewRecorder()
	h.ServeHTTP(rw, req)
	return rw
}

// Every chat route forwards the verified login, and never a body, query or
// header value, as the login or the reader.
func TestChatRoutesForwardTheVerifiedLogin(t *testing.T) {
	for _, login := range []string{chatOp, "c@x"} {
		fc := newFakeChat()
		h := NewHandler(chatAPIConfig(t, newPageHub(t), fc))
		spoof := []string{"X-Lever-Login", "evil@x", "X-Forwarded-User", "evil@x", "Cookie", "login=evil@x"}
		rw := chatDo(h, login, "GET", "/lever/api/conversations/w1/messages?login=evil@x&reader=evil@x&before=m9&limit=5", spoof...)
		if rw.Code != http.StatusOK {
			t.Fatalf("%s history: %d %s", login, rw.Code, rw.Body)
		}
		if rw := chatPost(h, login, "/lever/api/conversations/w1/messages?login=evil@x", `{"text":"hi","key":"k1"}`, spoof...); rw.Code != http.StatusCreated {
			t.Fatalf("%s post: %d %s", login, rw.Code, rw.Body)
		}
		if rw := chatPost(h, login, "/lever/api/conversations/w1/read?reader=evil@x", `{"id":"m1"}`, spoof...); rw.Code != http.StatusNoContent {
			t.Fatalf("%s read: %d %s", login, rw.Code, rw.Body)
		}
		// A login or reader in the body is not a field of the route: refused, and
		// the backend never sees it.
		for _, body := range []string{`{"text":"hi","key":"k2","login":"evil@x"}`, `{"text":"hi","key":"k2","reader":"evil@x"}`} {
			if rw := chatPost(h, login, "/lever/api/conversations/w1/messages", body); rw.Code != http.StatusBadRequest {
				t.Errorf("%s post %s: %d, want 400", login, body, rw.Code)
			}
		}
		if rw := chatPost(h, login, "/lever/api/conversations/w1/read", `{"id":"m1","login":"evil@x"}`); rw.Code != http.StatusBadRequest {
			t.Errorf("%s read with a login: %d, want 400", login, rw.Code)
		}
		want := []string{
			fmt.Sprintf("history %s %s w1 m9 5", login, login),
			fmt.Sprintf("send %s w1 k1 hi", login),
			fmt.Sprintf("read %s w1 m1", login),
		}
		if got := fc.got(); strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("%s: backend calls\n got %q\nwant %q", login, got, want)
		}
	}
}

// A broker 403 is the page's 403, for an operator and a contact alike, on
// every route; nothing of the broker's answer passes but the fixed word.
func TestChatBackendRefusalIsThePagesRefusal(t *testing.T) {
	for _, login := range []string{chatOp, "c@x"} {
		fc := newFakeChat()
		no := &ChatError{Status: http.StatusForbidden, Word: "secret broker text"}
		fc.sendErr, fc.histErr, fc.readErr = no, no, no
		h := NewHandler(chatAPIConfig(t, newPageHub(t), fc))
		for _, rw := range []*httptest.ResponseRecorder{
			chatDo(h, login, "GET", "/lever/api/conversations/w3/messages"),
			chatPost(h, login, "/lever/api/conversations/w3/messages", `{"text":"hi","key":"k1"}`),
			chatPost(h, login, "/lever/api/conversations/w3/read", `{"id":"m1"}`),
		} {
			if rw.Code != http.StatusForbidden || errorWord(rw) != "not-allowed" || strings.Contains(rw.Body.String(), "secret") {
				t.Errorf("%s: %d %s, want 403 not-allowed", login, rw.Code, rw.Body)
			}
		}
	}
}

func TestChatRefusalWords(t *testing.T) {
	for _, c := range []struct {
		err    error
		status int
		word   string
	}{
		{&ChatError{400, "too-long"}, 400, "too-long"},
		{&ChatError{400, "bad-key"}, 400, "bad-key"},
		{&ChatError{400, "<script>"}, 400, "bad-request"},
		{&ChatError{403, "import-off"}, 403, "not-allowed"},
		{&ChatError{409, "key-reused"}, 409, "key-reused"},
		{&ChatError{409, "not-running"}, 409, "not-running"},
		{&ChatError{409, "no-record"}, 409, "not-running"},
		{&ChatError{409, "imported"}, 409, "conflict"},
		{&ChatError{429, "rate"}, 429, "rate"},
		{&ChatError{429, "busy"}, 429, "busy"},
		{&ChatError{429, "<b>"}, 429, "rate"},
		{&ChatError{503, "unavailable"}, 503, "unavailable"},
		{&ChatError{500, "x"}, 503, "unavailable"},
		{errors.New("dial unix: no such file"), 503, "unavailable"},
	} {
		if s, w := chatRefusal(c.err); s != c.status || w != c.word {
			t.Errorf("%v: %d %s, want %d %s", c.err, s, w, c.status, c.word)
		}
	}
}

// A contact's post to an agent whose session is not fresh is 409 and never
// reaches the backend; an operator's is not checked.
func TestChatContactPostNeedsAFreshSession(t *testing.T) {
	fc := newFakeChat()
	cfg := chatAPIConfig(t, newPageHub(t), fc)
	cfg.ContactSession = func(agent string) error { return errors.New("started before the skill changed") }
	h := NewHandler(cfg)
	rw := chatPost(h, "c@x", "/lever/api/conversations/w1/messages", `{"text":"hi","key":"k1"}`)
	if rw.Code != http.StatusConflict || errorWord(rw) != "not-fresh" || strings.Contains(rw.Body.String(), "skill") {
		t.Fatalf("contact post: %d %s", rw.Code, rw.Body)
	}
	if got := fc.got(); len(got) != 0 {
		t.Fatalf("the backend was asked: %v", got)
	}
	if rw := chatPost(h, chatOp, "/lever/api/conversations/w1/messages", `{"text":"hi","key":"k1"}`); rw.Code != http.StatusCreated {
		t.Fatalf("operator post: %d", rw.Code)
	}
	cfg.ContactSession = nil
	h = NewHandler(cfg)
	if rw := chatPost(h, "c@x", "/lever/api/conversations/w1/messages", `{"text":"hi","key":"k2"}`); rw.Code != http.StatusConflict {
		t.Fatalf("no session check: %d, want 409", rw.Code)
	}
}

// 201 for a new post and 200 for a replay, both with the message.
func TestChatPostCreatedAndReplay(t *testing.T) {
	fc := newFakeChat()
	h := NewHandler(chatAPIConfig(t, newPageHub(t), fc))
	for _, replay := range []bool{false, true} {
		fc.replay = replay
		rw := chatPost(h, chatOp, "/lever/api/conversations/w1/messages", `{"text":"hello","key":"k1"}`)
		want := http.StatusCreated
		if replay {
			want = http.StatusOK
		}
		var m ChatMessage
		if rw.Code != want || json.Unmarshal(rw.Body.Bytes(), &m) != nil || m.ID != "m-k1" || m.Dir != "in" || m.Text != "hello" {
			t.Fatalf("replay %v: %d %s", replay, rw.Code, rw.Body)
		}
		if ct := rw.Header().Get("Content-Type"); ct != "application/json" {
			t.Fatalf("content type %q", ct)
		}
	}
}

func TestChatPostRefusals(t *testing.T) {
	fc := newFakeChat()
	h := NewHandler(chatAPIConfig(t, newPageHub(t), fc))
	path := "/lever/api/conversations/w1/messages"
	for _, c := range []struct {
		name, body string
		hdr        []string
		status     int
		word       string
	}{
		{"no origin", `{"text":"a","key":"k"}`, []string{"Origin", ""}, 403, "origin"},
		{"cross site", `{"text":"a","key":"k"}`, []string{"Origin", "https://evil.test"}, 403, ""},
		{"a form", `text=a`, []string{"Content-Type", "application/x-www-form-urlencoded"}, 415, "content-type"},
		{"not json", `hello`, nil, 400, "bad-request"},
		{"two objects", `{"text":"a","key":"k"}{}`, nil, 400, "bad-request"},
		{"too big", `{"text":"` + strings.Repeat("a", chatPostLimit) + `","key":"k"}`, nil, 400, "too-long"},
	} {
		rw := chatPost(h, chatOp, path, c.body, c.hdr...)
		if rw.Code != c.status || (c.word != "" && errorWord(rw) != c.word) {
			t.Errorf("%s: %d %s, want %d %s", c.name, rw.Code, rw.Body, c.status, c.word)
		}
	}
	for _, m := range []string{"PUT", "DELETE", "PATCH"} {
		if rw := chatDo(h, chatOp, m, path); rw.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: %d", m, rw.Code)
		}
	}
	if rw := chatDo(h, chatOp, "GET", "/lever/api/conversations/w1/read"); rw.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET read: %d", rw.Code)
	}
	for _, p := range []string{"/lever/api/conversations", "/lever/api/conversations/", "/lever/api/conversations/W1/messages",
		"/lever/api/conversations/w1", "/lever/api/conversations/w1/other", "/lever/api/conversations/w1/messages/x"} {
		if rw := chatDo(h, chatOp, "GET", p); rw.Code != http.StatusNotFound {
			t.Errorf("GET %s: %d, want 404", p, rw.Code)
		}
	}
	for _, q := range []string{"limit=0", "limit=201", "limit=x", "before=" + strings.Repeat("a", 129)} {
		if rw := chatDo(h, chatOp, "GET", path+"?"+q); rw.Code != http.StatusBadRequest {
			t.Errorf("?%s: %d, want 400", q, rw.Code)
		}
	}
	if got := fc.got(); len(got) != 0 {
		t.Fatalf("the backend was asked: %v", got)
	}
}

// The person's own page carries no unread list (the operator view's).
func TestChatHistoryAnswer(t *testing.T) {
	fc := newFakeChat()
	fc.page = ChatPage{Messages: []ChatMessage{{ID: "m1", Dir: "out", Text: "hello", Time: t0}}, More: true, Unread: []string{"m1"}}
	h := NewHandler(chatAPIConfig(t, newPageHub(t), fc))
	rw := chatDo(h, chatOp, "GET", "/lever/api/conversations/w1/messages")
	var page map[string]json.RawMessage
	if rw.Code != http.StatusOK || json.Unmarshal(rw.Body.Bytes(), &page) != nil {
		t.Fatalf("%d %s", rw.Code, rw.Body)
	}
	if _, ok := page["unread"]; ok || string(page["more"]) != "true" || !strings.Contains(string(page["messages"]), `"dir":"out"`) {
		t.Fatalf("page %s", rw.Body)
	}
	fc.page = ChatPage{}
	if rw := chatDo(h, chatOp, "GET", "/lever/api/conversations/w1/messages"); !strings.Contains(rw.Body.String(), `"messages":[]`) {
		t.Fatalf("an empty page: %s", rw.Body)
	}
}

// Without a backend every chat route answers 503.
func TestChatRoutesWithoutABackend(t *testing.T) {
	h := NewHandler(chatConfig(t, newPageHub(t)))
	for _, rw := range []*httptest.ResponseRecorder{
		chatDo(h, chatOp, "GET", "/lever/api/conversations/w1/messages"),
		chatPost(h, chatOp, "/lever/api/conversations/w1/messages", `{"text":"hi","key":"k1"}`),
		chatPost(h, chatOp, "/lever/api/conversations/w1/read", `{"id":"m1"}`),
		chatDo(h, chatOp, "GET", chatEventsPath),
	} {
		if rw.Code != http.StatusServiceUnavailable {
			t.Errorf("%d %s, want 503", rw.Code, rw.Body)
		}
	}
}

// Every method on each hub chat prefix is refused for an operator and a
// contact, before the hub sees it; so is an events stream that could carry
// a chat subject.
func TestHubChatRoutesAreRefused(t *testing.T) {
	hub := newPageHub(t)
	h := NewHandler(chatAPIConfig(t, hub, newFakeChat()))
	paths := []string{
		"/api/v1/chat/conversations/dm:agent:x:user:y/messages", "/api/v1/chat/dms", "/api/v1/chat/spaces", "/api/v1/chat",
		"/api/v1/Chat/dms", "/api/v1/messages", "/api/v1/messages/m1", "/api/v1/message-channels", "/api/v1/conversations",
		"/api/v1/conversations/c1/messages", "/api/v1/conversations/resolve", "/api/v1/notifications",
		"/api/v1/agents/a1/message", "/api/v1/agents/a1/messages/stream", "/api/v1/agents/a1/outbound-message",
		"/api/v1/agents/a1/message-logs", "/api/v1/projects/p1/agents/a1/message", "/api/v1/projects/p1/agents/a1/messages",
		"/api/v1/projects/p1/message-logs/stream",
	}
	for _, login := range []string{chatOp, "c@x"} {
		for _, p := range paths {
			for _, m := range []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"} {
				if rw := chatDo(h, login, m, p, "Origin", "https://"+testServeHost); rw.Code != http.StatusForbidden {
					t.Errorf("%s %s %s: %d, want 403", login, m, p, rw.Code)
				}
			}
		}
		for _, q := range []string{"", "sub=user.u-op.chat.>", "sub=user.u-op.chat.dm", "sub=project.p1.>", "sub=project.>",
			"sub=project.p1.CHAT.message", "sub=user.>", "sub=project.*.chat.message", "sub=user.u-op.*",
			"sub=project.p1.agent.>&sub=project.p1.chat.topic"} {
			if rw := chatDo(h, login, "GET", "/events?"+q); rw.Code != http.StatusForbidden {
				t.Errorf("%s /events?%s: %d, want 403", login, q, rw.Code)
			}
		}
	}
	if got := hub.reached(); len(got) != 0 {
		t.Fatalf("the hub was reached: %v", got)
	}
	// An operator's stream of agent states still reaches the hub.
	if rw := chatDo(h, chatOp, "GET", "/events?sub=project.p1.agent.status&sub=broker.>"); rw.Code != http.StatusOK {
		t.Fatalf("an agent stream: %d", rw.Code)
	}
}

func TestChatEventsRequest(t *testing.T) {
	for q, refused := range map[string]bool{
		"": true, "sub=": false, "sub=project.p1.agent.>": true, "sub=project.*.agent.>": true,
		"sub=notification.>": true, "sub=user.u1.notification": true, "sub=chat": true, "sub=a.b.c.chat": true,
		"sub=project.p1.agent.chat": true, "sub=agent.a1.>": true, "sub=agent.>": true, "sub=>": true, "sub=*.p1.chat": true,
		"sub=user.u1.*": true, "sub=Notification.>": true, "sub=agent.a1.chat": true, "sub=agent.a1.status": false,
		"sub=user.u1.message": true, "sub=project.p1.user.message": true, "sub=agent.a1.Message": true,
		"sub=project.p1.agent.status": false, "sub=project.p1.agent.*": true, "sub=broker.>": false,
	} {
		req := proxyRequest("GET", "/events?"+q, nil)
		if got := chatEventsRequest(req.URL.Query()); got != refused {
			t.Errorf("?%s: refused %v, want %v", q, got, refused)
		}
	}
}

// eventsStream opens /lever/api/events as login on a real server and
// returns its lines as they come.
func eventsStream(t *testing.T, srv *httptest.Server, login string) (<-chan string, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+chatEventsPath, nil)
	req.Host = testServeHost
	req.Header.Set("Tailscale-User-Login", login)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("events: %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	lines := make(chan string, 64)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			if sc.Text() != "" {
				lines <- sc.Text()
			}
		}
	}()
	return lines, func() { cancel(); resp.Body.Close() }
}

func nextLine(t *testing.T, lines <-chan string, what string) string {
	t.Helper()
	select {
	case l, ok := <-lines:
		if !ok {
			t.Fatalf("%s: the stream closed", what)
		}
		return l
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: no line", what)
	}
	return ""
}

type chatEventsEnv struct {
	fc  *fakeChat
	g   *gate
	srv *httptest.Server
	rev *revocation
}

func startChatEvents(t *testing.T) *chatEventsEnv {
	t.Helper()
	e := &chatEventsEnv{fc: newFakeChat(), rev: &revocation{}}
	cfg := chatAPIConfig(t, newPageHub(t), e.fc)
	cfg.LoginCurrent = e.rev.current
	e.g = NewHandler(cfg).(*gate)
	e.g.revokeEvery = 20 * time.Millisecond
	e.g.events.backoffMin, e.g.events.backoffMax = 10*time.Millisecond, 20*time.Millisecond
	e.srv = httptest.NewServer(e.g)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { RunChatEvents(ctx, e.g); close(done) }()
	t.Cleanup(func() { cancel(); <-done; e.srv.Close() })
	eventually(t, "the backend stream", func() bool { return e.fc.streams.Load() == 1 })
	return e
}

// A login receives only its own events, as the agent's name; text never.
func TestChatEventsOnlyTheLoginsOwn(t *testing.T) {
	e := startChatEvents(t)
	op, closeOp := eventsStream(t, e.srv, chatOp)
	defer closeOp()
	c, closeC := eventsStream(t, e.srv, "c@x")
	defer closeC()
	eventually(t, "two subscribers", func() bool {
		e.g.events.mu.Lock()
		defer e.g.events.mu.Unlock()
		return len(e.g.events.subs) == 2
	})
	e.fc.events <- ChatEvent{Kind: ChatEventMessage, Login: "c@x", Agent: "w1", ID: "m1", FromAgent: true}
	e.fc.events <- ChatEvent{Kind: ChatEventRead, Login: "OP@X", Agent: "w2", ID: "m2"}
	if l := nextLine(t, c, "contact"); l != "event: update" {
		t.Fatalf("contact got %q", l)
	}
	if l := nextLine(t, c, "contact data"); l != `data: {"agent":"w1"}` {
		t.Fatalf("contact got %q", l)
	}
	if l := nextLine(t, op, "operator"); l != "event: update" {
		t.Fatalf("operator got %q", l)
	}
	if l := nextLine(t, op, "operator data"); l != `data: {"agent":"w2"}` {
		t.Fatalf("operator got %q: another login's event", l)
	}
	// A sentinel for the contact, sent after the operator's event: the
	// stream is in order, so another login's event would come first.
	e.fc.events <- ChatEvent{Kind: ChatEventMessage, Login: "c@x", Agent: "w1", ID: "m3", FromAgent: true}
	if l := nextLine(t, c, "contact sentinel"); l != "event: update" {
		t.Fatalf("contact got %q", l)
	}
	if l := nextLine(t, c, "contact sentinel data"); l != `data: {"agent":"w1"}` {
		t.Fatalf("the contact got another login's event: %q", l)
	}
}

// The backend stream's end, and its return, reach every browser as reload.
func TestChatEventsReloadAfterTheStreamEnds(t *testing.T) {
	e := startChatEvents(t)
	op, closeOp := eventsStream(t, e.srv, chatOp)
	defer closeOp()
	eventually(t, "a subscriber", func() bool {
		e.g.events.mu.Lock()
		defer e.g.events.mu.Unlock()
		return len(e.g.events.subs) == 1
	})
	e.fc.end <- struct{}{}
	if l := nextLine(t, op, "reload"); l != "event: reload" {
		t.Fatalf("got %q", l)
	}
	eventually(t, "the reconnect", func() bool { return e.fc.streams.Load() == 2 })
}

// A revoked login's stream closes.
func TestChatEventsRevokedLoginStreamCloses(t *testing.T) {
	e := startChatEvents(t)
	op, closeOp := eventsStream(t, e.srv, chatOp)
	defer closeOp()
	e.rev.revoke(chatOp)
	deadline := time.After(5 * time.Second)
	for {
		select {
		case _, ok := <-op:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatal("the stream outlived the revocation")
		}
	}
}

func TestChatEventsKeepAlive(t *testing.T) {
	e := startChatEvents(t)
	e.g.eventsEvery = 20 * time.Millisecond
	op, closeOp := eventsStream(t, e.srv, chatOp)
	defer closeOp()
	if l := nextLine(t, op, "keep-alive"); !strings.HasPrefix(l, ":") {
		t.Fatalf("got %q", l)
	}
}

func TestChatEventsFanOutBounds(t *testing.T) {
	ev := newChatEvents()
	ch, cancel := ev.subscribe("a@x")
	defer cancel()
	for i := range chatSubBuffer + 5 {
		ev.publish(ChatEvent{Kind: ChatEventMessage, Login: "a@x", Agent: "w1", ID: fmt.Sprint(i)})
	}
	var last ChatEvent
	for range chatSubBuffer {
		last = <-ch
	}
	if last.Kind != ChatEventReload {
		t.Fatalf("an overflowing subscriber's last event is %+v, want a reload", last)
	}
	if ch, _ := ev.subscribe(""); ch != nil {
		t.Fatal("an empty login subscribed")
	}
	for range maxChatSubsPerLogin {
		ev.subscribe("b@x")
	}
	if ch, _ := ev.subscribe("B@X"); ch != nil {
		t.Fatal("a login went past its subscriber bound")
	}
}
