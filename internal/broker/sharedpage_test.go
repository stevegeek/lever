package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
)

// fakeRoomsAdmin is the central server's admin socket as a hub's broker
// sees it: it keeps the rooms, records every call, and mirrors the rooms
// into the fake chat server's directory (where the hub is a member).
type fakeRoomsAdmin struct {
	mu    sync.Mutex
	srv   string
	chat  *fakeChat
	names map[string]string // instance id -> its own name
	rooms map[string]*fakeAdminRoom
	order []string
	calls []string
	// failOpen fails an open; madeAnyway makes the room first. failDelete
	// fails a delete; otherOwner answers ids of another server.
	failOpen   error
	madeAnyway bool
	failDelete error
	failMember error
	otherOwner string
	instances  []RoomsAdminInstance
	n          int
}

type fakeAdminRoom struct {
	name    string
	members []RoomsAdminMember
}

func newFakeRoomsAdmin(srv string, chat *fakeChat) *fakeRoomsAdmin {
	return &fakeRoomsAdmin{srv: srv, chat: chat, names: map[string]string{}, rooms: map[string]*fakeAdminRoom{}}
}

func (a *fakeRoomsAdmin) record(s string) { a.calls = append(a.calls, s) }

// sync puts every room into the fake chat's directory. a.mu is held.
func (a *fakeRoomsAdmin) sync() {
	var dir []chatclient.SharedRoom
	for _, id := range a.order {
		r, ok := a.rooms[id]
		if !ok {
			continue
		}
		sr := chatclient.SharedRoom{ID: id, Name: r.name}
		for _, m := range r.members {
			sr.Members = append(sr.Members, chatclient.SharedMember{Instance: m.Instance, Name: a.names[m.Instance], Agents: slices.Clone(m.Agents)})
		}
		dir = append(dir, sr)
	}
	a.chat.setDirectory(dir)
}

// put makes a room the way another admin would (no call recorded).
func (a *fakeRoomsAdmin) put(name string, members ...RoomsAdminMember) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.n++
	id := ids.Room(a.srv, fmt.Sprintf("shared:%032x", 1000+a.n))
	a.rooms[id] = &fakeAdminRoom{name: name, members: members}
	a.order = append(a.order, id)
	a.sync()
	return id
}

func (a *fakeRoomsAdmin) Open(_ context.Context, name string, members []RoomsAdminMember) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.record("open " + name)
	if a.failOpen != nil && !a.madeAnyway {
		return "", a.failOpen
	}
	owner := a.srv
	if a.otherOwner != "" {
		owner = a.otherOwner
	}
	a.n++
	id := ids.Room(owner, fmt.Sprintf("shared:%032x", a.n))
	a.rooms[id] = &fakeAdminRoom{name: name, members: slices.Clone(members)}
	a.order = append(a.order, id)
	a.sync()
	return id, a.failOpen
}

func (a *fakeRoomsAdmin) Member(_ context.Context, room string, m RoomsAdminMember) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.record("member " + room + " " + m.Instance + " " + strings.Join(m.Agents, ","))
	if a.failMember != nil {
		return a.failMember
	}
	r, ok := a.rooms[room]
	if !ok {
		return ErrRoomsAdminNotFound
	}
	if i := slices.IndexFunc(r.members, func(o RoomsAdminMember) bool { return o.Instance == m.Instance }); i >= 0 {
		r.members[i] = m
	} else {
		r.members = append(r.members, m)
	}
	a.sync()
	return nil
}

func (a *fakeRoomsAdmin) Leave(_ context.Context, room, instance string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.record("leave " + room + " " + instance)
	r, ok := a.rooms[room]
	if !ok {
		return ErrRoomsAdminNotFound
	}
	r.members = slices.DeleteFunc(r.members, func(o RoomsAdminMember) bool { return o.Instance == instance })
	a.sync()
	return nil
}

func (a *fakeRoomsAdmin) Delete(_ context.Context, room string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.record("delete " + room)
	if a.failDelete != nil {
		return a.failDelete
	}
	if _, ok := a.rooms[room]; !ok {
		return ErrRoomsAdminNotFound
	}
	delete(a.rooms, room)
	a.sync()
	return nil
}

func (a *fakeRoomsAdmin) Instances(context.Context) ([]RoomsAdminInstance, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.record("instances")
	return slices.Clone(a.instances), nil
}

func (a *fakeRoomsAdmin) callList() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.calls)
}

func (a *fakeRoomsAdmin) has(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.rooms[id]
	return ok
}

func (a *fakeRoomsAdmin) set(fn func(a *fakeRoomsAdmin)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	fn(a)
}

// hubFix is a hub: the page room fixture with central chat, a pinned
// server, a RoomsAdmin, and two other instances of the server (peer pinned
// by chat.instances, other not).
type hubFix struct {
	*chatFixture
	admin       *fakeRoomsAdmin
	srv, self   string
	peer, other string
	dir         string
	audit       *bytes.Buffer
	t           *testing.T
}

const peerFingerprint = "00112233445566778899aabbccddeeff"

func newHubFix(t *testing.T, opts ...configOpt) *hubFix {
	t.Helper()
	testIdentity(t)
	h := &hubFix{srv: newPeerIdentity(t).ID(), self: testID.ID(), peer: newPeerIdentity(t).ID(), other: newPeerIdentity(t).ID(), audit: &bytes.Buffer{}, t: t}
	var admin *fakeRoomsAdmin
	all := append([]configOpt{withAudit(h.audit), func(c *Config) {
		c.Chat.Central = true
		c.Dispatch.Rooms.SharedServer = h.srv
		c.Dispatch.Rooms.Pins = map[string]string{h.peer: peerFingerprint}
		fc, _ := c.Chat.Server.(*fakeChat)
		admin = newFakeRoomsAdmin(h.srv, fc)
		c.Chat.RoomsAdmin = admin
	}}, opts...)
	f, dir := bookBroker(t, all...)
	h.chatFixture, h.admin, h.dir = f, admin, dir
	admin.names[h.self], admin.names[h.peer], admin.names[h.other] = "hub", "acme", "beta"
	return h
}

