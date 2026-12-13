package broker

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/rooms"
)

// joinsAt is a room book that says one party joined one room at one time.
type joinsAt struct {
	room  string
	party rooms.Party
	at    time.Time
}

func (j joinsAt) joined(room string, p rooms.Party) (time.Time, bool) {
	if room == j.room && p == j.party {
		return j.at, true
	}
	return time.Time{}, false
}

// The join bound through the routes the web page reads: a contact added to
// a room reads only what was said from its join, in the history, in a
// page before it and in the room list's last message; an operator, who
// reads every room, is not bounded.
func TestChatRoutesJoinBound(t *testing.T) {
	f := chatBroker(t, withNamed(rooms.Named{Name: "core", Members: []string{"assistant", "scratch"}, People: []string{opLogin, contactLogin}}))
	room := rooms.NamedRoom("core")
	join := time.Now().Add(-time.Hour)
	old1 := f.seed(t, room, rooms.User(opLogin), join.Add(-2*time.Minute), nil)
	old2 := f.seed(t, room, rooms.Agent("scratch"), join.Add(-time.Minute), nil)
	f.b.joins = joinsAt{room: room, party: rooms.User(contactLogin), at: join}

	// Nothing said since the join: no history, no last, and no page before.
	h, code := f.history(t, contactLogin, room)
	if code != 200 || len(h.Messages) != 0 || h.More || h.Unread != 0 {
		t.Fatalf("before any new message: %d %+v", code, h)
	}
	unreadIn := func() int {
		list, _ := f.roomsOf(t, contactLogin)
		for _, r := range list.Rooms {
			if r.ID == f.id(room) {
				return r.Unread
			}
		}
		t.Fatal("the room is not listed")
		return 0
	}
	// The server counts every message past the contact's mark, which it
	// never set: the count is bounded at the join.
	if n := unreadIn(); n != 0 {
		t.Fatalf("the room list counts %d unread from before the join", n)
	}
	if list, _ := f.roomsOf(t, contactLogin); len(list.Rooms) == 0 || func() bool {
		for _, r := range list.Rooms {
			if r.ID == f.id(room) {
				return r.Last != nil
			}
		}
		return true
	}() {
		t.Fatalf("the room list shows a message from before the join: %+v", list)
	}

	fresh := f.seed(t, room, rooms.Agent("scratch"), join.Add(time.Minute), nil)
	h, _ = f.history(t, contactLogin, room)
	if len(h.Messages) != 1 || h.Messages[0].ID != fresh.ID || h.More || h.Unread != 1 {
		t.Fatalf("after the join: %+v", h)
	}
	if n := unreadIn(); n != 1 {
		t.Fatalf("the room list counts %d unread, want 1", n)
	}
	// A page before the fresh one holds nothing from before the join.
	q := url.Values{"login": {contactLogin}, "room": {f.id(room)}, "before": {strconv.FormatUint(fresh.Seq, 10)}}
	rec := callOperator(t, f.b, http.MethodGet, PathOperatorChatHistory+"?"+q.Encode(), "")
	var page ChatHistoryResponse
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &page) != nil || len(page.Messages) != 0 || page.More {
		t.Fatalf("the page before the join: %d %s", rec.Code, rec.Body)
	}
	if list, _ := f.roomsOf(t, contactLogin); func() bool {
		for _, r := range list.Rooms {
			if r.ID == f.id(room) {
				return r.Last == nil || r.Last.ID != fresh.ID
			}
		}
		return true
	}() {
		t.Fatalf("the room list's last: %+v", list)
	}

	op, _ := f.history(t, opLogin, room)
	if len(op.Messages) != 3 || op.Messages[0].ID != old1.ID || op.Messages[1].ID != old2.ID {
		t.Fatalf("the operator is bounded: %+v", op)
	}
}
