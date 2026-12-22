package broker

import (
	"context"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
	"github.com/stevegeek/lever/internal/wire"
)

// A third instance in a room of the hub (S9.4, S9.7 and S4 of the W9
// review). The hub's record lists A (its worker and its login opLogin)
// and Z (its agent bot); Z posts to A's worker.
//
//   - A pins only the hub: the room is shown to opLogin, Z's row marked
//     unverified and not counted unread; the worker does not join;
//   - A pins Z too (a restart): the worker joins and gets Z's row as
//     information, at the first look;
//   - rows a hostile server or member could serve are not delivered: a
//     message id of another instance, a row of a sender whose span has
//     closed since.
func TestJoinedThirdInstance(t *testing.T) {
	hub, a, z := newInstanceKey(t), newInstanceKey(t), newInstanceKey(t)
	ch, cls := realChatServing(t, hub, a, z)
	dir := filepath.Join(t.TempDir(), "recs")
	ctx := context.Background()
	start := func(pins ...identity.Pin) *chatFixture {
		f, halt := onServerIn(t, dir, a, cls[0], func(c *Config) {
			c.Chat.Records.Pins = pins
			c.Chat.Records.PinNames = map[string]string{hub.ID(): "relay", z.ID(): "far"}
			c.Chat.Records.Joins = map[string]JoinPolicy{hub.ID(): {Agents: []string{"worker"}, Operators: []string{opLogin}, MaxRooms: 16}}
		})
		halt()
		return f
	}
	now := signedNow(time.Now())
	room := ids.Room(hub.ID(), ids.PageSlot("0123456789abcdef0123456789abcdef"))
	record := func(rev uint64, at time.Time, botUntil time.Time) {
		span := identity.Span{Since: now}
		members := []identity.Member{
			{Instance: hub.ID(), Span: span, Keys: []identity.KeySpan{{Key: hub.PublicKey(), Span: span}},
				People: []identity.PartySpan{{Name: opLogin, Span: span}}},
			{Instance: a.ID(), Span: span, Keys: []identity.KeySpan{{Key: a.PublicKey(), Span: span}},
				Agents: []identity.PartySpan{{Name: "worker", Span: span}}, People: []identity.PartySpan{{Name: opLogin, Span: span}}},
			{Instance: z.ID(), Span: span, Keys: []identity.KeySpan{{Key: z.PublicKey(), Span: span}},
				Agents: []identity.PartySpan{{Name: "bot", Span: identity.Span{Since: now, Until: botUntil}}}},
		}
		slices.SortFunc(members, func(x, y identity.Member) int { return strings.Compare(x.Instance, y.Instance) })
		raw, err := hub.SignRoom(identity.Record{ID: room, Rev: rev, Time: at, Cut: now, Name: "three", Members: members})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ch.PutRecord(ctx, raw); err != nil {
			t.Fatalf("put rev %d: %v", rev, err)
		}
	}
	record(1, now, time.Time{})
	worker := ids.Party{Kind: ids.KindAgent, Instance: a.ID(), Name: "worker"}.String()
	bot := ids.Party{Kind: ids.KindAgent, Instance: z.ID(), Name: "bot"}.String()
	zRow := func(text string, at time.Time, idOf string) msgstore.Message {
		mid, _ := ids.NewMessage(idOf)
		m := msgstore.Message{ID: mid, Room: room, From: bot, To: []string{worker}, Kind: msgstore.KindMsg, Text: text, Time: at.UTC()}
		m.Sig = z.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text})
		return m
	}

	// A pins the hub only.
	a1 := start(hub.Pin())
	a1.b.recRooms.joinPass(ctx)
	a1.b.roomsFeedPass(ctx)
	if _, err := cls[1].Post(ctx, zRow("from the third instance", time.Now(), z.ID())); err != nil {
		t.Fatalf("Z's post: %v", err)
	}
	a1.b.roomsFeedPass(ctx)
	settle(a1.b)
	if a1.b.roomq().May(rooms.Agent("worker"), rooms.Read, joinedKey(room)) || len(a1.rt.sends()) != 0 {
		t.Fatal("the worker joined a room with an instance A does not pin")
	}
	// The room list first: reading the history marks the room read.
	rs, _ := a1.roomsOf(t, opLogin)
	i := slices.IndexFunc(rs.Rooms, func(r ChatRoom) bool { return r.ID == room })
	if i < 0 || rs.Rooms[i].Unread != 0 {
		t.Fatalf("an unverified row counts unread: %+v", rs.Rooms)
	}
	h, code := a1.history(t, opLogin, joinedKey(room))
	if code != 200 || len(h.Messages) != 1 || !h.Messages[0].Unverified {
		t.Fatalf("opLogin's history %d %+v", code, h)
	}
	// Z dates a row back before opLogin's first sight of the room (gate
	// B, S3): it is not shown, and it does not cut opLogin's history.
	if _, err := cls[1].Post(ctx, zRow("dated back", now, z.ID())); err != nil {
		t.Fatalf("Z's dated-back post: %v", err)
	}
	pg, err := a1.b.readRoomPageWith(ctx, rooms.User(opLogin), joinedKey(room), 0, 50, true)
	if err != nil || pg.cut || len(pg.msgs) != 1 || pg.msgs[0].Text != "from the third instance" {
		t.Fatalf("a dated-back row of another instance cut the page: %v %+v", err, pg)
	}

	// A pins Z too: the worker joins, and Z's row arrives as information
	// at the first look.
	a2 := start(hub.Pin(), z.Pin())
	a2.b.recRooms.joinPass(ctx)
	a2.b.roomsFeedPass(ctx)
	settle(a2.b)
	if s := a2.rt.sends(); len(s) != 1 || s[0].To != "agent:worker" {
		t.Fatalf("Z's row to the worker: %+v", s)
	}
	ah, _ := historyAs(t, a2.b, "worker", wire.ChatHistoryRequest{Room: room})
	if len(ah.Messages) != 1 || ah.Messages[0].Tier != "" || ah.Messages[0].From != "bot@far" {
		t.Fatalf("chat_history = %+v", ah)
	}

	// Rows a hostile server or member serves.
	fr := feedRoom{key: joinedKey(room), id: room, rec: a2.b.recRooms.joinedRecord(room)}
	a2.b.handleRecordRow(ctx, fr, zRow("an id of the hub's", time.Now(), hub.ID()), false)
	// The hub closes bot's span; a row dated inside it, served after.
	closed := signedNow(time.Now())
	inside := zRow("inside the closed span", closed.Add(-time.Millisecond), z.ID())
	record(2, closed, closed)
	a2.b.recRooms.joinPass(ctx)
	fr.rec = a2.b.recRooms.joinedRecord(room)
	a2.b.handleRecordRow(ctx, fr, inside, false)
	settle(a2.b)
	if n := len(a2.rt.sends()); n != 1 {
		t.Fatalf("a hostile row was delivered: %d", n)
	}
	// Each hostile row is dropped for its own reason (gate B, N6).
	a2.b.shared.mu.Lock()
	drops := maps.Clone(a2.b.shared.dropped[room])
	a2.b.shared.mu.Unlock()
	if drops["dropped: message id"] != 1 || drops["sender left"] != 1 {
		t.Fatalf("drop reasons %v", drops)
	}
}
