package broker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/rooms"
	"github.com/stevegeek/lever/v2/internal/wire"
)

// jailCall serves one POST on the agents' listener.
func jailCall(b *Broker, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	b.JailHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
	return rec
}

// pageRoomOpts is pageOpts and extra: the configured room core, a
// listed room contact and a second operator.
func pageRoomOpts(extra ...configOpt) []configOpt {
	return append(append([]configOpt{}, pageOpts()...), extra...)
}

func newPageFixture(t *testing.T, extra ...configOpt) *recFixture {
	t.Helper()
	return recBroker(t, filepath.Join(t.TempDir(), "recs"), newFakeRecs(), nil, pageRoomOpts(extra...)...)
}

// pageRoom is the live record of the room made on the page id, as the
// local file holds it.
func (f *recFixture) pageRec(t *testing.T, id string) *identity.Record {
	t.Helper()
	r, err := f.b.recRooms.rs.records.ownRecord(f.b.recRooms.trustNow(), id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (f *recFixture) roomList(t *testing.T, login string) []ChatRoom {
	t.Helper()
	rec := callOperator(t, f.b, http.MethodGet, PathOperatorChatRooms+"?login="+login, "")
	var out ChatRoomsResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("rooms: %d %s", rec.Code, rec.Body)
	}
	return out.Rooms
}

func findRoom(rs []ChatRoom, id string) (ChatRoom, bool) {
	i := slices.IndexFunc(rs, func(r ChatRoom) bool { return r.ID == id })
	if i < 0 {
		return ChatRoom{}, false
	}
	return rs[i], true
}

func userParty(login string) ids.Party {
	return ids.Party{Kind: ids.KindUser, Instance: testID.ID(), Name: login}
}

func agentParty(name string) ids.Party {
	return ids.Party{Kind: ids.KindAgent, Instance: testID.ID(), Name: name}
}

// Make, add, remove, rename, delete and make again: each change is one rev
// of the room's record, local file first and then on the server; the
// record names the room, its maker and its members; a rename keeps the
// id; a delete is a signed tombstone kept here; a room made again of the
// same name is a new id that shows nothing of before.
func TestRoomOnPageChanges(t *testing.T) {
	f := newPageFixture(t)
	cr := f.create(t, opLogin, "pair", []string{"scratch"}, nil, false)
	if owner, ok := ids.RoomOwner(cr.ID); !ok || owner != testID.ID() || cr.Shape != ShapeGroup || cr.Kind != "page" {
		t.Fatalf("made %+v", cr)
	}
	r1 := f.pageRec(t, cr.ID)
	if r1.Name != "pair" || r1.Rev != 1 || !r1.PartyOpen(userParty(opLogin)) || !r1.PartyOpen(agentParty("scratch")) ||
		len(r1.OpenInstances()) != 1 || !r1.Cut.Equal(r1.Time) {
		t.Fatalf("record %+v", r1)
	}
	if srv := f.recs.get(t, cr.ID); srv == nil || srv.Rev != 1 {
		t.Fatalf("server record %+v", srv)
	}
	key := id2key(f, cr.ID)
	if rec := f.post(t, opLogin, key, "@scratch hello", "k1"); rec.Code != http.StatusCreated {
		t.Fatalf("post %d %s", rec.Code, rec.Body)
	}
	settle(f.b)
	// Add a person and an agent.
	if rec := addConfirmed(t, f.b, RoomMemberRequest{Login: opLogin, Room: cr.ID, Person: op2Login}); rec.Code != http.StatusOK {
		t.Fatalf("add %d %s", rec.Code, rec.Body)
	}
	if rec := addConfirmed(t, f.b, RoomMemberRequest{Login: opLogin, Room: cr.ID, Agent: "worker"}); rec.Code != http.StatusOK {
		t.Fatalf("add %d %s", rec.Code, rec.Body)
	}
	wantRefusal(t, "add again", roomsPost(t, f.b, PathOperatorRoomsAdd, RoomMemberRequest{Login: opLogin, Room: cr.ID, Agent: "worker"}),
		http.StatusConflict, ReasonRoomAlreadyMember)
	r2 := f.pageRec(t, cr.ID)
	if r2.Rev != 3 || !r2.PartyOpen(userParty(op2Login)) || !r2.PartyOpen(agentParty("worker")) {
		t.Fatalf("after the adds %+v", r2)
	}
	// The worker joined after the first post: it does not read it.
	ah, _ := historyAs(t, f.b, "worker", wire.ChatHistoryRequest{Room: cr.ID})
	if slices.Contains(texts(ah), "@scratch hello") {
		t.Fatalf("a member added later reads what was said before: %v", texts(ah))
	}
	// Remove the worker: its span closes, and it no longer reads the room.
	if rec := roomsPost(t, f.b, PathOperatorRoomsRemove, RoomMemberRequest{Login: opLogin, Room: cr.ID, Agent: "worker"}); rec.Code != http.StatusOK {
		t.Fatalf("remove %d %s", rec.Code, rec.Body)
	}
	wantRefusal(t, "remove again", roomsPost(t, f.b, PathOperatorRoomsRemove, RoomMemberRequest{Login: opLogin, Room: cr.ID, Agent: "worker"}),
		http.StatusConflict, ReasonRoomNotMember)
	r3 := f.pageRec(t, cr.ID)
	if r3.Rev != 4 || r3.PartyOpen(agentParty("worker")) || len(r3.PartySpans(agentParty("worker"))) != 1 {
		t.Fatalf("after the remove %+v", r3)
	}
	if f.b.roomq().May(rooms.Agent("worker"), rooms.Read, key) {
		t.Fatal("a removed agent still reads the room")
	}
	// Rename: the same id, the next rev, the new name everywhere.
	rec := roomsPost(t, f.b, PathOperatorRoomsRename, RoomRenameRequest{Login: opLogin, Room: cr.ID, Name: "duo"})
	var renamed ChatRoom
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &renamed) != nil || renamed.ID != cr.ID || renamed.Name != "duo" {
		t.Fatalf("rename %d %s", rec.Code, rec.Body)
	}
	if r4 := f.pageRec(t, cr.ID); r4.Rev != 5 || r4.Name != "duo" || !r4.Cut.Equal(r1.Cut) {
		t.Fatalf("after the rename %+v", r4)
	}
	wantRefusal(t, "rename to core", roomsPost(t, f.b, PathOperatorRoomsRename, RoomRenameRequest{Login: opLogin, Room: cr.ID, Name: "core"}),
		http.StatusConflict, ReasonRoomNameTaken)
	wantRefusal(t, "rename badly", roomsPost(t, f.b, PathOperatorRoomsRename, RoomRenameRequest{Login: opLogin, Room: cr.ID, Name: "No Way"}),
		http.StatusBadRequest, ReasonRoomBadName)
	if r, ok := findRoom(f.roomList(t, opLogin), cr.ID); !ok || r.Name != "duo" {
		t.Fatalf("room list %+v", r)
	}
	// Delete: a signed tombstone, here and on the server; the room is gone.
	if rec := roomsPost(t, f.b, PathOperatorRoomsDelete, RoomDeleteRequest{Login: opLogin, Room: cr.ID}); rec.Code != http.StatusNoContent {
		t.Fatalf("delete %d %s", rec.Code, rec.Body)
	}
	tomb := f.pageRec(t, cr.ID)
	if tomb == nil || !tomb.Deleted || tomb.Rev != 6 || f.recs.get(t, cr.ID).Rev != 6 || !f.recs.get(t, cr.ID).Deleted {
		t.Fatalf("tombstone %+v", tomb)
	}
	if _, ok := findRoom(f.roomList(t, opLogin), cr.ID); ok {
		t.Fatal("a deleted room is still listed")
	}
	wantRefusal(t, "add to a deleted room", roomsPost(t, f.b, PathOperatorRoomsAdd, RoomMemberRequest{Login: opLogin, Room: cr.ID, Agent: "worker"}),
		http.StatusNotFound, ReasonRoomNoRoom)
	// Made again: a new id, its own cut; nothing of before is shown.
	again := f.create(t, opLogin, "duo", []string{"scratch"}, nil, false)
	if again.ID == cr.ID {
		t.Fatal("a room made again took the deleted id")
	}
	h, code := f.history(t, opLogin, id2key(f, again.ID))
	if code != http.StatusOK || slices.ContainsFunc(h.Messages, func(m ChatMessage) bool { return m.Text == "@scratch hello" }) {
		t.Fatalf("history of the room made again %d %+v", code, h)
	}
}

