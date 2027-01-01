package broker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/msgstore"
	"github.com/stevegeek/lever/v2/internal/rooms"
)

// The page room fixture: the chat fixture with the configured room core
// (the manager, scratch and the operator), contactLogin (handle "client")
// on remote.room_contacts and otherContact off it, and a second operator.
const op2Login = "op2@example.com"

func pageOpts() []configOpt {
	return []configOpt{
		withNamed(rooms.Named{Name: "core", Members: []string{"assistant", "scratch"}, People: []string{opLogin}}),
		func(c *Config) {
			c.Dispatch.Rooms.RoomContacts = []string{contactLogin}
			c.Dispatch.Rooms.Operators = append(c.Dispatch.Rooms.Operators, op2Login)
		},
	}
}

func pageBroker(t *testing.T, opts ...configOpt) *chatFixture {
	t.Helper()
	return chatBroker(t, append(pageOpts(), opts...)...)
}

func roomsPost(t *testing.T, b *Broker, path string, v any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return callOperator(t, b, http.MethodPost, path, string(raw))
}

func reasonOf(rec *httptest.ResponseRecorder) string { return rec.Header().Get(ReasonHeader) }

func wantRefusal(t *testing.T, what string, rec *httptest.ResponseRecorder, status int, word string) {
	t.Helper()
	if rec.Code != status || reasonOf(rec) != word {
		t.Fatalf("%s: %d %q %s, want %d %q", what, rec.Code, reasonOf(rec), rec.Body, status, word)
	}
}

// confirmToken is the token of a confirm refusal, or "".
func confirmToken(rec *httptest.ResponseRecorder) string {
	var rf ChatRefusal
	if reasonOf(rec) != ReasonRoomConfirm || json.Unmarshal(rec.Body.Bytes(), &rf) != nil {
		return ""
	}
	return rf.Token
}

// create makes a page room as login and returns it; confirm answers a
// confirm with its token.
func (f *chatFixture) create(t *testing.T, login, name string, agents, people []string, confirm bool) ChatRoom {
	t.Helper()
	req := RoomCreateRequest{Login: login, Name: name, Agents: agents, People: people}
	rec := roomsPost(t, f.b, PathOperatorRoomsCreate, req)
	if tok := confirmToken(rec); confirm && tok != "" {
		req.Token = tok
		rec = roomsPost(t, f.b, PathOperatorRoomsCreate, req)
	}
	var cr ChatRoom
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &cr) != nil {
		t.Fatalf("create %s: %d %s", name, rec.Code, rec.Body)
	}
	return cr
}

// addConfirmed adds as req says, answering a confirm with its token.
func addConfirmed(t *testing.T, b *Broker, req RoomMemberRequest) *httptest.ResponseRecorder {
	t.Helper()
	rec := roomsPost(t, b, PathOperatorRoomsAdd, req)
	if tok := confirmToken(rec); tok != "" {
		req.Token = tok
		rec = roomsPost(t, b, PathOperatorRoomsAdd, req)
	}
	return rec
}

func (f *chatFixture) keyOf(t *testing.T, id string) string {
	t.Helper()
	k, ok := f.b.roomKey(id, f.b.rooms.AllRooms())
	if !ok {
		t.Fatalf("no room %s", id)
	}
	return k
}

func memberNames(cr ChatRoom) []string {
	var out []string
	for _, m := range cr.Members {
		out = append(out, m.Name+m.Login)
	}
	slices.Sort(out)
	return out
}

func TestReservedRoomNameIsConfigs(t *testing.T) {
	if !slices.Equal(reservedRoomNames, config.ReservedRoomNames) {
		t.Fatalf("%q != %q", reservedRoomNames, config.ReservedRoomNames)
	}
}

