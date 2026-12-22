package broker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
	"github.com/stevegeek/lever/internal/sentledger"
	"github.com/stevegeek/lever/internal/wire"
)

// The chat fixture: the manager (CN "manager", slug "assistant"), the
// workers "scratch" and "worker", the operator opLogin, the contact
// contactLogin listing scratch, and the contact otherContact listing worker.
// opts add configured rooms.
const otherContact = "other@example.org"

// chatRT records every send with whether its context was already done, and
// runs hook (when set) before it answers.
type chatRT struct {
	WorkerRuntime
	mu     sync.Mutex
	sent   []agentrt.MsgOpts
	ctxErr []error
	hook   func(ctx context.Context, o agentrt.MsgOpts) error
}

func (c *chatRT) Message(ctx context.Context, o agentrt.MsgOpts) error {
	var err error
	if c.hook != nil {
		err = c.hook(ctx, o)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sent = append(c.sent, o)
	c.ctxErr = append(c.ctxErr, ctx.Err())
	return err
}

func (c *chatRT) sends() []agentrt.MsgOpts {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.sent)
}

type chatFixture struct {
	b     *Broker
	rt    *chatRT
	fleet *fakeRuntime
	chat  *fakeChat
	sent  string
	// records is the broker's records config: a second broker of the same
	// instance (a restart) takes it.
	records *ChatRecords
}

func chatRooms(manager string, workers []string, named ...rooms.Named) rooms.Config {
	return rooms.Config{Manager: manager, Workers: workers, Operators: []string{opLogin},
		Contacts: map[string][]string{contactLogin: {"scratch"}, otherContact: {"worker"}}, Named: named}
}

// withNamed adds configured rooms to the chat fixture, and lets contacts
// into rooms.
func withNamed(named ...rooms.Named) configOpt {
	return func(c *Config) {
		c.Dispatch.Rooms.Named = named
		c.Dispatch.Rooms.RoomContacts = []string{contactLogin, otherContact}
		c.Dispatch.Rooms.Handles = map[string]string{opLogin: "op", contactLogin: "client"}
	}
}

func chatBroker(t *testing.T, opts ...configOpt) *chatFixture {
	t.Helper()
	dir := t.TempDir()
	f := &chatFixture{fleet: runningFleet(), sent: filepath.Join(dir, "sent-ledger"), chat: newFakeChat(t)}
	f.rt = &chatRT{WorkerRuntime: f.fleet}
	cfg := testConfig(t, withManager("manager", "assistant"), withRuntime(f.rt, msgWorkers...), withChat(f.chat), func(c *Config) {
		c.Chat.UsedPath, c.Chat.SentLedgerDir = filepath.Join(dir, "chat-verified.jsonl"), f.sent
		c.Chat.OperatorSeenPath = filepath.Join(dir, "operator-seen")
		c.Dispatch.Rooms = chatRooms("assistant", []string{"scratch", "worker"})
	})
	for _, o := range opts {
		o(&cfg)
	}
	f.records = cfg.Chat.Records
	f.b = New(cfg)
	t.Cleanup(func() {
		settle(f.b)
		close(f.b.sweepStop)
		f.b.sweepJob.Wait()
	})
	return f
}

func (f *chatFixture) id(key string) string { return f.b.roomID(key) }

func (f *chatFixture) all(t *testing.T, key string) []msgstore.Message {
	t.Helper()
	return f.chat.all(t, f.id(key))
}

func (f *chatFixture) roomLen(t *testing.T, key string) int {
	t.Helper()
	return len(f.all(t, key))
}

// seed stores a signed message in room key from p at at, as an earlier
// post would have left it.
func (f *chatFixture) seed(t *testing.T, key string, p rooms.Party, at time.Time, states map[string]string) msgstore.Message {
	t.Helper()
	recordSince(t, f.b, key, at)
	id, _ := ids.NewMessage(testID.ID())
	m := msgstore.Message{ID: id, Room: f.id(key), From: f.b.fullParty(p), Kind: msgstore.KindMsg, Text: "seeded",
		Time: at.UTC(), States: states}
	if p.Kind == rooms.KindUser {
		m.Tier = f.b.roomq().Tier(p.Name)
	}
	m.Sig = testID.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text})
	got, err := f.chat.st.Post(m)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// recordSince writes the record of the standing room key, when it has