// The records layer keeps a reopen of a page room's id safe: written over
// its tombstone, the next record keeps the tombstone's cut, so no row of
// before it verifies again.
func TestRoomOnPageReopenKeepsCut(t *testing.T) {
	f := newPageFixture(t)
	cr := f.create(t, opLogin, "pair", []string{"scratch"}, nil, false)
	key := id2key(f, cr.ID)
	if rec := f.post(t, opLogin, key, "@scratch before", "k1"); rec.Code != http.StatusCreated {
		t.Fatalf("post %d %s", rec.Code, rec.Body)
	}
	settle(f.b)
	if rec := roomsPost(t, f.b, PathOperatorRoomsDelete, RoomDeleteRequest{Login: opLogin, Room: cr.ID}); rec.Code != http.StatusNoContent {
		t.Fatalf("delete %d", rec.Code)
	}
	tomb := f.pageRec(t, cr.ID)
	r := f.b.recRooms
	next, _, _ := nextRecord(tomb, cr.ID, r.wantMap(pageWant{people: []string{opLogin}, agents: []string{"scratch"}}), r.trustNow(), f.b.now())
	next.Name = "pair"
	w := r.write(serverRec{Known: true, Rev: tomb.Rev, Digest: tomb.DigestHex()})
	w.Page = true
	reopened, _, err := r.rs.records.signOwn(w, next)
	if err != nil {
		t.Fatal(err)
	}
	r.wrote(reopened)
	if reopened.Rev != tomb.Rev+1 || reopened.Cut.Before(tomb.Cut) {
		t.Fatalf("reopened %+v after %+v", reopened, tomb)
	}
	// The fake server kept the old row: it does not verify against the
	// reopened record.
	for _, m := range f.chat.all(t, cr.ID) {
		if _, _, ok := f.b.acceptRow(cr.ID, m); ok && m.Time.Before(tomb.Cut) {
			t.Fatalf("a row of before the tombstone verifies: %+v", m)
		}
	}
}