// Each refusal of plan 4.8 on create, and the order: a request that fails
// two steps answers the earlier one.
func TestRoomCreateRefusals(t *testing.T) {
	f := pageBroker(t)
	req := func(login, name string, agents, people []string) RoomCreateRequest {
		return RoomCreateRequest{Login: login, Name: name, Agents: agents, People: people}
	}
	cases := []struct {
		what   string
		req    RoomCreateRequest
		status int
		word   string
	}{
		{"no login", req("", "plans", nil, nil), http.StatusForbidden, ReasonRoomNotAllowed},
		{"a contact", req(contactLogin, "plans", nil, nil), http.StatusForbidden, ReasonRoomNotAllowed},
		{"an unknown login", req("nobody@example.com", "plans", nil, nil), http.StatusForbidden, ReasonRoomNotAllowed},
		{"a contact with a bad name", req(contactLogin, "Bad Name", nil, nil), http.StatusForbidden, ReasonRoomNotAllowed},
		{"a bad name", req(opLogin, "Bad Name", nil, nil), http.StatusBadRequest, ReasonRoomBadName},
		{"the reserved name", req(opLogin, "candidates", nil, nil), http.StatusBadRequest, ReasonRoomBadName},
		{"the other reserved name", req(opLogin, "instances", nil, nil), http.StatusBadRequest, ReasonRoomBadName},
		{"a bad name and a bad member", req(opLogin, "-x", []string{"nobody"}, nil), http.StatusBadRequest, ReasonRoomBadName},
		{"a configured room's name", req(opLogin, "core", []string{"nobody"}, nil), http.StatusConflict, ReasonRoomNameTaken},
		{"an unknown agent", req(opLogin, "plans", []string{"nobody"}, nil), http.StatusBadRequest, ReasonRoomBadMember},
		{"an unknown login", req(opLogin, "plans", nil, []string{"x@example.com"}), http.StatusBadRequest, ReasonRoomBadMember},
		{"a contact off room_contacts", req(opLogin, "plans", nil, []string{otherContact}), http.StatusForbidden, ReasonRoomContactBarred},
		{"a contact, unconfirmed", req(opLogin, "plans", []string{"scratch"}, []string{contactLogin}), http.StatusConflict, ReasonRoomConfirm},
	}
	for _, c := range cases {
		wantRefusal(t, c.what, roomsPost(t, f.b, PathOperatorRoomsCreate, c.req), c.status, c.word)
	}
	rec := roomsPost(t, f.b, PathOperatorRoomsCreate, req(opLogin, "plans", []string{"scratch"}, []string{contactLogin}))
	var rf ChatRefusal
	_ = json.Unmarshal(rec.Body.Bytes(), &rf)
	if !strings.Contains(rf.Note, "client (contact) will be able to message every agent in this room: scratch") || !strings.Contains(rf.Note, "will not see earlier messages") {
		t.Fatalf("confirm note %q", rf.Note)
	}
	wantRefusal(t, "an unknown field", callOperator(t, f.b, http.MethodPost, PathOperatorRoomsCreate, `{"login":"`+opLogin+`","name":"x","by":"y"}`),
		http.StatusBadRequest, ReasonBadRequest)
	if live, _ := f.b.recRooms.pageIDs(); len(live) != 0 {
		t.Fatal("a refusal made a room")
	}
	cr := f.create(t, opLogin, "plans", []string{"scratch"}, []string{contactLogin}, true)
	if cr.Name != "plans" || cr.Source != "page" || !cr.Contacts || !slices.Equal(memberNames(cr), []string{contactLogin, opLogin, "scratch"}) {
		t.Fatalf("%+v", cr)
	}
	wantRefusal(t, "a page room's name", roomsPost(t, f.b, PathOperatorRoomsCreate, req(opLogin, "plans", nil, nil)), http.StatusConflict, ReasonRoomNameTaken)
}

