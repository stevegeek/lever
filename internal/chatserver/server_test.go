package chatserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/hostledger"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
)

const (
	inst  = "8c1f0a52-3b7e-4c19-9a55-0d2f6b7e41aa"
	other = "1d2e3f40-5a6b-4c7d-8e9f-a0b1c2d3e4f5"
)

var (
	rm    = ids.Room(inst, "room:plans")
	op    = "user:" + inst + "/op@example.com"
	alpha = "agent:" + inst + "/alpha"
	beta  = "agent:" + inst + "/beta"
	t0    = time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
)

func msgID(instance string, n int) string { return fmt.Sprintf("%s.%032x", instance, n) }

// instID is inst's identity: the supervising instance of handlerServer,
// which signs its record and its messages.
var instID = sync.OnceValue(func() *identity.Identity {
	k, err := identity.NewServerKey()
	if err != nil {
		panic(err)
	}
	id, err := identity.FromSeed(inst, k.Seed())
	if err != nil {
		panic(err)
	}
	return id
})

// signed is m with inst's signature over its fields.
func signed(m msgstore.Message) msgstore.Message {
	m.Sig = instID().SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind,
		Tier: m.Tier, Time: m.Time, Text: m.Text})
	return m
}

func message(n int) msgstore.Message {
	return signed(msgstore.Message{ID: msgID(inst, n), Room: rm, From: op, To: []string{alpha}, Kind: msgstore.KindMsg,
		Text: fmt.Sprintf("message %d", n), Time: t0.Add(time.Duration(n) * time.Second), Tier: "operator",
		States: map[string]string{alpha: msgstore.StatePending}})
}

// handlerServer is a local server of inst with no transport, for calling
// the handler directly with a caller in the context. Its clock is t0, and
// rm has a record of inst's with op, alpha and beta open since an hour
// before.
func handlerServer(t *testing.T) *Server {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "store")
	st, err := msgstore.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{cfg: Config{Local: inst, SupervisorKey: instID().PublicKey()}, tenants: map[string]*tenant{},
		stores: map[string]*msgstore.Store{}, refused: &refusedKeys{}, now: func() time.Time { return t0 }}
	ten := &tenant{instance: inst, store: st}
	if err := s.openRecords(ten, dir); err != nil {
		t.Fatal(err)
	}
	s.tenants[inst] = ten
	since := t0.Add(-time.Hour)
	b := sign(t, instID(), rm, 1, since, since, ent(instID(), since, time.Time{}, "alpha", "beta", "op@example.com"))
	if a := do(t, s, local, "PUT", "/v1/rooms/"+rm, b); a.code != 200 {
		t.Fatalf("put rm: %d %s", a.code, a.body)
	}
	return s
}

type answer struct {
	code int
	body []byte
}

func (a answer) word() string {
	var e ErrorAnswer
	_ = json.Unmarshal(a.body, &e)
	return e.Error
}

// do calls the handler as who (nil: no caller), with body JSON-encoded
// unless it is already bytes.
func do(t *testing.T, s *Server, who *Caller, method, path string, body any) answer {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, ok := body.([]byte)
		if !ok {
			var err error
			if b, err = json.Marshal(body); err != nil {
				t.Fatal(err)
			}
		}
		rd = bytes.NewReader(b)
	}
	if pp, ok := prodPaths.Load(s); ok {
		var raw []byte
		if rd != nil {
			raw, _ = io.ReadAll(rd)
		}
		return pp.(*prodPath).do(t, who, method, path, raw)
	}
	req := httptest.NewRequest(method, path, rd)
	req.Header.Set(ProtocolHeader, "3")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if who != nil {
		req = req.WithContext(context.WithValue(req.Context(), callerKey{}, *who))
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return answer{rec.Code, rec.Body.Bytes()}
}

var local = &Caller{Instance: inst, Key: instID().PublicKey()}

func postPath(room string) string { return "/v1/rooms/" + room + "/messages" }

