package broker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/hostledger"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
)

// The page room fixture: the chat fixture with the configured room core
// (the manager, scratch and the operator), the room book in a temporary
// directory, contactLogin (handle "client") on remote.room_contacts and
// otherContact off it, and a second operator.
const op2Login = "op2@example.com"

func withBook(dir string) configOpt {
	return func(c *Config) { c.Chat.RoomBookDir = dir }
}

func bookOpts(dir string) []configOpt {
	return []configOpt{
		withNamed(rooms.Named{Name: "core", Members: []string{"assistant", "scratch"}, People: []string{opLogin}}),
		func(c *Config) {
			c.Dispatch.Rooms.RoomContacts = []string{contactLogin}
			c.Dispatch.Rooms.Operators = append(c.Dispatch.Rooms.Operators, op2Login)
		},
		withBook(dir),
	}
}

func bookBroker(t *testing.T, opts ...configOpt) (*chatFixture, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "rooms")
	return chatBroker(t, append(bookOpts(dir), opts...)...), dir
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
	f, _ := bookBroker(t)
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
	if len(f.b.book.PageRooms()) != 0 {
		t.Fatal("a refusal changed the book")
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
	f, _ := bookBroker(t)
	for i := range maxPageRooms {
		login := opLogin
		if i >= 40 {
			login = op2Login
		}
		f.create(t, login, "r"+string(rune('a'+i/26))+string(rune('a'+i%26)), nil, nil, false)
	}
	wantRefusal(t, "the 65th room", roomsPost(t, f.b, PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "more"}), http.StatusConflict, ReasonRoomTooMany)
	wantRefusal(t, "a bad name at the cap", roomsPost(t, f.b, PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "core"}), http.StatusConflict, ReasonRoomNameTaken)
	// opLogin has made 40; 20 deletes bring it to 60.
	for _, pr := range f.b.book.PageRooms()[:20] {
		rec := roomsPost(t, f.b, PathOperatorRoomsDelete, RoomDeleteRequest{Login: opLogin, Room: f.b.roomID(pr.Key)})
		if rec.Code != http.StatusNoContent {
			t.Fatalf("delete: %d %s", rec.Code, rec.Body)
		}
	}
	wantRefusal(t, "the 61st change", roomsPost(t, f.b, PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "more"}), http.StatusTooManyRequests, ReasonRoomRate)
	wantRefusal(t, "a bad name past the rate", roomsPost(t, f.b, PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "-"}), http.StatusBadRequest, ReasonRoomBadName)
	// Another operator's budget is its own.
	f.create(t, op2Login, "more", nil, nil, false)
}

// A failed write changes nothing: not the memory copy, not the count, and
// no system line is written.
func TestRoomBookFailedWriteChangesNothing(t *testing.T) {
	f, _ := bookBroker(t)
	cr := f.create(t, opLogin, "plans", nil, nil, false)
	key := f.keyOf(t, cr.ID)
	before := f.roomLen(t, key)
	f.b.book.writeFile = func(string, string, []byte) error { return errors.New("disk full") }
	wantRefusal(t, "create", roomsPost(t, f.b, PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "other"}), http.StatusServiceUnavailable, ReasonRoomUnavailable)
	wantRefusal(t, "add", roomsPost(t, f.b, PathOperatorRoomsAdd, RoomMemberRequest{Login: opLogin, Room: cr.ID, Agent: "worker"}), http.StatusServiceUnavailable, ReasonRoomUnavailable)
	wantRefusal(t, "delete", roomsPost(t, f.b, PathOperatorRoomsDelete, RoomDeleteRequest{Login: opLogin, Room: cr.ID}), http.StatusServiceUnavailable, ReasonRoomUnavailable)
	if prs := f.b.book.PageRooms(); len(prs) != 1 || len(prs[0].Members) != 1 {
		t.Fatalf("memory changed: %+v", prs)
	}
	if f.b.rooms.May(rooms.Agent("worker"), rooms.Post, key) || f.roomLen(t, key) != before {
		t.Fatal("a failed add took effect")
	}
	if !f.b.roomChanges.fits(opLogin, time.Now(), 0, 2, 0) {
		t.Fatal("a failed write was counted")
	}
}

