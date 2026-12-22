package broker

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
)

// hubOnServer is a hub's broker (NewHub) on the real keyed chat server it
// supervises (records required), its rooms made on its page on records,
// pinning pins (named "lab", "far", ...).
func hubOnServer(t *testing.T, hub *identity.Identity, c *chatclient.Client, pins ...identity.Pin) *Broker {
	t.Helper()
	names := map[string]string{}
	for i, p := range pins {
		names[p.ID] = []string{"lab", "far", "near"}[i%3]
	}
	b, err := NewHub(HubConfig{
		Chat: ChatConfig{Server: c, Identity: hub, Central: true,
			Records: &ChatRecords{Dir: filepath.Join(t.TempDir(), "recs"), Server: c, Pins: pins, PinNames: names}},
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
	// An instance the hub pins and the server does not serve: the record is
	// the hub's (written here), and the server refuses it at its PUT.
	code, cr2, body := call(PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "far",
		Shared: []RoomInstance{{Instance: far.ID(), Agents: []string{"worker"}}}})
	if code != http.StatusCreated {
		t.Fatalf("create far %d %s", code, body)
	}
	if _, err := ch.Record(ctx, cr2.ID); err == nil {
		t.Fatal("the server took a record naming an instance it does not serve")
	}
	failed := false
	for _, f := range b.FailedRooms() {
		failed = failed || f.ID == cr2.ID
	}
	if !failed {
		t.Fatalf("the refused record is not failed here: %+v", b.FailedRooms())
	}
}
