package broker

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/ids"
)

// A queued room post holds the room's id, never its local key.
func TestQueuedRoomPostHoldsTheRoomID(t *testing.T) {
	f := roomBroker(t, "suspended")
	code, out := f.postAs(t, "op@x", "room:core", "hello all", "k1", false)
	if code != http.StatusCreated {
		t.Fatalf("post %d %+v", code, out)
	}
	q := f.queued(t, "scratch")
	if len(q) != 1 || q[0].Room == nil || q[0].Room.Room != f.b.roomID("room:core") || !ids.ValidRoom(q[0].Room.Room) {
		t.Fatalf("queued %+v", q)
	}
	c, err := ReadQueue(f.queueDir)
	if err != nil || len(c.Entries) != 1 || c.Entries[0].Room != f.b.roomID("room:core") {
		t.Fatalf("ReadQueue %+v %v", c, err)
	}
}

// A queued room post whose id is no room of this instance's now is
// dropped at delivery, with its sender told, as any post the policy no
// longer allows.
func TestQueuedPostForAnUnknownRoomIsDropped(t *testing.T) {
	f := roomBroker(t, "suspended")
	if code, out := f.postAs(t, "op@x", "room:core", "hello", "k1", false); code != http.StatusCreated {
		t.Fatalf("post %d %+v", code, out)
	}
	post := f.queued(t, "scratch")[0]
	m := post
	m.ID = "00000000000000f0"
	r := *post.Room
	r.Room = ids.Room(f.b.chatID.ID(), "named/gone")
	m.Room, m.file = &r, ""
	if _, err := f.b.queue.add(context.Background(), m, "manager"); err != nil {
		t.Fatal(err)
	}
	f.setPhase("scratch", "running")
	f.b.deliverQueued(context.Background(), "scratch")
	settle(f.b)
	if len(f.sentTo("scratch")) != 1 || f.b.queue.count("scratch") != 0 {
		t.Fatalf("sent %d, left %d", len(f.sentTo("scratch")), f.b.queue.count("scratch"))
	}
	if !strings.Contains(f.audit.String(), "no longer a member of the room") {
		t.Fatalf("audit:\n%s", f.audit)
	}
}
