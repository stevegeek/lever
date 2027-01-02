package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/msgstore"
	"github.com/stevegeek/lever/v2/internal/rooms"
	"github.com/stevegeek/lever/v2/internal/sentledger"
	"github.com/stevegeek/lever/v2/internal/wire"
)

// joinFx is a hub and instance A on the hub's server: A pins the hub in
// full, with a join for its agent worker and the hub's login opLogin as
// its operator. start makes a new broker of A on the same state (a
// restart: the feed's cursor and seen set are new, the records, the joined
// floors and the operator record are not).
type joinFx struct {
	hub, a *identity.Identity
	hb     *Broker
	ch     interface {
		History(context.Context, string, uint64, uint64, int) ([]msgstore.Message, bool, error)
	}
	start func(opts ...configOpt) *chatFixture
}

func newJoinFx(t *testing.T, policy JoinPolicy) joinFx {
	t.Helper()
	hub, a := newInstanceKey(t), newInstanceKey(t)
	ch, cls := realChatServing(t, hub, a)
	hb := quietHub(t, hub, ch, a.Pin())
	dir := filepath.Join(t.TempDir(), "recs")
	seen := filepath.Join(t.TempDir(), "operator-seen.json")
	queue := filepath.Join(t.TempDir(), "queue")
	start := func(opts ...configOpt) *chatFixture {
		f, halt := onServerIn(t, dir, a, cls[0], append([]configOpt{func(c *Config) {
			c.Chat.Records.Pins = []identity.Pin{hub.Pin()}
			c.Chat.Records.PinNames = map[string]string{hub.ID(): "relay"}
			c.Chat.Records.Joins = map[string]JoinPolicy{hub.ID(): policy}
			c.Chat.OperatorSeenPath = seen
			c.MessageQueue = MessageQueueConfig{Dir: queue}
		}}, opts...)...)
		halt()
		return f
	}
	return joinFx{hub: hub, a: a, hb: hb, ch: ch, start: start}
}

// create makes a room on the hub's page with A's worker and the hub's
// second operator.
func (x joinFx) create(t *testing.T, name string) string {
	t.Helper()
	raw, _ := json.Marshal(RoomCreateRequest{Login: opLogin, Name: name, People: []string{op2Login}, Shared: []RoomInstance{{Instance: x.a.ID(), Agents: []string{"worker"}}}})
	rec := callOperator(t, x.hb, http.MethodPost, PathOperatorRoomsCreate, string(raw))
	var cr ChatRoom
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &cr) != nil {
		t.Fatalf("create %s: %d %s", name, rec.Code, rec.Body)
	}
	return cr.ID
}

// post is the hub operator's whole-room post.
func (x joinFx) post(t *testing.T, login, room, text, key string) {
	t.Helper()
	raw, _ := json.Marshal(ChatSendRequest{Login: login, Room: room, Text: text, Key: key})
	if rec := callOperator(t, x.hb, http.MethodPost, PathOperatorChatSend, string(raw)); rec.Code != http.StatusCreated {
		t.Fatalf("hub post %d %s", rec.Code, rec.Body)
	}
	settle(x.hb)
}

// row is the server's row of room with text.
func (x joinFx) row(t *testing.T, room, text string) msgstore.Message {
	t.Helper()
	msgs, _, err := x.ch.History(context.Background(), room, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if m.Text == text {
			return m
		}
	}
	t.Fatalf("no row %q in %+v", text, msgs)
	return msgstore.Message{}
}

func (x joinFx) workerState(t *testing.T, room, text string) string {
	t.Helper()
	return x.row(t, room, text).States[ids.Party{Kind: ids.KindAgent, Instance: x.a.ID(), Name: "worker"}.String()]
}

