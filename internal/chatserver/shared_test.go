package chatserver

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
)

type sharedFix struct {
	f       *centralFixture
	a, b, c *identity.Identity
	room    string
	wa, wb  *Caller
	wc      *Caller
}

func agentOf(id *identity.Identity, name string) string { return "agent:" + ids.Agent(id.ID(), name) }

func (x *sharedFix) msg(id *identity.Identity, n int, from string, to []string, states map[string]string) msgstore.Message {
	m := msgstore.Message{ID: msgID(id.ID(), n), Room: x.room, From: from, To: to, Kind: msgstore.KindMsg, Text: "hi", Time: t0, States: states}
	m.Sig = id.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text})
	return m
}

// sharedRoom: A (planner) and B (coder) in a room; C is served and in none.
func startShared(t *testing.T) *sharedFix {
	t.Helper()
	srvID, a, b, c := newIdentity(t), newIdentity(t), newIdentity(t), newIdentity(t)
	f := startCentral(t, srvID, nil, a.Pin(), b.Pin(), c.Pin())
	x := &sharedFix{f: f, a: a, b: b, c: c,
		wa: &Caller{Instance: a.ID(), Key: a.PublicKey()}, wb: &Caller{Instance: b.ID(), Key: b.PublicKey()}, wc: &Caller{Instance: c.ID(), Key: c.PublicKey()}}
	r, err := f.srv.CreateSharedRoom("ops")
	if err != nil {
		t.Fatal(err)
	}
	x.room = r.ID
	if err := f.srv.SetRoomMember(r.ID, a.ID(), []string{"planner"}); err != nil {
		t.Fatal(err)
	}
	if err := f.srv.SetRoomMember(r.ID, b.ID(), []string{"coder"}); err != nil {
		t.Fatal(err)
	}
	return x
}

func TestSharedRoomMembersTalk(t *testing.T) {
	x := startShared(t)
	srv := x.f.srv
	if o, _ := ids.RoomOwner(x.room); o != srv.serverID {
		t.Fatalf("a shared room is owned by the server: %s", o)
	}
	planner, coder := agentOf(x.a, "planner"), agentOf(x.b, "coder")
	m := x.msg(x.a, 1, planner, []string{coder}, map[string]string{coder: msgstore.StatePending, planner: msgstore.StatePending})
	if r := do(t, srv, x.wa, "POST", postPath(x.room), m); r.code != 200 {
		t.Fatalf("A posts: %d %s", r.code, r.body)
	}
	// B reads A's message, signature and all, and marks its own agent's delivery.
	r := do(t, srv, x.wb, "GET", postPath(x.room), nil)
	if r.code != 200 || !strings.Contains(string(r.body), m.ID) || !strings.Contains(string(r.body), m.Sig) {
		t.Fatalf("B reads: %d %s", r.code, r.body)
	}
	mk := Mark{Kind: MarkDelivery, ID: m.ID, Party: coder, State: msgstore.StateDelivered}
	if r := do(t, srv, x.wb, "POST", "/v1/rooms/"+x.room+"/marks", mk); r.code != 200 {
		t.Fatalf("B marks its agent: %d %s", r.code, r.body)
	}
	// ...but not A's agent, and A cannot mark B's.
	mk.Party = planner
	if r := do(t, srv, x.wb, "POST", "/v1/rooms/"+x.room+"/marks", mk); r.code != 403 {
		t.Fatalf("B marks A's agent: %d", r.code)
	}
	mk = Mark{Kind: MarkRead, Reader: coder, Upto: m.ID}
	if r := do(t, srv, x.wb, "POST", "/v1/rooms/"+x.room+"/marks", mk); r.code != 200 {
		t.Fatalf("B reads up to A's message: %d %s", r.code, r.body)
	}
	// A summary of the room is B's own view.
	sr := do(t, srv, x.wb, "POST", "/v1/summary", SummaryRequest{Reader: coder, Rooms: []string{x.room}})
	if sr.code != 200 {
		t.Fatalf("summary: %d %s", sr.code, sr.body)
	}
}

