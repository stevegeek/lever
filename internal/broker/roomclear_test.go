package broker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
	"github.com/stevegeek/lever/internal/wire"
)

func clearAs(t *testing.T, b *Broker, login, room string) (int, bool) {
	t.Helper()
	rec := roomsPost(t, b, PathOperatorRoomsClear, RoomClearRequest{Login: login, Room: room})
	var out RoomClearResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out.Pending
}

// clearFixture is a broker with a page room, a configured room and rooms of
// two, and scratch suspended with a queue.
func clearFixture(t *testing.T) *recFixture {
	t.Helper()
	f := newPageFixture(t, func(c *Config) { c.MessageQueue = MessageQueueConfig{Dir: filepath.Join(t.TempDir(), "queue")} })
	f.setPhase("scratch", "suspended")
	return f
}

// A clear of a page room, a configured room and a room of two: nothing
// said before it is shown to anyone, the one line left says who cleared it,
// what waited for a stopped agent is dropped, and the next message is
// delivered and read.
func TestClearHistory(t *testing.T) {
	for _, kind := range []string{"page", "room", "dm"} {
		t.Run(kind, func(t *testing.T) {
			f := clearFixture(t)
			key := rooms.NamedKey("core")
			switch kind {
			case "page":
				key = id2key(f, f.create(t, opLogin, "pair", []string{"scratch"}, nil, false).ID)
			case "dm":
				key = rooms.DirectKey("scratch", opLogin)
			}
			id := f.id(key)
			if r, _ := findRoom(f.roomList(t, opLogin), id); kind != "page" && r.CanClear {
				t.Fatal("a room with no record can be cleared")
			}
			if rec := f.post(t, opLogin, key, "@scratch before", "k1"); rec.Code != http.StatusCreated {
				t.Fatalf("post %d %s", rec.Code, rec.Body)
			}
			settle(f.b)
			if f.b.queue.count("scratch") != 1 {
				t.Fatal("the message does not wait")
			}
			if r, _ := findRoom(f.roomList(t, opLogin), id); !r.CanClear || r.Starts == nil {
				t.Fatalf("room %+v", r)
			}
			before := f.pageRec(t, id)
			if code, pending := clearAs(t, f.b, opLogin, id); code != http.StatusOK || pending {
				t.Fatalf("clear %d %v", code, pending)
			}
			settle(f.b)
			after := f.pageRec(t, id)
			if after.Rev != before.Rev+1 || !after.Cut.After(before.Cut) || after.Name != before.Name || !after.PartyOpen(agentParty("scratch")) {
				t.Fatalf("record %+v", after)
			}
			if srv := f.recs.get(t, id); srv == nil || srv.Rev != after.Rev {
				t.Fatalf("server record %+v", srv)
			}
			if n := f.b.queue.count("scratch"); n != 0 {
				t.Fatalf("%d messages still wait", n)
			}
			if n := f.b.states.len(); n != 0 {
				t.Fatalf("%d states kept", n)
			}
			if rec := f.post(t, opLogin, key, "@scratch after", "k2"); rec.Code != http.StatusCreated {
				t.Fatalf("post after %d %s", rec.Code, rec.Body)
			}
			settle(f.b)
			if f.b.queue.count("scratch") != 1 {
				t.Fatal("a message sent after the clear does not wait")
			}
			h, _ := f.history(t, opLogin, key)
			var got []string
			for _, m := range h.Messages {
				got = append(got, m.Text)
			}
			if len(got) != 2 || !strings.HasSuffix(got[0], " cleared the history") || got[1] != "@scratch after" {
				t.Fatalf("history %q", got)
			}
			ah, _ := historyAs(t, f.b, "scratch", wire.ChatHistoryRequest{Room: id})
			if slices.Contains(texts(ah), "@scratch before") {
				t.Fatalf("the agent reads %v", texts(ah))
			}
		})
	}
}