func (h *hubFix) createShared(login, name string, people []string, shared ...RoomInstance) *httptest.ResponseRecorder {
	return roomsPost(h.t, h.b, PathOperatorRoomsCreate, RoomCreateRequest{Login: login, Name: name, People: people, Shared: shared})
}

func decodeRoom(t *testing.T, rec *httptest.ResponseRecorder) ChatRoom {
	t.Helper()
	var cr ChatRoom
	if err := json.Unmarshal(rec.Body.Bytes(), &cr); err != nil {
		t.Fatalf("decode %s: %v", rec.Body, err)
	}
	return cr
}

// mustShared makes a shared page room with peer's planner and op2.
func (h *hubFix) mustShared(t *testing.T, name string) (ChatRoom, string) {
	t.Helper()
	rec := h.createShared(opLogin, name, []string{op2Login}, RoomInstance{Instance: h.peer, Agents: []string{"planner"}})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create %s: %d %s", name, rec.Code, rec.Body)
	}
	cr := decodeRoom(t, rec)
	key := h.keyOf(t, cr.ID)
	return cr, key
}

func (h *hubFix) pending() []string { return h.b.book.pendingTags() }

// Server first, book second: the server makes the room with this instance
// (no agents) and the named instances, the book holds the server's id and
// no pending mark, the room is the server's id everywhere, the feed asks the
// directory again, and the change is audited with the login and the id.
func TestSharedPageRoomCreate(t *testing.T) {
	h := newHubFix(t)
	rec := h.createShared(opLogin, "launch", []string{op2Login}, RoomInstance{Instance: h.peer, Agents: []string{"planner", "coder"}})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	cr := decodeRoom(t, rec)
	calls := h.admin.callList()
	if len(calls) != 1 || !strings.HasPrefix(calls[0], "open ") || !strings.HasSuffix(calls[0], " launch") {
		t.Fatalf("calls %q", calls)
	}
	id := cr.ID
	owner, _ := ids.RoomOwner(id)
	if owner != h.srv || !h.admin.has(id) {
		t.Fatalf("the room id %s is not the server's", id)
	}
	h.admin.mu.Lock()
	ms := h.admin.rooms[id].members
	h.admin.mu.Unlock()
	if len(ms) != 2 || ms[0].Instance != h.self || len(ms[0].Agents) != 0 || ms[1].Instance != h.peer || !slices.Equal(ms[1].Agents, []string{"planner", "coder"}) {
		t.Fatalf("server members %+v", ms)
	}
	key := h.keyOf(t, id)
	room, ok := h.b.book.room(key)
	if !ok || room.SharedID != id || len(h.pending()) != 0 {
		t.Fatalf("book room %+v pending %v", room, h.pending())
	}
	if h.b.rooms.SharedSource(key) != rooms.SourcePage || h.b.roomID(key) != id {
		t.Fatalf("the table: source %q id %s", h.b.rooms.SharedSource(key), h.b.roomID(key))
	}
	if !cr.Shared || cr.Kind != "page" || cr.Name != "launch" {
		t.Fatalf("answer %+v", cr)
	}
	var foreign []string
	for _, m := range cr.Members {
		if m.Instance != "" {
			foreign = append(foreign, m.Name+"@"+m.InstanceName)
			if m.Instance != h.peer || m.Kind != "agent" {
				t.Fatalf("foreign member %+v", m)
			}
		}
	}
	if !slices.Equal(foreign, []string{"planner@acme", "coder@acme"}) {
		t.Fatalf("foreign members %v", foreign)
	}
	people, _ := h.b.rooms.Members(key)
	if len(people) != 2 || people[0] != rooms.User(opLogin) || people[1] != rooms.User(op2Login) {
		t.Fatalf("local members %v", people)
	}
	h.b.shared.mu.Lock()
	again := h.b.shared.again
	h.b.shared.mu.Unlock()
	if !again {
		t.Fatal("the feed does not read the directory again")
	}
	log := h.audit.String()
	if !strings.Contains(log, "made shared page room launch") || !strings.Contains(log, id) || !strings.Contains(log, "remote:"+opLogin) {
		t.Fatalf("audit: %s", log)
	}
	// The room list of the page marks it shared, with the foreign agents
	// once the feed read the directory.
	if _, err := h.b.sharedDirectory(context.Background()); err != nil {
		t.Fatal(err)
	}
	rec = callOperator(t, h.b, http.MethodGet, PathOperatorChatRooms+"?login="+opLogin, "")
	var list ChatRoomsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(list.Rooms, func(r ChatRoom) bool { return r.ID == id })
	if i < 0 || !list.Rooms[i].Shared || !slices.ContainsFunc(list.Rooms[i].Members, func(m ChatMember) bool { return m.Name == "coder" && m.Instance == h.peer }) {
		t.Fatalf("room list %+v", list.Rooms)
	}
}