// Add, remove and delete: the room named must be a page room; a member
// twice, a non-member, an operator removing itself; each change is live at
// once, with no broker restart, and writes its system line.
func TestRoomMembersAndDelete(t *testing.T) {
	f, _ := bookBroker(t)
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
	wantRefusal(t, "a room of two", roomsPost(t, f.b, PathOperatorRoomsAdd, RoomMemberRequest{Login: opLogin, Room: f.id(rooms.DM("scratch", opLogin)), Agent: "worker"}), http.StatusNotFound, ReasonRoomNoRoom)
	wantRefusal(t, "the manager's room", roomsPost(t, f.b, PathOperatorRoomsDelete, RoomDeleteRequest{Login: opLogin, Room: f.id(rooms.AgentRoom("scratch"))}), http.StatusNotFound, ReasonRoomNoRoom)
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
	f, _ := bookBroker(t)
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
	if len(f.b.book.PageRooms()) != 1 {
		t.Fatal("a refused route changed the book")
	}
}

// The candidates: agents that may be members, operators, and only the
// contacts room_contacts lists.
func TestRoomCandidates(t *testing.T) {
	f, _ := bookBroker(t)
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

// The file: 0600 in a 0700 directory; a link for the directory or the file
// is refused; a book that does not parse is refused, not read as empty.
func TestRoomBookFile(t *testing.T) {
	f, dir := bookBroker(t)
	f.create(t, opLogin, "plans", nil, nil, false)
	for p, want := range map[string]os.FileMode{dir: 0o700, filepath.Join(dir, bookFileName): 0o600} {
		fi, err := os.Lstat(p)
		if err != nil || fi.Mode().Perm() != want {
			t.Fatalf("%s: %v %v", p, fi.Mode(), err)
		}
	}
	link := filepath.Join(t.TempDir(), "rooms")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if _, err := openBook(link); !errors.Is(err, hostledger.ErrUnsafe) {
		t.Fatalf("a linked directory: %v", err)
	}
	other := filepath.Join(t.TempDir(), "rooms")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, bookFileName), filepath.Join(other, bookFileName)); err != nil {
		t.Fatal(err)
	}
	if _, err := openBook(other); !errors.Is(err, hostledger.ErrUnsafe) {
		t.Fatalf("a linked file: %v", err)
	}
	open := filepath.Join(t.TempDir(), "rooms")
	if err := os.Mkdir(open, 0o750); err != nil {
		t.Fatal(err)
	}
	if _, err := openBook(open); !errors.Is(err, hostledger.ErrUnsafe) {
		t.Fatalf("a group-readable directory: %v", err)
	}
	if err := os.Chmod(filepath.Join(dir, bookFileName), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := openBook(dir); !errors.Is(err, hostledger.ErrUnsafe) {
		t.Fatalf("a readable file: %v", err)
	}
	bad := filepath.Join(t.TempDir(), "rooms")
	_ = os.Mkdir(bad, 0o700)
	_ = os.WriteFile(filepath.Join(bad, bookFileName), []byte("{\"room\":{\"key\":1}}\n"), 0o600)
	if _, err := openBook(bad); err == nil {
		t.Fatal("a book that does not parse was opened")
	}
	// A broker whose book cannot be opened has no page rooms, refuses the
	// routes, and bounds every join at its start.
	g := chatBroker(t, bookOpts(bad)...)
	if g.b.book != nil {
		t.Fatal("a bad book was used")
	}
	wantRefusal(t, "create with no book", roomsPost(t, g.b, PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "x"}), http.StatusServiceUnavailable, ReasonRoomUnavailable)
	if at, ok := g.b.joins.joined("room:core", rooms.Agent("scratch")); !ok || !at.Equal(g.b.bookSince) {
		t.Fatalf("join with no book: %v %v", at, ok)
	}
	// No book directory at all fails closed the same way (the old rooms
	// table: on records the bound is the record's).
	n := chatBroker(t, withoutRecords())
	if n.b.book != nil || n.b.joins == nil {
		t.Fatalf("no book dir: book %v joins %v", n.b.book, n.b.joins)
	}
	if at, ok := n.b.joins.joined("room:core", rooms.Agent("scratch")); !ok || !at.Equal(n.b.bookSince) {
		t.Fatalf("join with no book dir: %v %v", at, ok)
	}
}

