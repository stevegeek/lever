package remoteproxy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// viewHub records every request that reaches it: the operator view reads
// no hub route.
type viewHub struct {
	*httptest.Server
	mu   sync.Mutex
	seen []string
}

func newViewHub(t *testing.T) *viewHub {
	h := &viewHub{}
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.seen = append(h.seen, r.Method+" "+r.URL.RequestURI())
		h.mu.Unlock()
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(h.Close)
	return h
}

func (h *viewHub) reached() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.seen)
}

type viewAudit struct {
	mu    sync.Mutex
	lines []AuditLine
}

func (a *viewAudit) add(l AuditLine) { a.mu.Lock(); a.lines = append(a.lines, l); a.mu.Unlock() }

func (a *viewAudit) last() AuditLine {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lines[len(a.lines)-1]
}

func (a *viewAudit) all() []AuditLine { a.mu.Lock(); defer a.mu.Unlock(); return slices.Clone(a.lines) }

// opSession hands out the operator's session only.
type opSession struct{}

func (opSession) Cookie(context.Context, string) (string, error) { return "sess-op", nil }
func (opSession) Invalidate(string, string)                      {}

func viewConfig(t *testing.T, hub *viewHub, fc *fakeChat, audit *viewAudit) Config {
	t.Helper()
	return Config{Target: mustURL(t, hub.URL), Session: opSession{}, ServeHost: testServeHost,
		AllowedUsers:   []string{"op@x", "c@x", "d@x"},
		Contacts:       map[string][]string{"c@x": {"w1", "boss"}, "d@x": {"w1"}},
		ContactSee:     map[string][]string{"c@x": {"w2"}},
		ContactSession: func(string) error { return nil },
		ChatAgent:      "boss",
		Workers:        []string{"w1", "w2"},
		Chat:           fc,
		AgentRecords: func(context.Context) (map[string]AgentRecord, error) {
			return map[string]AgentRecord{"boss": {ID: agentMgr, Phase: "running"},
				"w1": {ID: agentW1, Phase: "running", Activity: "working"}, "w2": {ID: agentW2, Phase: "suspended"}}, nil
		},
		Labels: func() map[string]string { return map[string]string{"w1": "Via Roma"} },
		Audit:  audit.add,
	}
}

func viewDo(h http.Handler, login, method, target string) *httptest.ResponseRecorder {
	return contactDo(h, login, method, target, "")
}

func TestOperatorViewListsContacts(t *testing.T) {
	hub, fc, audit := newViewHub(t), newFakeChat(), &viewAudit{}
	h := NewHandler(viewConfig(t, hub, fc, audit))
	rw := viewDo(h, "op@x", "GET", "/lever/api/contacts")
	if rw.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rw.Code, rw.Body)
	}
	want := `{"contacts":[{"login":"c@x","agents":[{"name":"boss","label":"","state":"running"},` +
		`{"name":"w1","label":"Via Roma","state":"running"}]},{"login":"d@x","agents":[{"name":"w1","label":"Via Roma","state":"running"}]}]}`
	if got := strings.TrimSpace(rw.Body.String()); got != want {
		t.Fatalf("list\n got %s\nwant %s", got, want)
	}
	for k, want := range map[string]string{"Content-Type": "application/json", "Cache-Control": "no-store", "Content-Security-Policy": "sandbox"} {
		if rw.Header().Get(k) != want {
			t.Errorf("%s = %q, want %q", k, rw.Header().Get(k), want)
		}
	}
	if len(hub.reached()) != 0 || len(fc.got()) != 0 {
		t.Fatalf("the list reads no hub route and no chat: %v %v", hub.reached(), fc.got())
	}
	l := audit.last()
	if l.Decision != DecisionOperatorView || l.Count == nil || *l.Count != 2 || l.TSLogin != "op@x" {
		t.Fatalf("audit %+v", l)
	}
}

