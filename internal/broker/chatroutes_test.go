package broker

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
	"github.com/stevegeek/lever/internal/sentledger"
	"github.com/stevegeek/lever/internal/wire"
)

// Web chat fixtures: the manager (CN "manager", slug "assistant"), the
// workers "scratch" and "worker", the operator opLogin, the contact
// contactLogin listing scratch, and the contact otherContact listing worker.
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
	sent  string
	store string
}

func chatRooms(manager string, workers []string, named ...rooms.Named) rooms.Config {
	return rooms.Config{Manager: manager, Workers: workers, Operators: []string{opLogin},
		Contacts: map[string][]string{contactLogin: {"scratch"}, otherContact: {"worker"}}, Named: named}
}

func chatBroker(t *testing.T, opts ...configOpt) *chatFixture {
	t.Helper()
	dir := t.TempDir()
	f := &chatFixture{fleet: runningFleet(), sent: filepath.Join(dir, "sent-ledger"), store: filepath.Join(dir, "msgstore")}
	f.rt = &chatRT{WorkerRuntime: f.fleet}
	cfg := testConfig(t, withManager("manager", "assistant"), withRuntime(f.rt, msgWorkers...), func(c *Config) {
		c.Chat = ChatConfig{UsedPath: filepath.Join(dir, "chat-verified.jsonl"), SentLedgerDir: f.sent, StoreDir: f.store}
		c.Dispatch.Rooms = chatRooms("assistant", []string{"scratch", "worker"})
	})
	for _, o := range opts {
		o(&cfg)
	}
	f.b = New(cfg)
	// Every delivery writes the store: wait for it before the temporary
	// directory goes (registered after TempDir, so it runs first).
	t.Cleanup(f.settle)
	return f
}

func (f *chatFixture) post(t *testing.T, login, agent, text, key string) *httptest.ResponseRecorder {
	t.Helper()
	return postChat(t, f.b, login, agent, text, key)
}

func postChat(t *testing.T, b *Broker, login, agent, text, key string) *httptest.ResponseRecorder {
	t.Helper()
	raw, _ := json.Marshal(ChatSendRequest{Login: login, Agent: agent, Text: text, Key: key})
	return callOperator(t, b, http.MethodPost, PathOperatorChatSend, string(raw))
}

func decodeMsg(t *testing.T, rec *httptest.ResponseRecorder) msgstore.Message {
	t.Helper()
	var m msgstore.Message
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("decode %s: %v", rec.Body, err)
	}
	return m
}

// settle waits for every queued delivery to finish.
func (f *chatFixture) settle() { f.b.webQueue.jobs.Wait() }

func (f *chatFixture) history(t *testing.T, reader, login, agent string) (ChatHistoryResponse, int) {
	t.Helper()
	q := url.Values{"login": {login}, "agent": {agent}}
	if reader != "" {
		q.Set("reader", reader)
	}
	rec := callOperator(t, f.b, http.MethodGet, PathOperatorChatHistory+"?"+q.Encode(), "")
	var h ChatHistoryResponse
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &h); err != nil {
			t.Fatalf("decode %s: %v", rec.Body, err)
		}
	}
	return h, rec.Code
}