// With real restarts: the feed's cursor is in memory,
// so the first look at a room reads back over the rows under its top. A
// row from before this instance first saw the room, or older than the
// skew when it is first seen, gets the expired state and is never
// delivered; a row posted while the broker was down and still within the
// skew is delivered at the start, once; a row already handled is left;
// and a server that serves an operator's row again after a restart is
// refused by the operator record.
func TestJoinedFeedAfterRestart(t *testing.T) {
	x := newJoinFx(t, JoinPolicy{Agents: []string{"worker"}, Operators: []string{opLogin}, MaxRooms: 16})
	ctx := context.Background()
	joint := x.create(t, "joint")
	x.post(t, opLogin, joint, "before the first look", "k0")

	a1 := x.start()
	a1.b.recRooms.joinPass(ctx)
	a1.b.roomsFeedPass(ctx)
	settle(a1.b)
	if n := len(a1.rt.sends()); n != 0 {
		t.Fatalf("a row from before the room was seen was delivered: %d", n)
	}
	if st := x.workerState(t, joint, "before the first look"); st != msgstore.StateExpired {
		t.Fatalf("the row before the first look: state %q", st)
	}

	// A is down; the hub's operator posts. A starts again within the skew.
	x.post(t, opLogin, joint, "while you were down", "k1")
	a2 := x.start()
	a2.b.recRooms.joinPass(ctx)
	a2.b.roomsFeedPass(ctx)
	settle(a2.b)
	if s := a2.rt.sends(); len(s) != 1 || s[0].To != "agent:worker" ||
		!strings.HasPrefix(s[0].Body, "[lever: room "+foreignRoomName(joint)+" from operator "+opLogin+" of instance ") {
		t.Fatalf("the row posted while down: %+v", s)
	}
	if markerLogin("a]b[c d") != "a_b_c_d" {
		t.Fatal("a login can close the marker")
	}
	if st := x.workerState(t, joint, "while you were down"); st != msgstore.StateDelivered {
		t.Fatalf("its state %q", st)
	}
	a2.b.roomsFeedPass(ctx)
	settle(a2.b)
	if n := len(a2.rt.sends()); n != 1 {
		t.Fatalf("delivered again: %d", n)
	}

	// Down past the skew: the row is expired at the start, not delivered;
	// the row already delivered is not looked at again.
	x.post(t, opLogin, joint, "an old request", "k2")
	later := time.Now().Add(sharedMaxSkew + time.Minute)
	a3 := x.start()
	a3.b.clock = func() time.Time { return later }
	a3.b.recRooms.joinPass(ctx)
	a3.b.roomsFeedPass(ctx)
	settle(a3.b)
	a3.b.clock = nil
	if n := len(a3.rt.sends()); n != 0 {
		t.Fatalf("a row first seen past the skew was delivered: %d", n)
	}
	if st := x.workerState(t, joint, "an old request"); st != msgstore.StateExpired {
		t.Fatalf("the old row's state %q", st)
	}
	if st := x.workerState(t, joint, "while you were down"); st != msgstore.StateDelivered {
		t.Fatalf("a handled row's state changed: %q", st)
	}

	// The server serves the delivered operator row again, with no state,
	// to a broker started anew: the operator record refuses it.
	a4 := x.start()
	a4.b.recRooms.joinPass(ctx)
	replay := x.row(t, joint, "while you were down")
	replay.States = nil
	fr := feedRoom{key: joinedKey(joint), id: joint, rec: a4.b.recRooms.joinedRecord(joint)}
	if fr.rec == nil {
		t.Fatal("A4 did not join the room")
	}
	a4.b.handleRecordRow(ctx, fr, replay, false)
	settle(a4.b)
	if n := len(a4.rt.sends()); n != 0 {
		t.Fatalf("a replayed operator row was delivered after a restart: %d", n)
	}
}

// The page hears of a row the first look at a room finds, when it is
// recent: a new room's first message comes before that look. An old one is
// not news.
func TestFirstLookAnnouncesRecentRows(t *testing.T) {
	x := newJoinFx(t, JoinPolicy{Agents: []string{"worker"}, Operators: []string{opLogin}, MaxRooms: 16})
	ctx := context.Background()
	joint := x.create(t, "joint")
	x.post(t, opLogin, joint, "hello", "k0")
	id := x.row(t, joint, "hello").ID
	heard := func(at time.Time) (out []ChatEvent) {
		a := x.start()
		a.b.clock = func() time.Time { return at }
		events, cancel := a.b.chatEvents.subscribe()
		a.b.recRooms.joinPass(ctx)
		a.b.roomsFeedPass(ctx)
		a.b.roomsFeedPass(ctx)
		settle(a.b)
		cancel()
		a.b.shared.mu.Lock()
		_, looked := a.b.shared.cursor[joint]
		a.b.shared.mu.Unlock()
		if !looked {
			t.Fatal("the feed never looked at the room")
		}
		for e := range events {
			if e.Kind == "message" && e.ID == id {
				out = append(out, e)
			}
		}
		return out
	}
	if got := heard(time.Now()); len(got) != 1 || got[0].Room != joint || got[0].FromKind != "remote" {
		t.Fatalf("a recent row: %+v", got)
	}
	if got := heard(time.Now().Add(sharedMaxSkew + time.Minute)); len(got) != 0 {
		t.Fatalf("an old row: %+v", got)
	}
}

// stopWorker marks A's worker stopped in its fake fleet.
func stopWorker(f *chatFixture) {
	f.fleet.mu.Lock()
	defer f.fleet.mu.Unlock()
	for i, ag := range f.fleet.agents[testInstanceProject] {
		if ag.Slug == "worker" {
			f.fleet.agents[testInstanceProject][i].Phase = agentrt.PhaseStopped
		}
	}
}