// TestNoRouteWithoutAuthentication: every route, and an unknown one,
// answers 401 to a request whose connection proved no instance.
func TestNoRouteWithoutAuthentication(t *testing.T) {
	s := handlerServer(t)
	for _, c := range []struct{ method, path string }{
		{"GET", "/v1/hello"},
		{"POST", postPath(rm)},
		{"GET", postPath(rm)},
		{"POST", "/v1/rooms/" + rm + "/marks"},
		{"PUT", "/v1/rooms/" + rm + "/files/" + strings.Repeat("a", 64)},
		{"GET", "/v1/rooms/" + rm + "/files/" + strings.Repeat("a", 64) + "?message=" + msgID(inst, 1)},
		{"POST", "/v1/summary"},
		{"GET", "/nope"},
	} {
		var body any
		if c.method == "POST" {
			body = map[string]string{}
		}
		a := do(t, s, nil, c.method, c.path, body)
		if a.code != 401 || a.word() != WordUnauthenticated {
			t.Errorf("%s %s = %d %s", c.method, c.path, a.code, a.body)
		}
		bad := &Caller{Instance: "not-a-uuid"}
		if a := do(t, s, bad, c.method, c.path, body); a.code != 401 {
			t.Errorf("%s %s with a bad caller = %d", c.method, c.path, a.code)
		}
	}
	if a := do(t, s, local, "GET", "/nope", nil); a.code != 404 || a.word() != WordNotFound {
		t.Fatalf("unknown route = %d %s", a.code, a.body)
	}
}

func TestHello(t *testing.T) {
	s := handlerServer(t)
	a := do(t, s, local, "GET", "/v1/hello", nil)
	var h Hello
	if a.code != 200 || json.Unmarshal(a.body, &h) != nil || h.Protocol != Protocol || h.Caller != inst || h.Card != nil {
		t.Fatalf("hello = %d %s", a.code, a.body)
	}
	if a := do(t, s, local, "GET", "/v1/hello", []byte("{}")); a.code != 400 {
		t.Fatalf("hello with a body = %d", a.code)
	}
}

// TestPost: a post is numbered, a replay answers the same number, other
// content is a conflict, and a reused key answers the message holding it.
func TestPost(t *testing.T) {
	s := handlerServer(t)
	m := message(1)
	m.Key = "k1"
	for i := 0; i < 2; i++ {
		a := do(t, s, local, "POST", postPath(rm), m)
		var pa PostAnswer
		if a.code != 200 || json.Unmarshal(a.body, &pa) != nil || pa.Seq != 1 || pa.Epoch == 0 {
			t.Fatalf("post %d = %d %s", i, a.code, a.body)
		}
	}
	c := m
	c.Text = "changed"
	if a := do(t, s, local, "POST", postPath(rm), signed(c)); a.code != 409 || a.word() != WordConflict {
		t.Fatalf("changed replay = %d %s", a.code, a.body)
	}
	k := message(2)
	k.Key = "k1"
	a := do(t, s, local, "POST", postPath(rm), k)
	var e ErrorAnswer
	if a.code != 409 || json.Unmarshal(a.body, &e) != nil || e.Error != WordKeyReused || e.Message == nil || e.Message.ID != m.ID || e.Message.Seq != 1 {
		t.Fatalf("reused key = %d %s", a.code, a.body)
	}
	if a := do(t, s, local, "POST", postPath(rm), message(3)); a.code != 200 || !strings.Contains(string(a.body), `"seq":2`) {
		t.Fatalf("next post = %d %s", a.code, a.body)
	}
	sys := message(4)
	sys.Kind, sys.From, sys.Tier, sys.To = msgstore.KindSystem, "system:"+inst, "", nil
	if a := do(t, s, local, "POST", postPath(rm), signed(sys)); a.code != 200 {
		t.Fatalf("system post = %d %s", a.code, a.body)
	}
}