// A book that refuses after the server made the room deletes it again and
// drops the mark; a server answer of another owner is deleted too; an open
// that fails leaves the mark, and the reconcile deletes the room the server
// made anyway; a delete that fails leaves the mark for the reconcile.
func TestSharedPageRoomCreateRollsBack(t *testing.T) {
	h := newHubFix(t)
	peer := RoomInstance{Instance: h.peer, Agents: []string{"planner"}}

	// The book's write of the room fails (the mark's write before it did not).
	writes := 0
	h.b.book.writeFile = func(dir, path string, data []byte) error {
		writes++
		if writes == 2 {
			return errors.New("disk full")
		}
		return writeBookFile(dir, path, data)
	}
	rec := h.createShared(opLogin, "one", nil, peer)
	wantRefusal(t, "a book that fails", rec, http.StatusServiceUnavailable, ReasonRoomUnavailable)
	calls := h.admin.callList()
	if len(calls) != 2 || !strings.HasPrefix(calls[0], "open ") || !strings.HasPrefix(calls[1], "delete ") {
		t.Fatalf("calls %q", calls)
	}
	h.admin.mu.Lock()
	left := len(h.admin.rooms)
	h.admin.mu.Unlock()
	if left != 0 || len(h.pending()) != 0 || len(h.b.book.PageRooms()) != 0 {
		t.Fatalf("left: %d server rooms, pending %v, book %v", left, h.pending(), h.b.book.PageRooms())
	}
	h.b.book.writeFile = writeBookFile

	// Another server's room.
	h.admin.set(func(a *fakeRoomsAdmin) { a.otherOwner, a.calls = newPeerIdentity(t).ID(), nil })
	wantRefusal(t, "another owner", h.createShared(opLogin, "two", nil, peer), http.StatusServiceUnavailable, ReasonRoomUnavailable)
	if calls := h.admin.callList(); len(calls) != 2 || !strings.HasPrefix(calls[1], "delete ") || len(h.pending()) != 0 || len(h.b.book.PageRooms()) != 0 {
		t.Fatalf("another owner: calls %q pending %v", calls, h.pending())
	}

	// The open fails, but the server made the room: the mark stays.
	h.admin.set(func(a *fakeRoomsAdmin) {
		a.otherOwner, a.calls, a.failOpen, a.madeAnyway = "", nil, errors.New("timeout"), true
	})
	wantRefusal(t, "a failed open", h.createShared(opLogin, "three", nil, peer), http.StatusServiceUnavailable, ReasonRoomUnavailable)
	if len(h.pending()) != 1 || len(h.b.book.PageRooms()) != 0 {
		t.Fatalf("pending %v", h.pending())
	}
	h.admin.set(func(a *fakeRoomsAdmin) { a.failOpen, a.madeAnyway = nil, false })
	if err := h.b.reconcileSharedRooms(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.admin.mu.Lock()
	left = len(h.admin.rooms)
	h.admin.mu.Unlock()
	if left != 0 || len(h.pending()) != 0 {
		t.Fatalf("after the reconcile: %d rooms, pending %v", left, h.pending())
	}

	// The undo's delete fails: the mark stays until a reconcile deletes it.
	h.b.book.writeFile = func(dir, path string, data []byte) error {
		writes++
		if writes == 4 {
			return errors.New("disk full")
		}
		return writeBookFile(dir, path, data)
	}
	writes = 2
	h.admin.set(func(a *fakeRoomsAdmin) { a.failDelete = errors.New("socket gone") })
	wantRefusal(t, "an undo that fails", h.createShared(opLogin, "four", nil, peer), http.StatusServiceUnavailable, ReasonRoomUnavailable)
	h.b.book.writeFile = writeBookFile
	if len(h.pending()) != 1 {
		t.Fatalf("pending %v", h.pending())
	}
	if err := h.b.reconcileSharedRooms(context.Background()); err == nil || len(h.pending()) != 1 {
		t.Fatalf("a reconcile whose delete fails: %v, pending %v", err, h.pending())
	}
	h.admin.set(func(a *fakeRoomsAdmin) { a.failDelete = nil })
	if err := h.b.reconcileSharedRooms(context.Background()); err != nil || len(h.pending()) != 0 {
		t.Fatalf("reconcile: %v, pending %v", err, h.pending())
	}
	h.admin.mu.Lock()
	left = len(h.admin.rooms)
	h.admin.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d rooms left", left)
	}

	// Refusals of the book's checks ask nothing of the server.
	h.admin.set(func(a *fakeRoomsAdmin) { a.calls = nil })
	h.mustShared(t, "taken")
	h.admin.set(func(a *fakeRoomsAdmin) { a.calls = nil })
	for _, c := range []struct {
		what   string
		name   string
		people []string
		status int
		word   string
	}{
		{"a bad name", "Bad Name", nil, http.StatusBadRequest, ReasonRoomBadName},
		{"a taken name", "taken", nil, http.StatusConflict, ReasonRoomNameTaken},
		{"a configured name", "core", nil, http.StatusConflict, ReasonRoomNameTaken},
		{"a contact", "c1", []string{contactLogin}, http.StatusForbidden, ReasonRoomContactBarred},
		{"an unknown login", "c2", []string{"nobody@example.com"}, http.StatusBadRequest, ReasonRoomBadMember},
	} {
		wantRefusal(t, c.what, h.createShared(opLogin, c.name, c.people, peer), c.status, c.word)
	}
	if calls := h.admin.callList(); len(calls) != 0 || len(h.pending()) != 0 {
		t.Fatalf("refused makes reached the server: %q, pending %v", calls, h.pending())
	}
}

// A shared page room holds people only, operators only: a local agent is
// refused at the make and at an add, and so is a contact, even one
// remote.room_contacts lists.
func TestSharedPageRoomRefusesLocalAgent(t *testing.T) {
	h := newHubFix(t)
	peer := RoomInstance{Instance: h.peer, Agents: []string{"planner"}}
	rec := roomsPost(t, h.b, PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "x", Agents: []string{"scratch"}, Shared: []RoomInstance{peer}})
	wantRefusal(t, "a local agent at the make", rec, http.StatusBadRequest, ReasonRoomBadMember)
	if calls := h.admin.callList(); len(calls) != 0 {
		t.Fatalf("calls %q", calls)
	}
	cr, key := h.mustShared(t, "launch")
	add := func(agent, person string) *httptest.ResponseRecorder {
		return roomsPost(t, h.b, PathOperatorRoomsAdd, RoomMemberRequest{Login: opLogin, Room: cr.ID, Agent: agent, Person: person})
	}
	wantRefusal(t, "a local agent", add("scratch", ""), http.StatusBadRequest, ReasonRoomBadMember)
	wantRefusal(t, "the manager", add("assistant", ""), http.StatusBadRequest, ReasonRoomBadMember)
	wantRefusal(t, "a room contact", add("", contactLogin), http.StatusForbidden, ReasonRoomContactBarred)
	if h.b.rooms.May(rooms.Agent("scratch"), rooms.Read, key) || h.b.rooms.May(rooms.User(contactLogin), rooms.Read, key) {
		t.Fatal("a refused member is in the room")
	}
	// A book that holds one anyway (an older or edited file) does not
	// give it the room.
	h.b.book.mu.Lock()
	i := h.b.book.roomIndexLocked(key)
	now := h.b.book.now()
	h.b.book.rooms[i].Members = append(h.b.book.rooms[i].Members,
		bookMember{Party: rooms.Agent("scratch"), AddedAt: now}, bookMember{Party: rooms.User(contactLogin), AddedAt: now})
	h.b.book.mu.Unlock()
	if h.b.rooms.May(rooms.Agent("scratch"), rooms.Read, key) || h.b.rooms.May(rooms.User(contactLogin), rooms.Post, key) {
		t.Fatal("a book entry put an agent or a contact into a shared room")
	}
	if lines, _, _ := h.b.book.prune(); len(lines) != 2 {
		t.Fatalf("prune: %q", lines)
	}
}

