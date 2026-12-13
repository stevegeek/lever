package hubimport

import (
	"context"
	"encoding/json"
	"errors"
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
		case strings.HasPrefix(r.URL.Path, "/api/v1/chat/conversations/") && !fail:
			// Another DM: never used.
			body, ok = `{"messages":[]}`, true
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
	switch login {
	case "c@x":
		return "sess-c", nil
	case "new@x":
		return "", errNoRecordedUser
	}
	return "", fmt.Errorf("no session for %s", login)
}
func (contactSession) Invalidate(string, string) {}

// fakeImporter is the broker half: it imports the rooms in rooms, refuses
// every other, and fails while fail is set.
type fakeImporter struct {
	mu    sync.Mutex
	rooms map[string][]string
	got   map[string][]Row // login/agent -> rows
	fail  error
	// skipAll: the broker skips every row it is handed.
	skipAll bool
}

func (f *fakeImporter) Import(_ context.Context, login, agent string, rows []Row) (int, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return 0, 0, f.fail
	}
	if !slices.Contains(f.rooms[login], agent) {
		return 0, 0, &Refused{Reason: "no such room"}
	}
	if f.got == nil {
		f.got = map[string][]Row{}
	}
	f.got[login+"/"+agent] = rows
	if f.skipAll {
		return 0, len(rows), nil
	}
	return len(rows), 0, nil
}

func importSource(t *testing.T, hub *importHub) ImportSource {
	cfg := Hub{Target: mustURL(t, hub.URL)}
	return HubImportSource(cfg, contactSession{}, []string{"c@x"}, map[string]string{"w1": agentW1, "w2": agentW2, "boss": agentMgr})
}

func rowsOf(ms []Row) string {
	var b strings.Builder
	for _, m := range ms {
		fmt.Fprintf(&b, "%s %s|", m.From, m.Text)
	}
	return b.String()
}

func resultsOf(rs []RoomResult) string {
	var b strings.Builder
	for _, r := range rs {
		fmt.Fprintf(&b, "%s/%s read %d imported %d note %q|", r.Login, r.Agent, r.Read, r.Imported, r.Note)
	}
	return b.String()
}

