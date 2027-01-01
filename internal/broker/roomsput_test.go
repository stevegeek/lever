package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/chatclient"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/rooms"
)

// testClock is a clock a test moves, shared by a broker and its fake
// record routes.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// clockedPageFixture is newPageFixture with its records loop halted, and
// one clock for the broker and the record routes, which keep the server's
// clock rules (fakeRecs.now).
func clockedPageFixture(t *testing.T, extra ...configOpt) (*recFixture, *testClock) {
	t.Helper()
	f := newPageFixture(t, extra...)
	f.halt()
	f.b.sweepJob.Wait() // the start's sweep reads the clock
	settle(f.b)
	c := &testClock{t: time.Now()}
	f.b.clock = c.now
	f.recs.mu.Lock()
	f.recs.now = c.now
	f.recs.mu.Unlock()
	return f, c
}

// withPins pins other instances for rooms made on the page.
func withPins(pins ...identity.Pin) configOpt {
	return func(c *Config) {
		c.Chat.Records.Pins = append(c.Chat.Records.Pins, pins...)
	}
}

func (f *fakeRecs) setPutFail(err error) {
	f.mu.Lock()
	f.putFail = err
	f.mu.Unlock()
}

// unavailable is a put failure that passes with time.
var unavailable = &chatclient.Error{Status: http.StatusServiceUnavailable, Word: "unavailable"}

// A delete whose put fails and lands more than the server's skew later
// is signed again (a new tombstone at now) and taken; the same bytes are
// refused for ever. An expired tombstone stays here while the server
// lists the id, and goes once it lists none.
func TestRoomOnPageLateDeleteSignedAgain(t *testing.T) {
	f, clk := clockedPageFixture(t)
	ctx := context.Background()
	r := f.b.recRooms
	cr := f.create(t, opLogin, "pair", []string{"scratch"}, nil, false)
	f.recs.setPutFail(unavailable)
	rec := roomsPost(t, f.b, PathOperatorRoomsDelete, RoomDeleteRequest{Login: opLogin, Room: cr.ID})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("delete with the server down: %d %s", rec.Code, rec.Body)
	}
	tomb := f.pageRec(t, cr.ID)
	if !tomb.Deleted || tomb.Rev != 2 || f.recs.get(t, cr.ID).Deleted {
		t.Fatalf("tombstone %+v", tomb)
	}
	clk.add(11 * time.Minute)
	f.recs.setPutFail(nil)
	if _, err := f.recs.PutRecord(ctx, tomb.Marshal()); err == nil {
		t.Fatal("the fake server took a tombstone outside its skew")
	}
	if failed := r.reconcile(ctx); len(failed) != 0 {
		t.Fatalf("failed %v", failed)
	}
	srv, local := f.recs.get(t, cr.ID), f.pageRec(t, cr.ID)
	if !srv.Deleted || srv.Rev != 3 || local.DigestHex() != srv.DigestHex() || !srv.Time.Equal(signedNow(clk.now())) || !srv.Cut.Equal(srv.Time) {
		t.Fatalf("server %+v local %+v", srv, local)
	}
	// Past the keep, while the server still lists it: kept here.
	clk.add(ownTombstoneKeep + time.Hour)
	if failed := r.reconcile(ctx); len(failed) != 0 || f.pageRec(t, cr.ID) == nil {
		t.Fatalf("an expired tombstone the server lists was removed: %v", failed)
	}
	// The server lists none (its own expired): removed here, no orphan.
	f.recs.mu.Lock()
	delete(f.recs.recs, cr.ID)
	f.recs.mu.Unlock()
	if failed := r.reconcile(ctx); len(failed) != 0 || f.pageRec(t, cr.ID) != nil {
		t.Fatalf("the expired tombstone stays: %v", failed)
	}
}