// none yet, as one written just before at: a row seeded at at is then
// inside its cut and its members' spans, as an earlier post would have
// left it on records. A room that has its record keeps it.
func recordSince(t *testing.T, b *Broker, key string, at time.Time) {
	t.Helper()
	r := b.recRooms
	if r == nil || !isStandingKey(key) {
		return
	}
	id, ok := r.standingID(key)
	if !ok {
		t.Fatalf("no standing room %s", key)
	}
	if rec, err := r.record(id); err != nil || rec != nil {
		return
	}
	w := r.write(serverRec{Known: true})
	w.Now = at.Add(-time.Second)
	if _, _, _, _, err := r.rs.syncRecord(w, id, r.wrote); err != nil {
		t.Fatalf("the record of %s: %v", key, err)
	}
}

func (f *chatFixture) post(t *testing.T, login, key, text, idem string) *httptest.ResponseRecorder {
	t.Helper()
	return postChat(t, f.b, login, f.id(key), text, idem, false)
}

func postChat(t *testing.T, b *Broker, login, room, text, key string, whole bool) *httptest.ResponseRecorder {
	t.Helper()
	raw, _ := json.Marshal(ChatSendRequest{Login: login, Room: room, Text: text, Key: key, WholeRoom: whole})
	return callOperator(t, b, http.MethodPost, PathOperatorChatSend, string(raw))
}

func decodeSend(t *testing.T, rec *httptest.ResponseRecorder) ChatSendResponse {
	t.Helper()
	var m ChatSendResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("decode %s: %v", rec.Body, err)
	}
	return m
}

func (f *chatFixture) history(t *testing.T, login, key string) (ChatHistoryResponse, int) {
	t.Helper()
	q := url.Values{"login": {login}, "room": {f.id(key)}}
	rec := callOperator(t, f.b, http.MethodGet, PathOperatorChatHistory+"?"+q.Encode(), "")
	var h ChatHistoryResponse
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &h); err != nil {
			t.Fatalf("decode %s: %v", rec.Body, err)
		}
	}
	return h, rec.Code
}

func (f *chatFixture) roomsOf(t *testing.T, login string) (ChatRoomsResponse, int) {
	t.Helper()
	rec := callOperator(t, f.b, http.MethodGet, PathOperatorChatRooms+"?"+url.Values{"login": {login}}.Encode(), "")
	var out ChatRoomsResponse
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode %s: %v", rec.Body, err)
		}
	}
	return out, rec.Code
}

func (f *chatFixture) verifyRef(t *testing.T, cn, ref string) wire.MessageVerifyResponse {
	t.Helper()
	raw, _ := json.Marshal(wire.MessageVerifyRequest{Ref: ref})
	rec := callWorker(t, f.b, wire.PathMessageVerify, string(raw), cn)
	var out wire.MessageVerifyResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("verify: %d %s", rec.Code, rec.Body)
	}
	return out
}

// statesOf is the stored states of message id in room key, by agent slug.
func (f *chatFixture) statesOf(t *testing.T, key, id string) map[string]string {
	t.Helper()
	for _, m := range f.all(t, key) {
		if m.ID == id {
			out := map[string]string{}
			for p, st := range m.States {
				if pp, ok := ids.ParseParty(p); ok {
					out[pp.Name] = st
				}
			}
			return out
		}
	}
	t.Fatalf("no message %s", id)
	return nil
}

// The route table of stage 1 on the new fixture: for every login and every
// room, a post is accepted exactly where May allows Post, and anything else
// is the one not-allowed refusal that stores nothing.
func TestChatRoutesFollowTheRooms(t *testing.T) {
	f := chatBroker(t, withNamed(rooms.Named{Name: "core", Members: []string{"assistant", "scratch"}, People: []string{opLogin, contactLogin}}))
	for _, login := range []string{opLogin, contactLogin, otherContact, "nobody@example.org"} {
		for _, key := range f.b.rooms.AllRooms() {
			rec := f.post(t, login, key, "hello there", "k-"+strconv.Itoa(len(key)))
			want := f.b.rooms.May(rooms.User(login), rooms.Post, key)
			if got := rec.Code == http.StatusCreated; got != want {
				t.Errorf("%s in %s: %d %s, May %v", login, key, rec.Code, rec.Body, want)
			}
			if !want && (rec.Code != http.StatusForbidden || rec.Header().Get(ReasonHeader) != ReasonChatNotAllowed) {
				t.Errorf("%s in %s: refusal %d %q", login, key, rec.Code, rec.Header().Get(ReasonHeader))
			}
		}
	}
	// An unknown room id, a room id of another instance and a key are the
	// same refusal.
	for _, room := range []string{"dm:scratch:" + opLogin, ids.Room("8c1f0a52-3b7e-4c19-9a55-0d2f6b7e41aa", "room:core"), ids.Room(testID.ID(), "room:nope")} {
		if rec := postChat(t, f.b, opLogin, room, "hi", "k1", false); rec.Code != http.StatusForbidden {
			t.Errorf("%q: %d", room, rec.Code)
		}
	}
	// The routes are on the operator socket only.
	req := httptest.NewRequest(http.MethodPost, PathOperatorChatSend, strings.NewReader(`{}`))
	req.TLS = fakeTLSWithCN("manager")
	rec := httptest.NewRecorder()
	f.b.JailHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("the jail listener answers %d", rec.Code)
	}
}

