package broker

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/chatclient"
	"github.com/stevegeek/lever/v2/internal/chatserver"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/msgstore"
	"github.com/stevegeek/lever/v2/internal/rooms"
	"github.com/stevegeek/lever/v2/internal/wire"
)

// realChatServing runs the real keyed chat server with records required,
// supervised by sup over the Unix socket and serving each of served over
// TCP; it returns the clients of sup and of each served instance.
func realChatServing(t *testing.T, sup *identity.Identity, served ...*identity.Identity) (*chatclient.Client, []*chatclient.Client) {
	t.Helper()
	d, err := os.MkdirTemp("", "lv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	sock, err := chatserver.BindSocket(filepath.Join(d, "chat.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sock.Close() })
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	key, err := identity.NewServerKey()
	if err != nil {
		t.Fatal(err)
	}
	var pins []identity.Pin
	for _, s := range served {
		pins = append(pins, s.Pin())
	}
	srv, err := chatserver.New(chatserver.Config{Server: key, Local: sup.ID(), SupervisorKey: sup.PublicKey(),
		Store: filepath.Join(d, "store"), Pins: pins},
		chatserver.Listeners{Unix: sock.Listener(), TCP: tcp})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	cs, err := chatclient.NewUnix(sock.Path(), key.Pin(), sup)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cs.Close)
	var out []*chatclient.Client
	for _, s := range served {
		c, err := chatclient.NewCentral("https://"+tcp.Addr().String(), key.Pin(), s)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.Close)
		out = append(out, c)
	}
	return cs, out
}

// quietHub is hubOnServer with its records, join and feed loops stopped
// at once: the test runs each pass itself.
func quietHub(t *testing.T, hub *identity.Identity, c *chatclient.Client, pins ...identity.Pin) *Broker {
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
	stopRecords(t, b)()
	for _, p := range pins {
		offered(b, p.ID, "worker", "scratch", "bot", "far-bot")
	}
	t.Cleanup(func() {
		settle(b)
		close(b.sweepStop)
		b.sweepJob.Wait()
	})
	return b
}