// A crash or failure between the local file and the PUT: the change stands
// here, is answered 202 with pending (the list marks the room pending), the
// room is failed, and the next post (or the repair of a broker started
// again) puts the record first.
func TestRoomOnPageFileBeforePut(t *testing.T) {
	dir, recs, chat := filepath.Join(t.TempDir(), "recs"), newFakeRecs(), newFakeChat(t)
	f := recBroker(t, dir, recs, chat, pageRoomOpts()...)
	f.halt()
	recs.mu.Lock()
	recs.fail = errors.New("the chat server is down")
	recs.mu.Unlock()
	rec0 := roomsPost(t, f.b, PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "pair", Agents: []string{"scratch"}})
	var cr ChatRoom
	if rec0.Code != http.StatusAccepted || json.Unmarshal(rec0.Body.Bytes(), &cr) != nil || !cr.Pending {
		t.Fatalf("create with the server down: %d %s", rec0.Code, rec0.Body)
	}
	if recs.get(t, cr.ID) != nil || f.pageRec(t, cr.ID) == nil {
		t.Fatal("the record is not local only")
	}
	if fr := f.b.FailedRooms(); len(fr) != 1 || fr[0].ID != cr.ID || fr[0].Room != id2key(f, cr.ID) || !strings.Contains(fr[0].Error, "not put") ||
		fr[0].Kind != FailurePending {
		t.Fatalf("failed rooms %+v", fr)
	}
	if r, ok := findRoom(f.roomList(t, opLogin), cr.ID); !ok || !r.Pending || r.Failed != "" {
		t.Fatalf("the list does not mark the room pending: %+v", r)
	}
	recs.mu.Lock()
	recs.fail = nil
	recs.mu.Unlock()
	key := id2key(f, cr.ID)
	if rec := f.post(t, opLogin, key, "@scratch after", "k1"); rec.Code != http.StatusCreated {
		t.Fatalf("post %d %s", rec.Code, rec.Body)
	}
	if srv := recs.get(t, cr.ID); srv == nil || srv.Rev != 1 || len(f.b.FailedRooms()) != 0 {
		t.Fatalf("the post did not put the record first: %+v", srv)
	}
	// A change whose put fails, then a restart: the repair puts it.
	recs.mu.Lock()
	recs.fail = errors.New("down again")
	recs.mu.Unlock()
	if rec := addConfirmed(t, f.b, RoomMemberRequest{Login: opLogin, Room: cr.ID, Agent: "worker"}); rec.Code != http.StatusAccepted {
		t.Fatalf("add %d %s", rec.Code, rec.Body)
	}
	recs.mu.Lock()
	recs.fail = nil
	recs.mu.Unlock()
	if recs.get(t, cr.ID).Rev != 1 {
		t.Fatal("the failed put reached the server")
	}
	g := recBroker(t, dir, recs, chat, pageRoomOpts()...)
	g.halt()
	if failed := g.b.recRooms.reconcile(context.Background()); len(failed) != 0 {
		t.Fatalf("failed %v", failed)
	}
	if srv := recs.get(t, cr.ID); srv.Rev != 2 || !srv.PartyOpen(agentParty("worker")) {
		t.Fatalf("after the repair %+v", srv)
	}
	if h, code := g.history(t, opLogin, key); code != http.StatusOK || len(h.Messages) == 0 {
		t.Fatalf("history after the restart %d %+v", code, h)
	}
}