// History reads only verified messages, oldest first, by sequence; an
// operator reads every room but has a mark only where it is a
// member; a read mark moves only for a member.
func TestChatHistoryAndReadMarks(t *testing.T) {
	f := chatBroker(t)
	room := rooms.DirectKey("scratch", contactLogin)
	a := decodeSend(t, f.post(t, contactLogin, room, "first", "k1")).Message
	settle(f.b)
	f.seed(t, room, rooms.Agent("scratch"), time.Now(), nil)
	h, code := f.history(t, contactLogin, room)
	if code != 200 || len(h.Messages) != 2 || h.Messages[0].ID != a.ID || !h.Messages[0].Mine || h.Messages[1].FromKind != "agent" || h.Unread != 1 {
		t.Fatalf("history %d %+v", code, h)
	}
	if h.Messages[0].States["scratch"] != msgstore.StateDelivered {
		t.Fatalf("states %v", h.Messages[0].States)
	}
	op, code := f.history(t, opLogin, room)
	if code != 200 || len(op.Messages) != 2 || op.Read != "" || op.Unread != 0 || op.Messages[0].Mine {
		t.Fatalf("operator's reading %d %+v", code, op)
	}
	if _, code := f.history(t, otherContact, room); code != http.StatusForbidden {
		t.Fatalf("another contact reads %d", code)
	}
	mark := func(login, id string) int {
		raw, _ := json.Marshal(ChatReadRequest{Login: login, Room: f.id(room), ID: id})
		return callOperator(t, f.b, http.MethodPost, PathOperatorChatRead, string(raw)).Code
	}
	if c := mark(opLogin, h.Messages[1].ID); c != http.StatusForbidden {
		t.Fatalf("an operator moved a contact's mark: %d", c)
	}
	if c := mark(contactLogin, h.Messages[1].ID); c != http.StatusNoContent {
		t.Fatalf("mark %d", c)
	}
	if c := mark(contactLogin, "nope"); c != http.StatusBadRequest {
		t.Fatalf("a bad id %d", c)
	}
	if h, _ := f.history(t, contactLogin, room); h.Read != h.Messages[1].ID || h.Unread != 0 {
		t.Fatalf("after the mark %+v", h)
	}
	// Paging back by sequence.
	q := url.Values{"login": {contactLogin}, "room": {f.id(room)}, "before": {strconv.FormatUint(h.Messages[1].Seq, 10)}}
	rec := callOperator(t, f.b, http.MethodGet, PathOperatorChatHistory+"?"+q.Encode(), "")
	var page ChatHistoryResponse
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &page) != nil || len(page.Messages) != 1 || page.Messages[0].ID != a.ID {
		t.Fatalf("page before %d %s", rec.Code, rec.Body)
	}
	for _, bad := range []string{"limit=0", "limit=201", "limit=x", "before=0", "before=-1"} {
		rec := callOperator(t, f.b, http.MethodGet, PathOperatorChatHistory+"?login="+contactLogin+"&room="+f.id(room)+"&"+bad, "")
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", bad, rec.Code)
		}
	}
}