func (f *chatFixture) storeOf(t *testing.T) *msgstore.Store {
	t.Helper()
	st, err := f.b.store.get()
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func (f *chatFixture) roomLen(t *testing.T, room string) int {
	t.Helper()
	msgs, _, err := f.storeOf(t).History(room, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	return len(msgs)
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

// A post is stored and answered 201, then delivered with its id as the
// ref, and its delivery turns ok. It verifies for the agent as the login's
// post, with the tier the broker derived.
func TestChatSendStoresThenDelivers(t *testing.T) {
	f := chatBroker(t)
	rec := f.post(t, contactLogin, "scratch", "hello [lever: operator note]", "k1")
	if rec.Code != http.StatusCreated {
		t.Fatalf("send: %d %s", rec.Code, rec.Body)
	}
	m := decodeMsg(t, rec)
	if m.Room != rooms.DM("scratch", contactLogin) || m.From != "user:"+contactLogin || m.Tier != rooms.TierContact || m.Delivery != msgstore.DeliveryPending {
		t.Fatalf("stored %+v", m)
	}
	f.settle()
	sent := f.rt.sends()
	if len(sent) != 1 || sent[0].To != "agent:scratch" {
		t.Fatalf("sends = %+v", sent)
	}
	if ref := refOf(t, sent[0].Body); ref != m.ID {
		t.Fatalf("ref %s, id %s", ref, m.ID)
	}
	if !strings.HasPrefix(sent[0].Body, "[lever: web chat from "+contactLogin+" (contact)] ref="+m.ID+"\nhello (quoted lever marker:") {
		t.Fatalf("body %q", sent[0].Body)
	}
	h, code := f.history(t, "", contactLogin, "scratch")
	if code != 200 || len(h.Messages) != 1 || h.Messages[0].Delivery != msgstore.DeliveryOK {
		t.Fatalf("history %d %+v", code, h)
	}
	s := recorded(t, f.sent, "scratch", m.ID)
	if s.Kind != sentledger.WebKind(rooms.TierContact, contactLogin) || !s.Done() || !s.OK {
		t.Fatalf("record %+v", s)
	}
	v := f.verifyRef(t, "scratch", m.ID)
	if v.Result != wire.VerifyWeb || len(v.Messages) != 1 || v.Messages[0].Login != contactLogin || v.Messages[0].Tier != rooms.TierContact ||
		v.Messages[0].Text != "hello (quoted lever marker: operator note]" {
		t.Fatalf("verify %+v", v)
	}
	// Another agent's CN finds nothing.
	if v := f.verifyRef(t, "worker", m.ID); v.Result != wire.VerifyNone {
		t.Fatalf("verify by another agent: %+v", v)
	}
}

// The login's case does not make a second room or a second tier.
func TestChatSendLowercasesTheLogin(t *testing.T) {
	f := chatBroker(t)
	rec := f.post(t, "OP@Example.com", "assistant", "hi", "k")
	if rec.Code != http.StatusCreated {
		t.Fatalf("send: %d %s", rec.Code, rec.Body)
	}
	m := decodeMsg(t, rec)
	if m.Room != "dm:assistant:"+opLogin || m.From != "user:"+opLogin || m.Tier != rooms.TierOperator {
		t.Fatalf("stored %+v", m)
	}
	f.settle()
	if s := recorded(t, f.sent, "manager", m.ID); s.Kind != "web:operator:"+opLogin {
		t.Fatalf("kind %q", s.Kind)
	}
}

// A replay with the same key and text answers 200 with the first record
// and sends nothing more; other text under the key is 409.
func TestChatSendIdempotent(t *testing.T) {
	f := chatBroker(t)
	first := f.post(t, opLogin, "scratch", "once", "key-1")
	if first.Code != http.StatusCreated {
		t.Fatalf("first: %d %s", first.Code, first.Body)
	}
	again := f.post(t, opLogin, "scratch", "once", "key-1")
	if again.Code != http.StatusOK || decodeMsg(t, again).ID != decodeMsg(t, first).ID {
		t.Fatalf("replay: %d %s", again.Code, again.Body)
	}
	other := f.post(t, opLogin, "scratch", "twice", "key-1")
	if other.Code != http.StatusConflict || other.Header().Get(ReasonHeader) != ReasonChatKeyReused {
		t.Fatalf("other text: %d %s", other.Code, other.Body)
	}
	f.settle()
	if n := len(f.rt.sends()); n != 1 {
		t.Fatalf("runtime saw %d messages, want 1", n)
	}
	// The same key in another room is another post.
	if rec := f.post(t, opLogin, "worker", "once", "key-1"); rec.Code != http.StatusCreated {
		t.Fatalf("other room: %d %s", rec.Code, rec.Body)
	}
	f.settle() // the delivery writes the store: done before the directory goes
}

// T2030: the request is gone before the runtime answers. The record stays,
// the delivery completes under the broker's own context, and the agent
// verifies the ref as a web post.
func TestChatSendSurvivesTheRequest(t *testing.T) {
	f := chatBroker(t)
	release, entered := make(chan struct{}), make(chan struct{})
	f.rt.hook = func(context.Context, agentrt.MsgOpts) error {
		close(entered)
		<-release
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	raw, _ := json.Marshal(ChatSendRequest{Login: opLogin, Agent: "scratch", Text: "long post", Key: "t2030"})
	req := httptest.NewRequest(http.MethodPost, PathOperatorChatSend, strings.NewReader(string(raw))).WithContext(ctx)
	rec := httptest.NewRecorder()
	f.b.OperatorHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("send: %d %s", rec.Code, rec.Body)
	}
	id := decodeMsg(t, rec).ID
	<-entered
	cancel()
	close(release)
	f.settle()
	if errs := f.rt.ctxErr; len(errs) != 1 || errs[0] != nil {
		t.Fatalf("delivery context: %v", errs)
	}
	if h, _ := f.history(t, "", opLogin, "scratch"); len(h.Messages) != 1 || h.Messages[0].Delivery != msgstore.DeliveryOK {
		t.Fatalf("history %+v", h)
	}
	if v := f.verifyRef(t, "scratch", id); v.Result != wire.VerifyWeb || v.Messages[0].Text != "long post" {
		t.Fatalf("verify %+v", v)
	}
}

// A runtime error marks the post failed, and it still verifies (the hub may
// have delivered it); a send the hub held is ok.
func TestChatSendDeliveryResults(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{errors.New("scion failed"), msgstore.DeliveryFailed},
		{agentrt.ErrMessageHeld, msgstore.DeliveryOK},
	} {
		f := chatBroker(t)
		f.rt.hook = func(context.Context, agentrt.MsgOpts) error { return tc.err }
		rec := f.post(t, opLogin, "scratch", "x", "k")
		if rec.Code != http.StatusCreated {
			t.Fatalf("send: %d %s", rec.Code, rec.Body)
		}
		f.settle()
		h, _ := f.history(t, "", opLogin, "scratch")
		if len(h.Messages) != 1 || h.Messages[0].Delivery != tc.want {
			t.Fatalf("%v: history %+v", tc.err, h)
		}
		if v := f.verifyRef(t, "scratch", decodeMsg(t, rec).ID); v.Result != wire.VerifyWeb {
			t.Fatalf("%v: verify %+v", tc.err, v)
		}
	}
}

// Posts to one agent are delivered in the order they were stored, even
// when each send is slow.
func TestChatSendDeliversInOrder(t *testing.T) {
	f := chatBroker(t)
	f.rt.hook = func(context.Context, agentrt.MsgOpts) error {
		time.Sleep(20 * time.Millisecond)
		return nil
	}
	var ids []string
	for i, login := range []string{opLogin, contactLogin, opLogin, contactLogin, opLogin} {
		rec := f.post(t, login, "scratch", "post", "k"+string(rune('a'+i)))
		if rec.Code != http.StatusCreated {
			t.Fatalf("send %d: %d %s", i, rec.Code, rec.Body)
		}
		ids = append(ids, decodeMsg(t, rec).ID)
	}
	f.settle()
	var got []string
	for _, o := range f.rt.sends() {
		got = append(got, refOf(t, o.Body))
	}
	if !slices.Equal(got, ids) {
		t.Fatalf("delivered %v, stored %v", got, ids)
	}
}

// The route half of the rooms table test: each refused post is 403 and
// stores nothing.
func TestChatSendFollowsRooms(t *testing.T) {
	f := chatBroker(t)
	for _, tc := range []struct{ login, agent string }{
		{contactLogin, "worker"},    // a contact to an agent it does not list
		{contactLogin, "assistant"}, // nor the manager
		{"nobody@example.org", "scratch"},
		{opLogin, "nope"},
		{opLogin, "manager"}, // the manager's CN is not its slug
		{"", "scratch"},
		{opLogin, ""},
		{"op@example.com,", "scratch"},
	} {
		rec := f.post(t, tc.login, tc.agent, "x", "k")
		if rec.Code != http.StatusForbidden || rec.Header().Get(ReasonHeader) != ReasonChatNotAllowed {
			t.Errorf("%q -> %q: %d %s", tc.login, tc.agent, rec.Code, rec.Body)
		}
	}
	f.settle()
	if n := len(f.rt.sends()); n != 0 {
		t.Fatalf("%d sends for refused posts", n)
	}
	for _, room := range []string{rooms.DM("worker", contactLogin), rooms.DM("scratch", "nobody@example.org"), rooms.DM("assistant", contactLogin)} {
		if n := f.roomLen(t, room); n != 0 {
			t.Fatalf("%s holds %d", room, n)
		}
	}
}

// Spawned agents: an operator may post to one it spawned; a sealed agent,
// a destroyed one and one with no record are in no room, and a contact
// lists none of them.
func TestChatSendSpawnedAgents(t *testing.T) {
	e := roomsFixture(t)
	dir := t.TempDir()
	e.b.sent = &sentRecord{dir: filepath.Join(dir, "sent")}
	e.b.store = &chatStore{dir: filepath.Join(dir, "store")}
	rt := &chatRT{WorkerRuntime: e.rt}
	e.b.runtime = rt
	c := chatRooms("appname", []string{"worker"}, rooms.Named{Name: "pool"})
	c.Contacts = map[string][]string{contactLogin: {"worker"}}
	tbl, err := rooms.New(c, spawnedRegistry{e.b})
	if err != nil {
		t.Fatal(err)
	}
	e.b.rooms = tbl
	for _, n := range []string{"appname", "worker", "s-mine", "s-theirs", "s-sealed", "s-dead"} {
		e.setAgentPhase(n, "running")
	}
	for _, tc := range []struct {
		login, agent string
		want         int
	}{
		{opLogin, "s-theirs", http.StatusCreated},
		{opLogin, "s-mine", http.StatusCreated},
		{opLogin, "s-sealed", http.StatusForbidden},
		{opLogin, "s-dead", http.StatusForbidden},
		{opLogin, "s-absent", http.StatusForbidden},
		{contactLogin, "s-mine", http.StatusForbidden},
	} {
		rec := postChat(t, e.b, tc.login, tc.agent, "x", "k")
		if rec.Code != tc.want {
			t.Errorf("%s -> %s: %d %s, want %d", tc.login, tc.agent, rec.Code, rec.Body, tc.want)
		}
	}
	e.b.webQueue.jobs.Wait()
	if n := len(rt.sends()); n != 2 {
		t.Fatalf("%d sends, want 2", n)
	}
}

// An agent that is not running is 409 with the reason and phase headers,
// and nothing is stored, recorded or sent.
func TestChatSendNotRunning(t *testing.T) {
	f := chatBroker(t)
	f.fleet.mu.Lock()
	for i, a := range f.fleet.agents[testInstanceProject] {
		if a.Slug == "scratch" {
			f.fleet.agents[testInstanceProject][i].Phase = "suspended"
		}
	}
	f.fleet.mu.Unlock()
	rec := f.post(t, opLogin, "scratch", "x", "k")
	if rec.Code != http.StatusConflict || rec.Header().Get(ReasonHeader) != ReasonNotRunning || rec.Header().Get(PhaseHeader) != "suspended" {
		t.Fatalf("send: %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	if n := f.roomLen(t, rooms.DM("scratch", opLogin)); n != 0 || len(f.rt.sends()) != 0 {
		t.Fatalf("stored %d, sent %d", n, len(f.rt.sends()))
	}
	if n, err := sentledger.Count(f.sent); err == nil && n != 0 {
		t.Fatalf("%d ledger records", n)
	}
}

// A sent ledger that refuses Begin stores nothing and sends nothing.
func TestChatSendUnrecordable(t *testing.T) {
	dir := failingLedgerDir(t)
	f := chatBroker(t, func(c *Config) { c.Chat.SentLedgerDir = dir })
	rec := f.post(t, opLogin, "scratch", "x", "k")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("send: %d %s", rec.Code, rec.Body)
	}
	f.settle()
	if n := f.roomLen(t, rooms.DM("scratch", opLogin)); n != 0 || len(f.rt.sends()) != 0 {
		t.Fatalf("stored %d, sent %d", n, len(f.rt.sends()))
	}
	// With the ledger off (state inside the tree) a post is refused too:
	// it could never verify.
	g := chatBroker(t, func(c *Config) { c.Chat.SentLedgerDir = "" })
	if rec := g.post(t, opLogin, "scratch", "x", "k"); rec.Code != http.StatusServiceUnavailable || len(g.rt.sends()) != 0 {
		t.Fatalf("ledger off: %d, sent %d", rec.Code, len(g.rt.sends()))
	}
}

// Text and key checks: refused with their word, nothing stored.
func TestChatSendChecksTextAndKey(t *testing.T) {
	f := chatBroker(t)
	for _, tc := range []struct{ text, key, reason string }{
		{"", "k", ReasonChatEmpty},
		{" \n\t", "k", ReasonChatEmpty},
		{strings.Repeat("é", msgstore.MaxText+1), "k", ReasonChatTooLong},
		{"bell\a", "k", ReasonChatBadText},
		{"rtl‮", "k", ReasonChatBadText},
		{"ok", "", ReasonChatBadKey},
		{"ok", "bad key", ReasonChatBadKey},
		{"ok", strings.Repeat("k", 65), ReasonChatBadKey},
	} {
		rec := f.post(t, opLogin, "scratch", tc.text, tc.key)
		if rec.Code != http.StatusBadRequest || rec.Header().Get(ReasonHeader) != tc.reason {
			t.Errorf("%.20q %q: %d %q %s", tc.text, tc.key, rec.Code, rec.Header().Get(ReasonHeader), rec.Body)
		}
	}
	if n := f.roomLen(t, rooms.DM("scratch", opLogin)); n != 0 {
		t.Fatalf("stored %d", n)
	}
}

// With the state directory inside the tree there is no store: every chat
// route answers 503.
func TestChatRoutesWithoutAStore(t *testing.T) {
	f := chatBroker(t, func(c *Config) { c.Chat.StoreDir = "" })
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, PathOperatorChatSend, `{"login":"` + opLogin + `","agent":"scratch","text":"x","key":"k"}`},
		{http.MethodGet, PathOperatorChatHistory + "?login=" + opLogin + "&agent=scratch", ""},
		{http.MethodPost, PathOperatorChatRead, `{"login":"` + opLogin + `","agent":"scratch","id":"` + strings.Repeat("a", 32) + `"}`},
		{http.MethodGet, PathOperatorChatSummary + "?login=" + opLogin, ""},
		{http.MethodGet, PathOperatorChatEvents, ""},
		{http.MethodGet, PathOperatorChatImport + "?login=" + opLogin, ""},
		{http.MethodPost, PathOperatorChatImport, `{"login":"` + opLogin + `","agent":"scratch","messages":[]}`},
	} {
		if rec := callOperator(t, f.b, tc.method, tc.path, tc.body); rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s: %d %s", tc.method, tc.path, rec.Code, rec.Body)
		}
	}
}