func TestSharedRoomRefusals(t *testing.T) {
	x := startShared(t)
	srv := x.f.srv
	planner, coder := agentOf(x.a, "planner"), agentOf(x.b, "coder")
	post := func(w *Caller, m msgstore.Message) int { return do(t, srv, w, "POST", postPath(x.room), m).code }

	// An agent the operator did not list, as sender or addressee.
	if c := post(x.wa, x.msg(x.a, 2, agentOf(x.a, "rogue"), []string{coder}, nil)); c != 403 {
		t.Errorf("an unlisted sender: %d", c)
	}
	if c := post(x.wa, x.msg(x.a, 3, planner, []string{agentOf(x.b, "rogue")}, nil)); c != 403 {
		t.Errorf("an unlisted addressee: %d", c)
	}
	// An addressee of an instance that is not a member.
	if c := post(x.wa, x.msg(x.a, 4, planner, []string{agentOf(x.c, "any")}, nil)); c != 403 {
		t.Errorf("an addressee of a non-member: %d", c)
	}
	// A's key cannot speak as B, nor B's ids be posted by A.
	if c := post(x.wa, x.msg(x.b, 5, coder, []string{planner}, nil)); c != 403 {
		t.Errorf("A posts B's message: %d", c)
	}
	// No tier, no system message, no import, no foreign state past pending.
	withTier := x.msg(x.a, 6, planner, nil, nil)
	withTier.Tier = "operator"
	if c := post(x.wa, withTier); c != 400 {
		t.Errorf("a tier: %d", c)
	}
	sys := x.msg(x.a, 7, "system:"+x.a.ID(), nil, nil)
	sys.Kind = msgstore.KindSystem
	if c := post(x.wa, sys); c != 400 {
		t.Errorf("a system message: %d", c)
	}
	imp := x.msg(x.a, 8, planner, nil, nil)
	imp.Imported = true
	if c := post(x.wa, imp); c != 400 {
		t.Errorf("an import: %d", c)
	}
	if c := post(x.wa, x.msg(x.a, 9, planner, []string{coder}, map[string]string{coder: msgstore.StateDelivered})); c != 400 {
		t.Errorf("a foreign recipient already delivered: %d", c)
	}
	// A served instance that is not a member touches nothing in the room.
	if r := do(t, srv, x.wc, "GET", postPath(x.room), nil); r.code != 403 {
		t.Errorf("C reads: %d", r.code)
	}
	if c := post(x.wc, x.msg(x.c, 10, agentOf(x.c, "any"), nil, nil)); c != 403 {
		t.Errorf("C posts: %d", c)
	}
	if r := do(t, srv, x.wc, "POST", "/v1/summary", SummaryRequest{Reader: agentOf(x.c, "any"), Rooms: []string{x.room}}); r.code != 403 {
		t.Errorf("C summarises: %d", r.code)
	}
	// A room that is not on the list is as closed as one that is not there.
	gone := ids.Room(srv.serverID, "shared:00000000000000000000000000000000")
	if r := do(t, srv, x.wa, "GET", postPath(gone), nil); r.code != 403 {
		t.Errorf("an unknown shared room: %d", r.code)
	}
	// Taking a member out closes the room to it at once.
	if err := srv.RemoveRoomMember(x.room, x.b.ID()); err != nil {
		t.Fatal(err)
	}
	if r := do(t, srv, x.wb, "GET", postPath(x.room), nil); r.code != 403 {
		t.Errorf("B after leaving: %d", r.code)
	}
}

func TestSharedDirectory(t *testing.T) {
	x := startShared(t)
	r := do(t, x.f.srv, x.wa, "GET", "/v1/shared", nil)
	if r.code != 200 {
		t.Fatalf("%d %s", r.code, r.body)
	}
	var d SharedDirectory
	if err := jsonUnmarshal(string(r.body), &d); err != nil || len(d.Rooms) != 1 || len(d.Rooms[0].Members) != 2 {
		t.Fatalf("directory %+v %v", d, err)
	}
	for _, m := range d.Rooms[0].Members {
		want := x.a.PublicKey()
		if m.Instance == x.b.ID() {
			want = x.b.PublicKey()
		}
		if string(m.Key) != string(want) {
			t.Errorf("the key of %s is not its own", m.Instance)
		}
	}
	// C is in no room: it learns of none.
	r = do(t, x.f.srv, x.wc, "GET", "/v1/shared", nil)
	var dc SharedDirectory
	if err := jsonUnmarshal(string(r.body), &dc); err != nil || len(dc.Rooms) != 0 {
		t.Fatalf("C sees %+v %v", dc, err)
	}
}