// The rooms route lists what a login may read, with members by handle; an
// operator also sees logins. Unread and last are for a member.
func TestChatRoomsRoute(t *testing.T) {
	f := chatBroker(t, withNamed(rooms.Named{Name: "core", Members: []string{"assistant", "scratch"}, People: []string{opLogin, contactLogin}}))
	decodeSend(t, f.post(t, contactLogin, "room:core", "hello all", "k1"))
	settle(f.b)
	out, code := f.roomsOf(t, contactLogin)
	if code != 200 {
		t.Fatalf("rooms %d", code)
	}
	var keys []string
	for _, r := range out.Rooms {
		keys = append(keys, r.Kind+":"+r.Name)
		if r.ID == f.id("room:core") {
			if !r.CanPost || !r.Contacts || r.Source != "config" || r.Last == nil || r.Last.Text != "hello all" || len(r.Members) != 4 {
				t.Fatalf("core %+v", r)
			}
		}
	}
	if len(out.Rooms) != 2 {
		t.Fatalf("a contact's rooms %v", keys)
	}
	op, _ := f.roomsOf(t, opLogin)
	if len(op.Rooms) != len(f.b.rooms.AllRooms()) {
		t.Fatalf("an operator reads %d of %d rooms", len(op.Rooms), len(f.b.rooms.AllRooms()))
	}
	sawLogin := false
	for _, r := range op.Rooms {
		for _, m := range r.Members {
			sawLogin = sawLogin || m.Login != ""
		}
		if r.Kind == "dm" && slices.ContainsFunc(r.Members, func(m ChatMember) bool { return m.Login == contactLogin }) && r.CanPost {
			t.Fatalf("an operator may post in a contact's room of two: %+v", r)
		}
	}
	if !sawLogin {
		t.Fatal("an operator sees no login")
	}
	// Every room carries the shape its kind maps to, and the list holds a
	// room of each shape: rooms of two (an operator's and a contact's),
	// the manager rooms and the configured room.
	shapes := map[string]bool{}
	for _, r := range op.Rooms {
		if want := map[string]string{"dm": ShapeDirect, "agent": ShapeAgents, "room": ShapeGroup, "page": ShapeGroup}[r.Kind]; r.Shape != want {
			t.Fatalf("room %s of kind %s has shape %q, want %q", r.Name, r.Kind, r.Shape, want)
		}
		shapes[r.Shape] = true
	}
	if !shapes[ShapeDirect] || !shapes[ShapeAgents] || !shapes[ShapeGroup] {
		t.Fatalf("shapes listed %v", shapes)
	}
	if _, code := f.roomsOf(t, "nobody@example.org"); code != http.StatusForbidden {
		t.Fatalf("an unknown login: %d", code)
	}
}

// Each kind of room maps to its shape; a kind the page does not show has
// none.
func TestRoomShape(t *testing.T) {
	for kind, want := range map[string]string{"dm": ShapeDirect, "agent": ShapeAgents, "room": ShapeGroup, "page": ShapeGroup, "hub": "", "": "", "other": ""} {
		if got := roomShape(kind); got != want {
			t.Errorf("roomShape(%q) = %q, want %q", kind, got, want)
		}
	}
}

// A contact never gets another login: the whole JSON of every chat route it
// reads holds no login but its own.
func TestContactRoutesHoldNoOtherLogin(t *testing.T) {
	f := chatBroker(t, withNamed(rooms.Named{Name: "core", Members: []string{"assistant", "scratch"}, People: []string{opLogin, contactLogin, otherContact}}))
	decodeSend(t, f.post(t, opLogin, "room:core", "@client please look", "k1"))
	sent := f.post(t, contactLogin, "room:core", "@op done", "k2")
	settle(f.b)
	bodies := []string{sent.Body.String()}
	out := callOperator(t, f.b, http.MethodGet, PathOperatorChatRooms+"?login="+contactLogin, "")
	bodies = append(bodies, out.Body.String())
	for _, key := range f.b.rooms.Rooms(rooms.User(contactLogin)) {
		rec := callOperator(t, f.b, http.MethodGet, PathOperatorChatHistory+"?login="+contactLogin+"&room="+f.id(key), "")
		bodies = append(bodies, rec.Body.String())
	}
	for _, b := range bodies {
		for _, other := range []string{opLogin, otherContact} {
			if strings.Contains(b, other) {
				t.Fatalf("a contact's answer holds %s: %s", other, b)
			}
		}
	}
}