// The caps and the rate, in their order: 64 page rooms, then 60 changes an
// hour for one login, each counted only once written.
func TestRoomCapsAndRate(t *testing.T) {
	f := pageBroker(t)
	for i := range maxRoomsOnPage {
		login := opLogin
		if i >= 40 {
			login = op2Login
		}
		f.create(t, login, "r"+string(rune('a'+i/26))+string(rune('a'+i%26)), nil, nil, false)
	}
	wantRefusal(t, "the 65th room", roomsPost(t, f.b, PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "more"}), http.StatusConflict, ReasonRoomTooMany)
	wantRefusal(t, "a bad name at the cap", roomsPost(t, f.b, PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "core"}), http.StatusConflict, ReasonRoomNameTaken)
	// opLogin has made 40; 20 deletes bring it to 60.
	live, _ := f.b.recRooms.pageIDs()
	for _, id := range live[:20] {
		rec := roomsPost(t, f.b, PathOperatorRoomsDelete, RoomDeleteRequest{Login: opLogin, Room: id})
		if rec.Code != http.StatusNoContent {
			t.Fatalf("delete: %d %s", rec.Code, rec.Body)
		}
	}
	wantRefusal(t, "the 61st change", roomsPost(t, f.b, PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "more"}), http.StatusTooManyRequests, ReasonRoomRate)
	wantRefusal(t, "a bad name past the rate", roomsPost(t, f.b, PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "-"}), http.StatusBadRequest, ReasonRoomBadName)
	// Another operator's budget is its own.
	f.create(t, op2Login, "more", nil, nil, false)
}

// Add, remove and delete: the room named must be a page room; a member
// twice, a non-member, an operator removing itself; each change is live at
// once, with no broker restart, and writes its system line.
func TestRoomMembersAndDelete(t *testing.T) {
	f := pageBroker(t)
	cr := f.create(t, opLogin, "plans", []string{"scratch"}, nil, false)
	key := f.keyOf(t, cr.ID)
	member := func(login, agent, person string, add bool) *httptest.ResponseRecorder {
		path := PathOperatorRoomsRemove
		if add {
			path = PathOperatorRoomsAdd
		}
		return roomsPost(t, f.b, path, RoomMemberRequest{Login: login, Room: cr.ID, Agent: agent, Person: person})
	}
	wantRefusal(t, "a configured room", roomsPost(t, f.b, PathOperatorRoomsAdd, RoomMemberRequest{Login: opLogin, Room: f.id("room:core"), Agent: "worker"}), http.StatusConflict, ReasonRoomConfig)
	wantRefusal(t, "a room of two", roomsPost(t, f.b, PathOperatorRoomsAdd, RoomMemberRequest{Login: opLogin, Room: f.id(rooms.DirectKey("scratch", opLogin)), Agent: "worker"}), http.StatusNotFound, ReasonRoomNoRoom)
	wantRefusal(t, "the manager's room", roomsPost(t, f.b, PathOperatorRoomsDelete, RoomDeleteRequest{Login: opLogin, Room: f.id(rooms.AgentsKey("scratch"))}), http.StatusNotFound, ReasonRoomNoRoom)
	wantRefusal(t, "an unknown id", roomsPost(t, f.b, PathOperatorRoomsAdd, RoomMemberRequest{Login: opLogin, Room: "nope", Agent: "worker"}), http.StatusNotFound, ReasonRoomNoRoom)
	wantRefusal(t, "a contact adds", member(contactLogin, "worker", "", true), http.StatusForbidden, ReasonRoomNotAllowed)
	wantRefusal(t, "a contact's add to a configured room", roomsPost(t, f.b, PathOperatorRoomsAdd, RoomMemberRequest{Login: contactLogin, Room: f.id("room:core"), Agent: "worker"}), http.StatusForbidden, ReasonRoomNotAllowed)
	wantRefusal(t, "both parties", member(opLogin, "worker", op2Login, true), http.StatusBadRequest, ReasonBadRequest)
	wantRefusal(t, "no party", member(opLogin, "", "", true), http.StatusBadRequest, ReasonBadRequest)
	wantRefusal(t, "twice", member(opLogin, "scratch", "", true), http.StatusConflict, ReasonRoomAlreadyMember)
	wantRefusal(t, "not a member", member(opLogin, "worker", "", false), http.StatusConflict, ReasonRoomNotMember)
	wantRefusal(t, "an off-list contact", member(opLogin, "", otherContact, true), http.StatusForbidden, ReasonRoomContactBarred)

	if f.b.rooms.May(rooms.Agent("worker"), rooms.Post, key) {
		t.Fatal("worker is in the room before its add")
	}
	if rec := member(opLogin, "worker", "", true); rec.Code != http.StatusOK {
		t.Fatalf("add: %d %s", rec.Code, rec.Body)
	}
	if !f.b.rooms.May(rooms.Agent("worker"), rooms.Post, key) {
		t.Fatal("the add is not live")
	}
	// A contact into a room with agents: asked first.
	wantRefusal(t, "a contact unconfirmed", member(opLogin, "", contactLogin, true), http.StatusConflict, ReasonRoomConfirm)
	if rec := addConfirmed(t, f.b, RoomMemberRequest{Login: opLogin, Room: cr.ID, Person: contactLogin}); rec.Code != http.StatusOK {
		t.Fatalf("confirmed add: %d %s", rec.Code, rec.Body)
	}
	// An agent into a room that holds a contact: asked too.
	wantRefusal(t, "an agent into a contact's room", member(opLogin, "assistant", "", true), http.StatusConflict, ReasonRoomConfirm)
	if rec := member(opLogin, "worker", "", false); rec.Code != http.StatusOK || f.b.rooms.May(rooms.Agent("worker"), rooms.Read, key) {
		t.Fatalf("remove: %d %s", rec.Code, rec.Body)
	}
	if rec := member(opLogin, "", opLogin, false); rec.Code != http.StatusOK || f.b.rooms.May(rooms.User(opLogin), rooms.Post, key) {
		t.Fatalf("an operator removes itself: %d %s", rec.Code, rec.Body)
	}
	var texts []string
	for _, m := range f.all(t, key) {
		if m.Kind == msgstore.KindSystem {
			texts = append(texts, m.Text)
		}
	}
	want := []string{"op made this room", "op added worker", "op added client", "op removed worker", "op removed op"}
	if !slices.Equal(texts, want) {
		t.Fatalf("system lines %q", texts)
	}
	if f.b.roomName(key) != "plans" {
		t.Fatalf("room name %q", f.b.roomName(key))
	}
	if rec := roomsPost(t, f.b, PathOperatorRoomsDelete, RoomDeleteRequest{Login: opLogin, Room: cr.ID}); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	if _, ok := f.b.rooms.Members(key); ok {
		t.Fatal("a deleted room is still a room")
	}
}

