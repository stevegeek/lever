package broker

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
	"github.com/stevegeek/lever/internal/wire"
)

// fakeRecs is the chat server's record routes in memory: it keeps the last
// record of each id, refuses a lower rev (or another record at the same
// rev) with 409, and answers 404 for an id it does not hold.
type fakeRecs struct {
	mu   sync.Mutex
	recs map[string][]byte
	puts int
	fail error
	// putFail, when set, answers every put (the reads still answer): a
	// refusal of the server's, or a failure that passes with time.
	putFail error
	// now, when set, gives the puts the server's clock rules (chatserver
	// putRecord, backdated): a tombstone dated outside identity.RecordSkew
	// of it, or a span of another instance the stored record does not hold
	// that starts outside it, is refused with 400; so is a cut below the
	// stored one.
	now func() time.Time
	// onPut, when set, runs before each put, outside the lock.
	onPut func(raw []byte)
}

func newFakeRecs() *fakeRecs { return &fakeRecs{recs: map[string][]byte{}} }

func (f *fakeRecs) Record(_ context.Context, id string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return nil, f.fail
	}
	b, ok := f.recs[id]
	if !ok {
		return nil, &chatclient.Error{Status: http.StatusNotFound, Word: chatserver.WordNotFound}
	}
	return slices.Clone(b), nil
}

func (f *fakeRecs) PutRecord(_ context.Context, raw []byte) (uint64, error) {
	f.mu.Lock()
	hook := f.onPut
	f.mu.Unlock()
	if hook != nil {
		hook(raw)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return 0, f.fail
	}
	if f.putFail != nil {
		return 0, f.putFail
	}
	r, err := identity.ParseRecord(raw)
	if err != nil {
		return 0, err
	}
	var o *identity.Record
	if old, ok := f.recs[r.ID]; ok {
		o, _ = identity.ParseRecord(old)
		if o.Rev > r.Rev || o.Rev == r.Rev && string(old) != string(raw) {
			return 0, &chatclient.Error{Status: http.StatusConflict, Word: "conflict"}
		}
	}
	if f.now != nil && (o == nil || o.Rev != r.Rev) {
		if why := fakeClockRules(o, r, f.now()); why != "" {
			return 0, &chatclient.Error{Status: http.StatusBadRequest, Word: "bad-request", Detail: why}
		}
	}
	f.recs[r.ID] = slices.Clone(raw)
	f.puts++
	return r.Rev, nil
}

// fakeClockRules is why the server's clock rules refuse rec over old (nil:
// none stored) at now; "" when they do not.
func fakeClockRules(old, rec *identity.Record, now time.Time) string {
	skew := identity.RecordSkew
	outside := func(t time.Time) bool { return now.Sub(t) > skew || t.Sub(now) > skew }
	if rec.Deleted && now.Sub(rec.Time) > skew {
		return "a tombstone is dated outside the server's clock skew"
	}
	if old != nil && rec.Cut.Before(old.Cut) {
		return "cut moves back"
	}
	owner := rec.Owner()
	type key struct {
		kind, name string
		since      time.Time
	}
	for _, m := range rec.Members {
		if m.Instance == owner {
			continue
		}
		known := map[key]time.Time{}
		if old != nil {
			if om, ok := old.Entry(m.Instance); ok {
				known[key{"i", "", om.Since}] = om.Until
				for _, k := range om.Keys {
					known[key{"k", string(k.Key), k.Since}] = k.Until
				}
				for _, a := range om.Agents {
					known[key{"a", a.Name, a.Since}] = a.Until
				}
				for _, p := range om.People {
					known[key{"p", p.Name, p.Since}] = p.Until
				}
			}
		}
		check := func(k key, s identity.Span) string {
			until, ok := known[k]
			switch {
			case ok && !until.IsZero() && !until.Equal(s.Until):
				return "a closed span of " + m.Instance + " moved"
			case !ok && outside(s.Since):
				return "a span of " + m.Instance + " starts outside the server's clock skew"
			}
			return ""
		}
		if why := check(key{"i", "", m.Since}, m.Span); why != "" {
			return why
		}
		for _, k := range m.Keys {
			if why := check(key{"k", string(k.Key), k.Since}, k.Span); why != "" {
				return why
			}
		}
		for _, a := range m.Agents {
			if why := check(key{"a", a.Name, a.Since}, a.Span); why != "" {
				return why
			}
		}
		for _, p := range m.People {
			if why := check(key{"p", p.Name, p.Since}, p.Span); why != "" {
				return why
			}
		}
	}
	return ""
}