// Who may not: a contact, another operator in a room of two, and anyone in
// a room that is not this instance's or does not exist. Nothing changes.
func TestClearHistoryRefused(t *testing.T) {
	f := clearFixture(t)
	key := rooms.DirectKey("scratch", opLogin)
	if rec := f.post(t, opLogin, key, "keep me", "k1"); rec.Code != http.StatusCreated {
		t.Fatalf("post %d %s", rec.Code, rec.Body)
	}
	settle(f.b)
	id := f.id(key)
	rev := f.pageRec(t, id).Rev
	if r, ok := findRoom(f.roomList(t, op2Login), id); ok && r.CanClear {
		t.Fatal("another operator is offered it")
	}
	for name, c := range map[string]struct {
		login, room string
		status      int
	}{
		"a contact":        {"c@x", id, http.StatusForbidden},
		"nobody":           {"", id, http.StatusForbidden},
		"another operator": {op2Login, id, http.StatusNotFound},
		"no such room":     {opLogin, testID.ID() + ".r" + strings.Repeat("0", 32), http.StatusNotFound},
		"no message yet":   {opLogin, f.id(rooms.NamedKey("core")), http.StatusNotFound},
	} {
		if code, _ := clearAs(t, f.b, c.login, c.room); code != c.status {
			t.Errorf("%s: %d", name, code)
		}
	}
	if r := f.pageRec(t, id); r.Rev != rev {
		t.Fatalf("the record changed: rev %d, was %d", r.Rev, rev)
	}
}

// A message that waits in memory for a running agent, or was read by the
// feed, is checked again when it is pasted.
func TestClearHistoryWaitingInMemory(t *testing.T) {
	f := clearFixture(t)
	key := rooms.NamedKey("core")
	if rec := f.post(t, opLogin, key, "before", "k1"); rec.Code != http.StatusCreated {
		t.Fatalf("post %d %s", rec.Code, rec.Body)
	}
	settle(f.b)
	cn, slug, _, _ := f.b.identity("scratch")
	d := webDelivery{slug: slug, cn: cn, gen: f.b.queueGeneration(cn, slug),
		p: roomPost{key: key, sender: rooms.User(opLogin), tier: rooms.TierOperator, msg: msgstore.Message{Room: f.id(key), Time: time.Now()}}}
	if why := f.b.stillDeliverable(d); why != "" {
		t.Fatalf("before the clear: %s", why)
	}
	if code, _ := clearAs(t, f.b, opLogin, f.id(key)); code != http.StatusOK {
		t.Fatalf("clear %d", code)
	}
	if why := f.b.stillDeliverable(d); why != clearedWhy {
		t.Fatalf("after the clear: %q", why)
	}
}

// A clear the server takes much later still holds the members' spans at the
// cut, so what they said since is not lost.
func TestFreshenKeepsAClear(t *testing.T) {
	x := newJoinFx(t, JoinPolicy{Agents: []string{"worker"}, MaxRooms: 16})
	id := x.create(t, "joint")
	held, err := x.hb.recRooms.record(id)
	if err != nil {
		t.Fatal(err)
	}
	next := cloneRecord(held)
	raiseCut(&next, held.Time.Add(time.Second))
	if got := freshen(&next, held, x.hub.ID(), held.Time.Add(time.Hour)); !sameContent(&next, &got) {
		t.Fatalf("spans moved: %+v", got.Members)
	}
}

// A queue file with no message time goes by the time it was queued.
func TestClearHistoryOldQueueFile(t *testing.T) {
	at := time.Now()
	m := queuedMsg{QueuedAt: at, Room: &queuedRoom{}}
	if !m.postedAt().Equal(at) {
		t.Fatalf("no time: %v", m.postedAt())
	}
	m.Room.Time = at.Add(-time.Second)
	if !m.postedAt().Equal(m.Room.Time) {
		t.Fatalf("with a time: %v", m.postedAt())
	}
}

// With the chat server not taking the record, the clear stands here: nothing
// old is shown, and the room says it waits.
func TestClearHistoryPending(t *testing.T) {
	f := clearFixture(t)
	key := rooms.NamedKey("core")
	if rec := f.post(t, opLogin, key, "before", "k1"); rec.Code != http.StatusCreated {
		t.Fatalf("post %d %s", rec.Code, rec.Body)
	}
	settle(f.b)
	f.recs.mu.Lock()
	f.recs.putFail = errors.New("down")
	f.recs.mu.Unlock()
	if code, pending := clearAs(t, f.b, opLogin, f.id(key)); code != http.StatusAccepted || !pending {
		t.Fatalf("clear %d %v", code, pending)
	}
	h, _ := f.history(t, opLogin, key)
	for _, m := range h.Messages {
		if m.Text == "before" {
			t.Fatal("the old message is still shown")
		}
	}
	if r, _ := findRoom(f.roomList(t, opLogin), f.id(key)); !r.Pending {
		t.Fatalf("room %+v", r)
	}
}