// TestPostRefusals: an id or sender of another instance, and an addressee
// or recipient with no open span, is 403; a room of an instance not served
// is 404; every malformed field is 400; nothing is stored.
func TestPostRefusals(t *testing.T) {
	s := handlerServer(t)
	otherRoom := ids.Room(other, "room:plans")
	cases := []struct {
		name   string
		room   string
		change func(*msgstore.Message)
		code   int
	}{
		{"room of another instance", otherRoom, func(m *msgstore.Message) { m.Room = otherRoom }, 404},
		{"not a room", "nope", func(m *msgstore.Message) { m.Room = "nope" }, 400},
		{"body names another room", rm, func(m *msgstore.Message) { m.Room = ids.Room(inst, "room:other") }, 400},
		{"id of another instance", rm, func(m *msgstore.Message) { m.ID = msgID(other, 1) }, 403},
		{"stage 1 id", rm, func(m *msgstore.Message) { m.ID = strings.Repeat("a", 32) }, 400},
		{"sender of another instance", rm, func(m *msgstore.Message) { m.From = "user:" + other + "/op@example.com" }, 403},
		{"system sender on a msg", rm, func(m *msgstore.Message) { m.From = "system:" + inst }, 400},
		{"system kind from a person", rm, func(m *msgstore.Message) { m.Kind = msgstore.KindSystem }, 400},
		{"system of another instance", rm, func(m *msgstore.Message) { m.Kind, m.From = msgstore.KindSystem, "system:"+other }, 400},
		{"no kind", rm, func(m *msgstore.Message) { m.Kind = "" }, 400},
		{"bad tier", rm, func(m *msgstore.Message) { m.Tier = "admin" }, 400},
		{"addressee of another instance", rm, func(m *msgstore.Message) { m.To = []string{"agent:" + other + "/alpha"} }, 403},
		{"addressee not a party", rm, func(m *msgstore.Message) { m.To = []string{"alpha"} }, 400},
		{"recipient of another instance", rm, func(m *msgstore.Message) {
			m.States = map[string]string{"agent:" + other + "/alpha": msgstore.StatePending}
		}, 403},
		{"recipient a person", rm, func(m *msgstore.Message) { m.States = map[string]string{op: msgstore.StatePending} }, 400},
		{"bad state", rm, func(m *msgstore.Message) { m.States = map[string]string{alpha: "ok"} }, 400},
		{"seq set", rm, func(m *msgstore.Message) { m.Seq = 5 }, 400},
		{"imported", rm, func(m *msgstore.Message) { m.Imported = true }, 400},
		{"no sig", rm, func(m *msgstore.Message) { m.Sig = "" }, 403},
		{"bad text", rm, func(m *msgstore.Message) { m.Text = "a‮b" }, 400},
		{"too long", rm, func(m *msgstore.Message) { m.Text = strings.Repeat("a", msgstore.MaxText+1) }, 400},
		{"no time", rm, func(m *msgstore.Message) { m.Time = time.Time{} }, 400},
		{"key on an agent's message", rm, func(m *msgstore.Message) { m.From, m.Key = alpha, "k1" }, 400},
		{"key on a system message", rm, func(m *msgstore.Message) {
			m.Kind, m.From, m.Tier, m.To, m.Key = msgstore.KindSystem, "system:"+inst, "", nil, "k1"
		}, 400},
	}
	many := make([]string, 65)
	for i := range many {
		many[i] = fmt.Sprintf("agent:%s/a%d", inst, i)
	}
	cases = append(cases, struct {
		name   string
		room   string
		change func(*msgstore.Message)
		code   int
	}{"65 addressees", rm, func(m *msgstore.Message) { m.To = many }, 400})
	for _, c := range cases {
		m := message(1)
		c.change(&m)
		if m.Sig != "" {
			m = signed(m)
		}
		if a := do(t, s, local, "POST", postPath(c.room), m); a.code != c.code {
			t.Errorf("%s = %d %s, want %d", c.name, a.code, a.body, c.code)
		}
	}
	if ms, _, _ := s.tenants[inst].store.Page(rm, 0, 0, 0); len(ms) != 0 {
		t.Fatalf("refused posts stored %d messages", len(ms))
	}
}