// The events stream carries the broker's own writes: a message, its
// delivery, a read mark, each naming the room id and no text.
func TestChatEvents(t *testing.T) {
	f := chatBroker(t)
	f.b.chatPing = 10 * time.Millisecond
	srv := httptest.NewServer(f.b.OperatorHandler())
	defer srv.Close()
	resp, err := http.Get(srv.URL + PathOperatorChatEvents)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	dec := json.NewDecoder(resp.Body)
	next := func() ChatEvent {
		for {
			var e ChatEvent
			if err := dec.Decode(&e); err != nil {
				t.Fatal(err)
			}
			if e.Kind != "ping" {
				return e
			}
		}
	}
	room := rooms.DirectKey("scratch", opLogin)
	m := decodeSend(t, f.post(t, opLogin, room, "the secret text", "k1")).Message
	settle(f.b)
	e := next()
	if e.Kind != "message" || e.Room != f.id(room) || e.ID != m.ID || e.FromKind != "user" {
		t.Fatalf("event %+v", e)
	}
	if e := next(); e.Kind != "delivery" || e.ID != m.ID {
		t.Fatalf("event %+v", e)
	}
}

// With no chat server, or one that is down, every chat route answers 503.
func TestChatRoutesWhileChatIsDown(t *testing.T) {
	up := true
	f := chatBroker(t, func(c *Config) { c.Chat.Ready = func() bool { return up } })
	room := rooms.DirectKey("scratch", opLogin)
	if rec := f.post(t, opLogin, room, "hi", "k1"); rec.Code != http.StatusCreated {
		t.Fatalf("up: %d", rec.Code)
	}
	settle(f.b)
	up = false
	checks := map[string]*httptest.ResponseRecorder{
		"send":    f.post(t, opLogin, room, "hi again", "k2"),
		"rooms":   callOperator(t, f.b, http.MethodGet, PathOperatorChatRooms+"?login="+opLogin, ""),
		"history": callOperator(t, f.b, http.MethodGet, PathOperatorChatHistory+"?login="+opLogin+"&room="+f.id(room), ""),
		"read":    callOperator(t, f.b, http.MethodPost, PathOperatorChatRead, `{"login":"`+opLogin+`","room":"`+f.id(room)+`","id":"x"}`),
		"events":  callOperator(t, f.b, http.MethodGet, PathOperatorChatEvents, ""),
	}
	for what, rec := range checks {
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s: %d", what, rec.Code)
		}
	}
	if n := len(f.rt.sends()); n != 1 {
		t.Fatalf("%d sends", n)
	}
	none := chatBroker(t, withoutChat())
	if rec := postChat(t, none.b, opLogin, f.id(room), "hi", "k1", false); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no chat: %d", rec.Code)
	}
}

// recordOf is the sent-ledger record of ref for cn.
func (f *chatFixture) recordOf(t *testing.T, cn, ref string) sentledger.Sent {
	t.Helper()
	return recorded(t, f.sent, cn, ref)
}

// A room's shape follows its open members; a room with a name of its own is
// a group whoever is in it.
func TestRoomShape(t *testing.T) {
	for _, tc := range []struct {
		source         string
		agents, people int
		want           string
	}{
		{"", 1, 1, ShapeDirect}, {"", 2, 0, ShapeAgents}, {"", 1, 0, ShapeAgents}, {"", 1, 2, ShapeGroup},
		{"", 2, 1, ShapeGroup}, {"", 0, 1, ShapeGroup}, {"", 0, 0, ShapeGroup},
		{"config", 1, 1, ShapeGroup}, {"page", 1, 1, ShapeGroup}, {"hub", 1, 1, ShapeGroup}, {"retired", 0, 0, ShapeGroup},
	} {
		if got := roomShape(tc.source, tc.agents, tc.people); got != tc.want {
			t.Errorf("roomShape(%q, %d, %d) = %q, want %q", tc.source, tc.agents, tc.people, got, tc.want)
		}
	}
}

// A remote/ room's people are of the other instance: its shape counts them,
// from its record.
func TestRemoteRoomShape(t *testing.T) {
	for want, ops := range map[string][]string{ShapeDirect: {opLogin}, ShapeGroup: {opLogin, op2Login}} {
		x := newJoinFx(t, JoinPolicy{Agents: []string{"worker"}, Operators: ops, MaxRooms: 16})
		a := x.start()
		remote := x.remoteRoom(t, a)
		out, code := a.roomsOf(t, opLogin)
		r, ok := findRoom(out.Rooms, remote)
		if code != http.StatusOK || !ok || r.Shape != want {
			t.Errorf("with %d operators: %d, listed %v, shape %q, want %q", len(ops), code, ok, r.Shape, want)
		}
	}
}