// An instance added while the put fails is put late with its spans
// restarted at now; one added and removed before any put is dropped, since
// the server never held it. The records put verify the clock rules.
func TestRoomOnPageLateInstanceSignedAgain(t *testing.T) {
	member := newInstanceKey(t)
	f, clk := clockedPageFixture(t, withPins(member.Pin()))
	ctx := context.Background()
	r := f.b.recRooms
	inst := func(add bool, room string) {
		t.Helper()
		path := PathOperatorRoomsRemove
		req := RoomMemberRequest{Login: opLogin, Room: room, Instance: member.ID()}
		if add {
			path, req.Agents = PathOperatorRoomsAdd, []string{"worker"}
		}
		if rec := roomsPost(t, f.b, path, req); rec.Code != http.StatusAccepted {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	offered(f.b, member.ID(), "worker")
	added := f.create(t, opLogin, "added", []string{"scratch"}, nil, false)
	gone := f.create(t, opLogin, "gone", []string{"scratch"}, nil, false)
	f.recs.setPutFail(unavailable)
	inst(true, added.ID)
	inst(true, gone.ID)
	clk.add(time.Minute) // a span that holds time: closed, not removed
	inst(false, gone.ID)
	if m, ok := f.pageRec(t, gone.ID).Entry(member.ID()); !ok || m.Open() {
		t.Fatal("the removed instance is not a closed entry here")
	}
	clk.add(10 * time.Minute)
	f.recs.setPutFail(nil)
	if _, err := f.recs.PutRecord(ctx, f.pageRec(t, added.ID).Marshal()); err == nil {
		t.Fatal("the fake server took a span of another instance outside its skew")
	}
	if failed := r.reconcile(ctx); len(failed) != 0 {
		t.Fatalf("failed %v", failed)
	}
	now := signedNow(clk.now())
	a := f.recs.get(t, added.ID)
	m, ok := a.Entry(member.ID())
	worker := ids.Party{Kind: ids.KindAgent, Instance: member.ID(), Name: "worker"}
	if !ok || !m.Open() || !m.Since.Equal(now) || !a.PartyOpen(worker) || a.Rev != 3 || a.DigestHex() != f.pageRec(t, added.ID).DigestHex() {
		t.Fatalf("added %+v", a)
	}
	g := f.recs.get(t, gone.ID)
	if _, ok := g.Entry(member.ID()); ok || g.Rev != 4 || len(g.Members) != 1 {
		t.Fatalf("gone %+v", g)
	}
}

// A refusal that does not pass with time is told from a failure that
// does. A create the server refuses is undone (no file, the name free,
// nothing counted); another change it refuses stands here and the room is
// marked failed; a failure that passes is 202 and pending; a server ahead
// is its own word; a delete of such a room is the operator's choice.
func TestRoomOnPageRefusedOrFailed(t *testing.T) {
	f := newPageFixture(t)
	f.halt()
	ctx := context.Background()
	forbidden := &chatclient.Error{Status: http.StatusForbidden, Word: "forbidden"}
	f.recs.setPutFail(forbidden)
	wantRefusal(t, "create refused", roomsPost(t, f.b, PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "pair"}),
		http.StatusBadGateway, ReasonRoomServerRefused)
	if live, _ := f.b.recRooms.pageIDs(); len(live) != 0 || len(f.b.FailedRooms()) != 0 {
		t.Fatalf("the refused create stays: %v %+v", live, f.b.FailedRooms())
	}
	if !f.b.roomChanges.fits(opLogin, f.b.now(), 0, 1, 0) {
		t.Fatal("the refused create was counted")
	}
	f.recs.setPutFail(nil)
	cr := f.create(t, opLogin, "pair", []string{"scratch"}, nil, false)
	f.recs.setPutFail(forbidden)
	wantRefusal(t, "add refused", addConfirmed(t, f.b, RoomMemberRequest{Login: opLogin, Room: cr.ID, Agent: "worker"}),
		http.StatusBadGateway, ReasonRoomServerRefused)
	if l := f.pageRec(t, cr.ID); l.Rev != 2 || !l.PartyOpen(agentParty("worker")) {
		t.Fatalf("the refused change does not stand here: %+v", l)
	}
	if r, ok := findRoom(f.roomList(t, opLogin), cr.ID); !ok || r.Failed != FailureRefused || r.CanPost || r.Pending {
		t.Fatalf("list %+v", r)
	}
	if fr := f.b.FailedRooms(); len(fr) != 1 || fr[0].Kind != FailureRefused {
		t.Fatalf("failed rooms %+v", fr)
	}
	// A failure that passes: 202, pending; the repair puts it.
	f.recs.setPutFail(unavailable)
	rec := roomsPost(t, f.b, PathOperatorRoomsRename, RoomRenameRequest{Login: opLogin, Room: cr.ID, Name: "duo"})
	var view ChatRoom
	if rec.Code != http.StatusAccepted || json.Unmarshal(rec.Body.Bytes(), &view) != nil || !view.Pending || view.Name != "duo" {
		t.Fatalf("rename while down %d %s", rec.Code, rec.Body)
	}
	f.recs.setPutFail(nil)
	if failed := f.b.recRooms.reconcile(ctx); len(failed) != 0 || f.recs.get(t, cr.ID).Rev != 3 || len(f.b.FailedRooms()) != 0 {
		t.Fatalf("the repair did not put it: %v %+v", failed, f.b.FailedRooms())
	}
	// The server ahead (a restored state directory): its own word.
	ahead := aheadServer(t, f, f.pageRec(t, cr.ID))
	wantRefusal(t, "rename over a server ahead", roomsPost(t, f.b, PathOperatorRoomsRename, RoomRenameRequest{Login: opLogin, Room: cr.ID, Name: "trio"}),
		http.StatusConflict, ReasonRoomServerAhead)
	if fr := f.b.FailedRooms(); len(fr) != 1 || fr[0].Kind != FailureAhead {
		t.Fatalf("failed rooms %+v", fr)
	}
	wantRefusal(t, "delete over a server ahead", roomsPost(t, f.b, PathOperatorRoomsDelete, RoomDeleteRequest{Login: opLogin, Room: cr.ID}),
		http.StatusConflict, ReasonRoomServerAhead)
	if rec := roomsPost(t, f.b, PathOperatorRoomsDelete, RoomDeleteRequest{Login: opLogin, Room: cr.ID, Force: true}); rec.Code != http.StatusNoContent {
		t.Fatalf("forced delete %d %s", rec.Code, rec.Body)
	}
	if srv := f.recs.get(t, cr.ID); !srv.Deleted || srv.Rev <= ahead || len(f.b.FailedRooms()) != 0 {
		t.Fatalf("after the forced delete %+v %+v", srv, f.b.FailedRooms())
	}
}

// A live room the server holds with no local file is reported (an
// orphan), and the operator deletes it with force; a tombstone the server
// holds with no local file is no orphan.
func TestRoomOnPageOrphan(t *testing.T) {
	f := newPageFixture(t)
	f.halt()
	ctx := context.Background()
	r := f.b.recRooms
	cr := f.create(t, opLogin, "pair", []string{"scratch"}, nil, false)
	if err := os.Remove(r.rs.records.path(cr.ID)); err != nil {
		t.Fatal(err)
	}
	r.forget(cr.ID)
	r.rescan()
	gone, _ := r.newPageID()
	tomb := identity.NewTombstone(gone, 1, signedNow(f.b.now()), testID.PublicKey())
	raw, err := testID.SignRoom(tomb)
	if err != nil {
		t.Fatal(err)
	}
	f.recs.mu.Lock()
	f.recs.recs[gone] = raw
	f.recs.mu.Unlock()
	failed := r.reconcile(ctx)
	if len(failed) != 1 || failed[0].ID != cr.ID || !errors.Is(failed[0].Err, errOrphan) {
		t.Fatalf("failed %v", failed)
	}
	if fr := f.b.FailedRooms(); len(fr) != 1 || fr[0].Kind != FailureOrphan {
		t.Fatalf("failed rooms %+v", fr)
	}
	wantRefusal(t, "delete without force", roomsPost(t, f.b, PathOperatorRoomsDelete, RoomDeleteRequest{Login: opLogin, Room: cr.ID}),
		http.StatusConflict, ReasonRoomServerAhead)
	if rec := roomsPost(t, f.b, PathOperatorRoomsDelete, RoomDeleteRequest{Login: opLogin, Room: cr.ID, Force: true}); rec.Code != http.StatusNoContent {
		t.Fatalf("forced delete %d %s", rec.Code, rec.Body)
	}
	if srv := f.recs.get(t, cr.ID); !srv.Deleted || srv.Rev != 2 || f.pageRec(t, cr.ID) == nil {
		t.Fatalf("server %+v", srv)
	}
	if failed := r.reconcile(ctx); len(failed) != 0 {
		t.Fatalf("after the delete: %v", failed)
	}
}

// A server that lists ids of this instance by the dozen, with
// records this instance did not sign, grows no map of the run and makes no
// orphan; a real orphan is audited once at its rev, however many passes
// find it.
func TestRecordRoomsHostileList(t *testing.T) {
	var buf bytes.Buffer
	f := newPageFixture(t, withAudit(&buf))
	f.halt()
	ctx := context.Background()
	r := f.b.recRooms
	cr := f.create(t, opLogin, "pair", []string{"scratch"}, nil, false)
	if err := os.Remove(r.rs.records.path(cr.ID)); err != nil {
		t.Fatal(err)
	}
	r.forget(cr.ID)
	r.rescan()
	f.recs.mu.Lock()
	raw := slices.Clone(f.recs.recs[cr.ID])
	f.recs.mu.Unlock()
	// The same signed bytes under other ids of this instance: each is a
	// record of another id, so this instance did not sign it as that id.
	var junk []string
	for range maxOrphanChecks + 8 {
		id, err := r.newPageID()
		if err != nil {
			t.Fatal(err)
		}
		junk = append(junk, id)
		f.recs.mu.Lock()
		f.recs.recs[id] = raw
		f.recs.mu.Unlock()
	}
	for pass := range 3 {
		failed := r.reconcile(ctx)
		if pass == 2 && (len(failed) != 1 || failed[0].ID != cr.ID || !errors.Is(failed[0].Err, errOrphan)) {
			t.Fatalf("failed %v", failed)
		}
	}
	if n := strings.Count(buf.String(), "chat records: "+cr.ID+": "); n != 1 {
		t.Fatalf("the orphan was audited %d times:\n%s", n, buf.String())
	}
	r.mu.Lock()
	for _, id := range junk {
		if _, ok := r.synced[id]; ok {
			t.Errorf("a listed id with no reason here is kept: %s", id)
		}
		if r.failed[id] != nil {
			t.Errorf("a record this instance did not sign is an orphan: %s", id)
		}
	}
	r.mu.Unlock()
	// The server stops listing them: the run forgets them.
	f.recs.mu.Lock()
	for _, id := range junk {
		delete(f.recs.recs, id)
	}
	f.recs.mu.Unlock()
	r.reconcile(ctx)
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.notOrphan) != 0 || len(r.orphanAt) != 1 {
		t.Fatalf("not orphans %d, orphans %d", len(r.notOrphan), len(r.orphanAt))
	}
}