// A contact's login, a login that is missing or unknown, and an agent
// cannot reach a room route: the broker checks the tier on each, and the
// routes are on the operator socket only, not the agents' listener.
func TestRoomRoutesOperatorsOnly(t *testing.T) {
	f := pageBroker(t)
	cr := f.create(t, opLogin, "plans", nil, nil, false)
	for _, login := range []string{contactLogin, "", "nobody@example.com", "assistant", "agent:scratch"} {
		wantRefusal(t, "create as "+login, roomsPost(t, f.b, PathOperatorRoomsCreate, RoomCreateRequest{Login: login, Name: "x"}), http.StatusForbidden, ReasonRoomNotAllowed)
		wantRefusal(t, "add as "+login, roomsPost(t, f.b, PathOperatorRoomsAdd, RoomMemberRequest{Login: login, Room: cr.ID, Agent: "worker"}), http.StatusForbidden, ReasonRoomNotAllowed)
		wantRefusal(t, "remove as "+login, roomsPost(t, f.b, PathOperatorRoomsRemove, RoomMemberRequest{Login: login, Room: cr.ID, Person: opLogin}), http.StatusForbidden, ReasonRoomNotAllowed)
		wantRefusal(t, "delete as "+login, roomsPost(t, f.b, PathOperatorRoomsDelete, RoomDeleteRequest{Login: login, Room: cr.ID}), http.StatusForbidden, ReasonRoomNotAllowed)
		wantRefusal(t, "candidates as "+login, callOperator(t, f.b, http.MethodGet, PathOperatorRoomsCands+"?login="+login, ""), http.StatusForbidden, ReasonRoomNotAllowed)
	}
	for _, path := range []string{PathOperatorRoomsCreate, PathOperatorRoomsAdd, PathOperatorRoomsRemove, PathOperatorRoomsDelete, PathOperatorRoomsCands} {
		rec := httptest.NewRecorder()
		f.b.JailHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"login":"`+opLogin+`","name":"x"}`)))
		if rec.Code < 400 {
			t.Errorf("%s on the agents' listener: %d", path, rec.Code)
		}
	}
	if live, _ := f.b.recRooms.pageIDs(); len(live) != 1 {
		t.Fatal("a refused route changed the rooms")
	}
}

// The candidates: agents that may be members, operators, and only the
// contacts room_contacts lists.
func TestRoomCandidates(t *testing.T) {
	f := pageBroker(t)
	rec := callOperator(t, f.b, http.MethodGet, PathOperatorRoomsCands+"?login="+opLogin, "")
	var out RoomCandidatesResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var agents, people []string
	for _, a := range out.Agents {
		agents = append(agents, a.Name)
	}
	for _, p := range out.People {
		people = append(people, p.Login)
	}
	if !slices.Equal(agents, []string{"assistant", "scratch", "worker"}) || !slices.Equal(people, []string{opLogin, op2Login, contactLogin}) {
		t.Fatalf("agents %v people %v", agents, people)
	}
}

// A message queued (in the disk queue) for a member that is then removed
// is not pasted, and leaves the disk queue.
func TestRemovedMemberGetsNoQueuedMessage(t *testing.T) {
	f := roomBroker(t, "suspended")
	rec := roomsPost(t, f.b, PathOperatorRoomsCreate, RoomCreateRequest{Login: "op@x", Name: "plans", Agents: []string{"scratch", "worker"}})
	var cr ChatRoom
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &cr) != nil {
		t.Fatalf("create %d %s", rec.Code, rec.Body)
	}
	key, _ := f.b.roomKey(cr.ID, f.b.rooms.AllRooms())
	code, out := f.postAs(t, "op@x", key, "for everyone", "k1", false)
	if code != http.StatusCreated || f.b.queue.count("scratch") != 1 {
		t.Fatalf("post %d, queued %d", code, f.b.queue.count("scratch"))
	}
	if rec := roomsPost(t, f.b, PathOperatorRoomsRemove, RoomMemberRequest{Login: "op@x", Room: cr.ID, Agent: "scratch"}); rec.Code != http.StatusOK {
		t.Fatalf("remove %d %s", rec.Code, rec.Body)
	}
	f.setPhase("scratch", "running")
	f.b.deliverQueued(context.Background(), "scratch")
	f.b.queueJobs.Wait()
	if len(f.sentTo("scratch")) != 0 {
		t.Fatalf("pasted to a removed member: %+v", f.sentTo("scratch"))
	}
	if got := f.stored(t, key, out.Message.ID); got["scratch"] == msgstore.StateDelivered {
		t.Fatalf("states %v", got)
	}
	// The disk queue holds nothing for it any more.
	if waiting, sending, _, _, err := f.b.queue.read("scratch"); err != nil || len(waiting)+len(sending) != 0 {
		t.Fatalf("on disk: waiting %d sending %d %v", len(waiting), len(sending), err)
	}
}

// With no chat identity there is no room id: the write routes answer 503
// before anything changes.
func TestRoomRoutesWithoutChat(t *testing.T) {
	f := pageBroker(t)
	cr := f.create(t, opLogin, "plans", nil, nil, false)
	// The start's sweep reads these fields: let it end before the swap.
	f.b.sweepJob.Wait()
	id := f.b.chatID
	f.b.chatID = nil
	t.Cleanup(func() { f.b.chatID = id })
	wantRefusal(t, "create", roomsPost(t, f.b, PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "x"}), http.StatusServiceUnavailable, ReasonRoomUnavailable)
	wantRefusal(t, "add", roomsPost(t, f.b, PathOperatorRoomsAdd, RoomMemberRequest{Login: opLogin, Room: cr.ID, Agent: "worker"}), http.StatusServiceUnavailable, ReasonRoomUnavailable)
	wantRefusal(t, "delete", roomsPost(t, f.b, PathOperatorRoomsDelete, RoomDeleteRequest{Login: opLogin, Room: cr.ID}), http.StatusServiceUnavailable, ReasonRoomUnavailable)
	if live, _ := f.b.recRooms.pageIDs(); len(live) != 1 {
		t.Fatal("the rooms changed")
	}
}
