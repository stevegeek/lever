package chatserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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
	rm     = ids.Room(inst, "room:plans")
	op     = "user:" + inst + "/op@example.com"
	alpha  = "agent:" + inst + "/alpha"
	beta   = "agent:" + inst + "/beta"
	t0     = time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	anySig = "c2lnbmF0dXJl"
)

func msgID(instance string, n int) string { return fmt.Sprintf("%s.%032x", instance, n) }

func message(n int) msgstore.Message {
	return msgstore.Message{ID: msgID(inst, n), Room: rm, From: op, To: []string{alpha}, Kind: msgstore.KindMsg,
		Text: fmt.Sprintf("message %d", n), Time: t0.Add(time.Duration(n) * time.Second), Tier: "operator", Sig: anySig,
		States: map[string]string{alpha: msgstore.StatePending}}
}

// handlerServer is a Server with a store and no transport, for calling the
// handler directly with a caller in the context.
func handlerServer(t *testing.T) *Server {
	t.Helper()
	st, err := msgstore.Open(filepath.Join(t.TempDir(), "store"))
	if err != nil {
		t.Fatal(err)
	}
	return &Server{tenants: map[string]*tenant{inst: {instance: inst, store: st}}, now: time.Now}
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
	req.Header.Set(ProtocolHeader, "2")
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

var local = &Caller{Instance: inst}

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
		if a.code != 200 || strings.TrimSpace(string(a.body)) != `{"seq":1}` {
			t.Fatalf("post %d = %d %s", i, a.code, a.body)
		}
	}
	c := m
	c.Text = "changed"
	if a := do(t, s, local, "POST", postPath(rm), c); a.code != 409 || a.word() != WordConflict {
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
	if a := do(t, s, local, "POST", postPath(rm), sys); a.code != 200 {
		t.Fatalf("system post = %d %s", a.code, a.body)
	}
}

// TestPostRefusals: a room, id, sender, addressee or recipient of another
// instance is 403; every malformed field is 400; nothing is stored.
func TestPostRefusals(t *testing.T) {
	s := handlerServer(t)
	otherRoom := ids.Room(other, "room:plans")
	cases := []struct {
		name   string
		room   string
		change func(*msgstore.Message)
		code   int
	}{
		{"room of another instance", otherRoom, func(m *msgstore.Message) { m.Room = otherRoom }, 403},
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
		{"no sig", rm, func(m *msgstore.Message) { m.Sig = "" }, 400},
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
	req.Header.Set(ProtocolHeader, "2")
	req.Header.Set("Content-Type", "text/plain")
	req = req.WithContext(context.WithValue(req.Context(), callerKey{}, *local))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Fatalf("text/plain = %d", rec.Code)
	}
}

// TestSignatureChecked: with the caller's key known (central mode), a post
// must carry the caller's signature over its fields.
func TestSignatureChecked(t *testing.T) {
	s := handlerServer(t)
	dir := filepath.Join(t.TempDir(), "id")
	held, err := identity.Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Unlock()
	idn, err := identity.Create(held, strings.Repeat("ab", 16))
	if err != nil {
		t.Fatal(err)
	}
	who := &Caller{Instance: idn.ID(), Key: idn.PublicKey()}
	s.tenants[idn.ID()] = &tenant{instance: idn.ID(), store: s.tenants[inst].store}
	room := ids.Room(idn.ID(), "room:plans")
	from := "user:" + idn.ID() + "/op@example.com"
	m := msgstore.Message{ID: msgID(idn.ID(), 1), Room: room, From: from, Kind: msgstore.KindMsg, Text: "signed",
		Time: t0, Tier: "operator"}
	sign := func(m msgstore.Message) string {
		return idn.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind,
			Tier: m.Tier, Time: m.Time, Text: m.Text})
	}
	m.Sig = sign(m)
	tampered := m
	tampered.ID = msgID(idn.ID(), 2)
	tampered.Tier = "contact"
	if a := do(t, s, who, "POST", postPath(room), tampered); a.code != 403 || a.word() != WordForbidden {
		t.Fatalf("tampered = %d %s", a.code, a.body)
	}
	if a := do(t, s, who, "POST", postPath(room), m); a.code != 200 {
		t.Fatalf("signed = %d %s", a.code, a.body)
	}
}