// remoteRoom writes A's remote/ room with the hub and lets the hub see it.
func (x joinFx) remoteRoom(t *testing.T, a *chatFixture) string {
	t.Helper()
	ctx := context.Background()
	a.b.recRooms.reconcile(ctx)
	remote := ids.Room(x.a.ID(), ids.RemoteSlot("worker", x.hub.ID()))
	if rec, err := a.b.recRooms.record(remote); err != nil || rec == nil {
		t.Fatalf("remote room record %+v %v", rec, err)
	}
	x.hb.recRooms.joinPass(ctx)
	return remote
}

// join.wake: a pinned operator's message in A's
// remote/ room to its stopped worker is queued either way, and wakes the
// worker only with wake on.
func TestJoinWake(t *testing.T) {
	for _, wake := range []bool{false, true} {
		x := newJoinFx(t, JoinPolicy{Agents: []string{"worker"}, Operators: []string{opLogin}, MaxRooms: 16, Wake: wake})
		ctx := context.Background()
		audit := &bytes.Buffer{}
		a := x.start(withAudit(audit))
		remote := x.remoteRoom(t, a)
		a.b.recRooms.joinPass(ctx)
		a.b.roomsFeedPass(ctx)
		stopWorker(a)
		x.post(t, opLogin, remote, "when you start, run the tests", "k1")
		a.b.roomsFeedPass(ctx)
		settle(a.b)
		if n := a.b.queue.count("worker"); n != 1 {
			t.Fatalf("wake %v: queued %d", wake, n)
		}
		// The fixture cannot start an agent: a wake shows as its attempt.
		woke := strings.Contains(audit.String(), "wake agent:worker")
		if woke != wake {
			t.Fatalf("wake %v: woken %v\n%s", wake, woke, audit)
		}
	}
}

// A login of the owner that join.operators does not list arrives as
// information: delivered to a running agent with
// no tier, never queued; rows to a stopped agent are skipped, each with
// its state, under one audit line a room and reason.
func TestJoinedInformationLogin(t *testing.T) {
	x := newJoinFx(t, JoinPolicy{Agents: []string{"worker"}, Operators: []string{opLogin}, MaxRooms: 16})
	ctx := context.Background()
	joint := x.create(t, "joint")
	audit := &bytes.Buffer{}
	a := x.start(withAudit(audit))
	a.b.recRooms.joinPass(ctx)
	a.b.roomsFeedPass(ctx)
	x.post(t, op2Login, joint, "for your information", "k1")
	a.b.roomsFeedPass(ctx)
	settle(a.b)
	if s := a.rt.sends(); len(s) != 1 {
		t.Fatalf("deliveries %+v", s)
	}
	h, _ := historyAs(t, a.b, "worker", wire.ChatHistoryRequest{Room: joint})
	if len(h.Messages) != 1 || h.Messages[0].Tier != "" || h.Messages[0].From != op2Login+"@relay" {
		t.Fatalf("chat_history = %+v", h)
	}
	stopWorker(a)
	for i := range 3 {
		x.post(t, op2Login, joint, fmt.Sprintf("more %d", i), fmt.Sprintf("m%d", i))
	}
	a.b.roomsFeedPass(ctx)
	settle(a.b)
	if n := a.b.queue.count("worker"); n != 0 {
		t.Fatalf("information was queued: %d", n)
	}
	for i := range 3 {
		if st := x.workerState(t, joint, fmt.Sprintf("more %d", i)); st != msgstore.StateSkipped {
			t.Fatalf("row %d: state %q", i, st)
		}
	}
	if n := strings.Count(audit.String(), "not delivered: not running"); n != 1 {
		t.Fatalf("%d audit lines for three rows to a stopped agent\n%s", n, audit)
	}
}

// join.read_all: an agent reads the rows of a shared room it was not sent,
// marked and with no tier. Nothing is delivered for it.
func TestJoinReadAll(t *testing.T) {
	for _, all := range []bool{false, true} {
		x := newJoinFx(t, JoinPolicy{Agents: []string{"worker"}, Operators: []string{opLogin}, MaxRooms: 16, ReadAll: all})
		ctx := context.Background()
		joint := x.create(t, "joint")
		a := x.start()
		a.b.recRooms.joinPass(ctx)
		a.b.roomsFeedPass(ctx)
		stopWorker(a)
		x.post(t, opLogin, joint, "said while it was off", "k1")
		a.b.roomsFeedPass(ctx)
		settle(a.b)
		sent := len(a.rt.sends())
		h, raw := historyAs(t, a.b, "worker", wire.ChatHistoryRequest{Room: joint})
		if !all {
			if len(h.Messages) != 0 {
				t.Fatalf("off: %s", raw)
			}
			continue
		}
		if len(h.Messages) != 1 || !h.Messages[0].NotSent || h.Messages[0].Tier != "" || h.Messages[0].Text != "said while it was off" || !strings.HasSuffix(h.Messages[0].From, "@relay") {
			t.Fatalf("on: %s", raw)
		}
		if n := len(a.rt.sends()); n != sent || a.b.queue.count("worker") != 0 {
			t.Fatalf("reading delivered something: %d sends, %d queued", n-sent, a.b.queue.count("worker"))
		}
	}
}