// Contacts in rooms made on the page: only a contact remote.room_contacts
// lists, after a confirm; it reads from its own span; a room with a
// contact is no room for msg send between agents; a room with another
// instance holds no contact.
func TestRoomOnPageContacts(t *testing.T) {
	f := newPageFixture(t)
	wantRefusal(t, "an unlisted contact", roomsPost(t, f.b, PathOperatorRoomsCreate,
		RoomCreateRequest{Login: opLogin, Name: "x", People: []string{otherContact}}), http.StatusForbidden, ReasonRoomContactBarred)
	cr := f.create(t, opLogin, "pair", []string{"scratch", "worker"}, nil, false)
	key := id2key(f, cr.ID)
	if r, err := f.b.recRooms.Between(rooms.Agent("scratch"), rooms.Agent("worker")); err != nil || r != key {
		t.Fatalf("between before the contact: %q %v", r, err)
	}
	if rec := f.post(t, opLogin, key, "@scratch before the contact", "k1"); rec.Code != http.StatusCreated {
		t.Fatalf("post %d", rec.Code)
	}
	settle(f.b)
	rec := roomsPost(t, f.b, PathOperatorRoomsAdd, RoomMemberRequest{Login: opLogin, Room: cr.ID, Person: contactLogin})
	if reasonOf(rec) != ReasonRoomConfirm || confirmToken(rec) == "" {
		t.Fatalf("a contact added without a confirm: %d %s", rec.Code, rec.Body)
	}
	if f.pageRec(t, cr.ID).PartyOpen(userParty(contactLogin)) {
		t.Fatal("the refused add was written")
	}
	if rec := addConfirmed(t, f.b, RoomMemberRequest{Login: opLogin, Room: cr.ID, Person: contactLogin}); rec.Code != http.StatusOK {
		t.Fatalf("confirmed add %d %s", rec.Code, rec.Body)
	}
	if !f.b.roomq().HoldsContact(key) || !f.b.roomq().May(rooms.User(contactLogin), rooms.Post, key) {
		t.Fatal("the contact is not a member")
	}
	h, code := f.history(t, contactLogin, key)
	if code != http.StatusOK || slices.ContainsFunc(h.Messages, func(m ChatMessage) bool { return m.Text == "@scratch before the contact" }) {
		t.Fatalf("the contact reads what was said before it joined: %d %+v", code, h)
	}
	if _, err := f.b.recRooms.Between(rooms.Agent("scratch"), rooms.Agent("worker")); !errors.Is(err, rooms.ErrContactOnly) {
		t.Fatalf("between with a contact: %v", err)
	}
	// An agent added to a room with a contact is confirmed too.
	if rec := roomsPost(t, f.b, PathOperatorRoomsAdd, RoomMemberRequest{Login: opLogin, Room: cr.ID, Agent: "assistant"}); reasonOf(rec) != ReasonRoomConfirm {
		t.Fatalf("an agent added beside a contact without a confirm: %d %s", rec.Code, rec.Body)
	}
	// The contact reads only the rooms it is in; it changes none.
	for _, r := range f.roomList(t, contactLogin) {
		if r.Source == "page" && r.ID != cr.ID {
			t.Fatalf("the contact lists %+v", r)
		}
	}
	wantRefusal(t, "a contact renames", roomsPost(t, f.b, PathOperatorRoomsRename, RoomRenameRequest{Login: contactLogin, Room: cr.ID, Name: "mine"}),
		http.StatusForbidden, ReasonRoomNotAllowed)
}

