package remoteproxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// importHub serves one DM, the contact's with w1, in pages by cursor, and
// records every request.
type importHub struct {
	*httptest.Server
	mu    sync.Mutex
	seen  []string
	pages map[string]string // cursor -> body
	fail  bool
}

const importDM = "/api/v1/chat/conversations/dm:agent:" + agentW1 + ":user:" + contactUID + "/messages"

func newImportHub(t *testing.T) *importHub {
	h := &importHub{pages: map[string]string{
		"": `{"messages":[
 {"id":"a2","sender":"agent:w1","senderId":"id-w1","type":"instruction","msg":"second answer","createdAt":"2026-10-06T10:03:00Z"},
 {"id":"c2","sender":"user:c@x","senderId":"u-contact","type":"instruction","msg":"second question","createdAt":"2026-10-06T10:02:00Z"},
 {"id":"s1","sender":"agent:w1","senderId":"id-w1","type":"state-change","msg":"went idle","createdAt":"2026-10-06T10:02:30Z"},
 {"id":"x1","sender":"agent:w2","senderId":"id-w2","type":"instruction","msg":"another agent","createdAt":"2026-10-06T10:02:40Z"},
 {"id":"h1","sender":"system","senderId":"hub","type":"system","msg":"hub line","createdAt":"2026-10-06T10:02:50Z"}],
 "nextCursor":"cur-1"}`,
		"cur-1": `{"messages":[
 {"id":"a1","sender":"agent:w1","senderId":"id-w1","type":"instruction","msg":"first answer","createdAt":"2026-10-06T10:01:00Z"},
 {"id":"c1","sender":"user:c@x","senderId":"u-contact","type":"instruction","msg":"first question","createdAt":"2026-10-06T10:00:00Z"},
 {"id":"u2","sender":"user:other@x","senderId":"u-other","type":"instruction","msg":"someone else","createdAt":"2026-10-06T10:00:30Z"}]}`,
	}}
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, _ := r.Cookie(sessionCookieName)
		h.mu.Lock()
		h.seen = append(h.seen, r.Method+" "+r.URL.RequestURI())
		fail, body, ok := h.fail, h.pages[r.URL.Query().Get("cursor")], false
		h.mu.Unlock()
		if c == nil || c.Value != "sess-c" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/api/v1/auth/me":
			_, _ = io.WriteString(w, `{"id":"`+contactUID+`"}`)
			return
		case r.URL.Path == importDM && !fail:
			ok = body != ""
		}
		if !ok {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(h.Close)
	return h
}

func (h *importHub) reached() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.seen)
}

type contactSession struct{}

func (contactSession) Cookie(_ context.Context, login string) (string, error) {
	if login == "c@x" {
		return "sess-c", nil
	}
	return "", fmt.Errorf("no session for %s", login)
}
func (contactSession) Invalidate(string, string) {}

// fakeImporter is the broker half.
type fakeImporter struct {
	mu       sync.Mutex
	imported map[string][]string
	rooms    map[string][]string
	got      map[string][]ChatMessage // login/agent -> rows
}

func (f *fakeImporter) Imported(_ context.Context, login string) ([]string, error) {
	return f.imported[login], nil
}

func (f *fakeImporter) Summary(_ context.Context, login string) (map[string]ChatAgentSummary, error) {
	out := map[string]ChatAgentSummary{}
	for _, a := range f.rooms[login] {
		out[a] = ChatAgentSummary{}
	}
	return out, nil
}

func (f *fakeImporter) Import(_ context.Context, login, agent string, msgs []ChatMessage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.got == nil {
		f.got = map[string][]ChatMessage{}
	}
	f.got[login+"/"+agent] = msgs
	return nil
}

func importSource(t *testing.T, hub *importHub) ImportSource {
	cfg := Config{Target: mustURL(t, hub.URL)}
	return ImportSource{Logins: []string{"c@x"}, Session: contactSession{},
		Agents: func(context.Context) (map[string]string, error) {
			return map[string]string{"w1": agentW1, "w2": agentW2, "boss": agentMgr}, nil
		},
		WhoAmI: hubWhoAmI(cfg), Get: hubGetBody(cfg, importAnswerMax)}
}

func rowsOf(ms []ChatMessage) string {
	var b strings.Builder
	for _, m := range ms {
		fmt.Fprintf(&b, "%s %s|", m.Dir, m.Text)
	}
	return b.String()
}