// A page room with a configured room's name is hidden, not merged, and
// comes back when the configured room goes. A deleted room's name gives a
// new, empty room.
func TestPageRoomHiddenAndNamesNotReused(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "rooms")
	f := chatBroker(t, bookOpts(dir)...)
	old := f.create(t, opLogin, "plans", []string{"scratch"}, nil, false)
	if rec := postChat(t, f.b, opLogin, old.ID, "the old plan", "k1", false); rec.Code != http.StatusCreated {
		t.Fatalf("post %d %s", rec.Code, rec.Body)
	}
	settle(f.b)
	if rec := roomsPost(t, f.b, PathOperatorRoomsDelete, RoomDeleteRequest{Login: opLogin, Room: old.ID}); rec.Code != http.StatusNoContent {
		t.Fatalf("delete %d", rec.Code)
	}
	cr := f.create(t, opLogin, "plans", []string{"scratch"}, nil, false)
	if cr.ID == old.ID {
		t.Fatal("a deleted room's id was reused")
	}
	key := f.keyOf(t, cr.ID)
	msgs, _, err := f.b.readRoom(context.Background(), rooms.User(opLogin), key, 0, 0)
	if err != nil || len(msgs) != 1 || msgs[0].Text != "op made this room" {
		t.Fatalf("the new room holds %+v %v", msgs, err)
	}

	plans := rooms.Named{Name: "plans", Members: []string{"worker", "assistant"}}
	g := chatBroker(t, append(bookOpts(dir), func(c *Config) { c.Dispatch.Rooms.Named = append(c.Dispatch.Rooms.Named, plans) })...)
	if slices.Contains(g.b.rooms.AllRooms(), key) || g.b.rooms.May(rooms.Agent("scratch"), rooms.Read, key) || g.b.rooms.May(rooms.User(opLogin), rooms.Read, key) {
		t.Fatal("a hidden page room is still a room")
	}
	if got := g.b.book.hidden(); !slices.Equal(got, []string{"plans"}) {
		t.Fatalf("hidden %v", got)
	}
	if m, _ := g.b.rooms.Members("room:plans"); slices.Contains(m, rooms.Agent("scratch")) {
		t.Fatal("the two rooms were merged")
	}
	wantRefusal(t, "a hidden room's name", roomsPost(t, g.b, PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "plans"}), http.StatusConflict, ReasonRoomNameTaken)
	wantRefusal(t, "an add to a hidden room", roomsPost(t, g.b, PathOperatorRoomsAdd, RoomMemberRequest{Login: opLogin, Room: cr.ID, Agent: "worker"}), http.StatusNotFound, ReasonRoomNoRoom)

	h := chatBroker(t, bookOpts(dir)...)
	if !h.b.rooms.May(rooms.Agent("scratch"), rooms.Post, key) || len(h.b.book.hidden()) != 0 {
		t.Fatal("the page room did not come back")
	}

	// A hidden page room can be deleted, through the book.
	i := chatBroker(t, append(bookOpts(dir), func(c *Config) { c.Dispatch.Rooms.Named = append(c.Dispatch.Rooms.Named, plans) })...)
	if rec := roomsPost(t, i.b, PathOperatorRoomsDelete, RoomDeleteRequest{Login: opLogin, Room: cr.ID}); rec.Code != http.StatusNoContent {
		t.Fatalf("delete a hidden room: %d %s", rec.Code, rec.Body)
	}
	if len(i.b.book.hidden()) != 0 || len(i.b.book.PageRooms()) != 0 {
		t.Fatal("the hidden room was not deleted")
	}
}