// The record writes of the hour. A post in a room whose
// change the server has not taken goes on when the server's record holds
// its sender; the records loop keeps a third of the server's bound for
// posts; and a refusal for the bound says so.
func TestRecordRoomsPutBudget(t *testing.T) {
	team := rooms.Named{Name: "team", Members: []string{"assistant", "worker"}, People: []string{opLogin}}
	f := newRecFixture(t, withNamed(team))
	f.halt()
	key := rooms.NamedKey("team")
	if rec := f.post(t, opLogin, key, "first", "k1"); rec.Code != http.StatusCreated {
		t.Fatalf("post = %d %s", rec.Code, rec.Body)
	}
	// The server takes no more record writes this hour; a restart adds
	// scratch to the room, a change the server lacks.
	f.recs.mu.Lock()
	f.recs.putFail = &chatclient.Error{Status: http.StatusTooManyRequests, Word: "quota"}
	f.recs.mu.Unlock()
	team.Members = append(team.Members, "scratch")
	g := recBroker(t, f.dir, f.recs, f.chat, withNamed(team))
	g.halt()
	local := g.localRecord(t, key)
	if srv := g.recs.get(t, g.id(key)); srv.Rev >= local.Rev {
		t.Fatalf("server rev %d, local %d", srv.Rev, local.Rev)
	}
	if rec := g.post(t, opLogin, key, "second", "k2"); rec.Code != http.StatusCreated {
		t.Fatalf("a post whose sender the server's record holds = %d %s", rec.Code, rec.Body)
	}
	ctx := context.Background()
	r := g.b.recRooms
	if err := r.ensure(ctx, key, rooms.Agent("scratch")); !errors.Is(err, errRecordBudget) {
		t.Fatalf("a sender the server's record lacks: %v", err)
	}
	f.recs.mu.Lock()
	f.recs.putFail = nil
	puts := f.recs.puts
	f.recs.mu.Unlock()

	// The loop's share: two thirds of the bound, then only posts put.
	fill := func(n int) {
		r.mu.Lock()
		r.puts = nil
		for range n {
			r.puts = append(r.puts, g.b.now())
		}
		r.mu.Unlock()
	}
	fill(recordPutsBackground)
	if err := r.put(backgroundPuts(ctx), local.Marshal()); !errors.Is(err, errRecordBudget) {
		t.Fatalf("a put of the loop past its share: %v", err)
	}
	if err := r.put(ctx, local.Marshal()); err != nil {
		t.Fatalf("a post's put inside the bound: %v", err)
	}
	if g.b.PutsThisHour() != recordPutsBackground+1 {
		t.Fatalf("puts this hour %d", g.b.PutsThisHour())
	}
	fill(recordPutsHour)
	if err := r.put(ctx, local.Marshal()); !errors.Is(err, errRecordBudget) {
		t.Fatalf("a put past the server's bound: %v", err)
	}
	f.recs.mu.Lock()
	defer f.recs.mu.Unlock()
	if f.recs.puts != puts+1 {
		t.Fatalf("puts reached the server: %d, want %d", f.recs.puts-puts, 1)
	}
}