// The member side, in process: a hub
// and two instances on the hub's server. Instance A pins the hub by its
// fingerprint only, with a join for its agent worker and the hub's login
// opLogin as its operator; it does not pin instance Z.
//
//   - the hub's key is resolved from the hub's own entry in a record, on
//     the full fingerprint, and written to pins.json;
//   - A's worker joins the hub's room with A alone, named from the id, and
//     not the room that also holds Z (unpinned);
//   - the hub operator's whole-room post reaches the running worker as its
//     operator's, once, and is in its chat_history with tier operator;
//   - the worker's answer reaches the hub's page as a row of A, current;
//   - A's remote/ room with the hub is written once the key is known, the
//     hub's page lists it to its operator, and that operator's post to the
//     stopped worker is queued, not pasted;
//   - a deleted room is left.
func TestJoinedRoomsOnOneServer(t *testing.T) {
	hub, a, z := newInstanceKey(t), newInstanceKey(t), newInstanceKey(t)
	ch, cls := realChatServing(t, hub, a, z)
	hb := quietHub(t, hub, ch, a.Pin(), z.Pin()) // A is "lab", Z "far" on the hub
	var savedMu sync.Mutex
	var saved []identity.PinHistory
	af, halt := onServerIn(t, filepath.Join(t.TempDir(), "recs"), a, cls[0], func(c *Config) {
		c.Chat.Records.Fingerprints = map[string]string{hub.ID(): identity.Fingerprint(hub.ID(), hub.PublicKey())}
		c.Chat.Records.PinNames = map[string]string{hub.ID(): "relay"}
		c.Chat.Records.Joins = map[string]JoinPolicy{hub.ID(): {Agents: []string{"worker"}, Operators: []string{opLogin}, MaxRooms: 16}}
		c.Chat.Records.SavePins = func(h identity.PinHistory) error {
			savedMu.Lock()
			defer savedMu.Unlock()
			saved = append(saved, h)
			return nil
		}
		c.MessageQueue = MessageQueueConfig{Dir: filepath.Join(t.TempDir(), "queue")}
	})
	halt()
	ab := af.b
	ctx := context.Background()
	if _, ok := ab.recRooms.trustNow().Pins[hub.ID()]; ok {
		t.Fatal("the hub is pinned before its key was seen")
	}
	create := func(name string, shared ...RoomInstance) string {
		raw, _ := json.Marshal(RoomCreateRequest{Login: opLogin, Name: name, Shared: shared})
		rec := callOperator(t, hb, http.MethodPost, PathOperatorRoomsCreate, string(raw))
		var cr ChatRoom
		if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &cr) != nil {
			t.Fatalf("create %s: %d %s", name, rec.Code, rec.Body)
		}
		return cr.ID
	}
	joint := create("joint", RoomInstance{Instance: a.ID(), Agents: []string{"worker"}})
	three := create("three", RoomInstance{Instance: a.ID(), Agents: []string{"worker"}}, RoomInstance{Instance: z.ID(), Agents: []string{"bot"}})

	ab.recRooms.joinPass(ctx)
	if k := ab.recRooms.trustNow().Pins[hub.ID()]; !slices.Equal(k, hub.PublicKey()) {
		t.Fatalf("the hub's key was not resolved: %x", k)
	}
	savedMu.Lock()
	last := saved[len(saved)-1]
	savedMu.Unlock()
	if !last.Known(hub.ID(), hub.PublicKey()) {
		t.Fatalf("pins.json does not hold the resolved key: %+v", last)
	}
	if !ab.roomq().May(rooms.Agent("worker"), rooms.Post, joinedKey(joint)) {
		t.Fatal("the worker is not in the hub's room")
	}
	if ab.roomq().May(rooms.Agent("worker"), rooms.Read, joinedKey(three)) {
		t.Fatal("the worker joined a room with an instance A does not pin")
	}
	if ab.roomq().May(rooms.Agent("scratch"), rooms.Read, joinedKey(joint)) {
		t.Fatal("an agent join.agents does not list is in the room")
	}
	rs, _ := chatRoomsAs(t, ab, "worker")
	found := false
	for _, r := range rs.Rooms {
		if r.Room == joint && r.Name == foreignRoomName(joint) {
			found = true
		}
		if r.Room == three {
			t.Fatalf("chat_rooms lists the room with Z: %+v", rs.Rooms)
		}
	}
	if !found {
		t.Fatalf("chat_rooms = %+v", rs.Rooms)
	}

	// The feed starts at the room's top; the hub operator's post then
	// reaches the worker as its operator's.
	ab.roomsFeedPass(ctx)
	raw, _ := json.Marshal(ChatSendRequest{Login: opLogin, Room: joint, Text: "please look at the build", Key: "k1"})
	if rec := callOperator(t, hb, http.MethodPost, PathOperatorChatSend, string(raw)); rec.Code != http.StatusCreated {
		t.Fatalf("hub post %d %s", rec.Code, rec.Body)
	}
	settle(hb)
	ab.roomsFeedPass(ctx)
	settle(ab)
	sends := af.rt.sends()
	if len(sends) != 1 || sends[0].To != "agent:worker" {
		t.Fatalf("deliveries %+v", sends)
	}
	ab.roomsFeedPass(ctx)
	settle(ab)
	if n := len(af.rt.sends()); n != 1 {
		t.Fatalf("a second pass delivered again: %d", n)
	}
	h, _ := historyAs(t, ab, "worker", wire.ChatHistoryRequest{Room: joint})
	if len(h.Messages) != 1 || h.Messages[0].Tier != rooms.TierOperator || h.Messages[0].Kind != "user" ||
		h.Messages[0].From != opLogin+"@relay" {
		t.Fatalf("chat_history = %+v", h)
	}

	// A's own operator is not one of the hub's: its page lists no room
	// of the hub that does not list it, and still answers.
	rec := callOperator(t, ab, http.MethodGet, PathOperatorChatRooms+"?login="+opLogin, "")
	var ars ChatRoomsResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &ars) != nil ||
		slices.ContainsFunc(ars.Rooms, func(r ChatRoom) bool { return r.ID == joint }) {
		t.Fatalf("A's operator's rooms %d %s", rec.Code, rec.Body)
	}
	// An @agent@instance the room's record does not list is refused.
	if res := chatSendAs(t, ab, "worker", joint, "@bot@relay hello"); res.Reason != ReasonChatUnknownMention {
		t.Fatalf("an unlisted mention: %+v", res)
	}

	// The worker answers; the hub's page shows the row of A as current.
	if res := chatSendAs(t, ab, "worker", joint, "on it"); res.Reason != "" {
		t.Fatalf("chat_send %+v", res)
	}
	settle(ab)
	hh, code := (&chatFixture{b: hb}).history(t, opLogin, keyPage+strings.TrimPrefix(joint, hub.ID()+".r"))
	var answer *ChatMessage
	for i := range hh.Messages {
		if hh.Messages[i].Text == "on it" {
			answer = &hh.Messages[i]
		}
	}
	if code != http.StatusOK || answer == nil || answer.FromKind != "remote" || answer.From != "worker" || answer.Instance != "lab" || answer.Unverified {
		t.Fatalf("hub history %d %+v", code, hh)
	}

	// A's remote/ room with the hub: written now that the key is known.
	ab.recRooms.reconcile(ctx)
	remote := ids.Room(a.ID(), ids.RemoteSlot("worker", hub.ID()))
	if rec, err := ab.recRooms.record(remote); err != nil || rec == nil ||
		!rec.PartyOpen(ids.Party{Kind: ids.KindUser, Instance: hub.ID(), Name: opLogin}) {
		t.Fatalf("remote room record %+v %v", rec, err)
	}
	hb.recRooms.joinPass(ctx)
	if !hb.roomq().May(rooms.User(opLogin), rooms.Post, joinedKey(remote)) {
		t.Fatal("the hub's page does not show A's remote/ room to its operator")
	}
	if hb.roomq().May(rooms.User(op2Login), rooms.Read, joinedKey(remote)) {
		t.Fatal("a login the room does not list reads it")
	}
	af.fleet.mu.Lock()
	for i, ag := range af.fleet.agents[testInstanceProject] {
		if ag.Slug == "worker" {
			af.fleet.agents[testInstanceProject][i].Phase = agentrt.PhaseStopped
		}
	}
	af.fleet.mu.Unlock()
	ab.roomsFeedPass(ctx)
	raw, _ = json.Marshal(ChatSendRequest{Login: opLogin, Room: remote, Text: "when you start, run the tests", Key: "k2"})
	if rec := callOperator(t, hb, http.MethodPost, PathOperatorChatSend, string(raw)); rec.Code != http.StatusCreated {
		t.Fatalf("hub post in the remote room %d %s", rec.Code, rec.Body)
	}
	settle(hb)
	ab.roomsFeedPass(ctx)
	settle(ab)
	if n := ab.queue.count("worker"); n != 1 {
		t.Fatalf("queued for the stopped worker: %d", n)
	}
	if n := len(af.rt.sends()); n != 1 {
		t.Fatalf("a stopped agent was pasted to: %d", n)
	}

	// A row first seen past the skew (A's broker was down): not delivered,
	// and its state is expired, which the hub's page offers to retry.
	raw, _ = json.Marshal(ChatSendRequest{Login: opLogin, Room: joint, Text: "an old request", Key: "k3"})
	if rec := callOperator(t, hb, http.MethodPost, PathOperatorChatSend, string(raw)); rec.Code != http.StatusCreated {
		t.Fatalf("hub post %d %s", rec.Code, rec.Body)
	}
	settle(hb)
	later := time.Now().Add(sharedMaxSkew + time.Minute)
	ab.clock = func() time.Time { return later }
	ab.roomsFeedPass(ctx)
	settle(ab)
	ab.clock = nil
	if n := len(af.rt.sends()); n != 1 {
		t.Fatalf("an expired row was pasted: %d", n)
	}
	msgs, _, err := ch.History(ctx, joint, 0, 0, 1)
	if err != nil || len(msgs) != 1 || msgs[0].States[ids.Party{Kind: ids.KindAgent, Instance: a.ID(), Name: "worker"}.String()] != msgstore.StateExpired {
		t.Fatalf("the expired row's state %+v %v", msgs, err)
	}

	// A hostile owner: a record of the hub that lists A's worker and a
	// contact of A is refused whole (1.4); the read bound of A's worker in
	// the joint room is when A first saw its span, never the record's
	// since alone.
	now := time.Now().UTC().Round(0)
	span := identity.Span{Since: now}
	hostile := ids.Room(hub.ID(), ids.PageSlot("00112233445566778899aabbccddeeff"))
	members := []identity.Member{
		{Instance: a.ID(), Span: span, Keys: []identity.KeySpan{{Key: a.PublicKey(), Span: span}},
			Agents: []identity.PartySpan{{Name: "worker", Span: span}}, People: []identity.PartySpan{{Name: contactLogin, Span: span}}},
		{Instance: hub.ID(), Span: span, Keys: []identity.KeySpan{{Key: hub.PublicKey(), Span: span}},
			People: []identity.PartySpan{{Name: opLogin, Span: span}}}}
	slices.SortFunc(members, func(x, y identity.Member) int { return strings.Compare(x.Instance, y.Instance) })
	hraw, err := hub.SignRoom(identity.Record{ID: hostile, Rev: 1, Time: now, Cut: now, Name: "bait", Members: members})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ch.PutRecord(ctx, hraw); err != nil {
		t.Fatalf("put %v", err)
	}
	ab.recRooms.joinPass(ctx)
	if ab.roomq().May(rooms.Agent("worker"), rooms.Read, joinedKey(hostile)) || ab.roomq().May(rooms.User(contactLogin), rooms.Read, joinedKey(hostile)) {
		t.Fatal("a record of another owner that lists a contact was joined")
	}
	if js := ab.JoinedRooms(); len(js) != 1 || js[0].Refused["contact"] != 1 || js[0].Refused["unpinned member"] != 1 {
		t.Fatalf("joined rooms %+v", js)
	}
	jr := ab.recRooms.joinedRoomOf(joinedKey(joint))
	sp := jr.rec.PartySpans(ids.Party{Kind: ids.KindAgent, Instance: a.ID(), Name: "worker"})
	if b := ab.recRooms.joinedBound(joinedKey(joint), rooms.Agent("worker")); len(sp) != 1 || b.Before(sp[0].Since) ||
		!b.Equal(jr.first[spanKey(ids.Party{Kind: ids.KindAgent, Instance: a.ID(), Name: "worker"}, sp[0].Since)]) {
		t.Fatalf("read bound %v, span %+v, first %v", b, sp, jr.first)
	}
	// A record the server withholds goes stale after 72 hours: the room
	// is not joined then, and returns with the next fresh record.
	ab.clock = func() time.Time { return time.Now().Add(identity.RecordMaxAge + time.Hour) }
	if ab.roomq().May(rooms.Agent("worker"), rooms.Read, joinedKey(joint)) {
		t.Fatal("a stale record is still joined")
	}
	ab.clock = nil
	if !ab.roomq().May(rooms.Agent("worker"), rooms.Read, joinedKey(joint)) {
		t.Fatal("the room did not return")
	}

	// The hub deletes the joint room: A leaves it.
	raw, _ = json.Marshal(RoomDeleteRequest{Login: opLogin, Room: joint})
	if rec := callOperator(t, hb, http.MethodPost, PathOperatorRoomsDelete, string(raw)); rec.Code != http.StatusNoContent {
		t.Fatalf("delete %d %s", rec.Code, rec.Body)
	}
	ab.recRooms.joinPass(ctx)
	if ab.roomq().May(rooms.Agent("worker"), rooms.Read, joinedKey(joint)) {
		t.Fatal("the worker is still in a deleted room")
	}
}