// Member, leave and delete reach the server only for a room id the book
// holds as a shared page room: a room of the server the book does not hold
// (made by another admin, with this hub in it), a configured shared room, a
// local page room, this instance and the server as an added instance are
// all refused before any call.
func TestSharedPageRoomOnlyOwnIDs(t *testing.T) {
	sharedID := ""
	h := newHubFix(t, func(c *Config) {
		srv := c.Dispatch.Rooms.SharedServer
		sharedID = ids.Room(srv, "shared:ffeeddccbbaa99887766554433221100")
		c.Dispatch.Rooms.Named = append(c.Dispatch.Rooms.Named, rooms.Named{Name: "ops", Members: []string{"worker"}, Shared: &rooms.Shared{ID: sharedID}})
	})
	foreign := h.admin.put("someone else's", RoomsAdminMember{Instance: h.self}, RoomsAdminMember{Instance: h.peer, Agents: []string{"planner"}})
	local := h.create(t, opLogin, "local", nil, nil, false)
	cr, _ := h.mustShared(t, "mine")
	h.admin.set(func(a *fakeRoomsAdmin) { a.calls = nil })

	for _, c := range []struct {
		what, room string
		status     int
		word       string
	}{
		{"a server room not in the book", foreign, http.StatusNotFound, ReasonRoomNoRoom},
		{"a configured shared room", sharedID, http.StatusConflict, ReasonRoomConfig},
		{"a made-up id", ids.Room(h.srv, "shared:00000000000000000000000000000001"), http.StatusNotFound, ReasonRoomNoRoom},
		{"a local page room", local.ID, http.StatusBadRequest, ReasonRoomBadMember},
	} {
		wantRefusal(t, "add: "+c.what, roomsPost(t, h.b, PathOperatorRoomsAdd, RoomMemberRequest{Login: opLogin, Room: c.room, Instance: h.other, Agents: []string{"x"}}), c.status, c.word)
		wantRefusal(t, "remove: "+c.what, roomsPost(t, h.b, PathOperatorRoomsRemove, RoomMemberRequest{Login: opLogin, Room: c.room, Instance: h.peer}), c.status, c.word)
		if c.word != ReasonRoomBadMember {
			wantRefusal(t, "delete: "+c.what, roomsPost(t, h.b, PathOperatorRoomsDelete, RoomDeleteRequest{Login: opLogin, Room: c.room}), c.status, c.word)
		}
	}
	for _, inst := range []string{h.self, h.srv, "not-an-id"} {
		wantRefusal(t, "add "+inst, roomsPost(t, h.b, PathOperatorRoomsAdd, RoomMemberRequest{Login: opLogin, Room: cr.ID, Instance: inst}), http.StatusBadRequest, ReasonRoomBadMember)
	}
	wantRefusal(t, "an instance and an agent", roomsPost(t, h.b, PathOperatorRoomsAdd, RoomMemberRequest{Login: opLogin, Room: cr.ID, Instance: h.other, Agent: "scratch"}), http.StatusBadRequest, ReasonBadRequest)
	wantRefusal(t, "agents on a remove", roomsPost(t, h.b, PathOperatorRoomsRemove, RoomMemberRequest{Login: opLogin, Room: cr.ID, Instance: h.peer, Agents: []string{"planner"}}), http.StatusBadRequest, ReasonBadRequest)
	wantRefusal(t, "agents with a person", roomsPost(t, h.b, PathOperatorRoomsAdd, RoomMemberRequest{Login: opLogin, Room: cr.ID, Person: op2Login, Agents: []string{"planner"}}), http.StatusBadRequest, ReasonBadRequest)
	// A local page room's delete reaches no server.
	if rec := roomsPost(t, h.b, PathOperatorRoomsDelete, RoomDeleteRequest{Login: opLogin, Room: local.ID}); rec.Code != http.StatusNoContent {
		t.Fatalf("local delete: %d %s", rec.Code, rec.Body)
	}
	if calls := h.admin.callList(); len(calls) != 0 {
		t.Fatalf("calls reached the server: %q", calls)
	}
	if !h.admin.has(foreign) {
		t.Fatal("another admin's room was deleted")
	}

	// Its own room: set, take out, delete, each by the book's id.
	if rec := roomsPost(t, h.b, PathOperatorRoomsAdd, RoomMemberRequest{Login: opLogin, Room: cr.ID, Instance: h.other, Agents: []string{"tester"}}); rec.Code != http.StatusOK {
		t.Fatalf("add: %d %s", rec.Code, rec.Body)
	} else if v := decodeRoom(t, rec); !slices.ContainsFunc(v.Members, func(m ChatMember) bool {
		return m.Instance == h.other && m.Name == "tester" && m.InstanceName == "beta"
	}) {
		t.Fatalf("answer after the add: %+v", v.Members)
	}
	if rec := roomsPost(t, h.b, PathOperatorRoomsRemove, RoomMemberRequest{Login: opLogin, Room: cr.ID, Instance: h.peer}); rec.Code != http.StatusOK {
		t.Fatalf("remove: %d %s", rec.Code, rec.Body)
	}
	wantRefusal(t, "remove twice", roomsPost(t, h.b, PathOperatorRoomsRemove, RoomMemberRequest{Login: opLogin, Room: cr.ID, Instance: h.peer}), http.StatusConflict, ReasonRoomNotMember)
	if rec := roomsPost(t, h.b, PathOperatorRoomsDelete, RoomDeleteRequest{Login: opLogin, Room: cr.ID}); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	want := []string{"member " + cr.ID + " " + h.other + " tester", "leave " + cr.ID + " " + h.peer, "delete " + cr.ID}
	if calls := h.admin.callList(); !slices.Equal(calls, want) {
		t.Fatalf("calls %q, want %q", calls, want)
	}
	log := h.audit.String()
	for _, s := range []string{"set instance " + h.other, "took instance " + h.peer, "deleted shared page room mine"} {
		if !strings.Contains(log, s) {
			t.Fatalf("audit lacks %q: %s", s, log)
		}
	}
}