// A login made a contact after it joined a room with another
// instance, and an instance no longer pinned, leave the room at the next
// prune (the start's reconcile): the contact reads it no more, and later
// changes are written. A contact is never a reader of such a room.
func TestRoomOnPageContactAndUnpinnedLeave(t *testing.T) {
	member := newInstanceKey(t)
	f := newPageFixture(t, withPins(member.Pin()))
	f.halt()
	offered(f.b, member.ID(), "worker")
	shared := RoomCreateRequest{Login: opLogin, Name: "joint", People: []string{op2Login},
		Shared: []RoomInstance{{Instance: member.ID(), Agents: []string{"worker"}}}}
	rec := roomsPost(t, f.b, PathOperatorRoomsCreate, shared)
	var cr ChatRoom
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &cr) != nil {
		t.Fatalf("create %d %s", rec.Code, rec.Body)
	}
	key := id2key(f, cr.ID)
	op2 := userParty(op2Login)
	// op2 becomes a listed contact.
	asContact := func(c *Config) {
		c.Dispatch.Rooms.Operators = slices.DeleteFunc(slices.Clone(c.Dispatch.Rooms.Operators), func(l string) bool { return l == op2Login })
		contacts := map[string][]string{op2Login: {"scratch"}}
		for l, a := range c.Dispatch.Rooms.Contacts {
			contacts[l] = a
		}
		c.Dispatch.Rooms.Contacts = contacts
		c.Dispatch.Rooms.RoomContacts = append(slices.Clone(c.Dispatch.Rooms.RoomContacts), op2Login)
	}
	g := recBroker(t, f.dir, f.recs, nil, pageRoomOpts(withPins(member.Pin()), asContact)...)
	g.halt()
	if g.b.roomq().May(rooms.User(op2Login), rooms.Read, key) || g.b.roomq().May(rooms.User(op2Login), rooms.Post, key) {
		t.Fatal("a contact reads a room with another instance")
	}
	l := g.pageRec(t, cr.ID)
	if l.PartyOpen(op2) || !l.PartyOpen(ids.Party{Kind: ids.KindAgent, Instance: member.ID(), Name: "worker"}) {
		t.Fatalf("the contact's span is open: %+v", l)
	}
	if srv := g.recs.get(t, cr.ID); srv.Rev != l.Rev {
		t.Fatalf("the prune was not put: %d, %d here", srv.Rev, l.Rev)
	}
	if rec := roomsPost(t, g.b, PathOperatorRoomsRename, RoomRenameRequest{Login: opLogin, Room: cr.ID, Name: "joint-two"}); rec.Code != http.StatusOK {
		t.Fatalf("rename after the contact left %d %s", rec.Code, rec.Body)
	}
	// The pin goes: the instance is closed at the start's prune, and the
	// room changes again.
	h := recBroker(t, f.dir, f.recs, nil, pageRoomOpts()...)
	h.halt()
	l = h.pageRec(t, cr.ID)
	if m, ok := l.Entry(member.ID()); !ok || m.Open() {
		t.Fatalf("the unpinned instance is still open: %+v", l)
	}
	if rec := roomsPost(t, h.b, PathOperatorRoomsRename, RoomRenameRequest{Login: opLogin, Room: cr.ID, Name: "alone"}); rec.Code != http.StatusOK {
		t.Fatalf("rename after the pin went %d %s", rec.Code, rec.Body)
	}
}