// Only an operator changes a room made on the page, on the operator socket
// only; a refused change writes nothing.
func TestRoomOnPageRoutesOperatorsOnly(t *testing.T) {
	f := newPageFixture(t)
	cr := f.create(t, opLogin, "plans", nil, nil, false)
	before := f.pageRec(t, cr.ID).Rev
	for _, login := range []string{contactLogin, "", "nobody@example.com", "assistant", "agent:scratch"} {
		wantRefusal(t, "create as "+login, roomsPost(t, f.b, PathOperatorRoomsCreate, RoomCreateRequest{Login: login, Name: "x"}), http.StatusForbidden, ReasonRoomNotAllowed)
		wantRefusal(t, "add as "+login, roomsPost(t, f.b, PathOperatorRoomsAdd, RoomMemberRequest{Login: login, Room: cr.ID, Agent: "worker"}), http.StatusForbidden, ReasonRoomNotAllowed)
		wantRefusal(t, "remove as "+login, roomsPost(t, f.b, PathOperatorRoomsRemove, RoomMemberRequest{Login: login, Room: cr.ID, Person: opLogin}), http.StatusForbidden, ReasonRoomNotAllowed)
		wantRefusal(t, "rename as "+login, roomsPost(t, f.b, PathOperatorRoomsRename, RoomRenameRequest{Login: login, Room: cr.ID, Name: "y"}), http.StatusForbidden, ReasonRoomNotAllowed)
		wantRefusal(t, "delete as "+login, roomsPost(t, f.b, PathOperatorRoomsDelete, RoomDeleteRequest{Login: login, Room: cr.ID}), http.StatusForbidden, ReasonRoomNotAllowed)
	}
	for _, path := range []string{PathOperatorRoomsCreate, PathOperatorRoomsAdd, PathOperatorRoomsRemove, PathOperatorRoomsRename, PathOperatorRoomsDelete} {
		if rec := jailCall(f.b, path, `{"login":"`+opLogin+`","name":"x","room":"`+cr.ID+`"}`); rec.Code < 400 {
			t.Errorf("%s on the agents' listener: %d", path, rec.Code)
		}
	}
	// A configured room is not one to change.
	core := f.id(rooms.NamedKey("core"))
	wantRefusal(t, "rename a configured room", roomsPost(t, f.b, PathOperatorRoomsRename, RoomRenameRequest{Login: opLogin, Room: core, Name: "y"}),
		http.StatusConflict, ReasonRoomConfig)
	if live, _ := f.b.recRooms.pageIDs(); len(live) != 1 || f.pageRec(t, cr.ID).Rev != before {
		t.Fatal("a refused route changed a record")
	}
}