func TestSharedAdminRoutesAndPersistence(t *testing.T) {
	self := newIdentity(t)
	a := newIdentity(t)
	f := startCentral(t, self, nil, a.Pin())
	adm := NewAdminClient(AdminSocket(f.dir))
	ctx := context.Background()
	room, err := adm.Room(ctx, AdminPathRoomCreate, AdminRoomAction{Name: "ops"})
	if err != nil || room.ID == "" || room.Name != "ops" {
		t.Fatalf("create: %+v %v", room, err)
	}
	if _, err := adm.Room(ctx, AdminPathRoomCreate, AdminRoomAction{Name: "bad\x00name"}); err == nil {
		t.Fatal("a name with a control character")
	}
	other := newIdentity(t)
	if _, err := adm.Room(ctx, AdminPathRoomMember, AdminRoomAction{Room: room.ID, Instance: other.ID()}); err == nil || !strings.Contains(err.Error(), "not one this server serves") {
		t.Fatalf("an instance that is not served: %v", err)
	}
	if _, err := adm.Room(ctx, AdminPathRoomMember, AdminRoomAction{Room: room.ID, Instance: a.ID(), Agents: []string{"planner", "planner"}}); err == nil {
		t.Fatal("a duplicate agent")
	}
	if _, err := adm.Room(ctx, AdminPathRoomMember, AdminRoomAction{Room: room.ID, Instance: a.ID(), Agents: []string{"planner"}}); err != nil {
		t.Fatal(err)
	}
	st, err := adm.State(ctx)
	if err != nil || len(st.Rooms) != 1 || len(st.Rooms[0].Members) != 1 || st.Rooms[0].Members[0].Agents[0] != "planner" {
		t.Fatalf("state %+v %v", st.Rooms, err)
	}
	// What the server wrote is what a restarted server reads.
	b2, err := openSharedBook(f.dir, f.srv.serverID, f.srv.now)
	if err != nil || len(b2.list()) != 1 || b2.list()[0].ID != room.ID {
		t.Fatalf("reopen: %v", err)
	}
	if _, err := adm.Room(ctx, AdminPathRoomDelete, AdminRoomAction{Room: room.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := adm.Room(ctx, AdminPathRoomDelete, AdminRoomAction{Room: room.ID}); err == nil {
		t.Fatal("deleting twice")
	}
}

func TestSharedBookLimitsAndFile(t *testing.T) {
	dir := t.TempDir()
	srv := newIdentity(t)
	b, err := openSharedBook(dir, srv.ID(), func() time.Time { return t0 })
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < MaxSharedRooms; i++ {
		if _, err := b.create("r"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := b.create("one more"); err != ErrRoomLimit {
		t.Fatalf("past the limit: %v", err)
	}
	// A hand-edited file that names a room another owner holds is refused.
	if err := writeFileForTest(dir+"/"+sharedFile, `{"v":1,"rooms":[{"id":"`+ids.Room(newIdentity(t).ID(), "shared:x")+`","name":"x","members":[],"created":"2026-01-01T00:00:00Z"}]}`); err != nil {
		t.Fatal(err)
	}
	if _, err := openSharedBook(dir, srv.ID(), func() time.Time { return t0 }); err == nil {
		t.Fatal("a room of another owner was accepted")
	}
}

func jsonUnmarshal(s string, v any) error { return json.Unmarshal([]byte(s), v) }

func writeFileForTest(path, s string) error { return os.WriteFile(path, []byte(s), 0o600) }

// A post that raced a change of the room is refused; a card with the
// server's own id is never queued.
func TestSharedRoomChangeAndServerID(t *testing.T) {
	x := startShared(t)
	srv := x.f.srv
	planner := agentOf(x.a, "planner")
	// The agent is unlisted between the check and the store: simulate by
	// changing the room under a held lock is racy, so check the guard itself.
	if sameMembers([]SharedMember{{Instance: "i", Agents: []string{"a"}}}, []SharedMember{{Instance: "i", Agents: []string{"a", "b"}}}) {
		t.Fatal("different agents are the same members")
	}
	if err := srv.SetRoomMember(x.room, srv.serverID, nil); err == nil {
		t.Fatal("the server's own id was added as a member")
	}
	// After the operator unlists A's agent, the post is refused.
	if err := srv.SetRoomMember(x.room, x.a.ID(), []string{"other"}); err != nil {
		t.Fatal(err)
	}
	if r := do(t, srv, x.wa, "POST", postPath(x.room), x.msg(x.a, 20, planner, nil, nil)); r.code != 403 {
		t.Fatalf("an unlisted agent after the change: %d", r.code)
	}
	if sharedQuota.Rooms < MaxSharedRooms*16 {
		t.Fatal("deleted rooms would wedge the shared store")
	}
}