// A shared page room whose server room is gone (deleted with lever chat
// admin) can still be deleted: not found counts as done. A delete the
// server fails changes nothing in the book.
func TestSharedPageRoomDeleteOrphan(t *testing.T) {
	h := newHubFix(t)
	cr, key := h.mustShared(t, "gone")
	h.admin.set(func(a *fakeRoomsAdmin) { a.failDelete = errors.New("socket gone") })
	wantRefusal(t, "a failed delete", roomsPost(t, h.b, PathOperatorRoomsDelete, RoomDeleteRequest{Login: opLogin, Room: cr.ID}), http.StatusServiceUnavailable, ReasonRoomUnavailable)
	if _, ok := h.b.book.room(key); !ok {
		t.Fatal("a failed server delete changed the book")
	}
	h.admin.set(func(a *fakeRoomsAdmin) {
		a.failDelete = nil
		delete(a.rooms, cr.ID)
		a.sync()
	})
	if rec := roomsPost(t, h.b, PathOperatorRoomsDelete, RoomDeleteRequest{Login: opLogin, Room: cr.ID}); rec.Code != http.StatusNoContent {
		t.Fatalf("delete an orphan: %d %s", rec.Code, rec.Body)
	}
	if _, ok := h.b.book.room(key); ok {
		t.Fatal("the orphan is still in the book")
	}
}

// Only an operator reaches a shared room route, the instances included; a
// contact, an unknown login and none get 403 and no call. An instance that
// is not a hub answers no-rooms-admin.
func TestSharedPageRoomNeedsOperator(t *testing.T) {
	h := newHubFix(t)
	cr, _ := h.mustShared(t, "launch")
	h.admin.set(func(a *fakeRoomsAdmin) { a.calls = nil })
	for _, login := range []string{contactLogin, "", "nobody@example.com"} {
		wantRefusal(t, "create as "+login, h.createShared(login, "x", nil, RoomInstance{Instance: h.peer}), http.StatusForbidden, ReasonRoomNotAllowed)
		wantRefusal(t, "add as "+login, roomsPost(t, h.b, PathOperatorRoomsAdd, RoomMemberRequest{Login: login, Room: cr.ID, Instance: h.other}), http.StatusForbidden, ReasonRoomNotAllowed)
		wantRefusal(t, "remove as "+login, roomsPost(t, h.b, PathOperatorRoomsRemove, RoomMemberRequest{Login: login, Room: cr.ID, Instance: h.peer}), http.StatusForbidden, ReasonRoomNotAllowed)
		wantRefusal(t, "delete as "+login, roomsPost(t, h.b, PathOperatorRoomsDelete, RoomDeleteRequest{Login: login, Room: cr.ID}), http.StatusForbidden, ReasonRoomNotAllowed)
		wantRefusal(t, "instances as "+login, callOperator(t, h.b, http.MethodGet, PathOperatorRoomsInstances+"?login="+login, ""), http.StatusForbidden, ReasonRoomNotAllowed)
	}
	rec := httptest.NewRecorder()
	h.b.JailHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, PathOperatorRoomsInstances+"?login="+opLogin, nil))
	if rec.Code < 400 {
		t.Fatalf("instances on the agents' listener: %d", rec.Code)
	}
	if calls := h.admin.callList(); len(calls) != 0 {
		t.Fatalf("calls %q", calls)
	}
	// Not a hub.
	f, _ := bookBroker(t)
	wantRefusal(t, "create on a non-hub", roomsPost(t, f.b, PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "x", Shared: []RoomInstance{{Instance: h.peer}}}), http.StatusConflict, ReasonRoomNoAdmin)
	wantRefusal(t, "instances on a non-hub", callOperator(t, f.b, http.MethodGet, PathOperatorRoomsInstances+"?login="+opLogin, ""), http.StatusConflict, ReasonRoomNoAdmin)
}