// TestStrictBodies: the body cap, unknown fields, trailing data, the wrong
// content type and malformed JSON are all refused.
func TestStrictBodies(t *testing.T) {
	s := handlerServer(t)
	good, _ := json.Marshal(message(1))
	open := func(tail string) []byte { return append(bytes.Clone(bytes.TrimSuffix(good, []byte("}"))), tail...) }
	unknown := open(`,"extra":1}`)
	big := open(`,"pad":"` + strings.Repeat("a", MaxBody) + `"}`)
	for name, c := range map[string]struct {
		body []byte
		code int
		word string
	}{
		"unknown field": {unknown, 400, WordBadRequest},
		"trailing data": {append(bytes.Clone(good), `{}`...), 400, WordBadRequest},
		"not JSON":      {[]byte("hello"), 400, WordBadRequest},
		"two values":    {append(bytes.Clone(good), good...), 400, WordBadRequest},
		"over the cap":  {big, 413, WordTooLarge},
	} {
		if a := do(t, s, local, "POST", postPath(rm), c.body); a.code != c.code || a.word() != c.word {
			t.Errorf("%s = %d %s", name, a.code, a.body)
		}
	}
	req := httptest.NewRequest("POST", postPath(rm), bytes.NewReader(good))
	req.Header.Set(ProtocolHeader, "3")
	req.Header.Set("Content-Type", "text/plain")
	req = req.WithContext(context.WithValue(req.Context(), callerKey{}, *local))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Fatalf("text/plain = %d", rec.Code)
	}
}

// TestPostImported: an imported row is an ordinary post by the room's
// owner: numbered, signed in the import form (the message form is
// refused), from a user or an agent of the caller, with nothing a message
// adds.
func TestPostImported(t *testing.T) {
	s := handlerServer(t)
	idn, who, room, from := instID(), local, rm, alpha
	row := msgstore.Message{ID: msgID(idn.ID(), 1), Room: room, From: from, Text: "an old answer", Time: t0.Add(-time.Minute), Imported: true}
	importSig := func(m msgstore.Message) string {
		return idn.SignImport(identity.ImportFields{ID: m.ID, Room: m.Room, From: m.From, Time: m.Time, Text: m.Text})
	}
	asMessage := row
	asMessage.Sig = idn.SignMessage(identity.MessageFields{ID: row.ID, Room: row.Room, From: row.From, Time: row.Time, Text: row.Text})
	if a := do(t, s, who, "POST", postPath(room), asMessage); a.code != 403 {
		t.Fatalf("message-form signature = %d %s", a.code, a.body)
	}
	row.Sig = importSig(row)
	// The import form does not pass as a message.
	live := row
	live.Imported, live.Kind = false, msgstore.KindMsg
	if a := do(t, s, who, "POST", postPath(room), live); a.code != 403 {
		t.Fatalf("import-form signature on a message = %d %s", a.code, a.body)
	}
	for name, c := range map[string]struct {
		change func(*msgstore.Message)
		code   int
	}{
		"kind":     {func(m *msgstore.Message) { m.Kind = msgstore.KindMsg }, 400},
		"tier":     {func(m *msgstore.Message) { m.Tier = "operator" }, 400},
		"key":      {func(m *msgstore.Message) { m.Key = "k1" }, 400},
		"to":       {func(m *msgstore.Message) { m.To = []string{from} }, 400},
		"states":   {func(m *msgstore.Message) { m.States = map[string]string{from: msgstore.StatePending} }, 400},
		"system":   {func(m *msgstore.Message) { m.From = "system:" + idn.ID() }, 400},
		"other":    {func(m *msgstore.Message) { m.From = "agent:" + other + "/alpha" }, 403},
		"tampered": {func(m *msgstore.Message) { m.Text = "another text" }, 403},
	} {
		bad := row
		c.change(&bad)
		if a := do(t, s, who, "POST", postPath(room), bad); a.code != c.code {
			t.Errorf("%s = %d %s, want %d", name, a.code, a.body, c.code)
		}
	}
	if a := do(t, s, who, "POST", postPath(room), row); a.code != 200 || !strings.Contains(string(a.body), `"seq":1`) {
		t.Fatalf("import = %d %s", a.code, a.body)
	}
	// Run again: the same row answers its number, nothing is stored twice.
	if a := do(t, s, who, "POST", postPath(room), row); a.code != 200 || !strings.Contains(string(a.body), `"seq":1`) {
		t.Fatalf("import again = %d %s", a.code, a.body)
	}
	ms, _, _ := s.tenants[who.Instance].store.Page(room, 0, 0, 0)
	if len(ms) != 1 || !ms[0].Imported || ms[0].Seq != 1 {
		t.Fatalf("stored = %+v", ms)
	}
}