// texts is the texts of the msg rows reader reads in room.
func readTexts(t *testing.T, b *Broker, reader rooms.Party, room string) []string {
	t.Helper()
	msgs, _, err := b.readRoom(context.Background(), reader, room, 0, 0)
	if err != nil {
		t.Fatalf("read %s as %v: %v", room, reader, err)
	}
	var out []string
	for _, m := range msgs {
		if m.Kind == msgstore.KindMsg {
			out = append(out, m.Text)
		}
	}
	return out
}

// The join bound in a page room: an agent and a contact read from their
// add; an operator reads all; a party removed and added again does not
// read the gap.
func TestJoinBoundPageRoom(t *testing.T) {
	f, _ := bookBroker(t)
	now := time.Now().UTC()
	clock := func() time.Time { return now }
	f.b.clock, f.b.book.now = clock, clock
	cr := f.create(t, opLogin, "plans", nil, nil, false)
	key := f.keyOf(t, cr.ID)
	f.seed(t, key, rooms.User(opLogin), now.Add(time.Minute), nil) // before the adds
	now = now.Add(2 * time.Minute)
	for _, rq := range []RoomMemberRequest{{Agent: "scratch"}, {Person: contactLogin}} {
		rq.Login, rq.Room = opLogin, cr.ID
		if rec := addConfirmed(t, f.b, rq); rec.Code != http.StatusOK {
			t.Fatalf("add %d %s", rec.Code, rec.Body)
		}
	}
	f.seed(t, key, rooms.User(opLogin), now.Add(time.Minute), nil) // after
	count := func(p rooms.Party) int { return len(readTexts(t, f.b, p, key)) }
	if count(rooms.Agent("scratch")) != 1 || count(rooms.User(contactLogin)) != 1 || count(rooms.User(opLogin)) != 2 {
		t.Fatalf("agent %d contact %d operator %d", count(rooms.Agent("scratch")), count(rooms.User(contactLogin)), count(rooms.User(opLogin)))
	}
	// A page that reaches back past the join says there is no more.
	if _, more, err := f.b.readRoom(context.Background(), rooms.Agent("scratch"), key, 0, 4); err != nil || more {
		t.Fatalf("more past the join: %v %v", more, err)
	}
	// Removed, a message, added again: the gap is not read.
	now = now.Add(2 * time.Minute)
	roomsPost(t, f.b, PathOperatorRoomsRemove, RoomMemberRequest{Login: opLogin, Room: cr.ID, Agent: "scratch"})
	f.seed(t, key, rooms.User(opLogin), now.Add(time.Minute), nil)
	now = now.Add(2 * time.Minute)
	addConfirmed(t, f.b, RoomMemberRequest{Login: opLogin, Room: cr.ID, Agent: "scratch"})
	f.seed(t, key, rooms.User(opLogin), now.Add(time.Minute), nil)
	if count(rooms.Agent("scratch")) != 1 || count(rooms.User(contactLogin)) != 3 {
		t.Fatalf("after re-add: agent %d contact %d", count(rooms.Agent("scratch")), count(rooms.User(contactLogin)))
	}
}