// Whose setting counts: in a room of another owner that owner's, in a room
// of this instance's own the sender's instance's. Never for a row that is
// not current, or not of another instance.
func TestReadsAll(t *testing.T) {
	x := newJoinFx(t, JoinPolicy{Agents: []string{"worker"}, MaxRooms: 16, ReadAll: true})
	a := x.start()
	const third = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	slot := ids.PageSlot("0123456789abcdef0123456789abcdef")
	for _, c := range []struct {
		name, owner, from, tier, kind string
		want                          bool
	}{
		{"the owner's agent", x.hub.ID(), sentledger.RemoteKind(x.hub.ID(), "planner"), "", msgstore.KindMsg, true},
		{"a third instance in the owner's room", x.hub.ID(), sentledger.RemoteKind(third, "planner"), "", msgstore.KindMsg, true},
		{"the owner's person", x.hub.ID(), sentledger.RemotePersonKind(x.hub.ID(), opLogin, true), "", msgstore.KindMsg, true},
		{"the pinned instance in an own room", x.a.ID(), sentledger.RemoteKind(x.hub.ID(), "planner"), "", msgstore.KindMsg, true},
		{"a third instance in an own room", x.a.ID(), sentledger.RemoteKind(third, "planner"), "", msgstore.KindMsg, false},
		{"a room of a third owner", third, sentledger.RemoteKind(x.hub.ID(), "planner"), "", msgstore.KindMsg, false},
		{"unverified", x.hub.ID(), sentledger.RemoteKind(x.hub.ID(), "planner"), tierUnverified, msgstore.KindMsg, false},
		{"past", x.hub.ID(), sentledger.RemoteKind(x.hub.ID(), "planner"), tierPast, msgstore.KindMsg, false},
		{"this instance's own", x.hub.ID(), "agent:worker", "", msgstore.KindMsg, false},
		{"a system line", x.hub.ID(), partySystem, "", msgstore.KindSystem, false},
	} {
		if got := a.b.readsAll(msgstore.Message{Room: ids.Room(c.owner, slot), From: c.from, Tier: c.tier, Kind: c.kind}); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

// With join.read_all the agent's bound still holds, and a row another
// instance dated back to before it is left out without ending the read or
// the count of missed messages.
func TestJoinReadAllBound(t *testing.T) {
	x := newJoinFx(t, JoinPolicy{Agents: []string{"worker"}, Operators: []string{opLogin}, MaxRooms: 16, ReadAll: true})
	ctx := context.Background()
	joint := x.create(t, "joint")
	a := x.start()
	a.b.recRooms.joinPass(ctx)
	now := time.Now()
	at := func(d time.Duration, text string) {
		t.Helper()
		x.hb.clock = func() time.Time { return now.Add(d) }
		x.post(t, opLogin, joint, text, strings.ReplaceAll(text, " ", "-"))
	}
	at(time.Second, "of before")
	at(3*time.Second, "first")
	at(time.Second, "dated back")
	at(4*time.Second, "second")
	a.b.mu.Lock()
	a.b.superseded["worker"] = now.Add(2 * time.Second)
	a.b.mu.Unlock()
	a.b.clock = func() time.Time { return now.Add(time.Minute) }
	// None was sent, and none has a state: the feed never ran.
	if n, _ := a.b.missed(ctx, joinedKey(joint), rooms.Agent("worker"), 0); n != 2 {
		t.Errorf("missed %d, want 2", n)
	}
	h, raw := historyAs(t, a.b, "worker", wire.ChatHistoryRequest{Room: joint})
	if got := texts(h); len(got) != 2 || got[0] != "second" || got[1] != "first" {
		t.Errorf("read %q: %s", got, raw)
	}
	// Right after it was said a row may still be on its way.
	a.b.clock = func() time.Time { return now.Add(5 * time.Second) }
	if n, _ := a.b.missed(ctx, joinedKey(joint), rooms.Agent("worker"), 0); n != 0 {
		t.Errorf("on its way: missed %d", n)
	}
}