// Two pages become the person's and the agent's rows in time order; rows
// from neither party, and the hub's status lines, are dropped. Only the
// login's rooms that are not imported are read.
func TestImportHubChats(t *testing.T) {
	hub := newImportHub(t)
	b := &fakeImporter{rooms: map[string][]string{"c@x": {"w1"}}}
	var audit viewAudit
	ImportHubChats(context.Background(), importSource(t, hub), b, audit.add)
	want := "in first question|out first answer|in second question|out second answer|"
	if got := rowsOf(b.got["c@x/w1"]); got != want {
		t.Fatalf("rows\n got %s\nwant %s", got, want)
	}
	if !b.got["c@x/w1"][0].Time.Equal(time.Date(2026, 10, 6, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("time %v", b.got["c@x/w1"][0].Time)
	}
	reads := 0
	for _, s := range hub.reached() {
		if strings.Contains(s, "/chat/") {
			reads++
			if strings.Contains(s, agentW2) || strings.Contains(s, agentMgr) {
				t.Fatalf("an agent the login has no room with was read: %s", s)
			}
		}
	}
	if reads != 2 {
		t.Fatalf("hub reads %v", hub.reached())
	}
	l := audit.last()
	if l.Decision != DecisionImport || l.Agent != "w1" || l.Count == nil || *l.Count != 4 {
		t.Fatalf("audit %+v", l)
	}
	for _, line := range audit.all() {
		if raw, _ := json.Marshal(line); strings.Contains(string(raw), "question") {
			t.Fatalf("audit holds text: %s", raw)
		}
	}
}

// A room already imported, or with no hub record, is not read; a login
// with nothing to do asks for no session.
func TestImportHubChatsSkipsDoneRooms(t *testing.T) {
	hub := newImportHub(t)
	b := &fakeImporter{rooms: map[string][]string{"c@x": {"w1", "gone"}}, imported: map[string][]string{"c@x": {"w1"}}}
	ImportHubChats(context.Background(), importSource(t, hub), b, nil)
	if len(hub.reached()) != 0 || len(b.got) != 0 {
		t.Fatalf("hub %v, imports %v", hub.reached(), b.got)
	}
}

// A hub fault imports nothing and leaves no mark, so the next start tries
// again.
func TestImportHubChatsHubFault(t *testing.T) {
	hub := newImportHub(t)
	hub.pages["cur-1"] = "" // the second page fails
	b := &fakeImporter{rooms: map[string][]string{"c@x": {"w1"}}}
	var audit viewAudit
	ImportHubChats(context.Background(), importSource(t, hub), b, audit.add)
	if len(b.got) != 0 || audit.last().Decision != DecisionImportError || audit.last().Error == "" {
		t.Fatalf("imports %v, audit %+v", b.got, audit.last())
	}
	hub.fail, hub.pages["cur-1"] = false, `{"messages":[]}`
	ImportHubChats(context.Background(), importSource(t, hub), b, audit.add)
	if len(b.got["c@x/w1"]) != 2 {
		t.Fatalf("the retry imported %v", b.got)
	}
}

// A login with no hub session is skipped without a hub read.
func TestImportHubChatsNoSession(t *testing.T) {
	hub := newImportHub(t)
	b := &fakeImporter{rooms: map[string][]string{"d@x": {"w1"}}}
	src := importSource(t, hub)
	src.Logins = []string{"d@x"}
	ImportHubChats(context.Background(), src, b, nil)
	if len(hub.reached()) != 0 || len(b.got) != 0 {
		t.Fatalf("hub %v, imports %v", hub.reached(), b.got)
	}
}

// The cap keeps the newest 2,000 rows.
func TestImportHubChatsKeepsTheNewest(t *testing.T) {
	hub := newImportHub(t)
	page := func(from, n int, next string) string {
		var rows []string
		for i := from; i > from-n; i-- {
			rows = append(rows, fmt.Sprintf(`{"id":"m%d","sender":"user:c@x","senderId":"u-contact","msg":"row %d","createdAt":"%s"}`,
				i, i, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(i)*time.Second).Format(time.RFC3339)))
		}
		return `{"messages":[` + strings.Join(rows, ",") + `],"nextCursor":"` + next + `"}`
	}
	hub.pages = map[string]string{}
	for p := range 12 {
		cur := ""
		if p > 0 {
			cur = fmt.Sprintf("p%d", p)
		}
		hub.pages[cur] = page(2400-p*200, 200, fmt.Sprintf("p%d", p+1))
	}
	b := &fakeImporter{rooms: map[string][]string{"c@x": {"w1"}}}
	ImportHubChats(context.Background(), importSource(t, hub), b, nil)
	got := b.got["c@x/w1"]
	if len(got) != importRows || got[0].Text != "row 401" || got[len(got)-1].Text != "row 2400" {
		t.Fatalf("%d rows, first %+v", len(got), got[0])
	}
	reads := 0
	for _, s := range hub.reached() {
		if strings.Contains(s, "/chat/") {
			reads++
		}
	}
	if reads != 10 {
		t.Fatalf("read %d pages for 2,000 rows", reads)
	}
}

func TestNewestRowsByteCap(t *testing.T) {
	big := strings.Repeat("x", importBytes/2)
	rows := []ChatMessage{{Text: big, Time: t0.Add(2 * time.Second)}, {Text: big, Time: t0}, {Text: "small", Time: t0.Add(time.Second)}}
	got := newestRows(rows)
	if len(got) != 2 || got[0].Text != "small" || got[1].Text != big {
		t.Fatalf("kept %d rows", len(got))
	}
}