// The shape bounds hold at the make and at every member change: at most
// 8 instances (the hub included) of 8 agents each, names that are agent
// names, no instance twice.
func TestSharedPageRoomMemberBounds(t *testing.T) {
	h := newHubFix(t)
	nine := []string{"a1", "a2", "a3", "a4", "a5", "a6", "a7", "a8", "a9"}
	var many []RoomInstance
	for range maxSharedPageMembers {
		many = append(many, RoomInstance{Instance: newPeerIdentity(t).ID()})
	}
	wantRefusal(t, "8 other instances", h.createShared(opLogin, "x", nil, many...), http.StatusConflict, ReasonRoomTooManyMembers)
	wantRefusal(t, "9 agents", h.createShared(opLogin, "x", nil, RoomInstance{Instance: h.peer, Agents: nine}), http.StatusConflict, ReasonRoomTooManyMembers)
	wantRefusal(t, "a bad agent name", h.createShared(opLogin, "x", nil, RoomInstance{Instance: h.peer, Agents: []string{"Bad Name"}}), http.StatusBadRequest, ReasonRoomBadMember)
	wantRefusal(t, "an agent twice", h.createShared(opLogin, "x", nil, RoomInstance{Instance: h.peer, Agents: []string{"a", "a"}}), http.StatusBadRequest, ReasonRoomBadMember)
	wantRefusal(t, "an instance twice", h.createShared(opLogin, "x", nil, RoomInstance{Instance: h.peer}, RoomInstance{Instance: h.peer}), http.StatusBadRequest, ReasonRoomBadMember)
	wantRefusal(t, "this instance", h.createShared(opLogin, "x", nil, RoomInstance{Instance: h.self}), http.StatusBadRequest, ReasonRoomBadMember)
	wantRefusal(t, "the server", h.createShared(opLogin, "x", nil, RoomInstance{Instance: h.srv}), http.StatusBadRequest, ReasonRoomBadMember)
	if calls := h.admin.callList(); len(calls) != 0 {
		t.Fatalf("calls %q", calls)
	}
	rec := h.createShared(opLogin, "full", nil, many[:maxSharedPageMembers-1]...)
	if rec.Code != http.StatusCreated {
		t.Fatalf("7 other instances: %d %s", rec.Code, rec.Body)
	}
	cr := decodeRoom(t, rec)
	add := func(inst string, agents []string) *httptest.ResponseRecorder {
		return roomsPost(t, h.b, PathOperatorRoomsAdd, RoomMemberRequest{Login: opLogin, Room: cr.ID, Instance: inst, Agents: agents})
	}
	wantRefusal(t, "a 9th instance", add(h.peer, nil), http.StatusConflict, ReasonRoomTooManyMembers)
	wantRefusal(t, "9 agents on an add", add(many[0].Instance, nine), http.StatusConflict, ReasonRoomTooManyMembers)
	if rec := add(many[0].Instance, nine[:8]); rec.Code != http.StatusOK {
		t.Fatalf("8 agents of a member: %d %s", rec.Code, rec.Body)
	}
	// The bound is the server's room as it is now: a room another admin
	// filled past it takes no new instance.
	h.admin.set(func(a *fakeRoomsAdmin) {
		a.rooms[cr.ID].members = a.rooms[cr.ID].members[:2]
		a.sync()
	})
	if rec := add(h.peer, []string{"planner"}); rec.Code != http.StatusOK {
		t.Fatalf("an add under the bound: %d %s", rec.Code, rec.Body)
	}
}

// The reconcile deletes only a room of the directory whose name holds a
// pending mark's tag and whose id the book does not hold, then drops the
// mark; a directory that cannot be read keeps it. The mark is in the book
// file.
func TestSharedPageRoomReconcile(t *testing.T) {
	h := newHubFix(t)
	cr, _ := h.mustShared(t, "kept")
	tag, rf := h.b.book.addPending()
	if rf != nil {
		t.Fatal(rf)
	}
	leaked := h.admin.put(serverRoomName(tag, "leaked"), RoomsAdminMember{Instance: h.self})
	other := h.admin.put("an admin's room", RoomsAdminMember{Instance: h.self})
	// A room the book holds under the tag's name stays.
	h.admin.set(func(a *fakeRoomsAdmin) { a.rooms[cr.ID].name = serverRoomName(tag, "kept"); a.sync() })
	raw, err := os.ReadFile(filepath.Join(h.dir, bookFileName))
	if err != nil || !strings.Contains(string(raw), `"pending":{"tag":"`+tag+`"`) {
		t.Fatalf("book file: %s %v", raw, err)
	}
	h.chat.setFail(errors.New("down"))
	if err := h.b.reconcileSharedRooms(context.Background()); err == nil || len(h.pending()) != 1 {
		t.Fatalf("an unread directory: %v, pending %v", err, h.pending())
	}
	h.chat.setFail(nil)
	h.admin.set(func(a *fakeRoomsAdmin) { a.calls = nil })
	if err := h.b.reconcileSharedRooms(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls := h.admin.callList(); !slices.Equal(calls, []string{"delete " + leaked}) {
		t.Fatalf("calls %q", calls)
	}
	if h.admin.has(leaked) || !h.admin.has(other) || !h.admin.has(cr.ID) || len(h.pending()) != 0 {
		t.Fatalf("after: leaked %v other %v kept %v pending %v", h.admin.has(leaked), h.admin.has(other), h.admin.has(cr.ID), h.pending())
	}
	if !strings.Contains(h.audit.String(), "made and never recorded") {
		t.Fatalf("audit: %s", h.audit.String())
	}
	// Nothing pending: no call at all.
	h.admin.set(func(a *fakeRoomsAdmin) { a.calls = nil })
	before := h.chat.directoryCalls()
	if err := h.b.reconcileSharedRooms(context.Background()); err != nil || h.chat.directoryCalls() != before || len(h.admin.callList()) != 0 {
		t.Fatal("a reconcile with no mark asked the server")
	}

	// The book file refuses a malformed tag, a tag twice, and too many marks.
	line := func(tag string) string { return `{"pending":{"tag":"` + tag + `","at":"2026-12-01T00:00:00Z"}}` + "\n" }
	for what, body := range map[string]string{
		"malformed": line("XYZ"),
		"twice":     line("0123456789abcdef") + line("0123456789abcdef"),
		"too many":  manyPending(maxPending+1, line),
		"two kinds": `{"pending":{"tag":"0123456789abcdef","at":"2026-12-01T00:00:00Z"},"synced":"2026-12-01T00:00:00Z"}` + "\n",
	} {
		p := filepath.Join(t.TempDir(), bookFileName)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, _, _, err := readBookAll(p); err == nil {
			t.Errorf("%s: read", what)
		}
	}
}

func manyPending(n int, line func(string) string) string {
	var s string
	for i := range n {
		s += line(fmt.Sprintf("%016x", i))
	}
	return s
}

// A person's whole-room post in a shared page room is signed by this
// instance, from user:<instance>/<login>, with no tier, and addressed to
// the other instances' agents the room names.
func TestSharedPagePersonPostIsSignedAndAddressed(t *testing.T) {
	h := newHubFix(t)
	_, key := h.mustShared(t, "launch")
	if _, err := h.b.sharedDirectory(context.Background()); err != nil {
		t.Fatal(err)
	}
	res, ref := h.b.postRoom(context.Background(), rooms.User(opLogin), key, "ship the page first", "k1", postOpts{wholeRoom: true})
	settle(h.b)
	if ref != nil {
		t.Fatalf("refused: %+v", ref)
	}
	var m msgstore.Message
	for _, got := range h.chat.all(t, h.b.roomID(key)) {
		if got.ID == res.Msg.ID {
			m = got
		}
	}
	pl := "agent:" + ids.Agent(h.peer, "planner")
	if m.ID == "" || m.Tier != "" || m.From != "user:"+ids.Person(h.self, opLogin) || !slices.Equal(m.To, []string{pl}) || m.States[pl] != msgstore.StatePending {
		t.Fatalf("stored %+v", m)
	}
	if !identity.VerifyMessage(testID.PublicKey(), identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text}, m.Sig) {
		t.Fatal("this instance did not sign it")
	}
	// A contact cannot post or read there.
	if _, ref := h.b.postRoom(context.Background(), rooms.User(contactLogin), key, "hi", "k2", postOpts{}); ref == nil {
		t.Fatal("a contact posted in a shared page room")
	}
	if h.b.rooms.May(rooms.User(contactLogin), rooms.Read, key) {
		t.Fatal("a contact reads a shared page room")
	}
}