func TestOperatorViewRefusesContacts(t *testing.T) {
	hub, fc, audit := newViewHub(t), newFakeChat(), &viewAudit{}
	h := NewHandler(viewConfig(t, hub, fc, audit))
	for _, method := range []string{"GET", "HEAD", "POST", "DELETE"} {
		for _, p := range []string{"/lever/api/contacts", "/lever/api/contacts/c%40x/agents/w1/messages", "/lever/api/contacts/x"} {
			rw := viewDo(h, "c@x", method, p)
			if rw.Code != http.StatusForbidden || audit.last().Decision != DecisionDenyContact {
				t.Fatalf("%s %s as a contact: %d %s (%s)", method, p, rw.Code, rw.Body, audit.last().Decision)
			}
		}
	}
	if len(hub.reached()) != 0 || len(fc.got()) != 0 {
		t.Fatalf("a refused request went on: %v %v", hub.reached(), fc.got())
	}
}

func TestOperatorViewOnlyReads(t *testing.T) {
	hub, fc, audit := newViewHub(t), newFakeChat(), &viewAudit{}
	h := NewHandler(viewConfig(t, hub, fc, audit))
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		for _, p := range []string{"/lever/api/contacts", "/lever/api/contacts/c%40x/agents/w1/messages"} {
			rw := viewDo(h, "op@x", method, p)
			if rw.Code != http.StatusMethodNotAllowed || rw.Header().Get("Allow") != "GET, HEAD" {
				t.Fatalf("%s %s: %d Allow=%q", method, p, rw.Code, rw.Header().Get("Allow"))
			}
		}
	}
	if len(hub.reached()) != 0 || len(fc.got()) != 0 {
		t.Fatal("a write must not reach the chat or the hub")
	}
}

func TestOperatorViewNeedsTheChatPage(t *testing.T) {
	hub, fc, audit := newViewHub(t), newFakeChat(), &viewAudit{}
	cfg := viewConfig(t, hub, fc, audit)
	cfg.ChatAgent = ""
	viewDo(NewHandler(cfg), "op@x", "GET", "/lever/api/contacts")
	if len(fc.got()) != 0 {
		t.Fatal("with the chat page off there is no operator view")
	}
	if got := hub.reached(); len(got) != 1 || got[0] != "GET /lever/api/contacts" {
		t.Fatalf("with the page off the path is the hub's, as every /lever path is: %v", got)
	}
}

func viewMessages(t *testing.T, rw *httptest.ResponseRecorder) viewAnswer {
	t.Helper()
	if rw.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rw.Code, rw.Body)
	}
	var a viewAnswer
	if err := json.Unmarshal(rw.Body.Bytes(), &a); err != nil {
		t.Fatal(err)
	}
	return a
}

const viewC = "/lever/api/contacts/c%40x/agents/w1/messages"

// The operator reads the contact's room from the store, as the reader: the
// broker decides. Rows after the contact's mark carry read false.
func TestOperatorViewReadsTheContactsRoom(t *testing.T) {
	hub, fc, audit := newViewHub(t), newFakeChat(), &viewAudit{}
	fc.page = ChatPage{More: true, Unread: []string{"m3"}, Messages: []ChatMessage{
		{ID: "m1", Dir: "out", Text: "old", Time: t0, Imported: true},
		{ID: "m2", Dir: "in", Text: "from the contact", Time: t0, Delivery: "ok"},
		{ID: "m3", Dir: "out", Text: "not yet read", Time: t0},
	}}
	h := NewHandler(viewConfig(t, hub, fc, audit))
	a := viewMessages(t, viewDo(h, "op@x", "GET", viewC+"?before=m9&limit=20&login=op@x&reader=c@x"))
	if got := fc.got(); !slices.Equal(got, []string{"history op@x c@x w1 m9 20"}) {
		t.Fatalf("backend calls %v", got)
	}
	if a.Contact != "c@x" || a.Agent != "w1" || a.NextCursor != "m1" || len(a.Messages) != 3 {
		t.Fatalf("answer %+v", a)
	}
	want := []viewRow{
		{ID: "m1", From: "agent", Text: "old", CreatedAt: "2026-10-07T12:00:00Z", Read: true, Imported: true},
		{ID: "m2", From: "contact", Text: "from the contact", CreatedAt: "2026-10-07T12:00:00Z", Read: true},
		{ID: "m3", From: "agent", Text: "not yet read", CreatedAt: "2026-10-07T12:00:00Z", Read: false},
	}
	if !slices.Equal(a.Messages, want) {
		t.Fatalf("rows\n got %+v\nwant %+v", a.Messages, want)
	}
	if len(hub.reached()) != 0 {
		t.Fatalf("the view read the hub: %v", hub.reached())
	}
	l := audit.last()
	if l.Decision != DecisionOperatorView || l.Contact != "c@x" || l.Agent != "w1" || l.Count == nil || *l.Count != 3 {
		t.Fatalf("audit %+v", l)
	}
	for _, line := range audit.all() {
		if b, _ := json.Marshal(line); strings.Contains(string(b), "not yet read") {
			t.Fatalf("audit holds message text: %s", b)
		}
	}
	// The last page has no cursor.
	fc.page.More = false
	if a := viewMessages(t, viewDo(h, "op@x", "GET", viewC)); a.NextCursor != "" {
		t.Fatalf("cursor on the last page: %+v", a)
	}
}