// The join bound in a configured room: the first time this broker saw the
// party there, kept in the book across restarts; a party taken out of the
// room and put back joins again.
func TestJoinBoundConfiguredRoom(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "rooms")
	club := rooms.Named{Name: "club", Members: []string{"scratch"}, People: []string{opLogin, contactLogin}}
	withClub := func(c *Config) { c.Dispatch.Rooms.Named = append(c.Dispatch.Rooms.Named, club) }
	f := chatBroker(t, append(bookOpts(dir), withClub)...)
	start := f.b.book.since
	f.seed(t, "room:club", rooms.User(opLogin), start.Add(-time.Hour), nil)
	f.seed(t, "room:club", rooms.User(opLogin), start.Add(time.Hour), nil)
	for _, p := range []rooms.Party{rooms.Agent("scratch"), rooms.User(contactLogin)} {
		if n := len(readTexts(t, f.b, p, "room:club")); n != 1 {
			t.Fatalf("%v reads %d", p, n)
		}
	}
	if n := len(readTexts(t, f.b, rooms.User(opLogin), "room:club")); n != 2 {
		t.Fatalf("the operator reads %d", n)
	}
	// A restart keeps the first sight.
	g := chatBroker(t, append(bookOpts(dir), withClub)...)
	if at, _ := g.b.joins.joined("room:club", rooms.Agent("scratch")); at.Sub(start).Abs() > time.Second {
		t.Fatalf("join moved to %v from %v", at, start)
	}
	// Out of the room (a broker on a config without scratch), then back.
	club.Members = []string{"assistant"}
	chatBroker(t, append(bookOpts(dir), withClub)...)
	club.Members = []string{"scratch"}
	h := chatBroker(t, append(bookOpts(dir), withClub)...)
	if at, _ := h.b.joins.joined("room:club", rooms.Agent("scratch")); !at.After(start) {
		t.Fatalf("a party put back kept its old join %v", at)
	}
	// Rooms of two and operators have no bound.
	if _, ok := h.b.joins.joined(rooms.DM("scratch", contactLogin), rooms.User(contactLogin)); ok {
		t.Fatal("a room of two is bounded")
	}
	if _, ok := h.b.joins.joined("room:club", rooms.User(opLogin)); ok {
		t.Fatal("an operator is bounded")
	}
}

// The prune at start: a removed login, a contact off the list, a destroyed
// agent, an agent whose name a newer record has, and a sealed agent are
// taken out; the others stay.
func TestRoomBookPrune(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "rooms")
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	rec := func(name string, at time.Time, state string, sealed bool) AgentRecord {
		return AgentRecord{Name: name, Template: "session", CreatedBy: operatorActor, CreatedAt: at, State: state, Dir: "sessions/" + name, Sealed: sealed}
	}
	spawned := func(recs ...AgentRecord) configOpt {
		return func(c *Config) { c.Persistence.Agents = AgentsState{Agents: recs} }
	}
	names := []string{"s-aaaaaa", "s-bbbbbb", "s-cccccc", "s-dddddd"}
	f := chatBroker(t, append(bookOpts(dir), spawned(rec(names[0], t0, AgentActive, false), rec(names[1], t0, AgentActive, false),
		rec(names[2], t0, AgentActive, false), rec(names[3], t0, AgentActive, false)))...)
	cr := f.create(t, opLogin, "plans", append([]string{"assistant", "scratch"}, names...), []string{op2Login, contactLogin}, true)
	if len(cr.Members) != 9 {
		t.Fatalf("members %v", memberNames(cr))
	}
	g := chatBroker(t, append(bookOpts(dir),
		func(c *Config) {
			c.Dispatch.Rooms.Operators = []string{opLogin} // op2 removed
			c.Dispatch.Rooms.RoomContacts = nil            // the contact off the list
		},
		spawned(rec(names[0], t0, AgentActive, false), rec(names[1], t0, AgentDestroyed, false),
			rec(names[2], t0.Add(time.Hour), AgentActive, false), rec(names[3], t0, AgentActive, true)))...)
	prs := g.b.book.PageRooms()
	got := map[string]bool{}
	for _, m := range g.b.book.rooms[0].Members {
		got[m.Party.Name] = true
	}
	want := map[string]bool{opLogin: true, "assistant": true, "scratch": true, names[0]: true}
	if len(prs) != 1 || len(got) != len(want) {
		t.Fatalf("after the prune: %v", got)
	}
	for n := range want {
		if !got[n] {
			t.Fatalf("after the prune: %v, missing %s", got, n)
		}
	}
	// Written, not only filtered: a third broker reads the pruned book.
	k, err := openBook(dir)
	if err != nil || len(k.rooms[0].Members) != 4 {
		t.Fatalf("on disk: %+v %v", k, err)
	}
}