// No room is made on the page while maxTombstonesForNew own
// tombstones are kept, with a word that says so; the count is of the
// tombstones here.
func TestRoomOnPageTombstoneCap(t *testing.T) {
	f := newPageFixture(t)
	f.halt()
	r := f.b.recRooms
	r.mu.Lock()
	for i := range maxTombstonesForNew {
		r.tombs[fmt.Sprint(i)] = f.b.now()
	}
	r.mu.Unlock()
	rec := roomsPost(t, f.b, PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "pair"})
	wantRefusal(t, "create at the cap", rec, http.StatusConflict, ReasonRoomDeletedFull)
	if !strings.Contains(rec.Body.String(), "deleted rooms are kept") {
		t.Fatalf("the refusal does not say why: %s", rec.Body)
	}
	r.rescan()
	cr := f.create(t, opLogin, "pair", nil, nil, false)
	if rec := roomsPost(t, f.b, PathOperatorRoomsDelete, RoomDeleteRequest{Login: opLogin, Room: cr.ID}); rec.Code != http.StatusNoContent {
		t.Fatalf("delete %d", rec.Code)
	}
	r.rescan()
	r.mu.Lock()
	n := len(r.tombs)
	r.mu.Unlock()
	if n != 1 {
		t.Fatalf("tombstones %d", n)
	}
}