// The page's room list: a room made on the page is a group the operator
// may change; a retired standing room is listed for operators only, read
// only; a read mark in a room with no record is answered here.
func TestRoomOnPageList(t *testing.T) {
	dir, recs, chat := filepath.Join(t.TempDir(), "recs"), newFakeRecs(), newFakeChat(t)
	team := withNamed(rooms.Named{Name: "team", Members: []string{"assistant", "worker"}, People: []string{opLogin}})
	f := recBroker(t, dir, recs, chat, pageRoomOpts(team)...)
	f.halt()
	cr := f.create(t, opLogin, "plans", []string{"scratch"}, []string{op2Login}, false)
	r, ok := findRoom(f.roomList(t, opLogin), cr.ID)
	if !ok || r.Shape != ShapeGroup || r.Source != "page" || !r.CanChange || !r.CanPost || r.Name != "plans" || len(r.Members) != 3 {
		t.Fatalf("page room in the list %+v", r)
	}
	if r, ok := findRoom(f.roomList(t, op2Login), cr.ID); !ok || !r.CanPost {
		t.Fatalf("a member operator %+v", r)
	}
	teamKey := rooms.NamedKey("team")
	if out := chatSendAs(t, f.b, "worker", f.id(teamKey), "in the team"); !out.OK {
		t.Fatalf("send %+v", out)
	}
	settle(f.b)
	// The team room leaves config: retired, read by its operators only.
	g := recBroker(t, dir, recs, chat, pageRoomOpts()...)
	g.halt()
	if failed := g.b.recRooms.reconcile(context.Background()); len(failed) != 0 {
		t.Fatal(failed)
	}
	teamID := f.id(teamKey)
	r, ok = findRoom(g.roomList(t, opLogin), teamID)
	if !ok || r.Source != "retired" || r.CanPost || r.CanChange || r.Shape != ShapeGroup {
		t.Fatalf("retired room %+v", r)
	}
	// Named by its agents; listed with no newest row (no server call per
	// retired room on each list); its history reads it.
	if r.Name != "retired room of assistant worker" || r.Last != nil {
		t.Fatalf("retired room %+v", r)
	}
	if h, code := g.history(t, opLogin, keyRetired+strings.TrimPrefix(teamID, testID.ID()+".r")); code != http.StatusOK ||
		!slices.ContainsFunc(h.Messages, func(m ChatMessage) bool { return m.Text == "in the team" }) {
		t.Fatalf("the operator does not read the retired room: %d %+v", code, h)
	}
	if _, ok := findRoom(g.roomList(t, contactLogin), teamID); ok {
		t.Fatal("a contact lists a retired room")
	}
	if rs, _ := chatRoomsAs(t, g.b, "worker"); slices.ContainsFunc(rs.Rooms, func(x wire.ChatRoom) bool { return x.Room == teamID }) {
		t.Fatal("an agent lists a retired room")
	}
	if rec := g.post(t, opLogin, keyRetired+strings.TrimPrefix(teamID, testID.ID()+".r"), "x", "k9"); rec.Code < 400 {
		t.Fatal("a post in a retired room")
	}
	// A read mark in a standing room with no record: answered here.
	direct := rooms.DirectKey("scratch", opLogin)
	marks := chat.marks()
	raw, _ := json.Marshal(ChatReadRequest{Login: opLogin, Room: g.id(direct), ID: cr.ID[:36] + "." + strings.Repeat("0", 32)})
	if rec := callOperator(t, g.b, http.MethodPost, PathOperatorChatRead, string(raw)); rec.Code != http.StatusBadRequest || reasonOf(rec) != ReasonChatBadID {
		t.Fatalf("read mark with no record: %d %s", rec.Code, rec.Body)
	}
	if chat.marks() != marks {
		t.Fatal("the server was asked to mark a room with no record")
	}
}

// A member that may no longer be one (a destroyed agent) leaves every room
// made on the page at the next reconcile: its span closes; a delivery
// state for it is not kept to retry.
func TestRoomOnPagePrune(t *testing.T) {
	t0 := time.Now().Add(-time.Hour).UTC()
	f := newPageFixture(t, func(c *Config) {
		c.Persistence.Agents = AgentsState{Agents: []AgentRecord{{Name: "s-aaaaaa", Template: "session", CreatedAt: t0, State: AgentActive, Dir: "sessions/s-aaaaaa"}}}
	})
	f.halt()
	cr := f.create(t, opLogin, "plans", []string{"s-aaaaaa", "scratch"}, nil, false)
	if !f.pageRec(t, cr.ID).PartyOpen(agentParty("s-aaaaaa")) {
		t.Fatal("not added")
	}
	if _, err := f.b.workers.update("s-aaaaaa", func(r *AgentRecord) { r.State = AgentDestroyed }); err != nil {
		t.Fatal(err)
	}
	if failed := f.b.recRooms.reconcile(context.Background()); len(failed) != 0 {
		t.Fatal(failed)
	}
	r := f.pageRec(t, cr.ID)
	if r.PartyOpen(agentParty("s-aaaaaa")) || !r.PartyOpen(agentParty("scratch")) || r.Name != "plans" {
		t.Fatalf("after the destroy %+v", r)
	}
	if !f.b.recRooms.closedFor(cr.ID, rooms.Agent("s-aaaaaa")) || f.b.recRooms.closedFor(cr.ID, rooms.Agent("scratch")) {
		t.Fatal("closedFor")
	}
	marks := f.chat.marks()
	f.b.setState(cr.ID, "x", rooms.User(opLogin), rooms.Agent("s-aaaaaa"), "delivered")
	if f.chat.marks() != marks || f.b.states.len() != 0 {
		t.Fatal("a state for a member that left was sent or kept")
	}
}