// A destroyed agent leaves the book at destroy.
func TestDestroyedAgentLeavesTheBook(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "rooms")
	t0 := time.Now().Add(-time.Hour).UTC()
	f := chatBroker(t, append(bookOpts(dir), func(c *Config) {
		c.Persistence.Agents = AgentsState{Agents: []AgentRecord{{Name: "s-aaaaaa", Template: "session", CreatedAt: t0, State: AgentActive, Dir: "sessions/s-aaaaaa"}}}
	})...)
	f.create(t, opLogin, "plans", []string{"s-aaaaaa"}, nil, false)
	f.b.pruneAgentState("s-aaaaaa")
	if m := f.b.book.rooms[0].Members; len(m) != 1 || m[0].Party != rooms.User(opLogin) {
		t.Fatalf("members %+v", m)
	}
}

// A message queued (in the disk queue) for a member that is then removed
// is not pasted, and leaves the disk queue.
func TestRemovedMemberGetsNoQueuedMessage(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "rooms")
	f := roomBroker(t, "suspended", withBook(dir))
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

// The book's own caps, with every party allowed: 64 members a room.
func TestRoomBookMemberCap(t *testing.T) {
	k, err := openBook(filepath.Join(t.TempDir(), "rooms"))
	if err != nil {
		t.Fatal(err)
	}
	k.member = func(rooms.Party) (time.Time, string) { return time.Time{}, "" }
	var many []rooms.Party
	for i := range maxPageMembers {
		many = append(many, rooms.Agent("a"+string(rune('a'+i/26))+string(rune('a'+i%26))))
	}
	if _, rf := k.create(opLogin, "big", many, bookChange{}); rf == nil || rf.word != ReasonRoomTooManyMembers {
		t.Fatalf("65 members: %v", rf)
	}
	r, rf := k.create(opLogin, "big", many[:maxPageMembers-1], bookChange{})
	if rf != nil {
		t.Fatal(rf)
	}
	if rf := k.add(opLogin, r.Key, rooms.Agent("zz"), bookChange{}); rf == nil || rf.word != ReasonRoomTooManyMembers {
		t.Fatalf("the 65th add: %v", rf)
	}
}

// With no chat identity there is no room id: the write routes answer 503
// before anything changes.
func TestRoomRoutesWithoutChat(t *testing.T) {
	f, _ := bookBroker(t)
	cr := f.create(t, opLogin, "plans", nil, nil, false)
	// The start's sweep reads these fields: let it end before the swap.
	f.b.sweepJob.Wait()
	id := f.b.chatID
	f.b.chatID = nil
	t.Cleanup(func() { f.b.chatID = id })
	wantRefusal(t, "create", roomsPost(t, f.b, PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "x"}), http.StatusServiceUnavailable, ReasonRoomUnavailable)
	wantRefusal(t, "add", roomsPost(t, f.b, PathOperatorRoomsAdd, RoomMemberRequest{Login: opLogin, Room: cr.ID, Agent: "worker"}), http.StatusServiceUnavailable, ReasonRoomUnavailable)
	wantRefusal(t, "delete", roomsPost(t, f.b, PathOperatorRoomsDelete, RoomDeleteRequest{Login: opLogin, Room: cr.ID}), http.StatusServiceUnavailable, ReasonRoomUnavailable)
	if len(f.b.book.PageRooms()) != 1 {
		t.Fatal("the book changed")
	}
}