// The broker decides who reads: its 403 passes through, for a login that
// is not a configured contact too.
func TestOperatorViewBrokerRefusalPassesThrough(t *testing.T) {
	hub, fc, audit := newViewHub(t), newFakeChat(), &viewAudit{}
	h := NewHandler(viewConfig(t, hub, fc, audit))
	fc.histErr = &ChatError{Status: http.StatusForbidden, Word: "not-allowed"}
	for _, p := range []string{viewC, "/lever/api/contacts/z%40x/agents/w2/messages"} {
		rw := viewDo(h, "op@x", "GET", p)
		if rw.Code != http.StatusForbidden || !strings.Contains(rw.Body.String(), `"not-allowed"`) ||
			audit.last().Decision != DecisionDenyOperatorView {
			t.Fatalf("%s: %d %s", p, rw.Code, rw.Body)
		}
	}
	fc.histErr = &ChatError{Status: http.StatusServiceUnavailable, Word: "unavailable"}
	if rw := viewDo(h, "op@x", "GET", viewC); rw.Code != http.StatusServiceUnavailable || audit.last().Error == "" {
		t.Fatalf("broker down: %d %s %+v", rw.Code, rw.Body, audit.last())
	}
}

func TestOperatorViewQuery(t *testing.T) {
	hub, fc, audit := newViewHub(t), newFakeChat(), &viewAudit{}
	h := NewHandler(viewConfig(t, hub, fc, audit))
	for _, q := range []string{"limit=0", "limit=201", "limit=x", "before=" + strings.Repeat("a", 129)} {
		if rw := viewDo(h, "op@x", "GET", viewC+"?"+q); rw.Code != http.StatusBadRequest {
			t.Errorf("?%s: %d", q, rw.Code)
		}
	}
	if len(fc.got()) != 0 {
		t.Fatalf("a bad query reached the backend: %v", fc.got())
	}
	cfg := viewConfig(t, hub, nil, audit)
	cfg.Chat = nil
	if rw := viewDo(NewHandler(cfg), "op@x", "GET", viewC); rw.Code != http.StatusServiceUnavailable {
		t.Fatalf("no chat backend: %d", rw.Code)
	}
}

// A login holding "/" stays one path segment.
func TestOperatorViewLoginEncoding(t *testing.T) {
	hub, fc, audit := newViewHub(t), newFakeChat(), &viewAudit{}
	cfg := viewConfig(t, hub, fc, audit)
	h := NewHandler(cfg)
	viewMessages(t, viewDo(h, "op@x", "GET", "/lever/api/contacts/a%2Bb%40x/agents/w1/messages"))
	if got := fc.got(); !slices.Equal(got, []string{"history op@x a+b@x w1  0"}) {
		t.Fatalf("backend calls %v", got)
	}
}