// Two pages become the person's and the agent's rows in time order, each
// with its hub id; rows from neither party (another agent's, another
// user's) and the hub's status lines are dropped. A room the broker
// refuses is skipped with its reason.
func TestImportHubChats(t *testing.T) {
	hub := newImportHub(t)
	b := &fakeImporter{rooms: map[string][]string{"c@x": {"w1"}}}
	var audit viewAudit
	res, err := ImportHubChats(context.Background(), importSource(t, hub), b, audit.add)
	if err != nil {
		t.Fatal(err)
	}
	want := "user first question|agent first answer|user second question|agent second answer|"
	if got := rowsOf(b.got["c@x/w1"]); got != want {
		t.Fatalf("rows\n got %s\nwant %s", got, want)
	}
	if r := b.got["c@x/w1"][0]; !r.Time.Equal(time.Date(2026, 10, 6, 10, 0, 0, 0, time.UTC)) || r.Source != "c1" {
		t.Fatalf("first row %+v", r)
	}
	wantRes := `c@x/boss read 0 imported 0 note "no such room"|c@x/w1 read 4 imported 4 note ""|c@x/w2 read 0 imported 0 note "no such room"|`
	if got := resultsOf(res); got != wantRes {
		t.Fatalf("results\n got %s\nwant %s", got, wantRes)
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
	for _, s := range hub.reached() {
		if !strings.HasPrefix(s, "GET ") {
			t.Fatalf("not a GET: %s", s)
		}
	}
}

// An agent with no usable hub id is skipped without a read.
func TestImportHubChatsBadAgentID(t *testing.T) {
	hub := newImportHub(t)
	b := &fakeImporter{rooms: map[string][]string{"c@x": {"w1"}}}
	src := importSource(t, hub)
	src.Agents = map[string]string{"w1": "../id"}
	res, err := ImportHubChats(context.Background(), src, b, nil)
	if err != nil || len(hub.reached()) != 0 || len(b.got) != 0 || len(res) != 1 || res[0].Note == "" {
		t.Fatalf("results %s, %v; hub %v", resultsOf(res), err, hub.reached())
	}
}

// A hub fault stops the import with an error and hands the room nothing;
// run again, it imports.
func TestImportHubChatsHubFault(t *testing.T) {
	hub := newImportHub(t)
	hub.pages["cur-1"] = "" // the second page fails
	b := &fakeImporter{rooms: map[string][]string{"c@x": {"w1"}}}
	var audit viewAudit
	src := importSource(t, hub)
	src.Agents = map[string]string{"w1": agentW1}
	if _, err := ImportHubChats(context.Background(), src, b, audit.add); err == nil {
		t.Fatal("a hub fault did not fail the import")
	}
	if len(b.got) != 0 || audit.last().Decision != DecisionImportError || audit.last().Error == "" {
		t.Fatalf("imports %v, audit %+v", b.got, audit.last())
	}
	hub.pages["cur-1"] = `{"messages":[]}`
	if _, err := ImportHubChats(context.Background(), src, b, audit.add); err != nil || len(b.got["c@x/w1"]) != 2 {
		t.Fatalf("the retry imported %v, %v", b.got, err)
	}
}

// A broker failure stops the import with an error.
func TestImportHubChatsBrokerFault(t *testing.T) {
	hub := newImportHub(t)
	b := &fakeImporter{rooms: map[string][]string{"c@x": {"w1"}}, fail: errors.New("chat is unavailable")}
	if _, err := ImportHubChats(context.Background(), importSource(t, hub), b, nil); err == nil {
		t.Fatal("a broker failure did not fail the import")
	}
}

// A login with no recorded hub user is skipped with a note and no hub
// read; a login whose session fails stops the import.
func TestImportHubChatsSessions(t *testing.T) {
	hub := newImportHub(t)
	b := &fakeImporter{rooms: map[string][]string{"new@x": {"w1"}}}
	src := importSource(t, hub)
	src.Logins = []string{"new@x"}
	res, err := ImportHubChats(context.Background(), src, b, nil)
	if err != nil || len(hub.reached()) != 0 || len(b.got) != 0 || len(res) != 1 || res[0].Agent != "" || res[0].Note == "" {
		t.Fatalf("results %s, %v; hub %v", resultsOf(res), err, hub.reached())
	}
	src.Logins = []string{"d@x"}
	if _, err := ImportHubChats(context.Background(), src, b, nil); err == nil || len(hub.reached()) != 0 {
		t.Fatalf("a failed session = %v; hub %v", err, hub.reached())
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
	src := importSource(t, hub)
	src.Agents = map[string]string{"w1": agentW1}
	if _, err := ImportHubChats(context.Background(), src, b, nil); err != nil {
		t.Fatal(err)
	}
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

func TestFitBodyCaps(t *testing.T) {
	big := strings.Repeat("x", importBytes/2)
	rows := []Row{{Text: big, Time: t0.Add(2 * time.Second)}, {Text: big, Time: t0}, {Text: "small", Time: t0.Add(time.Second)}}
	got := fitBody(rows)
	if len(got) != 2 || got[0].Text != "small" || got[1].Text != big {
		t.Fatalf("kept %d rows", len(got))
	}
	many := make([]Row, importRows+5)
	for i := range many {
		many[i] = Row{Text: "r", Time: t0.Add(time.Duration(i) * time.Second)}
	}
	if got := fitBody(many); len(got) != importRows || !got[0].Time.Equal(t0.Add(5*time.Second)) {
		t.Fatalf("kept %d rows", len(got))
	}
}

// importRow drops every row the broker would skip, before it counts toward
// the caps.
func TestImportRowChecks(t *testing.T) {
	now := time.Now().UTC()
	ok := hubRow{ID: "m1", Sender: "user:c@x", SenderID: "u", Msg: "hello", CreatedAt: now.Format(time.RFC3339Nano)}
	if _, good := importRow(ok, "u", "a"); !good {
		t.Fatal("a good row was dropped")
	}
	soon := ok
	soon.CreatedAt = now.Add(importSkew - time.Minute).Format(time.RFC3339Nano)
	if _, good := importRow(soon, "u", "a"); !good {
		t.Fatal("a row within the skew was dropped")
	}
	for name, mod := range map[string]func(*hubRow){
		"no id":        func(r *hubRow) { r.ID = "" },
		"bad id":       func(r *hubRow) { r.ID = "a b" },
		"long id":      func(r *hubRow) { r.ID = strings.Repeat("x", 129) },
		"blank text":   func(r *hubRow) { r.Msg = " \n" },
		"control text": func(r *hubRow) { r.Msg = "bell\a" },
		"long text":    func(r *hubRow) { r.Msg = strings.Repeat("x", 16001) },
		"year 0":       func(r *hubRow) { r.CreatedAt = "0000-01-01T00:00:00Z" },
		"future":       func(r *hubRow) { r.CreatedAt = now.Add(importSkew + time.Minute).Format(time.RFC3339Nano) },
		"no time":      func(r *hubRow) { r.CreatedAt = "" },
	} {
		r := ok
		mod(&r)
		if _, good := importRow(r, "u", "a"); good {
			t.Errorf("%s: kept", name)
		}
	}
}

// A row's size counts its hub id as well as its text as JSON carries it.
func TestRowSizeCountsTheID(t *testing.T) {
	if n := rowSize(Row{Source: "abcd", Text: "x\n"}); n != 4+len(`"x\n"`) {
		t.Fatalf("rowSize = %d", n)
	}
}

// Rows the broker would skip do not count toward the 2,000-row cap: real
// rows behind 2,200 future-dated ones are still read and imported.
func TestImportHubChatsJunkDoesNotCrowd(t *testing.T) {
	hub := newImportHub(t)
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	hub.pages = map[string]string{}
	for p := range 11 {
		var rows []string
		for i := range 200 {
			rows = append(rows, fmt.Sprintf(`{"id":"j%d-%d","sender":"user:c@x","senderId":"u-contact","msg":"junk","createdAt":"%s"}`, p, i, future))
		}
		cur := ""
		if p > 0 {
			cur = fmt.Sprintf("p%d", p)
		}
		hub.pages[cur] = `{"messages":[` + strings.Join(rows, ",") + `],"nextCursor":"` + fmt.Sprintf("p%d", p+1) + `"}`
	}
	hub.pages["p11"] = `{"messages":[
 {"id":"a1","sender":"agent:w1","senderId":"id-w1","msg":"real answer","createdAt":"2026-10-06T10:01:00Z"},
 {"id":"c1","sender":"user:c@x","senderId":"u-contact","msg":"real question","createdAt":"2026-10-06T10:00:00Z"}]}`
	b := &fakeImporter{rooms: map[string][]string{"c@x": {"w1"}}}
	src := importSource(t, hub)
	src.Agents = map[string]string{"w1": agentW1}
	res, err := ImportHubChats(context.Background(), src, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := rowsOf(b.got["c@x/w1"]); got != "user real question|agent real answer|" || res[0].Read != 2 {
		t.Fatalf("rows %s, results %s", got, resultsOf(res))
	}
}

// A room that read rows but had every one skipped by the broker fails the
// import, naming the room.
func TestImportHubChatsAllSkippedFails(t *testing.T) {
	hub := newImportHub(t)
	b := &fakeImporter{rooms: map[string][]string{"c@x": {"w1"}}, skipAll: true}
	var audit viewAudit
	src := importSource(t, hub)
	src.Agents = map[string]string{"w1": agentW1}
	_, err := ImportHubChats(context.Background(), src, b, audit.add)
	if err == nil || !strings.Contains(err.Error(), "c@x with w1") || !strings.Contains(err.Error(), "skipped all 4 rows") {
		t.Fatalf("err = %v", err)
	}
	if audit.last().Decision != DecisionImportError {
		t.Fatalf("audit %+v", audit.last())
	}
}