// TestPostImported: an imported row is an ordinary post by the room's
// owner: numbered, signed in the import form when the caller's key is
// known (the message form is refused), from a user or an agent of the
// caller, with nothing a message adds.
func TestPostImported(t *testing.T) {
	s := handlerServer(t)
	dir := filepath.Join(t.TempDir(), "id")
	held, err := identity.Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Unlock()
	idn, err := identity.Create(held, strings.Repeat("ab", 16))
	if err != nil {
		t.Fatal(err)
	}
	who := &Caller{Instance: idn.ID(), Key: idn.PublicKey()}
	s.tenants[idn.ID()] = &tenant{instance: idn.ID(), store: s.tenants[inst].store}
	room := ids.Room(idn.ID(), "dm:alpha:op@example.com")
	from := "agent:" + idn.ID() + "/alpha"
	row := msgstore.Message{ID: msgID(idn.ID(), 1), Room: room, From: from, Text: "an old answer", Time: t0, Imported: true}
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

// TestHistory: paging by number, the strict query, a room of another
// instance.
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
	if a := do(t, s, local, "GET", postPath(empty), nil); a.code != 200 || !strings.Contains(string(a.body), `"messages":[]`) {
		t.Fatalf("empty room = %d %s", a.code, a.body)
	}
	for _, q := range []string{"?limit=0", "?limit=201", "?limit=-1", "?before=+1", "?before=x", "?after=1&after=2",
		"?page=1", "?before=18446744073709551616", "?limit=", "?after=01", "?limit=-0"} {
		if _, a := get(q); a.code != 400 {
			t.Errorf("query %q = %d", q, a.code)
		}
	}
	if a := do(t, s, local, "GET", postPath(ids.Room(other, "room:plans")), nil); a.code != 403 {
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
		{Mark{Kind: MarkDelivery, ID: m.ID, Party: "agent:" + inst + "/gamma", State: msgstore.StateFailed}, 400},
		{Mark{Kind: MarkDelivery, ID: m.ID, Party: op, State: msgstore.StateFailed}, 400},
		{Mark{Kind: MarkDelivery, ID: m.ID, Party: "agent:" + other + "/alpha", State: msgstore.StateFailed}, 403},
		{Mark{Kind: MarkDelivery, ID: msgID(other, 1), Party: alpha, State: msgstore.StateFailed}, 403},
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
	if a := do(t, s, local, "POST", "/v1/rooms/"+ids.Room(other, "room:plans")+"/marks", ok[0]); a.code != 403 {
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
	if len(ans.Rooms) != 2 || got.Unread != 40 || got.LastOther == nil || got.LastOther.ID != msgID(inst, 40) ||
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
		"another's room":     {SummaryRequest{Reader: op, Rooms: []string{ids.Room(other, "room:plans")}}, 403},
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

// startLocal binds and serves a local server; it stops at the test's end.
func startLocal(t *testing.T) (Config, func()) {
	t.Helper()
	d := shortDir(t)
	cfg := Config{StateDir: filepath.Join(d, "chat"), Socket: filepath.Join(d, "chat.sock"), Local: inst}
	srv, err := Listen(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx) }()
	stop := func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serve: %v", err)
		}
	}
	t.Cleanup(func() {
		if ctx.Err() == nil {
			stop()
		}
	})
	return cfg, stop
}

func socketClient(sock string) *http.Client {
	return &http.Client{Timeout: 5 * time.Second, Transport: protoTransport{&http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		},
	}}}
}

// protoTransport sends this protocol's header on every request.
type protoTransport struct{ http.RoundTripper }

func (p protoTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set(ProtocolHeader, "2")
	return p.RoundTripper.RoundTrip(r)
}