// TestHistory: paging by number, the strict query, a room with no record
// and one of an instance not served.
func TestHistory(t *testing.T) {
	s := handlerServer(t)
	for i := 1; i <= 5; i++ {
		if a := do(t, s, local, "POST", postPath(rm), message(i)); a.code != 200 {
			t.Fatal(a.code)
		}
	}
	get := func(q string) (Page, answer) {
		a := do(t, s, local, "GET", postPath(rm)+q, nil)
		var p Page
		_ = json.Unmarshal(a.body, &p)
		return p, a
	}
	if p, a := get("?limit=2"); a.code != 200 || len(p.Messages) != 2 || !p.More || p.Messages[0].Seq != 4 {
		t.Fatalf("newest two = %d %s", a.code, a.body)
	}
	if p, _ := get("?after=3"); len(p.Messages) != 2 || p.More || p.Messages[0].Seq != 4 {
		t.Fatalf("after 3 = %+v", p)
	}
	if p, _ := get("?before=3&limit=200"); len(p.Messages) != 2 || p.More || p.Messages[1].Seq != 2 {
		t.Fatalf("before 3 = %+v", p)
	}
	if p, a := get(""); len(p.Messages) != 5 || p.Messages[0].States[alpha] != msgstore.StatePending {
		t.Fatalf("all = %s", a.body)
	}
	empty := ids.Room(inst, "room:empty")
	if a := do(t, s, local, "GET", postPath(empty), nil); a.code != 404 {
		t.Fatalf("a room with no record = %d %s", a.code, a.body)
	}
	for _, q := range []string{"?limit=0", "?limit=201", "?limit=-1", "?before=+1", "?before=x", "?after=1&after=2",
		"?page=1", "?before=18446744073709551616", "?limit=", "?after=01", "?limit=-0"} {
		if _, a := get(q); a.code != 400 {
			t.Errorf("query %q = %d", q, a.code)
		}
	}
	if a := do(t, s, local, "GET", postPath(ids.Room(other, "room:plans")), nil); a.code != 404 {
		t.Fatalf("another instance's room = %d", a.code)
	}
	if a := do(t, s, local, "GET", "/v1/rooms/"+inst+"%2Fr00/messages", nil); a.code != 400 {
		t.Fatalf("an encoded slash = %d", a.code)
	}
}

