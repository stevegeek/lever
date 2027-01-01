package broker

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/chatclient"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/msgstore"
	"github.com/stevegeek/lever/v2/internal/rooms"
)

// hubOnServer is a hub's broker (NewHub) on the real keyed chat server it
// supervises (records required), its rooms made on its page on records,
// pinning pins (named "lab", "far", ...).
func hubOnServer(t *testing.T, hub *identity.Identity, c *chatclient.Client, pins ...identity.Pin) *Broker {
	t.Helper()
	return hubOnServerRecs(t, hub, c, c, pins...)
}

// hubOnServerRecs is hubOnServer with recs as its record routes.
func hubOnServerRecs(t *testing.T, hub *identity.Identity, c *chatclient.Client, recs RecordServer, pins ...identity.Pin) *Broker {
	t.Helper()
	names := map[string]string{}
	for i, p := range pins {
		names[p.ID] = []string{"lab", "far", "near"}[i%3]
	}
	b, err := NewHub(HubConfig{
		Chat: ChatConfig{Server: c, Identity: hub, Central: true,
			Records: &ChatRecords{Dir: filepath.Join(t.TempDir(), "recs"), Server: recs, Pins: pins, PinNames: names}},
		Rooms: rooms.Config{NoManager: true, Operators: []string{opLogin, op2Login}, Handles: map[string]string{opLogin: "op"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	stopRecords(t, b)
	t.Cleanup(func() {
		settle(b)
		close(b.sweepStop)
		b.sweepJob.Wait()
	})
	return b
}

// memberPost is a row the member instance m signs as its party from in the
// hub's room.
func memberPost(t *testing.T, m *identity.Identity, room string, from ids.Party) msgstore.Message {
	t.Helper()
	id, err := ids.NewMessage(m.ID())
	if err != nil {
		t.Fatal(err)
	}
	msg := msgstore.Message{ID: id, Room: room, From: from.String(), Kind: msgstore.KindMsg, Text: "from the member", Time: time.Now().UTC()}
	msg.Sig = m.SignMessage(identity.MessageFields{ID: msg.ID, Room: msg.Room, From: msg.From, Kind: msg.Kind, Time: msg.Time, Text: msg.Text})
	return msg
}

// Two instances and one server, the hub's (records required): the hub
// makes a room on its page with a member instance and an agent of it. The
// record is the membership: the server takes a row from the agent it
// lists and refuses one from an agent or a person it does not, refuses
// the member a write of the hub's record, and stops taking the member's
// rows once the hub takes the instance out. A record naming an instance
// the server does not serve is refused at its PUT and kept failed here.
func TestHubRoomWithAMemberInstance(t *testing.T) {
	hub, member, far := newInstanceKey(t), newInstanceKey(t), newInstanceKey(t)
	ch, cm := realChat(t, hub, member)
	b := hubOnServer(t, hub, ch, member.Pin(), far.Pin())
	ctx := context.Background()
	call := func(path string, v any) (int, ChatRoom, string) {
		raw, _ := json.Marshal(v)
		rec := callOperator(t, b, http.MethodPost, path, string(raw))
		var cr ChatRoom
		_ = json.Unmarshal(rec.Body.Bytes(), &cr)
		return rec.Code, cr, rec.Body.String()
	}
	// The picker lists the pinned instances by their local names.
	rec := callOperator(t, b, http.MethodGet, PathOperatorRoomsInstances+"?login="+opLogin, "")
	var insts RoomInstancesResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &insts) != nil || len(insts.Instances) != 2 {
		t.Fatalf("instances %d %s", rec.Code, rec.Body)
	}
	// A hub has no agent of its own.
	if code, _, body := call(PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "x", Agents: []string{"worker"}}); code != http.StatusBadRequest {
		t.Fatalf("a local agent on a hub: %d %s", code, body)
	}
	if code, _, body := call(PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "x",
		Shared: []RoomInstance{{Instance: newInstanceKey(t).ID(), Agents: []string{"worker"}}}}); code != http.StatusBadRequest {
		t.Fatalf("an instance the hub does not pin: %d %s", code, body)
	}
	offered(b, member.ID(), "worker")
	code, cr, body := call(PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "joint", People: []string{op2Login},
		Shared: []RoomInstance{{Instance: member.ID(), Agents: []string{"worker"}}}})
	if code != http.StatusCreated || !cr.Shared {
		t.Fatalf("create %d %s", code, body)
	}
	found := false
	for _, m := range cr.Members {
		if m.Instance == member.ID() && m.Name == "worker" && m.InstanceName == "lab" {
			found = true
		}
	}
	if !found {
		t.Fatalf("members %+v", cr.Members)
	}
	raw, err := ch.Record(ctx, cr.ID)
	if err != nil {
		t.Fatalf("the server holds no record: %v", err)
	}
	r, _ := identity.ParseRecord(raw)
	if r.Owner() != hub.ID() || r.Name != "joint" || len(r.OpenInstances()) != 2 ||
		!r.PartyOpen(ids.Party{Kind: ids.KindAgent, Instance: member.ID(), Name: "worker"}) ||
		!r.PartyOpen(ids.Party{Kind: ids.KindUser, Instance: hub.ID(), Name: opLogin}) {
		t.Fatalf("record %+v", r)
	}
	// The hub's operator posts; a room with another instance has no system
	// line.
	key := keyPage + strings.TrimPrefix(cr.ID, hub.ID()+".r")
	raw2, _ := json.Marshal(ChatSendRequest{Login: opLogin, Room: cr.ID, Text: "hello lab", Key: "k1"})
	if rec := callOperator(t, b, http.MethodPost, PathOperatorChatSend, string(raw2)); rec.Code != http.StatusCreated {
		t.Fatalf("hub post %d %s", rec.Code, rec.Body)
	}
	settle(b)
	if msgs, _, err := b.readRoom(ctx, rooms.User(opLogin), key, 0, 0); err != nil || len(msgs) != 1 || msgs[0].Kind == msgstore.KindSystem {
		t.Fatalf("hub reads %v %+v", err, msgs)
	}
	// The server enforces the record for the member.
	worker := ids.Party{Kind: ids.KindAgent, Instance: member.ID(), Name: "worker"}
	if _, err := cm.Post(ctx, memberPost(t, member, cr.ID, worker)); err != nil {
		t.Fatalf("the listed agent's row was refused: %v", err)
	}
	for _, p := range []ids.Party{
		{Kind: ids.KindAgent, Instance: member.ID(), Name: "other"},
		{Kind: ids.KindUser, Instance: member.ID(), Name: "someone@example.com"},
		{Kind: ids.KindUser, Instance: hub.ID(), Name: opLogin},
	} {
		if _, err := cm.Post(ctx, memberPost(t, member, cr.ID, p)); err == nil {
			t.Fatalf("the server took a row from %s, which the record does not list for the member", p)
		}
	}
	if _, err := cm.PutRecord(ctx, raw); err == nil {
		t.Fatal("the member wrote the hub's record")
	}
	// The hub takes the instance out: one rev, and the member's rows stop.
	if code, _, body := call(PathOperatorRoomsRemove, RoomMemberRequest{Login: opLogin, Room: cr.ID, Instance: member.ID()}); code != http.StatusOK {
		t.Fatalf("remove instance %d %s", code, body)
	}
	raw3, _ := ch.Record(ctx, cr.ID)
	r3, _ := identity.ParseRecord(raw3)
	if r3.Rev != r.Rev+1 || len(r3.OpenInstances()) != 1 {
		t.Fatalf("after the remove %+v", r3)
	}
	if _, err := cm.Post(ctx, memberPost(t, member, cr.ID, worker)); err == nil {
		t.Fatal("the server took a row from an instance the hub took out")
	}
	// An instance the hub pins and the server does not serve: the server
	// refuses the record at its PUT, a refusal that does not pass with
	// time. The create is answered with the server's refusal and undone:
	// no record here, the name free, nothing failed or counted.
	offered(b, far.ID(), "worker")
	raw4, _ := json.Marshal(RoomCreateRequest{Login: opLogin, Name: "far", Shared: []RoomInstance{{Instance: far.ID(), Agents: []string{"worker"}}}})
	rec4 := callOperator(t, b, http.MethodPost, PathOperatorRoomsCreate, string(raw4))
	if rec4.Code != http.StatusBadGateway || rec4.Header().Get(ReasonHeader) != ReasonRoomServerRefused {
		t.Fatalf("create far %d %s", rec4.Code, rec4.Body)
	}
	if live, names := b.recRooms.pageIDs(); len(live) != 1 || names[live[0]] != "joint" || len(b.FailedRooms()) != 0 {
		t.Fatalf("the refused create was kept: %v %+v", names, b.FailedRooms())
	}
	if code, _, body := call(PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "far",
		Shared: []RoomInstance{{Instance: member.ID(), Agents: []string{"worker"}}}}); code != http.StatusCreated {
		t.Fatalf("the name of the refused room is not free: %d %s", code, body)
	}
}