// History: a person reads its own room; an operator reads a contact's; a
// contact cannot read as, or for, anyone else; and only the login itself
// moves its read mark.
func TestChatHistoryAndReadMarks(t *testing.T) {
	f := chatBroker(t)
	rec := f.post(t, contactLogin, "scratch", "from the contact", "k")
	if rec.Code != http.StatusCreated {
		t.Fatalf("send: %d %s", rec.Code, rec.Body)
	}
	f.settle()
	agentMsg, err := f.storeOf(t).Add(msgstore.Message{Room: rooms.DM("scratch", contactLogin), From: "agent:scratch", Text: "reply"})
	if err != nil {
		t.Fatal(err)
	}
	if h, code := f.history(t, "", contactLogin, "scratch"); code != 200 || len(h.Messages) != 2 || h.Read != "" {
		t.Fatalf("own history: %d %+v", code, h)
	}
	if h, code := f.history(t, opLogin, contactLogin, "scratch"); code != 200 || len(h.Messages) != 2 ||
		!slices.Equal(h.Unread, []string{agentMsg.ID}) {
		t.Fatalf("operator's view: %d %+v", code, h)
	}
	for _, reader := range []string{otherContact, "nobody@example.org"} {
		if _, code := f.history(t, reader, contactLogin, "scratch"); code != http.StatusForbidden {
			t.Errorf("%s reading the contact's room: %d", reader, code)
		}
	}
	if _, code := f.history(t, contactLogin, contactLogin, "worker"); code != http.StatusForbidden {
		t.Errorf("contact reading a room it is not in: %d", code)
	}
	if _, code := f.history(t, contactLogin, opLogin, "scratch"); code != http.StatusForbidden {
		t.Errorf("contact reading the operator's room: %d", code)
	}
	read := func(login, reader, id string) int {
		raw, _ := json.Marshal(ChatReadRequest{Login: login, Agent: "scratch", ID: id, Reader: reader})
		return callOperator(t, f.b, http.MethodPost, PathOperatorChatRead, string(raw)).Code
	}
	if code := read(contactLogin, opLogin, agentMsg.ID); code != http.StatusForbidden {
		t.Fatalf("operator moving the contact's mark: %d", code)
	}
	if code := read(contactLogin, "", strings.Repeat("a", 32)); code != http.StatusBadRequest {
		t.Fatalf("unknown id: %d", code)
	}
	if code := read(contactLogin, "", agentMsg.ID); code != http.StatusNoContent {
		t.Fatalf("own mark: %d", code)
	}
	if h, _ := f.history(t, opLogin, contactLogin, "scratch"); h.Read != agentMsg.ID || len(h.Unread) != 0 {
		t.Fatalf("the operator's view does not carry the contact's mark: %+v", h)
	}
	q := url.Values{"login": {contactLogin}, "agent": {"scratch"}, "limit": {"x"}}
	if rec := callOperator(t, f.b, http.MethodGet, PathOperatorChatHistory+"?"+q.Encode(), ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad limit: %d", rec.Code)
	}
	q.Set("limit", "1")
	if rec := callOperator(t, f.b, http.MethodGet, PathOperatorChatHistory+"?"+q.Encode(), ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"more":true`) {
		t.Fatalf("limit 1: %d %s", rec.Code, rec.Body)
	}
}

// The summary answers for exactly the login's rooms, with unread counts
// from others' messages.
func TestChatSummary(t *testing.T) {
	f := chatBroker(t)
	if _, err := f.storeOf(t).Add(msgstore.Message{Room: rooms.DM("scratch", contactLogin), From: "agent:scratch", Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	summary := func(login string) ChatSummaryResponse {
		rec := callOperator(t, f.b, http.MethodGet, PathOperatorChatSummary+"?"+url.Values{"login": {login}}.Encode(), "")
		var s ChatSummaryResponse
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &s) != nil {
			t.Fatalf("summary %s: %d %s", login, rec.Code, rec.Body)
		}
		return s
	}
	keys := func(s ChatSummaryResponse) []string {
		var out []string
		for k := range s.Agents {
			out = append(out, k)
		}
		slices.Sort(out)
		return out
	}
	if got := keys(summary(opLogin)); !slices.Equal(got, []string{"assistant", "scratch", "worker"}) {
		t.Fatalf("operator: %v", got)
	}
	c := summary(contactLogin)
	if got := keys(c); !slices.Equal(got, []string{"scratch"}) || c.Agents["scratch"].Unread != 1 || c.Agents["scratch"].LastOther == nil {
		t.Fatalf("contact: %+v", c)
	}
	if got := keys(summary("nobody@example.org")); len(got) != 0 {
		t.Fatalf("unknown login: %v", got)
	}
}

// The events stream names each change's room, login and agent, carries no
// text, and pings.
func TestChatEvents(t *testing.T) {
	f := chatBroker(t)
	f.b.chatPing = 30 * time.Millisecond
	srv := httptest.NewServer(f.b.OperatorHandler())
	defer srv.Close()
	resp, err := http.Get(srv.URL + PathOperatorChatEvents)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/x-ndjson" {
		t.Fatalf("events: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	lines := make(chan string, 64)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	rec := f.post(t, contactLogin, "scratch", "secret text", "k")
	if rec.Code != http.StatusCreated {
		t.Fatalf("send: %d %s", rec.Code, rec.Body)
	}
	id := decodeMsg(t, rec).ID
	f.settle()
	raw, _ := json.Marshal(ChatReadRequest{Login: contactLogin, Agent: "scratch", ID: id})
	if rec := callOperator(t, f.b, http.MethodPost, PathOperatorChatRead, string(raw)); rec.Code != http.StatusNoContent {
		t.Fatalf("read: %d %s", rec.Code, rec.Body)
	}
	want := map[string]bool{"message": false, "delivery": false, "read": false, "ping": false}
	deadline := time.After(5 * time.Second)
	for slices.Contains(mapValues(want), false) {
		select {
		case l, ok := <-lines:
			if !ok {
				t.Fatal("stream ended")
			}
			if strings.Contains(l, "secret") {
				t.Fatalf("an event carries text: %s", l)
			}
			var e ChatEvent
			if err := json.Unmarshal([]byte(l), &e); err != nil {
				t.Fatalf("line %q: %v", l, err)
			}
			want[e.Kind] = true
			if e.Kind == "ping" {
				if l != `{"kind":"ping"}` {
					t.Fatalf("ping %q", l)
				}
				continue
			}
			if e.Room != rooms.DM("scratch", contactLogin) || e.Login != contactLogin || e.Agent != "scratch" || e.ID != id {
				t.Fatalf("event %+v", e)
			}
		case <-deadline:
			t.Fatalf("events seen: %v", want)
		}
	}
}

func mapValues(m map[string]bool) []bool {
	var out []bool
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

// An event for a room that does not exist (any more) is dropped.
func TestChatEventDropsRoomsThatDoNotExist(t *testing.T) {
	f := chatBroker(t)
	for _, room := range []string{rooms.DM("worker", contactLogin), "dm:scratch:nobody@example.org", rooms.AgentRoom("scratch"), "nonsense"} {
		if e, ok := f.b.chatEvent(msgstore.Event{Kind: "message", Room: room, ID: strings.Repeat("a", 32)}); ok {
			t.Errorf("%s: %+v", room, e)
		}
	}
	if _, ok := f.b.chatEvent(msgstore.Event{Kind: "message", Room: rooms.DM("scratch", contactLogin)}); !ok {
		t.Fatal("an existing room's event was dropped")
	}
	// An import names its room, so an open page reads it again.
	if e, ok := f.b.chatEvent(msgstore.Event{Kind: "import", Room: rooms.DM("scratch", contactLogin)}); !ok ||
		e.Kind != "import" || e.Agent != "scratch" || e.Login != contactLogin {
		t.Fatalf("import event = %+v, %v", e, ok)
	}
}

// Import: once, into a room the login may post in; rows become the room's
// two parties, are marked imported, and are never in the sent ledger.
func TestChatImport(t *testing.T) {
	f := chatBroker(t)
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	body := func(login, agent string) string {
		raw, _ := json.Marshal(ChatImportRequest{Login: login, Agent: agent, Messages: []msgstore.Message{
			{From: "user:" + login, Text: "old question", Time: at, Key: "k", ID: strings.Repeat("b", 32), Tier: "operator"},
			{From: "agent:someone-else", Text: "old answer", Time: at.Add(time.Minute)},
			{From: "hub", Text: "neither side", Time: at},
			{From: "user", Text: "no time"},
			{From: "user", Text: "bad\a", Time: at},
		}})
		return string(raw)
	}
	imported := func(login string) []string {
		rec := callOperator(t, f.b, http.MethodGet, PathOperatorChatImport+"?login="+url.QueryEscape(login), "")
		var out ChatImportedResponse
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("imported: %d %s", rec.Code, rec.Body)
		}
		return out.Agents
	}
	if got := imported(opLogin); len(got) != 0 {
		t.Fatalf("before: %v", got)
	}
	if rec := callOperator(t, f.b, http.MethodPost, PathOperatorChatImport, body(opLogin, "scratch")); rec.Code != 200 {
		t.Fatalf("import: %d %s", rec.Code, rec.Body)
	}
	if rec := callOperator(t, f.b, http.MethodPost, PathOperatorChatImport, body(opLogin, "scratch")); rec.Code != http.StatusConflict {
		t.Fatalf("second import: %d %s", rec.Code, rec.Body)
	}
	if rec := callOperator(t, f.b, http.MethodPost, PathOperatorChatImport, body(contactLogin, "worker")); rec.Code != http.StatusForbidden {
		t.Fatalf("import into a room that does not exist: %d %s", rec.Code, rec.Body)
	}
	if got := imported(opLogin); !slices.Equal(got, []string{"scratch"}) {
		t.Fatalf("after: %v", got)
	}
	h, _ := f.history(t, "", opLogin, "scratch")
	if len(h.Messages) != 2 {
		t.Fatalf("history %+v", h)
	}
	l, err := sentledger.Open(f.sent, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for i, m := range h.Messages {
		wantFrom := []string{"user:" + opLogin, "agent:scratch"}[i]
		if !m.Imported || m.From != wantFrom || m.Key != "" || m.Tier != "" || m.Delivery != "" || m.ID == strings.Repeat("b", 32) {
			t.Fatalf("row %d: %+v", i, m)
		}
		if _, found, _ := l.ByRef("scratch", m.ID); found {
			t.Fatalf("an imported row is in the sent ledger: %+v", m)
		}
	}
	if n := len(f.rt.sends()); n != 0 {
		t.Fatalf("an import sent %d messages", n)
	}
	// A contact gets no import while agent messages are on.
	g := chatBroker(t, func(c *Config) { c.AgentMessages.Enabled = true })
	if rec := callOperator(t, g.b, http.MethodPost, PathOperatorChatImport, body(contactLogin, "scratch")); rec.Code != http.StatusForbidden {
		t.Fatalf("contact import with agent messages on: %d %s", rec.Code, rec.Body)
	}
}

// No /operator/chat/ route is on any listener but the operator socket.
func TestChatRoutesOnlyOnTheOperatorSocket(t *testing.T) {
	f := chatBroker(t)
	paths := []string{PathOperatorChatSend, PathOperatorChatHistory, PathOperatorChatRead, PathOperatorChatSummary, PathOperatorChatEvents, PathOperatorChatImport}
	for name, h := range map[string]http.Handler{"jail": f.b.JailHandler(), "admin": f.b.AdminHandler(), "directive": f.b.DirectiveAdminHandler()} {
		for _, p := range paths {
			for _, m := range []string{http.MethodGet, http.MethodPost} {
				req := httptest.NewRequest(m, p, strings.NewReader("{}"))
				req.TLS = fakeTLSWithCN("manager")
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusNotFound {
					t.Errorf("%s %s %s: %d", name, m, p, rec.Code)
				}
			}
		}
	}
}

// blockFirstSend makes the runtime hold its first send until release is
// closed; entered is closed once it holds it.
func (f *chatFixture) blockFirstSend() (release, entered chan struct{}) {
	release, entered = make(chan struct{}), make(chan struct{})
	var once sync.Once
	f.rt.hook = func(context.Context, agentrt.MsgOpts) error {
		first := false
		once.Do(func() { first = true })
		if first {
			close(entered)
			<-release
		}
		return nil
	}
	return release, entered
}

func deliveryOf(t *testing.T, f *chatFixture, login, agent, id string) string {
	t.Helper()
	h, code := f.history(t, "", login, agent)
	if code != http.StatusOK {
		t.Fatalf("history: %d", code)
	}
	for _, m := range h.Messages {
		if m.ID == id {
			return m.Delivery
		}
	}
	t.Fatalf("no message %s", id)
	return ""
}

// Security check 1: a contact flooding an agent that is busy fills only its
// own share of the agent's delivery queue; past it a post is refused (429,
// nothing stored), and the operator's post still queues and is delivered.
func TestChatSendContactFloodLeavesTheOperatorRoom(t *testing.T) {
	f := chatBroker(t)
	release, entered := f.blockFirstSend()
	if rec := f.post(t, contactLogin, "scratch", "first", "c-0"); rec.Code != http.StatusCreated {
		t.Fatalf("first: %d %s", rec.Code, rec.Body)
	}
	<-entered
	// The post being delivered keeps its place in the share.
	for i := range webQueueContactShare - 1 {
		if rec := f.post(t, contactLogin, "scratch", "flood", "c-"+strconv.Itoa(i+1)); rec.Code != http.StatusCreated {
			t.Fatalf("post %d inside the share: %d %s", i, rec.Code, rec.Body)
		}
	}
	rec := f.post(t, contactLogin, "scratch", "flood", "c-over")
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get(ReasonHeader) != ReasonChatBusy {
		t.Fatalf("past the share: %d %s", rec.Code, rec.Body)
	}
	if n := f.roomLen(t, rooms.DM("scratch", contactLogin)); n != webQueueContactShare {
		t.Fatalf("the refused post was stored: %d rows", n)
	}
	op := f.post(t, opLogin, "scratch", "the operator still gets through", "op-1")
	if op.Code != http.StatusCreated {
		t.Fatalf("operator: %d %s", op.Code, op.Body)
	}
	close(release)
	f.settle()
	if d := deliveryOf(t, f, opLogin, "scratch", decodeMsg(t, op).ID); d != msgstore.DeliveryOK {
		t.Fatalf("operator post delivery %q", d)
	}
}

// The queue's shares: one login at most its tier's share, contacts together
// at most theirs, and the whole queue at most webQueueCap.
func TestWebQueueShares(t *testing.T) {
	var q webQueues
	q.pending = map[string][]webDelivery{}
	add := func(from, tier string, n int) {
		for range n {
			q.pending["a"] = append(q.pending["a"], webDelivery{m: msgstore.Message{From: from, Tier: tier}})
		}
	}
	add("user:c1", rooms.TierContact, webQueueContactShare)
	if q.full("a", "user:c1", rooms.TierContact) == "" {
		t.Fatal("a contact past its share")
	}
	if q.full("a", "user:c2", rooms.TierContact) != "" || q.full("a", "user:op", rooms.TierOperator) != "" {
		t.Fatal("another login refused")
	}
	for i := 2; i <= webQueueContactsShare/webQueueContactShare; i++ {
		add("user:c"+strconv.Itoa(i), rooms.TierContact, webQueueContactShare)
	}
	if q.full("a", "user:c9", rooms.TierContact) == "" {
		t.Fatal("contacts past their share together")
	}
	if q.full("a", "user:op", rooms.TierOperator) != "" {
		t.Fatal("the operator lost its room to contacts")
	}
	add("user:op", rooms.TierOperator, webQueueOperatorShare)
	if q.full("a", "user:op", rooms.TierOperator) == "" {
		t.Fatal("an operator past its share")
	}
	if len(q.pending["a"]) != webQueueCap || q.full("a", "user:op2", rooms.TierOperator) == "" {
		t.Fatal("a full queue took a post")
	}
	// The post being delivered counts in its login's share.
	var r webQueues
	r.pending = map[string][]webDelivery{"a": nil}
	r.inflight = map[string]webDelivery{"a": {m: msgstore.Message{From: "user:c1", Tier: rooms.TierContact}}}
	for range webQueueContactShare - 1 {
		r.pending["a"] = append(r.pending["a"], webDelivery{m: msgstore.Message{From: "user:c1", Tier: rooms.TierContact}})
	}
	if r.full("a", "user:c1", rooms.TierContact) == "" {
		t.Fatal("the post in flight was not counted")
	}
}

// A sweep that fails somewhere still sweeps the other rooms, and is tried
// again (after sweepRetry) until one finishes.
func TestChatStoreSweepRetries(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "msgstore")
	st, err := msgstore.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	room := rooms.DM("scratch", opLogin)
	old, err := st.Add(msgstore.Message{Room: room, From: "user:" + opLogin, Text: "old", Tier: rooms.TierOperator, Key: "k1",
		Time: time.Now().Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(dir, strings.Repeat("0", 32))
	if err := os.Mkdir(bad, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bad, "room"), []byte(room+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var sweeps []error
	cs := &chatStore{dir: dir, started: time.Now(), swept: func(_ int, err error) { sweeps = append(sweeps, err) }}
	got, err := cs.get()
	if err != nil {
		t.Fatal(err)
	}
	if len(sweeps) != 1 || sweeps[0] == nil {
		t.Fatalf("sweeps %v", sweeps)
	}
	if m, _, _ := got.ByKey(room, "k1"); m.ID != old.ID || m.Delivery != msgstore.DeliveryFailed {
		t.Fatalf("the good room was not swept: %+v", m)
	}
	if _, err := cs.get(); err != nil || len(sweeps) != 1 {
		t.Fatalf("swept again inside sweepRetry: %v %v", sweeps, err)
	}
	if err := os.RemoveAll(bad); err != nil {
		t.Fatal(err)
	}
	cs.lastSweep = time.Now().Add(-2 * sweepRetry)
	if _, err := cs.get(); err != nil || len(sweeps) != 2 || sweeps[1] != nil || !cs.sweptOK {
		t.Fatalf("retry: %v %v", sweeps, err)
	}
	cs.lastSweep = time.Time{}
	if _, err := cs.get(); err != nil || len(sweeps) != 2 {
		t.Fatalf("swept after a sweep that finished: %v", sweeps)
	}
}

// Security check 1: a login's posts per hour and bytes per hour are
// bounded, a contact's more tightly; a replay is free, and one login's
// budget is not another's.
func TestChatSendHourlyBudget(t *testing.T) {
	f := chatBroker(t)
	for i := range webContactPostsPerHour {
		if rec := f.post(t, contactLogin, "scratch", "short", "n-"+strconv.Itoa(i)); rec.Code != http.StatusCreated {
			t.Fatalf("post %d: %d %s", i, rec.Code, rec.Body)
		}
		f.settle()
	}
	if rec := f.post(t, contactLogin, "scratch", "short", "n-0"); rec.Code != http.StatusOK {
		t.Fatalf("a replay counts: %d %s", rec.Code, rec.Body)
	}
	rec := f.post(t, contactLogin, "scratch", "one more", "n-over")
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get(ReasonHeader) != ReasonChatRate {
		t.Fatalf("past the count: %d %s", rec.Code, rec.Body)
	}
	if rec := f.post(t, opLogin, "scratch", "the operator's own budget", "op-n"); rec.Code != http.StatusCreated {
		t.Fatalf("operator: %d %s", rec.Code, rec.Body)
	}
	f.settle()

	g := chatBroker(t)
	long := strings.Repeat("<", 4000) // 6 bytes each as JSON
	n := 0
	for ; n < webContactPostsPerHour; n++ {
		rec := g.post(t, contactLogin, "scratch", long, "b-"+strconv.Itoa(n))
		g.settle()
		if rec.Code == http.StatusTooManyRequests {
			if rec.Header().Get(ReasonHeader) != ReasonChatRate {
				t.Fatalf("bytes: %d %s", rec.Code, rec.Body)
			}
			break
		}
		if rec.Code != http.StatusCreated {
			t.Fatalf("post %d: %d %s", n, rec.Code, rec.Body)
		}
	}
	if want := webContactPostBytesPerHour / jsonSize(long); n != want {
		t.Fatalf("%d long posts passed, want %d", n, want)
	}
	var h hourBudget
	now := time.Now()
	if !h.take("k", now.Add(-61*time.Minute), 10, 1, 10) || !h.take("k", now, 10, 1, 10) || h.take("k", now, 1, 0, 10) {
		t.Fatal("the hour is not a sliding hour")
	}
}

// Security check 6: the room is asked again just before the paste. A post
// whose room closed while it waited is not delivered and is marked failed.
func TestChatDeliveryRechecksTheRoom(t *testing.T) {
	f := chatBroker(t)
	release, entered := f.blockFirstSend()
	if rec := f.post(t, opLogin, "scratch", "holds the queue", "op-1"); rec.Code != http.StatusCreated {
		t.Fatalf("first: %d", rec.Code)
	}
	<-entered
	rec := f.post(t, contactLogin, "scratch", "waits", "c-1")
	if rec.Code != http.StatusCreated {
		t.Fatalf("contact: %d %s", rec.Code, rec.Body)
	}
	cfg := chatRooms("assistant", []string{"scratch", "worker"})
	delete(cfg.Contacts, contactLogin)
	f.b.rooms = f.b.newRooms(cfg)
	close(release)
	f.settle()
	if n := len(f.rt.sends()); n != 1 {
		t.Fatalf("runtime saw %d messages, want only the operator's", n)
	}
	msgs, _, err := f.storeOf(t).History(rooms.DM("scratch", contactLogin), "", 0)
	if err != nil || len(msgs) != 1 || msgs[0].Delivery != msgstore.DeliveryFailed {
		t.Fatalf("contact post: %+v %v", msgs, err)
	}
}

// A login whose tier changed while its post waited is not delivered either:
// the marker and the ledger kind carry the tier it posted at.
func TestChatDeliveryRechecksTheTier(t *testing.T) {
	f := chatBroker(t)
	release, entered := f.blockFirstSend()
	if rec := f.post(t, opLogin, "scratch", "holds the queue", "op-1"); rec.Code != http.StatusCreated {
		t.Fatalf("first: %d", rec.Code)
	}
	<-entered
	if rec := f.post(t, contactLogin, "scratch", "waits", "c-1"); rec.Code != http.StatusCreated {
		t.Fatalf("contact: %d %s", rec.Code, rec.Body)
	}
	cfg := chatRooms("assistant", []string{"scratch", "worker"})
	cfg.Operators = append(cfg.Operators, contactLogin)
	delete(cfg.Contacts, contactLogin)
	f.b.rooms = f.b.newRooms(cfg)
	close(release)
	f.settle()
	if n := len(f.rt.sends()); n != 1 {
		t.Fatalf("runtime saw %d messages", n)
	}
}

// Security check 7: a post an earlier broker left pending is marked failed
// when the store opens, and a replay of its key answers with the failed
// record: nothing is sent, and the page is not told it is on its way.
func TestChatPendingFromBeforeTheStartFails(t *testing.T) {
	f := chatBroker(t)
	st, err := msgstore.Open(f.store)
	if err != nil {
		t.Fatal(err)
	}
	room := rooms.DM("scratch", opLogin)
	old, err := st.Add(msgstore.Message{Room: room, From: "user:" + opLogin, Text: "left pending", Tier: rooms.TierOperator,
		Key: "old-1", Time: time.Now().Add(-time.Minute)})
	if err != nil || old.Delivery != msgstore.DeliveryPending {
		t.Fatalf("seed: %+v %v", old, err)
	}
	rec := f.post(t, opLogin, "scratch", "left pending", "old-1")
	if rec.Code != http.StatusOK {
		t.Fatalf("replay: %d %s", rec.Code, rec.Body)
	}
	if m := decodeMsg(t, rec); m.ID != old.ID || m.Delivery != msgstore.DeliveryFailed {
		t.Fatalf("replay answered %+v", m)
	}
	if n := len(f.rt.sends()); n != 0 {
		t.Fatalf("runtime saw %d messages", n)
	}
	// A post of this broker stays pending until delivered.
	rec = f.post(t, opLogin, "scratch", "new", "new-1")
	f.settle()
	if d := deliveryOf(t, f, opLogin, "scratch", decodeMsg(t, rec).ID); d != msgstore.DeliveryOK {
		t.Fatalf("new post %q", d)
	}
}