// The instances answer: the server's instances but this one and the
// server, each once, sorted by id, with the name made safe, the fingerprint
// without spaces, pinned only when chat.instances pins that fingerprint,
// and the agents the directory lists for it.
func TestRoomsInstancesAnswer(t *testing.T) {
	h := newHubFix(t)
	h.mustShared(t, "launch")
	spaced := "0011 2233 4455 6677 8899 AABB CCDD EEFF"
	hostile := "evil‮​name\x1b[31m\x07" + strings.Repeat("x", 200)
	third := newPeerIdentity(t).ID()
	h.admin.set(func(a *fakeRoomsAdmin) {
		a.instances = []RoomsAdminInstance{
			{ID: h.self, Name: "hub", Fingerprint: strings.Repeat("1", 32)},
			{ID: h.srv, Name: "server", Fingerprint: strings.Repeat("2", 32)},
			{ID: h.peer, Name: "acme", Fingerprint: spaced},
			{ID: h.other, Name: hostile, Fingerprint: strings.Repeat("3", 32)},
			{ID: third, Name: "gamma", Fingerprint: "not hex"},
			{ID: h.peer, Name: "acme again", Fingerprint: strings.Repeat("4", 32)},
			{ID: "nope", Name: "bad id"},
		}
	})
	rec := callOperator(t, h.b, http.MethodGet, PathOperatorRoomsInstances+"?login="+opLogin, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var out RoomInstancesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	byID := map[string]RoomInstanceView{}
	for _, in := range out.Instances {
		byID[in.ID] = in
	}
	if len(out.Instances) != 3 || !slices.IsSortedFunc(out.Instances, func(a, c RoomInstanceView) int { return strings.Compare(a.ID, c.ID) }) {
		t.Fatalf("instances %+v", out.Instances)
	}
	if p := byID[h.peer]; !p.Pinned || p.Fingerprint != peerFingerprint || p.Name != "acme" || !slices.Equal(p.Agents, []string{"planner"}) {
		t.Fatalf("peer %+v", p)
	}
	o := byID[h.other]
	if o.Pinned || len([]rune(o.Name)) > maxInstanceName || strings.ContainsAny(o.Name, "‮​\x1b\x07") || o.Agents == nil {
		t.Fatalf("other %+v", o)
	}
	if g := byID[third]; g.Pinned || g.Fingerprint != "" {
		t.Fatalf("third %+v", g)
	}
}

// storedPost is the message id as the fake server stored it in room key.
func (h *hubFix) storedPost(t *testing.T, key, id string) msgstore.Message {
	t.Helper()
	for _, got := range h.chat.all(t, h.b.roomID(key)) {
		if got.ID == id {
			return got
		}
	}
	t.Fatalf("message %s not stored", id)
	return msgstore.Message{}
}

// A shared page room's post addresses only what this hub set there: an
// agent or an instance the server alone added (another admin, or a server
// that lies in its directory) is neither addressed by a whole-room post nor
// named by @agent@instance, and the book records the hub's own changes.
func TestSharedPagePostAddressesOnlyWhatTheHubSet(t *testing.T) {
	h := newHubFix(t)
	cr, key := h.mustShared(t, "launch")
	h.admin.set(func(a *fakeRoomsAdmin) {
		ms := a.rooms[cr.ID].members
		ms[1].Agents = append(ms[1].Agents, "manager")
		a.rooms[cr.ID].members = append(ms, RoomsAdminMember{Instance: h.other, Agents: []string{"tester"}})
		a.sync()
	})
	h.b.shared.refresh()
	if _, err := h.b.sharedDirectory(context.Background()); err != nil {
		t.Fatal(err)
	}
	res, ref := h.b.postRoom(context.Background(), rooms.User(opLogin), key, "status please", "k1", postOpts{wholeRoom: true})
	settle(h.b)
	if ref != nil {
		t.Fatalf("refused: %+v", ref)
	}
	pl := "agent:" + ids.Agent(h.peer, "planner")
	if m := h.storedPost(t, key, res.Msg.ID); !slices.Equal(m.To, []string{pl}) {
		t.Fatalf("addressed %v, want only %s", m.To, pl)
	}
	for i, text := range []string{"@manager@acme status", "@tester@beta status"} {
		if _, ref := h.b.postRoom(context.Background(), rooms.User(opLogin), key, text, fmt.Sprintf("k-%d", i), postOpts{wholeRoom: true}); ref == nil || ref.word != ReasonChatUnknownMention {
			t.Fatalf("%q: %+v", text, ref)
		}
	}
	// The hub's own add is recorded and then addressed.
	if rec := roomsPost(t, h.b, PathOperatorRoomsAdd, RoomMemberRequest{Login: opLogin, Room: cr.ID, Instance: h.other, Agents: []string{"tester"}}); rec.Code != http.StatusOK {
		t.Fatalf("add: %d %s", rec.Code, rec.Body)
	}
	if _, err := h.b.sharedDirectory(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, _ := h.b.sharedRecipients(cr.ID)
	slices.Sort(got)
	want := []string{pl, "agent:" + ids.Agent(h.other, "tester")}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("recipients %v, want %v", got, want)
	}
	// The record is in the book file and read back.
	rs, _, _, _, err := readBookAll(filepath.Join(h.dir, bookFileName))
	if err != nil || len(rs) != 1 || len(rs[0].Instances) != 2 {
		t.Fatalf("book %+v %v", rs, err)
	}
	// A room the book does not hold (configured, or a hub room) is
	// addressed by the directory, as before.
	h.b.book.mu.Lock()
	h.b.book.rooms[0].SharedID = ids.Room(h.srv, "shared:00000000000000000000000000000abc")
	h.b.book.mu.Unlock()
	if got, _ = h.b.sharedRecipients(cr.ID); len(got) != 3 {
		t.Fatalf("a room the book does not hold: %v", got)
	}
}

// A removed member is dropped at once, before the feed reads the directory
// again; and a post the server refuses as forbidden (a stale directory: the
// server's admin took a member out) reads the directory again and is posted
// once more with the addressees it gives now.
func TestSharedPageStaleDirectory(t *testing.T) {
	h := newHubFix(t)
	cr, key := h.mustShared(t, "launch")
	add := func() {
		t.Helper()
		if rec := roomsPost(t, h.b, PathOperatorRoomsAdd, RoomMemberRequest{Login: opLogin, Room: cr.ID, Instance: h.other, Agents: []string{"tester"}}); rec.Code != http.StatusOK {
			t.Fatalf("add: %d %s", rec.Code, rec.Body)
		}
		if _, err := h.b.sharedDirectory(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	add()
	pl, te := "agent:"+ids.Agent(h.peer, "planner"), "agent:"+ids.Agent(h.other, "tester")
	// The hub takes other out: the cached directory still lists it.
	if rec := roomsPost(t, h.b, PathOperatorRoomsRemove, RoomMemberRequest{Login: opLogin, Room: cr.ID, Instance: h.other}); rec.Code != http.StatusOK {
		t.Fatalf("remove: %d %s", rec.Code, rec.Body)
	}
	if got, _ := h.b.sharedRecipients(cr.ID); !slices.Equal(got, []string{pl}) {
		t.Fatalf("after the hub's remove: %v", got)
	}
	// Put other back, then the server's admin takes it out behind the
	// hub's back: the cache is stale.
	add()
	h.admin.set(func(a *fakeRoomsAdmin) {
		a.rooms[cr.ID].members = slices.DeleteFunc(a.rooms[cr.ID].members, func(m RoomsAdminMember) bool { return m.Instance == h.other })
		a.sync()
	})
	if got, _ := h.b.sharedRecipients(cr.ID); len(got) != 2 || !slices.Contains(got, te) {
		t.Fatalf("the stale cache: %v", got)
	}
	// The server refuses an addressee its room does not hold.
	refused := 0
	h.chat.mu.Lock()
	h.chat.postCheck = func(m msgstore.Message) error {
		h.chat.mu.Lock()
		defer h.chat.mu.Unlock()
		for _, to := range m.To {
			p, ok := ids.ParseParty(to)
			if !ok || p.Instance == h.self {
				continue
			}
			in := false
			for _, sr := range h.chat.dir {
				if sr.ID == cr.ID && slices.ContainsFunc(sr.Members, func(sm chatclient.SharedMember) bool {
					return sm.Instance == p.Instance && slices.Contains(sm.Agents, p.Name)
				}) {
					in = true
				}
			}
			if !in {
				refused++
				return &chatclient.Error{Status: http.StatusForbidden, Word: "forbidden"}
			}
		}
		return nil
	}
	h.chat.mu.Unlock()
	before := h.chat.directoryCalls()
	res, ref := h.b.postRoom(context.Background(), rooms.User(opLogin), key, "status please", "k1", postOpts{wholeRoom: true})
	settle(h.b)
	if ref != nil {
		t.Fatalf("refused: %+v", ref)
	}
	m := h.storedPost(t, key, res.Msg.ID)
	if !slices.Equal(m.To, []string{pl}) || refused != 1 || h.chat.directoryCalls() != before+1 {
		t.Fatalf("to %v, refused %d, directory reads %d", m.To, refused, h.chat.directoryCalls()-before)
	}
	if !identity.VerifyMessage(testID.PublicKey(), identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text}, m.Sig) {
		t.Fatal("the second post is not signed over its addressees")
	}
	// A server that refuses again: one retry only, then the post fails.
	refused = 0
	h.chat.mu.Lock()
	h.chat.postCheck = func(msgstore.Message) error {
		refused++
		return &chatclient.Error{Status: http.StatusForbidden, Word: "forbidden"}
	}
	h.chat.mu.Unlock()
	if _, ref := h.b.postRoom(context.Background(), rooms.User(opLogin), key, "again", "k2", postOpts{wholeRoom: true}); ref == nil || refused != 2 {
		t.Fatalf("refused %d times, answer %+v", refused, ref)
	}
}