// Changes by two operators, posts (ensurePage) and reconciles at
// once: every rev is put in order, the server ends at the local rev, and
// no room is failed (never "server ahead"). Run with -race.
func TestRoomOnPageConcurrentChanges(t *testing.T) {
	f := newPageFixture(t)
	f.halt()
	ctx := context.Background()
	r := f.b.recRooms
	cr := f.create(t, opLogin, "pair", []string{"scratch"}, []string{op2Login}, false)
	key := id2key(f, cr.ID)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 5 {
			for _, path := range []string{PathOperatorRoomsAdd, PathOperatorRoomsRemove} {
				if rec := roomsPost(t, f.b, path, RoomMemberRequest{Login: op2Login, Room: cr.ID, Agent: "worker"}); rec.Code != http.StatusOK {
					t.Errorf("%s %d %s", path, rec.Code, rec.Body)
				}
			}
		}
	}()
	for i := range 5 {
		wg.Add(3)
		go func() {
			defer wg.Done()
			rec := roomsPost(t, f.b, PathOperatorRoomsRename, RoomRenameRequest{Login: opLogin, Room: cr.ID, Name: fmt.Sprintf("pair-%d", i)})
			if rec.Code != http.StatusOK {
				t.Errorf("rename %d %s", rec.Code, rec.Body)
			}
		}()
		go func() {
			defer wg.Done()
			if err := r.ensurePage(ctx, key); err != nil {
				t.Errorf("ensure %v", err)
			}
		}()
		go func() {
			defer wg.Done()
			r.reconcile(ctx)
		}()
	}
	wg.Wait()
	if failed := r.reconcile(ctx); len(failed) != 0 {
		t.Fatalf("failed %v", failed)
	}
	local, srv := f.pageRec(t, cr.ID), f.recs.get(t, cr.ID)
	if local.Rev != 16 || srv.Rev != local.Rev || srv.DigestHex() != local.DigestHex() || len(f.b.FailedRooms()) != 0 {
		t.Fatalf("local rev %d, server rev %d, failed %+v", local.Rev, srv.Rev, f.b.FailedRooms())
	}
}