// TestLocalSocket: the socket is 0600, hello answers over it as the one
// instance, and the store sits under the state directory.
func TestLocalSocket(t *testing.T) {
	cfg, stop := startLocal(t)
	fi, err := os.Lstat(cfg.Socket)
	if err != nil || fi.Mode()&os.ModeSocket == 0 || fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket = %v, %v", fi.Mode(), err)
	}
	resp, err := socketClient(cfg.Socket).Get("http://chat/v1/hello")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"caller":"`+inst+`"`) {
		t.Fatalf("hello = %d %s", resp.StatusCode, body)
	}
	if fi, err := os.Stat(filepath.Join(cfg.StateDir, storeDir)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("store dir = %v", err)
	}
	stop()
	if _, err := os.Lstat(cfg.Socket); !os.IsNotExist(err) {
		t.Fatalf("the socket outlived the server: %v", err)
	}
}

// TestPeerUserChecked: a connection from another user is closed before a
// byte is answered.
func TestPeerUserChecked(t *testing.T) {
	oldOwn, oldPeer := ownUID, peerCred
	for name, seam := range map[string]func(){
		"another user": func() { ownUID = func() int { return os.Getuid() + 1 } },
		"a user that cannot be read": func() {
			peerCred = func(*net.UnixConn) (int, int, error) { return -1, 0, fmt.Errorf("no credentials") }
		},
	} {
		// The seams are set before the server starts and put back after it
		// stops, so its accept loop never reads them as they change.
		seam()
		cfg, stop := startLocal(t)
		resp, err := socketClient(cfg.Socket).Get("http://chat/v1/hello")
		stop()
		ownUID, peerCred = oldOwn, oldPeer
		if err == nil {
			resp.Body.Close()
			t.Fatalf("%s got an answer: %d", name, resp.StatusCode)
		}
	}
}

// TestSocketInUse: a socket another live server answers on is not taken
// over, even from another state directory.
func TestSocketInUse(t *testing.T) {
	cfg, _ := startLocal(t)
	second := cfg
	second.StateDir = filepath.Join(shortDir(t), "chat")
	if srv, err := Listen(second); err == nil {
		srv.Close()
		t.Fatal("a second server took over a live socket")
	}
	resp, err := socketClient(cfg.Socket).Get("http://chat/v1/hello")
	if err != nil {
		t.Fatalf("the first server lost its socket: %v", err)
	}
	resp.Body.Close()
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

// TestConnectionLimit: past maxLocalConns open connections, a new one is
// closed.
func TestConnectionLimit(t *testing.T) {
	cfg, _ := startLocal(t)
	var conns []net.Conn
	t.Cleanup(func() {
		for _, c := range conns {
			c.Close()
		}
	})
	for i := 0; i < maxLocalConns; i++ {
		c, err := net.Dial("unix", cfg.Socket)
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
	}
	// Let the server accept them all.
	hc := socketClient(cfg.Socket)
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := hc.Get("http://chat/v1/hello")
		if err != nil {
			break
		}
		resp.Body.Close()
		hc.CloseIdleConnections()
		if time.Now().After(deadline) {
			t.Fatal("a connection past the limit was answered")
		}
		time.Sleep(10 * time.Millisecond)
	}
	conns[0].Close()
	conns = conns[1:]
	deadline = time.Now().Add(5 * time.Second)
	for {
		resp, err := hc.Get("http://chat/v1/hello")
		if err == nil {
			resp.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no slot came free: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestListenRefuses: the configuration and the paths a local server will
// not start with.
func TestListenRefuses(t *testing.T) {
	d := shortDir(t)
	good := Config{StateDir: filepath.Join(d, "chat"), Socket: filepath.Join(d, "chat.sock"), Local: inst}
	file := filepath.Join(d, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	open := filepath.Join(d, "open")
	if err := os.Mkdir(open, 0o777); err != nil {
		t.Fatal(err)
	}
	os.Chmod(open, 0o777)
	pin := identity.Pin{ID: other}
	for name, change := range map[string]func(*Config){
		"central":           func(c *Config) { c.Listen = "127.0.0.1:0" },
		"no socket":         func(c *Config) { c.Socket = "" },
		"no instance":       func(c *Config) { c.Local = "" },
		"bad instance":      func(c *Config) { c.Local = strings.ToUpper(inst) },
		"pins":              func(c *Config) { c.Pins = []identity.Pin{pin} },
		"relative state":    func(c *Config) { c.StateDir = "chat" },
		"relative socket":   func(c *Config) { c.Socket = "chat.sock" },
		"long socket":       func(c *Config) { c.Socket = "/" + strings.Repeat("s", MaxSocketPath) },
		"socket is a file":  func(c *Config) { c.Socket = file },
		"open socket dir":   func(c *Config) { c.Socket = filepath.Join(open, "chat.sock") },
		"open state dir":    func(c *Config) { c.StateDir = open },
		"state dir is file": func(c *Config) { c.StateDir = file },
	} {
		c := good
		change(&c)
		if srv, err := Listen(c); err == nil {
			srv.Close()
			t.Errorf("%s: Listen succeeded", name)
		}
	}
	if b, _ := os.ReadFile(file); len(b) != 0 {
		t.Fatal("the file was changed")
	}
}

// TestOneServerPerStateDir: a second server on the same state directory is
// refused while the first runs, and a stale socket is replaced.
func TestOneServerPerStateDir(t *testing.T) {
	cfg, stop := startLocal(t)
	second := cfg
	second.Socket = filepath.Join(filepath.Dir(cfg.Socket), "second.sock")
	if srv, err := Listen(second); err == nil {
		srv.Close()
		t.Fatal("a second server started on the same state directory")
	}
	stop()
	// A socket file left behind by a crash.
	ln, err := net.Listen("unix", cfg.Socket)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close()
	srv, err := Listen(cfg)
	if err != nil {
		t.Fatalf("a stale socket blocked the start: %v", err)
	}
	srv.Close()
}

// TestPostYearOutOfRange: a time whose UTC year falls outside 1 to 9999
// (JSON cannot hold it) is 400 before any write, and leaves no room
// directory behind.
func TestPostYearOutOfRange(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "store")
	st, err := msgstore.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{tenants: map[string]*tenant{inst: {instance: inst, store: st}}, now: time.Now}
	for name, tm := range map[string]time.Time{
		"UTC year 0":     time.Date(1, 1, 1, 0, 30, 0, 0, time.FixedZone("east", 3600)),
		"UTC year 10000": time.Date(9999, 12, 31, 23, 30, 0, 0, time.FixedZone("west", -3600)),
	} {
		m := message(1)
		m.Time = tm
		if a := do(t, s, local, "POST", postPath(rm), m); a.code != 400 || a.word() != WordBadRequest {
			t.Errorf("%s = %d %s", name, a.code, a.body)
		}
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Fatalf("a refused post left %d entries in the store", len(ents))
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

// TestSocketDirPrivate: a socket directory that others can read or enter
// is refused, though no one else can write it.
func TestSocketDirPrivate(t *testing.T) {
	d := shortDir(t)
	loose := filepath.Join(d, "loose")
	if err := os.Mkdir(loose, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(loose, 0o750); err != nil {
		t.Fatal(err)
	}
	cfg := Config{StateDir: filepath.Join(d, "chat"), Socket: filepath.Join(loose, "chat.sock"), Local: inst}
	if srv, err := Listen(cfg); err == nil {
		srv.Close()
		t.Fatal("a 0750 socket directory was taken")
	}
	if _, err := os.Lstat(cfg.Socket); !os.IsNotExist(err) {
		t.Fatalf("a socket was bound: %v", err)
	}
}

// TestSocketLock: while another process holds the socket's lock, a stale
// socket is neither probed away nor replaced; once the lock is free it is.
func TestSocketLock(t *testing.T) {
	d := shortDir(t)
	cfg := Config{StateDir: filepath.Join(d, "chat"), Socket: filepath.Join(d, "chat.sock"), Local: inst}
	ln, err := net.Listen("unix", cfg.Socket)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close()
	before, _ := os.Lstat(cfg.Socket)
	unlock, err := hostledger.TryLockFile(cfg.Socket + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	if srv, err := Listen(cfg); err == nil {
		srv.Close()
		t.Fatal("a server started while another held the socket's lock")
	}
	if after, err := os.Lstat(cfg.Socket); err != nil || !os.SameFile(before, after) {
		t.Fatalf("the stale socket was touched without the lock: %v", err)
	}
	unlock()
	srv, err := Listen(cfg)
	if err != nil {
		t.Fatalf("with the lock free: %v", err)
	}
	// The server holds the lock while it is bound.
	if _, err := hostledger.TryLockFile(cfg.Socket + ".lock"); err == nil {
		t.Fatal("the socket's lock is free while a server is bound")
	}
	srv.Close()
	if _, err := os.Lstat(cfg.Socket); !os.IsNotExist(err) {
		t.Fatalf("Close left the socket: %v", err)
	}
	unlock, err = hostledger.TryLockFile(cfg.Socket + ".lock")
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