// TestHistoryFitsTheCap: a page of the largest messages is trimmed to fit
// the response cap, and says more.
func TestHistoryFitsTheCap(t *testing.T) {
	s := handlerServer(t)
	text := strings.Repeat("<\"", msgstore.MaxText/2) // escapes to the most bytes
	for i := 1; i <= 30; i++ {
		m := message(i)
		m.Text = text
		if _, err := s.tenants[inst].store.Post(m); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{"", "?after=1"} {
		a := do(t, s, local, "GET", postPath(rm)+q, nil)
		var p Page
		if a.code != 200 || json.Unmarshal(a.body, &p) != nil {
			t.Fatalf("page = %d", a.code)
		}
		if len(a.body) > MaxResponse || !p.More || len(p.Messages) == 0 || len(p.Messages) >= 29 {
			t.Fatalf("%q: %d bytes, %d messages, more %v", q, len(a.body), len(p.Messages), p.More)
		}
		if q == "" && p.Messages[len(p.Messages)-1].Seq != 30 || q != "" && p.Messages[0].Seq != 2 {
			t.Fatalf("%q kept the wrong end", q)
		}
	}
}

// TestMarks: read marks and delivery states, and every refusal.
func TestMarks(t *testing.T) {
	s := handlerServer(t)
	m := message(1)
	m.States = map[string]string{alpha: msgstore.StatePending, beta: msgstore.StateQueued}
	if a := do(t, s, local, "POST", postPath(rm), m); a.code != 200 {
		t.Fatal(a.code)
	}
	marks := "/v1/rooms/" + rm + "/marks"
	ok := []Mark{
		{Kind: MarkRead, Reader: op, Upto: m.ID},
		{Kind: MarkRead, Reader: alpha, Upto: m.ID},
		{Kind: MarkDelivery, ID: m.ID, Party: alpha, State: msgstore.StateDelivered},
		{Kind: MarkDelivery, ID: m.ID, Party: beta, State: msgstore.StateExpired},
	}
	for _, mk := range ok {
		if a := do(t, s, local, "POST", marks, mk); a.code != 200 {
			t.Fatalf("%+v = %d %s", mk, a.code, a.body)
		}
	}
	bad := []struct {
		mk   Mark
		code int
	}{
		{Mark{Kind: MarkDelivery, ID: m.ID, Party: alpha, State: msgstore.StateFailed}, 409},
		{Mark{Kind: MarkDelivery, ID: m.ID, Party: "agent:" + inst + "/gamma", State: msgstore.StateFailed}, 403},
		{Mark{Kind: MarkDelivery, ID: m.ID, Party: op, State: msgstore.StateFailed}, 400},
		{Mark{Kind: MarkDelivery, ID: m.ID, Party: "agent:" + other + "/alpha", State: msgstore.StateFailed}, 403},
		{Mark{Kind: MarkDelivery, ID: msgID(other, 1), Party: alpha, State: msgstore.StateFailed}, 400},
		{Mark{Kind: MarkDelivery, ID: m.ID, Party: alpha, State: "ok"}, 400},
		{Mark{Kind: MarkDelivery, ID: m.ID, Party: alpha, State: msgstore.StateFailed, Reader: op}, 400},
		{Mark{Kind: MarkRead, Reader: "user:" + other + "/op@example.com", Upto: m.ID}, 403},
		{Mark{Kind: MarkRead, Reader: "system:" + inst, Upto: m.ID}, 400},
		{Mark{Kind: MarkRead, Reader: op, Upto: msgID(inst, 9)}, 400},
		{Mark{Kind: MarkRead, Reader: op, Upto: m.ID, State: "x"}, 400},
		{Mark{Kind: "wake"}, 400},
	}
	for _, c := range bad {
		if a := do(t, s, local, "POST", marks, c.mk); a.code != c.code {
			t.Errorf("%+v = %d %s, want %d", c.mk, a.code, a.body, c.code)
		}
	}
	if a := do(t, s, local, "POST", "/v1/rooms/"+ids.Room(other, "room:plans")+"/marks", ok[0]); a.code != 404 {
		t.Fatalf("mark in another instance's room = %d", a.code)
	}
}

// TestSummary: counts and ids for each room, the bounds and the refusals.
func TestSummary(t *testing.T) {
	s := handlerServer(t)
	for i := 1; i <= 40; i++ {
		m := message(i)
		m.From = alpha
		if _, err := s.tenants[inst].store.Post(m); err != nil {
			t.Fatal(err)
		}
	}
	empty := ids.Room(inst, "room:empty")
	a := do(t, s, local, "POST", "/v1/summary", SummaryRequest{Reader: op, Rooms: []string{rm, empty}})
	var ans SummaryAnswer
	if a.code != 200 || json.Unmarshal(a.body, &ans) != nil {
		t.Fatalf("summary = %d %s", a.code, a.body)
	}
	got := ans.Rooms[rm]
	if len(ans.Rooms) != 1 || got.Unread != 40 || got.LastOther == nil || got.LastOther.ID != msgID(inst, 40) ||
		len(got.OtherSinceOwn) != MaxSinceOwn || !got.OtherSinceOwn[MaxSinceOwn-1].Equal(t0.Add(40*time.Second)) {
		t.Fatalf("summary = %s", a.body)
	}
	if strings.Contains(string(a.body), "message 1") {
		t.Fatal("a summary carries text")
	}
	tooMany := make([]string, MaxSummaryRooms+1)
	for i := range tooMany {
		tooMany[i] = ids.Room(inst, fmt.Sprintf("room:%d", i))
	}
	for name, c := range map[string]struct {
		req  SummaryRequest
		code int
	}{
		"257 rooms":          {SummaryRequest{Reader: op, Rooms: tooMany}, 400},
		"a room twice":       {SummaryRequest{Reader: op, Rooms: []string{rm, rm}}, 400},
		"another's room":     {SummaryRequest{Reader: op, Rooms: []string{ids.Room(other, "room:plans")}}, 200},
		"another's reader":   {SummaryRequest{Reader: "user:" + other + "/op@example.com", Rooms: []string{rm}}, 403},
		"not a room":         {SummaryRequest{Reader: op, Rooms: []string{"x"}}, 400},
		"system as a reader": {SummaryRequest{Reader: "system:" + inst, Rooms: []string{rm}}, 400},
	} {
		if a := do(t, s, local, "POST", "/v1/summary", c.req); a.code != c.code {
			t.Errorf("%s = %d %s", name, a.code, a.body)
		}
	}
}

// shortDir is a temporary directory with a short path, so a socket in it
// can be bound.
func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "cs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

// TestQueries: only history takes a query.
func TestQueries(t *testing.T) {
	s := handlerServer(t)
	if a := do(t, s, local, "GET", "/v1/hello?x=1", nil); a.code != 400 {
		t.Fatalf("hello with a query = %d", a.code)
	}
	if a := do(t, s, local, "POST", "/v1/summary?x=1", SummaryRequest{Reader: op, Rooms: []string{rm}}); a.code != 400 {
		t.Fatalf("summary with a query = %d", a.code)
	}
	if a := do(t, s, local, "POST", postPath(rm)+"?x=1", message(1)); a.code != 400 {
		t.Fatalf("post with a query = %d", a.code)
	}
}

// TestBindSocketRefuses: the paths a socket is not bound at.
func TestBindSocketRefuses(t *testing.T) {
	d := shortDir(t)
	file := filepath.Join(d, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	open := filepath.Join(d, "open")
	if err := os.Mkdir(open, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	loose := filepath.Join(d, "loose")
	if err := os.Mkdir(loose, 0o700); err != nil {
		t.Fatal(err)
	}
	// Others may read or enter it, though no one else can write it.
	if err := os.Chmod(loose, 0o750); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]string{
		"relative":       "chat.sock",
		"long":           "/" + strings.Repeat("s", MaxSocketPath),
		"a file":         file,
		"an open dir":    filepath.Join(open, "chat.sock"),
		"a readable dir": filepath.Join(loose, "chat.sock"),
	} {
		if s, err := BindSocket(p); err == nil {
			_ = s.Close()
			t.Errorf("%s: bound", name)
		}
	}
	if b, _ := os.ReadFile(file); len(b) != 0 {
		t.Fatal("the file was changed")
	}
	if _, err := os.Lstat(filepath.Join(loose, "chat.sock")); !os.IsNotExist(err) {
		t.Fatalf("a socket was bound: %v", err)
	}
}

// TestBindSocketStale: a socket file left behind by a crash is replaced.
func TestBindSocketStale(t *testing.T) {
	p := filepath.Join(shortDir(t), "chat.sock")
	ln, err := net.Listen("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close()
	s, err := BindSocket(p)
	if err != nil {
		t.Fatalf("a stale socket blocked the bind: %v", err)
	}
	_ = s.Close()
}

// TestPostYearOutOfRange: a time whose UTC year falls outside 1 to 9999
// (JSON cannot hold it) is 400 before any write, and makes no room.
func TestPostYearOutOfRange(t *testing.T) {
	s := handlerServer(t)
	for name, tm := range map[string]time.Time{
		"UTC year 0":     time.Date(1, 1, 1, 0, 30, 0, 0, time.FixedZone("east", 3600)),
		"UTC year 10000": time.Date(9999, 12, 31, 23, 30, 0, 0, time.FixedZone("west", -3600)),
	} {
		m := message(1)
		m.Time = tm
		if a := do(t, s, local, "POST", postPath(rm), signed(m)); a.code != 400 || a.word() != WordBadRequest {
			t.Errorf("%s = %d %s", name, a.code, a.body)
		}
	}
	if has, err := s.tenants[inst].store.HasRoom(rm); err != nil || has {
		t.Fatalf("a refused post made the room: %v %v", has, err)
	}
}

// TestStrictKeys: a repeated key, or a key that matches a field only
// without regard to case, is refused; encoding/json alone would take it.
func TestStrictKeys(t *testing.T) {
	s := handlerServer(t)
	good, _ := json.Marshal(message(1))
	open := func(tail string) []byte { return append(bytes.Clone(bytes.TrimSuffix(good, []byte("}"))), tail...) }
	for name, body := range map[string][]byte{
		"text and TEXT":       open(`,"TEXT":"other"}`),
		"text twice":          open(`,"text":"other"}`),
		"a miscased field":    open(`,"Key":"k1"}`),
		"a state twice":       open(`,"states":{"` + alpha + `":"pending","` + alpha + `":"failed"}}`),
		"a mark in caps":      []byte(`{"KIND":"read","reader":"` + op + `","upto":"` + msgID(inst, 1) + `"}`),
		"a summary key twice": []byte(`{"reader":"` + op + `","rooms":[],"reader":"` + alpha + `"}`),
	} {
		path := postPath(rm)
		switch {
		case strings.HasPrefix(name, "a mark"):
			path = "/v1/rooms/" + rm + "/marks"
		case strings.HasPrefix(name, "a summary"):
			path = "/v1/summary"
		}
		if a := do(t, s, local, "POST", path, body); a.code != 400 || a.word() != WordBadRequest {
			t.Errorf("%s = %d %s", name, a.code, a.body)
		}
	}
	if ms, _, _ := s.tenants[inst].store.Page(rm, 0, 0, 0); len(ms) != 0 {
		t.Fatalf("refused posts stored %d messages", len(ms))
	}
	if a := do(t, s, local, "POST", postPath(rm), good); a.code != 200 {
		t.Fatalf("the good body = %d %s", a.code, a.body)
	}
}

// TestSocketLock: while another process holds the socket's lock, a stale
// socket is neither probed away nor replaced; once the lock is free it is.
func TestSocketLock(t *testing.T) {
	p := filepath.Join(shortDir(t), "chat.sock")
	ln, err := net.Listen("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close()
	before, _ := os.Lstat(p)
	unlock, err := hostledger.TryLockFile(p + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	if s, err := BindSocket(p); err == nil {
		_ = s.Close()
		t.Fatal("a socket was bound while another held its lock")
	}
	if after, err := os.Lstat(p); err != nil || !os.SameFile(before, after) {
		t.Fatalf("the stale socket was touched without the lock: %v", err)
	}
	unlock()
	s, err := BindSocket(p)
	if err != nil {
		t.Fatalf("with the lock free: %v", err)
	}
	if _, err := hostledger.TryLockFile(p + ".lock"); err == nil {
		t.Fatal("the socket's lock is free while it is bound")
	}
	_ = s.Close()
	if _, err := os.Lstat(p); !os.IsNotExist(err) {
		t.Fatalf("Close left the socket: %v", err)
	}
	unlock, err = hostledger.TryLockFile(p + ".lock")
	if err != nil {
		t.Fatalf("Close kept the socket's lock: %v", err)
	}
	unlock()
}

// TestCheckKeysDepth: the pre-pass refuses deep nesting before the decode,
// so a peer's body cannot drive it into a deep recursion.
func TestCheckKeysDepth(t *testing.T) {
	var v struct {
		X any `json:"x"`
	}
	ok := `{"x":` + strings.Repeat("[", 20) + strings.Repeat("]", 20) + `}`
	if err := CheckKeys([]byte(ok), &v); err != nil {
		t.Fatalf("20 levels: %v", err)
	}
	deep := `{"x":` + strings.Repeat("[", 200000) + `}`
	if err := CheckKeys([]byte(deep), &v); err == nil || !strings.Contains(err.Error(), "nested deeper") {
		t.Fatalf("deep nesting: %v", err)
	}
}
