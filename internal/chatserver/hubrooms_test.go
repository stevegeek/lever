package chatserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
)

// fakeInstance is a valid instance id that no identity holds.
func fakeInstance(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012x", n) }

// agentsN is n distinct agent names.
func agentsN(n int) []string {
	out := []string{}
	for i := range n {
		out = append(out, fmt.Sprintf("a%d", i))
	}
	return out
}

func testBook(t *testing.T) *sharedBook {
	t.Helper()
	b, err := openSharedBook(t.TempDir(), newIdentity(t).ID(), func() time.Time { return t0 })
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A room is opened with all its members in one save, or not at all.
func TestSharedRoomOpenIsAtomic(t *testing.T) {
	b := testBook(t)
	hub, other := fakeInstance(1), fakeInstance(2)
	members := []SharedMember{{Instance: hub}, {Instance: other, Agents: []string{"coder"}}}
	good := b.path
	b.path = filepath.Join(t.TempDir(), "missing", sharedFile)
	if _, err := b.open("ops", hub, members); err == nil {
		t.Fatal("a save that failed made a room")
	}
	if len(b.list()) != 0 {
		t.Fatalf("a failed save left %d rooms", len(b.list()))
	}
	b.path = good
	r, err := b.open("ops", hub, members)
	if err != nil {
		t.Fatal(err)
	}
	if r.Hub != hub || len(r.Members) != 2 || r.Members[0].Agents == nil || r.Members[1].Agents[0] != "coder" {
		t.Fatalf("the room as made: %+v", r)
	}
	if o, _ := ids.RoomOwner(r.ID); o != b.server {
		t.Fatalf("the room's owner %s", o)
	}
	// What was saved is what a restarted server reads.
	b2, err := openSharedBook(filepath.Dir(good), b.server, b.now)
	if err != nil || len(b2.list()) != 1 || b2.list()[0].Hub != hub || len(b2.list()[0].Members) != 2 {
		t.Fatalf("reopen: %+v %v", b2, err)
	}

	// On the server: a bad member leaves no room.
	x := startShared(t)
	before := len(x.f.srv.SharedRooms())
	if _, err := x.f.srv.OpenSharedRoom("ops", x.a.ID(), []SharedMember{{Instance: x.a.ID()}, {Instance: newIdentity(t).ID()}}); err == nil {
		t.Fatal("an unserved member was accepted")
	}
	if len(x.f.srv.SharedRooms()) != before {
		t.Fatal("a refused open left a room")
	}
}

func TestSharedRoomOpenRefusals(t *testing.T) {
	x := startShared(t)
	srv := x.f.srv
	a, b := x.a.ID(), x.b.ID()
	cases := []struct {
		name    string
		hub     string
		members []SharedMember
		want    error
	}{
		{"no hub member", a, []SharedMember{{Instance: b}}, ErrBadRoom},
		{"a hub not named at all", "", []SharedMember{{Instance: a}}, ErrBadRoom},
		{"an unserved member", a, []SharedMember{{Instance: a}, {Instance: newIdentity(t).ID()}}, ErrNotServed},
		{"the server's own id", a, []SharedMember{{Instance: a}, {Instance: srv.serverID}}, ErrNotServed},
		{"a duplicate", a, []SharedMember{{Instance: a}, {Instance: b}, {Instance: b, Agents: []string{"coder"}}}, ErrBadRoom},
		{"a bad agent", a, []SharedMember{{Instance: a}, {Instance: b, Agents: []string{"Bad Name"}}}, ErrBadRoom},
		{"nine agents", a, []SharedMember{{Instance: a}, {Instance: b, Agents: agentsN(MaxHubAgents + 1)}}, ErrBadRoom},
	}
	for _, tc := range cases {
		if _, err := srv.OpenSharedRoom("ops", tc.hub, tc.members); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
		}
	}
	if _, err := srv.OpenSharedRoom("bad\x00name", a, []SharedMember{{Instance: a}}); !errors.Is(err, ErrBadRoom) {
		t.Errorf("a bad name: %v", err)
	}
	if _, err := srv.OpenSharedRoom(strings.Repeat("n", MaxSharedNameLen+1), a, []SharedMember{{Instance: a}}); !errors.Is(err, ErrBadRoom) {
		t.Errorf("a long name: %v", err)
	}
	if _, err := srv.OpenSharedRoom("ops", a, nil); !errors.Is(err, ErrBadRoom) {
		t.Errorf("no members: %v", err)
	}
	if len(srv.SharedRooms()) != 1 {
		t.Fatalf("a refusal made a room: %d", len(srv.SharedRooms()))
	}

	// Nine members (the book checks the shape; every member served or not).
	bk := testBook(t)
	nine := []SharedMember{}
	for i := range MaxHubMembers + 1 {
		nine = append(nine, SharedMember{Instance: fakeInstance(i + 1)})
	}
	if _, err := bk.open("ops", fakeInstance(1), nine); !errors.Is(err, ErrBadRoom) {
		t.Errorf("nine members: %v", err)
	}
	// The shape holds on a later add as well: a ninth member, a ninth agent.
	r, err := bk.open("ops", fakeInstance(1), nine[:MaxHubMembers])
	if err != nil {
		t.Fatal(err)
	}
	if err := bk.setMember(r.ID, fakeInstance(99), nil); !errors.Is(err, ErrMemberLimit) {
		t.Errorf("a ninth member added: %v", err)
	}
	if err := bk.setMember(r.ID, fakeInstance(2), agentsN(MaxHubAgents+1)); !errors.Is(err, ErrBadRoom) {
		t.Errorf("a ninth agent added: %v", err)
	}
	if err := bk.setMember(r.ID, fakeInstance(2), agentsN(MaxHubAgents)); err != nil {
		t.Errorf("eight agents: %v", err)
	}
	// A room made with `lever chat admin` keeps the larger shape.
	c, err := bk.create("wide")
	if err != nil {
		t.Fatal(err)
	}
	if err := bk.setMember(c.ID, fakeInstance(2), agentsN(MaxMemberAgents)); err != nil {
		t.Errorf("an admin room with %d agents: %v", MaxMemberAgents, err)
	}
	// A hand-edited file with a hub room past the shape is refused.
	bad := bk.list()
	bad[0].Members = append(bad[0].Members, SharedMember{Instance: fakeInstance(99), Agents: []string{}})
	bk.rooms = bad
	if err := bk.saveLocked(); err != nil {
		t.Fatal(err)
	}
	if _, err := openSharedBook(filepath.Dir(bk.path), bk.server, bk.now); err == nil {
		t.Fatal("a hub room of nine members was read")
	}
}

// The book's budget: member entries and agent names over all rooms.
func TestSharedBookBudget(t *testing.T) {
	b := testBook(t)
	n := 0
	for len(b.list())*MaxRoomMembers < MaxBookMembers {
		r, err := b.create("r")
		if err != nil {
			t.Fatal(err)
		}
		for range MaxRoomMembers {
			n++
			if err := b.setMember(r.ID, fakeInstance(n), nil); err != nil {
				t.Fatalf("member %d: %v", n, err)
			}
		}
	}
	r, err := b.create("one more")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.setMember(r.ID, fakeInstance(n+1), nil); !errors.Is(err, ErrBookFull) {
		t.Fatalf("the %dth member: %v", MaxBookMembers+1, err)
	}
	if _, err := b.open("hub", fakeInstance(1), []SharedMember{{Instance: fakeInstance(1)}}); !errors.Is(err, ErrBookFull) {
		t.Fatalf("an open past the budget: %v", err)
	}
	if len(b.list()) != MaxBookMembers/MaxRoomMembers+1 {
		t.Fatalf("a refusal changed the book: %d rooms", len(b.list()))
	}

	a := testBook(t)
	for i := range MaxBookAgents / MaxMemberAgents {
		r, err := a.create("r")
		if err != nil {
			t.Fatal(err)
		}
		if err := a.setMember(r.ID, fakeInstance(i+1), agentsN(MaxMemberAgents)); err != nil {
			t.Fatal(err)
		}
	}
	r, err = a.create("one more")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.setMember(r.ID, fakeInstance(1), []string{"x"}); !errors.Is(err, ErrBookFull) {
		t.Fatalf("the %dth agent: %v", MaxBookAgents+1, err)
	}
	if err := a.setMember(r.ID, fakeInstance(1), nil); err != nil {
		t.Fatalf("a member with no agent fits: %v", err)
	}

	// A file past the budget refuses to load.
	rooms := a.list()
	rooms[len(rooms)-1].Members[0].Agents = []string{"x"}
	a.rooms = rooms
	if err := a.saveLocked(); err != nil {
		t.Fatal(err)
	}
	if _, err := openSharedBook(filepath.Dir(a.path), a.server, a.now); err == nil || !strings.Contains(err.Error(), "agents in all") {
		t.Fatalf("a file past the budget: %v", err)
	}
}

// A full book, with one instance in every room and every name as long as
// it may be: the directory answer is under MaxResponse and the book file
// under the 4 MiB it is read with.
func TestDirectoryFitsMaxResponse(t *testing.T) {
	b := testBook(t)
	me := fakeInstance(1)
	perRoom := MaxBookMembers / MaxSharedRooms
	agents := MaxBookAgents / MaxBookMembers
	longAgents := func(k int) []string {
		out := []string{}
		for i := range k {
			out = append(out, fmt.Sprintf("%d", i)+strings.Repeat("a", 62))
		}
		return out
	}
	// A quote is escaped: two bytes for one.
	roomName := strings.Repeat(`"`, MaxSharedNameLen)
	keys, names := map[string][]byte{}, map[string]string{}
	inst := 1
	for range MaxSharedRooms {
		ms := []SharedMember{{Instance: me, Agents: longAgents(agents)}}
		for range perRoom - 1 {
			inst++
			ms = append(ms, SharedMember{Instance: fakeInstance(inst), Agents: longAgents(agents)})
		}
		if _, err := b.open(roomName, me, ms); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= inst; i++ {
		keys[fakeInstance(i)] = make([]byte, 32)
		// Four bytes a character, the most a card's name holds.
		names[fakeInstance(i)] = strings.Repeat("\U0001F600", identity.MaxName)
	}
	if err := b.setMember(b.list()[0].ID, fakeInstance(999), nil); !errors.Is(err, ErrBookFull) {
		t.Fatalf("the book is not full: %v", err)
	}
	rec := httptest.NewRecorder()
	writeJSON(rec, directoryOf(b.roomsOf(me), keys, names))
	if n := rec.Body.Len(); n >= MaxResponse {
		t.Fatalf("the directory is %d bytes, over %d", n, MaxResponse)
	} else {
		t.Logf("directory: %d bytes", n)
	}
	raw, err := os.ReadFile(b.path)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) >= 4<<20 {
		t.Fatalf("the book file is %d bytes", len(raw))
	}
	t.Logf("book file: %d bytes", len(raw))
}

// sharedServer is a central server with a shared room of A and B, a shared
// store of store bytes, and no transport serving: the handler is called
// directly.
type sharedServer struct {
	*sharedFix
	cfg Config
}

func listenShared(t *testing.T, store int64) *sharedServer {
	t.Helper()
	srvID, a, b := newIdentity(t), newIdentity(t), newIdentity(t)
	cfg := Config{StateDir: shortDir(t), Listen: "127.0.0.1:0", Server: srvID, Pins: []identity.Pin{a.Pin(), b.Pin()}, SharedStore: store}
	srv, err := Listen(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	x := &sharedServer{sharedFix: &sharedFix{f: &centralFixture{srv: srv, self: srvID, dir: cfg.StateDir}, a: a, b: b,
		wa: &Caller{Instance: a.ID(), Key: a.PublicKey()}, wb: &Caller{Instance: b.ID(), Key: b.PublicKey()}}, cfg: cfg}
	x.open(t)
	return x
}

// open makes a new room of A (the hub, planner) and B (coder).
func (x *sharedServer) open(t *testing.T) {
	t.Helper()
	r, err := x.f.srv.OpenSharedRoom("ops", x.a.ID(), []SharedMember{{Instance: x.a.ID(), Agents: []string{"planner"}}, {Instance: x.b.ID(), Agents: []string{"coder"}}})
	if err != nil {
		t.Fatal(err)
	}
	x.room = r.ID
}

func (x *sharedServer) post(t *testing.T, n int) int {
	t.Helper()
	planner := agentOf(x.a, "planner")
	return do(t, x.f.srv, x.wa, "POST", postPath(x.room), x.msg(x.a, n, planner, nil, nil)).code
}

func TestDeleteSharedRoomDeletesMessages(t *testing.T) {
	x := listenShared(t, 4096)
	srv := x.f.srv
	full := false
	n := 0
	for n < 200 && !full {
		n++
		switch c := x.post(t, n); c {
		case http.StatusOK:
		case http.StatusInsufficientStorage:
			full = true
		default:
			t.Fatalf("post %d: %d", n, c)
		}
	}
	if !full {
		t.Fatal("the shared store never filled")
	}
	rooms, bytes, err := srv.sharedT.store.Usage()
	if err != nil || rooms != 1 || bytes == 0 {
		t.Fatalf("usage %d %d %v", rooms, bytes, err)
	}
	if err := srv.DeleteSharedRoom(x.room); err != nil {
		t.Fatal(err)
	}
	if has, _ := srv.sharedT.store.HasRoom(x.room); has {
		t.Fatal("the deleted room's messages stay")
	}
	if rooms, bytes, _ := srv.sharedT.store.Usage(); rooms != 0 || bytes != 0 {
		t.Fatalf("usage after the delete: %d %d", rooms, bytes)
	}
	if err := srv.DeleteSharedRoom(x.room); !errors.Is(err, ErrNoRoom) {
		t.Fatalf("deleting twice: %v", err)
	}
	// The store has room again at once.
	x.open(t)
	if c := x.post(t, n+1); c != http.StatusOK {
		t.Fatalf("a post after the delete: %d", c)
	}
}

// Posts that race a delete never make the deleted room's directory again.
func TestDeleteSharedRoomRacesPosts(t *testing.T) {
	x := listenShared(t, 0)
	srv := x.f.srv
	// A post that has passed its room check holds the shared store's write
	// lock until its message is stored: the delete waits for it, then
	// removes what it wrote.
	srv.sharedT.write.Lock()
	done := make(chan error, 1)
	go func() { done <- srv.DeleteSharedRoom(x.room) }()
	select {
	case err := <-done:
		t.Fatalf("the delete ran across a post in flight: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	planner := agentOf(x.a, "planner")
	if _, err := srv.sharedT.store.Post(x.msg(x.a, 1, planner, nil, nil)); err != nil {
		t.Fatal(err)
	}
	srv.sharedT.write.Unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if has, _ := srv.sharedT.store.HasRoom(x.room); has {
		t.Fatal("the post in flight left the deleted room's directory")
	}

	// Many posts at once with a delete among them.
	x.open(t)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for g := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := range 25 {
				x.post(t, 1+g*1000+i)
			}
		}()
	}
	close(start)
	time.Sleep(2 * time.Millisecond)
	if err := srv.DeleteSharedRoom(x.room); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if has, _ := srv.sharedT.store.HasRoom(x.room); has {
		t.Fatal("a post that raced the delete made the room again")
	}
}

// At open, the shared store drops the directories of rooms the book does
// not hold: a delete that stopped half way, or an older server's.
func TestSharedStorePrunedAtOpen(t *testing.T) {
	x := listenShared(t, 0)
	srv := x.f.srv
	if c := x.post(t, 1); c != http.StatusOK {
		t.Fatalf("post: %d", c)
	}
	kept := x.room
	x.open(t)
	if c := x.post(t, 2); c != http.StatusOK {
		t.Fatalf("post: %d", c)
	}
	// The book forgets the second room, its messages do not.
	if err := srv.book.remove(x.room); err != nil {
		t.Fatal(err)
	}
	_ = srv.Close()
	srv2, err := Listen(x.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer srv2.Close()
	if has, _ := srv2.sharedT.store.HasRoom(x.room); has {
		t.Fatal("the orphan's messages stay")
	}
	if has, _ := srv2.sharedT.store.HasRoom(kept); !has {
		t.Fatal("a room of the book lost its messages")
	}
}

// A state directory restored without the shared rooms file keeps the
// shared store's messages: no book, no prune.
func TestSharedStoreNotPrunedWithoutBook(t *testing.T) {
	x := listenShared(t, 0)
	srv := x.f.srv
	if c := x.post(t, 1); c != http.StatusOK {
		t.Fatalf("post: %d", c)
	}
	path := srv.book.path
	_ = srv.Close()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	srv2, err := Listen(x.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer srv2.Close()
	if has, _ := srv2.sharedT.store.HasRoom(x.room); !has {
		t.Fatal("a missing book removed the shared store's messages")
	}
}

func TestSharedStoreSizeFromConfig(t *testing.T) {
	x := listenShared(t, 5<<20)
	if q := x.f.srv.sharedT.quota; q.Store != 5<<20 || q.Rooms != 2*MaxSharedRooms {
		t.Fatalf("quota %+v", *q)
	}
	y := listenShared(t, 0)
	if q := y.f.srv.sharedT.quota; q.Store != DefaultSharedStore {
		t.Fatalf("default quota %+v", *q)
	}
	bad := x.cfg
	bad.StateDir = shortDir(t)
	bad.SharedStore = -1
	if _, err := Listen(bad); err == nil {
		t.Fatal("a negative shared store")
	}
}

// RoomsAdminClient has the five methods and reaches the five paths, and
// nothing else.
func TestRoomsAdminClientPaths(t *testing.T) {
	want := []string{"Delete", "Leave", "Member", "Open", "State"}
	var got []string
	ty := reflect.TypeOf(&RoomsAdminClient{})
	for i := range ty.NumMethod() {
		got = append(got, ty.Method(i).Name)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("methods %v, want %v", got, want)
	}
	sock := filepath.Join(shortDir(t), "admin.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	seen := map[string]bool{}
	hs := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen[r.Method+" "+r.URL.Path] = true
		mu.Unlock()
		writeJSON(w, map[string]any{})
	})}
	go func() { _ = hs.Serve(ln) }()
	t.Cleanup(func() { _ = hs.Close() })
	c := NewRoomsAdminClient(sock)
	ctx := context.Background()
	_, _ = c.Open(ctx, "ops", fakeInstance(1), []SharedMember{{Instance: fakeInstance(1)}})
	_ = c.Member(ctx, "r", fakeInstance(2), nil)
	_ = c.Leave(ctx, "r", fakeInstance(2))
	_ = c.Delete(ctx, "r")
	_, _ = c.State(ctx)
	paths := map[string]bool{"POST " + AdminPathRoomOpen: true, "POST " + AdminPathRoomMember: true, "POST " + AdminPathRoomLeave: true,
		"POST " + AdminPathRoomDelete: true, "GET " + AdminPathState: true}
	if !reflect.DeepEqual(seen, paths) {
		t.Fatalf("paths %v", seen)
	}
}

// The rooms client against a real server's admin socket.
func TestRoomsAdminClientOnServer(t *testing.T) {
	srvID, a, b := newIdentity(t), newIdentity(t), newIdentity(t)
	f := startCentral(t, srvID, nil, a.Pin(), b.Pin())
	c := NewRoomsAdminClient(AdminSocket(f.dir))
	ctx := context.Background()
	st, err := c.State(ctx)
	if err != nil || st.Server != srvID.ID() {
		t.Fatalf("state: %q %v", st.Server, err)
	}
	r, err := c.Open(ctx, "ops", a.ID(), []SharedMember{{Instance: a.ID()}, {Instance: b.ID(), Agents: []string{"coder"}}})
	if err != nil || r.Hub != a.ID() || len(r.Members) != 2 {
		t.Fatalf("open: %+v %v", r, err)
	}
	if _, err := c.Open(ctx, "ops", a.ID(), []SharedMember{{Instance: b.ID()}}); err == nil || !strings.Contains(err.Error(), "conflict") {
		t.Fatalf("no hub member: %v", err)
	}
	if err := c.Member(ctx, r.ID, b.ID(), agentsN(MaxHubAgents+1)); err == nil {
		t.Fatal("nine agents on a later add")
	}
	if err := c.Member(ctx, r.ID, b.ID(), []string{"coder", "tester"}); err != nil {
		t.Fatal(err)
	}
	if err := c.Leave(ctx, r.ID, b.ID()); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(ctx, r.ID); !errors.Is(err, ErrAdminNotFound) {
		t.Fatalf("a room the server does not hold: %v", err)
	}
}

// A post to the whole of a hub's room names fewer parties than a message
// may: every other member's agents.
func TestHubShapeUnderMaxParties(t *testing.T) {
	if (MaxHubMembers-1)*MaxHubAgents > msgstore.MaxParties {
		t.Fatalf("a hub room's other agents (%d) are more than a message names (%d)", (MaxHubMembers-1)*MaxHubAgents, msgstore.MaxParties)
	}
}