func (f *fakeRecs) Rooms(_ context.Context, owner, after string) ([]chatclient.RoomTriple, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return nil, false, f.fail
	}
	out := []chatclient.RoomTriple{}
	for id, raw := range f.recs {
		if o, _ := ids.RoomOwner(id); o != owner || id <= after {
			continue
		}
		r, _ := identity.ParseRecord(raw)
		out = append(out, chatclient.RoomTriple{ID: id, Rev: r.Rev, Hash: r.DigestHex()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, false, nil
}

func (f *fakeRecs) get(t *testing.T, id string) *identity.Record {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, ok := f.recs[id]
	if !ok {
		return nil
	}
	r, err := identity.ParseRecord(raw)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// withRecords puts the standing rooms on records in dir, with srv as the
// record routes.
func withRecords(dir string, srv *fakeRecs, retired identity.RetiredKeys) configOpt {
	return func(c *Config) {
		c.Chat.Records = &ChatRecords{Dir: dir, Server: srv, Retired: retired}
	}
}

// recStopOnce is each broker's one close of recStop, however many
// stopRecords ask for it.
var recStopOnce sync.Map

// stopRecords ends b's records loop at the end of the test, and returns a
// func that ends it at once (after its start reconcile), for a test that
// starts another broker on the same records directory: two live loops on
// one directory would race.
func stopRecords(t *testing.T, b *Broker) func() {
	t.Helper()
	if b.recRooms == nil {
		t.Fatal("the broker does not keep its standing rooms on records")
	}
	o, _ := recStopOnce.LoadOrStore(b, &sync.Once{})
	once := o.(*sync.Once)
	halt := func() {
		once.Do(func() {
			close(b.recStop)
			b.recJob.Wait()
		})
	}
	t.Cleanup(halt)
	return halt
}

// recFixture is the chat fixture with the standing rooms on records, over a
// fake chat server and fake record routes the test may share between
// brokers (a restart, a config change). halt ends its records loop.
type recFixture struct {
	*chatFixture
	dir  string
	recs *fakeRecs
	halt func()
}

func recBroker(t *testing.T, dir string, recs *fakeRecs, chat *fakeChat, opts ...configOpt) *recFixture {
	t.Helper()
	all := append([]configOpt{withRecords(dir, recs, identity.RetiredKeys{})}, opts...)
	if chat != nil {
		all = append([]configOpt{withChat(chat)}, all...)
	}
	f := chatBroker(t, all...)
	if chat != nil {
		f.chat = chat
	}
	halt := stopRecords(t, f.b)
	return &recFixture{chatFixture: f, dir: dir, recs: recs, halt: halt}
}

func newRecFixture(t *testing.T, opts ...configOpt) *recFixture {
	t.Helper()
	return recBroker(t, filepath.Join(t.TempDir(), "chat-records"), newFakeRecs(), nil, opts...)
}

func (f *recFixture) localRecord(t *testing.T, key string) *identity.Record {
	t.Helper()
	r, err := f.b.recRooms.rs.records.ownRecord(f.b.recRooms.trustNow(), f.id(key))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// The new ids: no standing id equals an alpha.6 id, and each names its
// slot.
func TestRecordRoomsIDs(t *testing.T) {
	f := newRecFixture(t, withNamed(rooms.Named{Name: "docs", Members: []string{"assistant", "scratch"}}))
	self := testID.ID()
	for key, slot := range map[string]string{
		rooms.DM("scratch", opLogin): ids.DirectSlot("scratch", opLogin),
		rooms.AgentRoom("scratch"):   ids.AgentsSlot("scratch"),
		rooms.NamedRoom("docs"):      ids.NamedSlot("docs"),
	} {
		if got := f.b.roomID(key); got != ids.Room(self, slot) || got == ids.Room(self, key) {
			t.Errorf("roomID(%s) = %s", key, got)
		}
		if k, ok := f.b.roomKey(ids.Room(self, slot), f.b.roomq().AllRooms()); !ok || k != key {
			t.Errorf("roomKey of %s = %q %v", slot, k, ok)
		}
	}
	// The page's room list (what a push names and opens) carries the new
	// direct id.
	list, code := f.roomsOf(t, opLogin)
	direct := ids.Room(self, ids.DirectSlot("scratch", opLogin))
	if code != http.StatusOK || !slices.ContainsFunc(list.Rooms, func(r ChatRoom) bool { return r.ID == direct && r.Shape == ShapeDirect }) {
		t.Fatalf("rooms = %d %+v", code, list)
	}
}

// recordQuestions asks every room question of q for every party and room
// key, in a fixed order, so two implementations can be compared.
func recordQuestions(q roomQuestions, parties []rooms.Party, keys []string) []string {
	var out []string
	add := func(f string, a ...any) { out = append(out, fmt.Sprintf(f, a...)) }
	add("all %v", q.AllRooms())
	for _, k := range keys {
		m, ok := q.Members(k)
		add("members %s %v %v", k, m, ok)
		add("contact %s %v", k, q.HoldsContact(k))
	}
	for _, p := range parties {
		add("rooms %v %v", p, q.Rooms(p))
		add("peers %v %v", p, q.Peers(p))
		for _, k := range keys {
			add("may %v post %s %v", p, k, q.May(p, rooms.Post, k))
			add("may %v read %s %v", p, k, q.May(p, rooms.Read, k))
			a, ok := q.Address(p, k, []string{"scratch", "op", "client", "nobody"}, "scratch")
			add("address %v %s %+v %v", p, k, a, ok)
		}
		for _, o := range parties {
			r, err := q.Between(p, o)
			add("between %v %v %s %v", p, o, r, err)
		}
	}
	return out
}

// The standing rooms on records answer every room question as the rooms
// table does for the same config and registry, also after the registry
// changes (a seal, a destroy): the set is rebuilt before the next answer.
func TestRecordRoomsMatchTable(t *testing.T) {
	e := roomsFixture(t)
	b := e.b
	c := rooms.Config{Manager: b.managerSlug, Workers: []string{"worker"}, Operators: []string{opLogin, "Second@Example.com"},
		Contacts:     map[string][]string{contactLogin: {"worker"}, otherContact: {b.managerSlug}},
		RoomContacts: []string{contactLogin},
		Handles:      map[string]string{opLogin: "op", contactLogin: "client"},
		Named: []rooms.Named{
			{Name: "pool"},
			{Name: "team", Members: []string{b.managerSlug, "worker"}, People: []string{opLogin}},
			{Name: "clients", Members: []string{"worker"}, People: []string{contactLogin}},
			{Name: "quiet", Members: []string{"worker"}},
		}}
	b.sweepJob.Wait()
	settle(b)
	rr, err := b.newRecordRooms(c, &ChatRecords{Dir: filepath.Join(t.TempDir(), "recs"), Server: newFakeRecs()})
	if err != nil {
		t.Fatal(err)
	}
	tbl, err := rooms.New(c, spawnedRegistry{b}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	parties := []rooms.Party{rooms.Agent(b.managerSlug), rooms.Agent("worker"), rooms.Agent("s-mine"), rooms.Agent("s-mine2"),
		rooms.Agent("s-theirs"), rooms.Agent("s-sealed"), rooms.Agent("s-dead"), rooms.Agent("nobody"),
		rooms.User(opLogin), rooms.User("second@example.com"), rooms.User(contactLogin), rooms.User(otherContact), rooms.User("stranger@x")}
	keys := func() []string {
		ks := tbl.AllRooms()
		return append(ks, rooms.DM("s-sealed", opLogin), rooms.AgentRoom("s-theirs"), rooms.NamedRoom("nope"), "dm:bad", "page:00")
	}
	compare := func(when string) {
		t.Helper()
		want, got := recordQuestions(tbl, parties, keys()), recordQuestions(rr, parties, keys())
		if len(want) != len(got) {
			t.Fatalf("%s: %d answers, want %d", when, len(got), len(want))
		}
		for i := range want {
			if want[i] != got[i] {
				t.Errorf("%s: got  %s\nwant %s", when, got[i], want[i])
			}
		}
	}
	compare("start")
	if _, err := b.workers.update("s-mine", func(r *AgentRecord) { r.Sealed = true }); err != nil {
		t.Fatal(err)
	}
	if _, err := b.workers.update("s-mine2", func(r *AgentRecord) { r.State = AgentDestroyed }); err != nil {
		t.Fatal(err)
	}
	compare("after a seal and a destroy")
	if rr.May(rooms.Agent("s-mine"), rooms.Read, rooms.NamedRoom("pool")) {
		t.Fatal("a sealed agent still reads its room")
	}
}

// Lazy: a room has no record until its first row that is not a system row;
// a lifecycle line and a read mark make none. The first post writes the
// record (local file first, then the server), with the sender's span; a
// system line is written only once a record exists.
func TestRecordRoomsLazy(t *testing.T) {
	f := newRecFixture(t)
	key := rooms.DM("scratch", opLogin)
	f.b.lifecycleLine(rooms.Agent("scratch"), PageStop, opLogin)
	settle(f.b)
	if f.localRecord(t, key) != nil || f.recs.get(t, f.id(key)) != nil || f.roomLen(t, key) != 0 {
		t.Fatal("a lifecycle line made a record or a row")
	}
	mid, _ := ids.NewMessage(testID.ID())
	callOperator(t, f.b, http.MethodPost, PathOperatorChatRead, fmt.Sprintf(`{"login":%q,"room":%q,"id":%q}`, opLogin, f.id(key), mid))
	if f.localRecord(t, key) != nil {
		t.Fatal("a read mark made a record")
	}
	if rec := f.post(t, opLogin, key, "hello", "k1"); rec.Code != http.StatusCreated {
		t.Fatalf("post = %d %s", rec.Code, rec.Body)
	}
	settle(f.b)
	local := f.localRecord(t, key)
	if local == nil || f.recs.get(t, f.id(key)) == nil || f.recs.get(t, f.id(key)).Rev != local.Rev {
		t.Fatal("the first post did not write the record here and on the server")
	}
	op := ids.Party{Kind: ids.KindUser, Instance: testID.ID(), Name: opLogin}
	agent := ids.Party{Kind: ids.KindAgent, Instance: testID.ID(), Name: "scratch"}
	if !local.PartyOpen(op) || !local.PartyOpen(agent) || local.Cut.After(f.all(t, key)[0].Time) {
		t.Fatalf("record %+v", local)
	}
	f.b.lifecycleLine(rooms.Agent("scratch"), PageStop, opLogin)
	settle(f.b)
	msgs := f.all(t, key)
	if len(msgs) != 2 || msgs[1].Kind != msgstore.KindSystem {
		t.Fatalf("rows %+v", msgs)
	}
	// Both rows read back on the page, and the post reaches the agent.
	h, code := f.history(t, opLogin, key)
	if code != http.StatusOK || len(h.Messages) != 2 {
		t.Fatalf("history = %d %+v", code, h)
	}
	ah, _ := historyAs(t, f.b, "scratch", wire.ChatHistoryRequest{Room: f.id(key)})
	if got := texts(ah); len(got) != 2 || got[1] != "hello" {
		t.Fatalf("chat_history = %v", got)
	}
}

// A post fails closed when the record cannot reach the server; nothing is
// stored, and the next post writes the record again.
func TestRecordRoomsPostFailsWithoutRecord(t *testing.T) {
	f := newRecFixture(t)
	key := rooms.DM("scratch", opLogin)
	f.recs.mu.Lock()
	f.recs.fail = errors.New("down")
	f.recs.mu.Unlock()
	if rec := f.post(t, opLogin, key, "hello", "k1"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("post = %d %s", rec.Code, rec.Body)
	}
	if f.roomLen(t, key) != 0 {
		t.Fatal("a row went into a room whose record the server lacks")
	}
	f.recs.mu.Lock()
	f.recs.fail = nil
	f.recs.mu.Unlock()
	if rec := f.post(t, opLogin, key, "hello", "k2"); rec.Code != http.StatusCreated {
		t.Fatalf("post = %d %s", rec.Code, rec.Body)
	}
	if f.recs.get(t, f.id(key)) == nil {
		t.Fatal("the record never reached the server")
	}
}

// B6 on records: rows signed with a retired key, dated inside its span, are
// shown to the operator on the page and never to an agent: not in
// chat_history, not counted unread, whatever tier they carry.
func TestRecordRoomsRetiredKeyRowsArePageOnly(t *testing.T) {
	dir, recs, chat := filepath.Join(t.TempDir(), "recs"), newFakeRecs(), newFakeChat(t)
	seed := make([]byte, 32)
	_, _ = rand.Read(seed)
	old, err := identity.FromSeed(testID.ID(), seed)
	if err != nil {
		t.Fatal(err)
	}
	key := rooms.DM("scratch", opLogin)
	before := recBroker(t, dir, recs, chat, func(c *Config) { c.Chat.Identity = old })
	if rec := before.post(t, opLogin, key, "@scratch signed by the old key", "k1"); rec.Code != http.StatusCreated {
		t.Fatalf("post = %d %s", rec.Code, rec.Body)
	}
	settle(before.b)
	before.halt()
	// The rotation: the old key is retired now, testID is the key.
	retired, err := identity.RetiredKeys{}.Add(old.PublicKey(), time.Now().Add(-time.Hour), time.Now(), false)
	if err != nil {
		t.Fatal(err)
	}
	after := recBroker(t, dir, recs, chat, withRecords(dir, recs, retired))
	after.halt()
	after.b.recRooms.reconcile(context.Background())
	rec := after.localRecord(t, key)
	m, _ := rec.Entry(testID.ID())
	if len(m.Keys) != 2 || m.Keys[0].Open() || !m.Keys[1].Open() {
		t.Fatalf("the old key's span was not closed: %+v", m.Keys)
	}
	h, code := after.history(t, opLogin, key)
	if code != http.StatusOK || len(h.Messages) != 1 {
		t.Fatalf("the operator does not see the past row: %d %+v", code, h)
	}
	ah, _ := historyAs(t, after.b, "scratch", wire.ChatHistoryRequest{Room: after.id(key)})
	rs, _ := chatRoomsAs(t, after.b, "scratch")
	if len(ah.Messages) != 0 || roomOf(t, after.b, rs, key).Unread != 0 {
		t.Fatalf("an agent sees a row of a retired key: %+v", ah)
	}
	// A new post with the current key is current again.
	if r := after.post(t, opLogin, key, "@scratch now", "k2"); r.Code != http.StatusCreated {
		t.Fatalf("post = %d %s", r.Code, r.Body)
	}
	ah, _ = historyAs(t, after.b, "scratch", wire.ChatHistoryRequest{Room: after.id(key)})
	if got := texts(ah); !slices.Equal(got, []string{"@scratch now"}) {
		t.Fatalf("chat_history = %v", got)
	}
}

// The contact fence on records (1.4): an own row keeps its signed tier. A
// contact's rows stay a contact's when the login is later made an operator
// (they never show as an operator's), and stay fenced from an agent whose
// session is not fresh when the contact is re-tiered or removed.
func TestRecordRoomsContactFence(t *testing.T) {
	dir, recs, chat := filepath.Join(t.TempDir(), "recs"), newFakeRecs(), newFakeChat(t)
	key := rooms.DM("scratch", contactLogin)
	first := recBroker(t, dir, recs, chat)
	if rec := first.post(t, contactLogin, key, "from the contact", "k1"); rec.Code != http.StatusCreated {
		t.Fatalf("post = %d %s", rec.Code, rec.Body)
	}
	settle(first.b)
	first.halt()
	fenced := func(c *Config) { c.Chat.ContactSession = func(string) error { return errors.New("stale") } }
	promoted := func(c *Config) {
		c.Dispatch.Rooms.Operators = append(c.Dispatch.Rooms.Operators, contactLogin)
		c.Dispatch.Rooms.Contacts = map[string][]string{otherContact: {"worker"}}
	}
	removed := func(c *Config) { c.Dispatch.Rooms.Contacts = map[string][]string{otherContact: {"worker"}} }
	for _, tc := range []struct {
		name string
		opt  configOpt
	}{{"unchanged", func(*Config) {}}, {"promoted", promoted}} {
		f := recBroker(t, dir, recs, chat, fenced, tc.opt)
		f.halt()
		f.b.recRooms.reconcile(context.Background())
		h, code := f.history(t, opLogin, key)
		if code != http.StatusOK || len(h.Messages) != 1 || h.Messages[0].Tier != rooms.TierContact {
			t.Fatalf("%s: the operator reads %d %+v", tc.name, code, h)
		}
		ah, _ := historyAs(t, f.b, "scratch", wire.ChatHistoryRequest{Room: f.id(key)})
		if len(ah.Messages) != 0 {
			t.Fatalf("%s: a fenced agent reads a contact's row: %+v", tc.name, ah)
		}
	}
	// With a fresh session the agent reads it, as a contact's.
	g := recBroker(t, dir, recs, chat)
	g.halt()
	ah, _ := historyAs(t, g.b, "scratch", wire.ChatHistoryRequest{Room: g.id(key)})
	if len(ah.Messages) != 1 || ah.Messages[0].Tier != rooms.TierContact {
		t.Fatalf("a fresh session reads %+v", ah)
	}
	// Removed: the room is retired, its agent and contact spans closed.
	f := recBroker(t, dir, recs, chat, fenced, removed)
	f.halt()
	f.b.recRooms.reconcile(context.Background())
	rec := f.localRecord(t, key)
	con := ids.Party{Kind: ids.KindUser, Instance: testID.ID(), Name: contactLogin}
	if rec == nil || rec.PartyOpen(con) || rec.PartyOpen(ids.Party{Kind: ids.KindAgent, Instance: testID.ID(), Name: "scratch"}) {
		t.Fatalf("the removed contact's room was not retired: %+v", rec)
	}
	// Listed again: new spans, so neither the agent nor the contact reads
	// what was said before.
	again := recBroker(t, dir, recs, chat)
	again.halt()
	again.b.recRooms.reconcile(context.Background())
	ah, _ = historyAs(t, again.b, "scratch", wire.ChatHistoryRequest{Room: again.id(key)})
	if len(ah.Messages) != 0 {
		t.Fatalf("an agent added again reads the old room: %+v", ah)
	}
	if h, _ := again.history(t, contactLogin, key); len(h.Messages) != 0 {
		t.Fatalf("a contact added again reads the old room: %+v", h)
	}
}

// Reconcile: idempotent; it keeps the since of unchanged members, never
// deletes, retires a room config no longer wants (agent spans closed, the
// operator keeps reading), and a party added again gets a new span, its
// new read bound: a worker that leaves config and comes back reads nothing
// of before.
func TestRecordRoomsReconcile(t *testing.T) {
	dir, recs, chat := filepath.Join(t.TempDir(), "recs"), newFakeRecs(), newFakeChat(t)
	team := withNamed(rooms.Named{Name: "team", Members: []string{"assistant", "worker"}, People: []string{opLogin}})
	// Each broker's loop is stopped (after its start reconcile) before the
	// test acts, so only the reconciles the test runs touch the directory.
	f := recBroker(t, dir, recs, chat, team)
	f.halt()
	key := rooms.NamedRoom("team")
	if out := chatSendAs(t, f.b, "worker", f.id(key), "first"); !out.OK {
		t.Fatalf("send %+v", out)
	}
	settle(f.b)
	r1 := f.localRecord(t, key)
	if failed := f.b.recRooms.reconcile(context.Background()); len(failed) != 0 {
		t.Fatal(failed)
	}
	if r2 := f.localRecord(t, key); r2.Rev != r1.Rev {
		t.Fatal("reconcile is not idempotent")
	}
	// The worker leaves config: its span closes, the room stays.
	gone := recBroker(t, dir, recs, chat, team, func(c *Config) {
		c.Dispatch.Rooms.Workers = []string{"scratch"}
		c.Dispatch.Rooms.Contacts = map[string][]string{contactLogin: {"scratch"}}
		c.Dispatch.Rooms.RoomContacts = []string{contactLogin}
		c.Dispatch.Rooms.Named = []rooms.Named{{Name: "team", Members: []string{"assistant"}, People: []string{opLogin}}}
	})
	gone.halt()
	if failed := gone.b.recRooms.reconcile(context.Background()); len(failed) != 0 {
		t.Fatal(failed)
	}
	worker := ids.Party{Kind: ids.KindAgent, Instance: testID.ID(), Name: "worker"}
	manager := ids.Party{Kind: ids.KindAgent, Instance: testID.ID(), Name: "assistant"}
	r3 := gone.localRecord(t, key)
	if r3.PartyOpen(worker) || !r3.PartyOpen(manager) || r3.PartySpans(manager)[0].Since != r1.PartySpans(manager)[0].Since {
		t.Fatalf("after the worker left: %+v", r3)
	}
	// It comes back: a new span, so it reads nothing said before.
	back := recBroker(t, dir, recs, chat, team)
	back.halt()
	if failed := back.b.recRooms.reconcile(context.Background()); len(failed) != 0 {
		t.Fatal(failed)
	}
	r4 := back.localRecord(t, key)
	sp := r4.PartySpans(worker)
	if len(sp) != 2 || !sp[1].Open() || !sp[1].Since.After(r1.PartySpans(worker)[0].Since) {
		t.Fatalf("spans of the worker %+v", sp)
	}
	ah, _ := historyAs(t, back.b, "worker", wire.ChatHistoryRequest{Room: back.id(key)})
	if len(ah.Messages) != 0 {
		t.Fatalf("a worker added again reads what was said before: %+v", ah)
	}
	h, _ := back.history(t, opLogin, key)
	if len(h.Messages) != 1 {
		t.Fatalf("the operator lost the history: %+v", h)
	}
	// A config with no such room: retired, never deleted, the operator reads.
	none := recBroker(t, dir, recs, chat)
	none.halt()
	none.b.recRooms.reconcile(context.Background())
	r5, err := none.b.recRooms.rs.records.ownRecord(none.b.recRooms.trustNow(), ids.Room(testID.ID(), ids.NamedSlot("team")))
	if err != nil {
		t.Fatal(err)
	}
	if r5 == nil || r5.Deleted || r5.PartyOpen(manager) {
		t.Fatalf("a room config no longer wants: %+v", r5)
	}
	if !r5.PartyOpen(ids.Party{Kind: ids.KindUser, Instance: testID.ID(), Name: opLogin}) {
		t.Fatal("a retired room's operator no longer reads it")
	}
}

// A spawn whose rooms' records cannot be brought in line is refused: the
// failure names a room the new agent is in.
func TestRecordRoomsSpawnFailsClosed(t *testing.T) {
	f := newRecFixture(t, withNamed(rooms.Named{Name: "team", Members: []string{"assistant", "worker"}}))
	key := rooms.NamedRoom("team")
	if out := chatSendAs(t, f.b, "worker", f.id(key), "first"); !out.OK {
		t.Fatalf("send %+v", out)
	}
	settle(f.b)
	if err := f.b.roomsAfterSpawn(context.Background(), "worker"); err != nil {
		t.Fatalf("a sound reconcile refused: %v", err)
	}
	// The room's file no longer reads (another user's mode): fail closed.
	p := f.b.recRooms.rs.records.path(f.id(key))
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	f.b.recRooms.forget(f.id(key))
	if err := f.b.roomsAfterSpawn(context.Background(), "worker"); err == nil || !strings.Contains(err.Error(), f.id(key)) {
		t.Fatalf("roomsAfterSpawn = %v", err)
	}
	if err := f.b.roomsAfterSpawn(context.Background(), "scratch"); err != nil {
		t.Fatalf("an agent not in the room was refused: %v", err)
	}
}

// Repair: a record the server lacks is put again; one the server holds at
// a higher rev is reported, never overwritten.
func TestRecordRoomsRepair(t *testing.T) {
	f := newRecFixture(t)
	key := rooms.DM("scratch", opLogin)
	if rec := f.post(t, opLogin, key, "hello", "k1"); rec.Code != http.StatusCreated {
		t.Fatalf("post = %d %s", rec.Code, rec.Body)
	}
	id := f.id(key)
	f.recs.mu.Lock()
	delete(f.recs.recs, id)
	f.recs.mu.Unlock()
	if failed := f.b.recRooms.reconcile(context.Background()); len(failed) != 0 {
		t.Fatal(failed)
	}
	if f.recs.get(t, id) == nil {
		t.Fatal("the repair did not put the record")
	}
	// The server ahead: a restored state directory.
	local := f.localRecord(t, id2key(f, id))
	ahead := *local
	ahead.Rev, ahead.Time = local.Rev+5, local.Time.Add(time.Second)
	raw, err := testID.SignRoom(ahead)
	if err != nil {
		t.Fatal(err)
	}
	f.recs.mu.Lock()
	f.recs.recs[id] = raw
	f.recs.mu.Unlock()
	failed := f.b.recRooms.reconcile(context.Background())
	if len(failed) != 1 || !errors.Is(failed[0].Err, errServerAhead) {
		t.Fatalf("failed = %v", failed)
	}
	if got := f.recs.get(t, id); got.Rev != local.Rev+5 {
		t.Fatal("the server's newer record was overwritten")
	}
}

func id2key(f *recFixture, id string) string {
	k, _ := f.b.roomKey(id, f.b.roomq().AllRooms())
	return k
}

// Contacts and files after the id change: share_file names the person by
// the new direct room's id; the id an alpha.6 room had names no one.
func TestRecordRoomsFilesUseTheNewDirectID(t *testing.T) {
	tree, dir := t.TempDir(), t.TempDir()
	recs := newFakeRecs()
	f := &filesFixture{verifyFixture: verifyBroker(t, filesOpt(tree, dir), withRecordsOpt(filepath.Join(dir, "recs"), recs)), tree: tree, dir: dir}
	stopRecords(t, f.b)
	newID := f.b.roomID(rooms.DM("scratch", "client@example.org"))
	if newID != ids.Room(testID.ID(), ids.DirectSlot("scratch", "client@example.org")) {
		t.Fatalf("direct room id %s", newID)
	}
	if got := f.b.directRoom("scratch", "client@example.org"); got != newID {
		t.Fatalf("directRoom = %s", got)
	}
	if login, ok := f.b.filePerson("scratch", newID); !ok || login != "client@example.org" {
		t.Fatalf("filePerson(new id) = %q %v", login, ok)
	}
	if _, ok := f.b.filePerson("scratch", ids.Room(testID.ID(), rooms.DM("scratch", "client@example.org"))); ok {
		t.Fatal("an alpha.6 room id still names the person")
	}
}

func withRecordsOpt(dir string, recs *fakeRecs) verifyOpt {
	return verifyOpt(withRecords(dir, recs, identity.RetiredKeys{}))
}
