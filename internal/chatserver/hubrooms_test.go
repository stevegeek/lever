package chatserver

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/identity"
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
	keys := map[string][]byte{}
	inst := 1
	for range MaxSharedRooms {
		ms := []SharedMember{{Instance: me, Agents: longAgents(agents)}}
		for range perRoom - 1 {
			inst++
			ms = append(ms, SharedMember{Instance: fakeInstance(inst), Agents: longAgents(agents)})
		}
		r, err := b.create(roomName)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range ms {
			if err := b.setMember(r.ID, m.Instance, m.Agents); err != nil {
				t.Fatal(err)
			}
		}
	}
	for i := 1; i <= inst; i++ {
		keys[fakeInstance(i)] = make([]byte, 32)
	}
	if err := b.setMember(b.list()[0].ID, fakeInstance(999), nil); !errors.Is(err, ErrBookFull) {
		t.Fatalf("the book is not full: %v", err)
	}
	rec := httptest.NewRecorder()
	writeJSON(rec, directoryOf(b.roomsOf(me), keys))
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

// open makes a new room of A (planner) and B (coder).
func (x *sharedServer) open(t *testing.T) {
	t.Helper()
	r, err := x.f.srv.CreateSharedRoom("ops")
	if err != nil {
		t.Fatal(err)
	}
	if err := x.f.srv.SetRoomMember(r.ID, x.a.ID(), []string{"planner"}); err != nil {
		t.Fatal(err)
	}
	if err := x.f.srv.SetRoomMember(r.ID, x.b.ID(), []string{"coder"}); err != nil {
		t.Fatal(err)
	}
	x.room = r.ID
}

func (x *sharedServer) post(t *testing.T, n int) int {
	t.Helper()
	planner := agentOf(x.a, "planner")
	return do(t, x.f.srv, x.wa, "POST", postPath(x.room), x.msg(x.a, n, planner, nil, nil)).code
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
	srv.book.mu.Lock()
	srv.book.rooms = slices.DeleteFunc(slices.Clone(srv.book.rooms), func(r SharedRoom) bool { return r.ID == x.room })
	err := srv.book.saveLocked()
	srv.book.mu.Unlock()
	if err != nil {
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