// flakyRecords is a RecordServer whose puts fail while down is set, as a
// chat child that is down or over its write rate.
type flakyRecords struct {
	RecordServer
	mu   sync.Mutex
	down bool
}

func (f *flakyRecords) set(down bool) {
	f.mu.Lock()
	f.down = down
	f.mu.Unlock()
}

func (f *flakyRecords) PutRecord(ctx context.Context, raw []byte) (uint64, error) {
	f.mu.Lock()
	down := f.down
	f.mu.Unlock()
	if down {
		return 0, &chatclient.Error{Status: http.StatusServiceUnavailable, Word: "unavailable"}
	}
	return f.RecordServer.PutRecord(ctx, raw)
}

// On the real server (records required, its clock rules): an instance
// added, and a room deleted, while the puts fail, put 11 minutes later.
// The same bytes are refused for ever (the backdating rule, the
// tombstone's skew); the repair signs them again and the server takes
// them: the deleted room's rows are gone and the member is served.
func TestHubRoomLatePutsOnRealServer(t *testing.T) {
	hub, member := newInstanceKey(t), newInstanceKey(t)
	ch, _ := realChat(t, hub, member)
	flaky := &flakyRecords{RecordServer: ch}
	b := hubOnServerRecs(t, hub, ch, flaky, member.Pin())
	b.sweepJob.Wait() // the start's sweep reads the clock
	settle(b)
	ctx := context.Background()
	// The server's clock is the wall's: the broker's starts 22 minutes
	// behind it, so what it signs "now" is late for the server.
	clk := &testClock{t: time.Now().Add(-22 * time.Minute)}
	b.clock = clk.now
	call := func(path string, v any, want int) ChatRoom {
		t.Helper()
		raw, _ := json.Marshal(v)
		rec := callOperator(t, b, http.MethodPost, path, string(raw))
		var cr ChatRoom
		if rec.Code != want || rec.Code != http.StatusNoContent && json.Unmarshal(rec.Body.Bytes(), &cr) != nil {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		return cr
	}
	offered(b, member.ID(), "worker")
	joint := call(PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "joint", People: []string{op2Login}}, http.StatusCreated)
	gone := call(PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "gone"}, http.StatusCreated)
	clk.add(11 * time.Minute)
	flaky.set(true)
	call(PathOperatorRoomsAdd, RoomMemberRequest{Login: opLogin, Room: joint.ID, Instance: member.ID(), Agents: []string{"worker"}}, http.StatusAccepted)
	call(PathOperatorRoomsDelete, RoomDeleteRequest{Login: opLogin, Room: gone.ID}, http.StatusAccepted)
	flaky.set(false)
	r := b.recRooms
	for _, id := range []string{joint.ID, gone.ID} {
		local, _ := r.record(id)
		if _, err := ch.PutRecord(ctx, local.Marshal()); err == nil {
			t.Fatalf("the server took the late record of %s as it was", id)
		}
	}
	clk.mu.Lock()
	clk.t = time.Now()
	clk.mu.Unlock()
	if failed := r.reconcile(ctx); len(failed) != 0 {
		t.Fatalf("failed %v", failed)
	}
	for _, id := range []string{joint.ID, gone.ID} {
		raw, err := ch.Record(ctx, id)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		srv, _ := identity.ParseRecord(raw)
		local, _ := r.record(id)
		if srv.Rev != local.Rev || srv.DigestHex() != local.DigestHex() {
			t.Fatalf("%s: server rev %d, local rev %d", id, srv.Rev, local.Rev)
		}
	}
	raw, _ := ch.Record(ctx, joint.ID)
	srv, _ := identity.ParseRecord(raw)
	if !srv.PartyOpen(ids.Party{Kind: ids.KindAgent, Instance: member.ID(), Name: "worker"}) {
		t.Fatalf("the member is not served: %+v", srv)
	}
	raw, _ = ch.Record(ctx, gone.ID)
	if srv, _ := identity.ParseRecord(raw); !srv.Deleted {
		t.Fatalf("the deleted room is live on the server: %+v", srv)
	}
}