// A state for a message the server no longer holds is dropped, and the
// states behind it are still written.
func TestStateOfAMissingMessageIsDropped(t *testing.T) {
	f := clearFixture(t)
	f.chat.mu.Lock()
	f.chat.markFail = &chatclient.Error{Status: http.StatusBadRequest, Word: chatserver.WordBadRequest}
	f.chat.mu.Unlock()
	f.b.setState(f.id(rooms.NamedKey("core")), "gone", rooms.User(opLogin), rooms.Agent("scratch"), msgstore.StateFailed)
	if n := f.b.states.len(); n != 0 {
		t.Fatalf("%d states kept", n)
	}
}

// On the real chat server, a room with another instance: the owner's clear
// deletes the rows there, both see when the history starts, the other
// instance cannot clear it, and both go on posting.
func TestClearSharedRoomOnRealServer(t *testing.T) {
	x := newJoinFx(t, JoinPolicy{Agents: []string{"worker"}, Operators: []string{opLogin}, MaxRooms: 16})
	rec := roomsPost(t, x.hb, PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "joint",
		Shared: []RoomInstance{{Instance: x.a.ID(), Agents: []string{"worker"}}}})
	var cr ChatRoom
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &cr) != nil {
		t.Fatalf("create %d %s", rec.Code, rec.Body)
	}
	af := x.start()
	ctx := context.Background()
	af.b.recRooms.joinPass(ctx)
	send := func(text, key string) {
		t.Helper()
		if rec := roomsPost(t, x.hb, PathOperatorChatSend, ChatSendRequest{Login: opLogin, Room: cr.ID, Text: text, Key: key}); rec.Code != http.StatusCreated {
			t.Fatalf("send %d %s", rec.Code, rec.Body)
		}
	}
	send("before", "k1")
	sent := time.Now()
	settle(x.hb)
	if code, _ := clearAs(t, af.b, opLogin, cr.ID); code != http.StatusNotFound {
		t.Fatalf("the other instance clears it: %d", code)
	}
	at := time.Now()
	events, stop := af.b.chatEvents.subscribe()
	defer stop()
	if code, pending := clearAs(t, x.hb, opLogin, cr.ID); code != http.StatusOK || pending {
		t.Fatalf("clear %d %v", code, pending)
	}
	if ms, _, err := x.ch.History(ctx, cr.ID, 0, 0, 0); err != nil || len(ms) != 0 {
		t.Fatalf("the server still holds %v (%v)", ms, err)
	}
	// What waited there from before the clear is dropped, by the message's
	// own time; the worker's read bound is the clear, not this pass.
	if r := af.b.recRooms; r.clearedSince(cr.ID, sent) {
		t.Fatal("cleared before its join pass saw it")
	}
	send("between", "k3")
	time.Sleep(10 * time.Millisecond)
	af.b.recRooms.joinPass(ctx)
	cut := af.b.recRooms.joinedRecord(cr.ID).Cut
	if !af.b.recRooms.clearedSince(cr.ID, sent) || af.b.recRooms.clearedSince(cr.ID, time.Now()) {
		t.Fatal("the other instance does not see the clear")
	}
	if got := af.b.recRooms.joinedBound(joinedKey(cr.ID), rooms.Agent("worker")); !got.Equal(cut) {
		t.Fatalf("the worker reads from %v, cleared at %v", got, cut)
	}
	select {
	case ev := <-events:
		if ev.Room != cr.ID || ev.Kind != "message" {
			t.Fatalf("event %+v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the other instance's page is not told")
	}
	hubRooms := callOperator(t, x.hb, http.MethodGet, PathOperatorChatRooms+"?login="+opLogin, "")
	var hl ChatRoomsResponse
	if json.Unmarshal(hubRooms.Body.Bytes(), &hl) != nil {
		t.Fatal(hubRooms.Body)
	}
	if r, _ := findRoom(hl.Rooms, cr.ID); !r.CanClear || r.Starts == nil || r.Starts.Before(at) {
		t.Fatalf("the owner's room %+v", r)
	}
	send("after", "k2")
	settle(x.hb)
	if ms, _, err := x.ch.History(ctx, cr.ID, 0, 0, 0); err != nil || len(ms) != 2 || ms[1].Text != "after" || ms[0].Seq < 2 {
		t.Fatalf("after the clear %+v (%v)", ms, err)
	}
	worker := ids.Party{Kind: ids.KindAgent, Instance: x.a.ID(), Name: "worker"}
	rc, err := x.hb.recRooms.record(cr.ID)
	if err != nil || !rc.PartyOpen(worker) {
		t.Fatalf("the member is gone: %v", err)
	}
}
