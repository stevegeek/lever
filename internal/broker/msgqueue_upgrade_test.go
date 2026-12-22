package broker

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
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
	if err != nil || len(c.Entries) != 1 || c.Earlier() != 0 || c.Entries[0].Room != f.b.roomID("room:core") {
		t.Fatalf("ReadQueue %+v %v", c, err)
	}
}

// Design 5.3 and section 9, the upgrade row: a non-empty queue left by an
// earlier 2.0 pre-release. ReadQueue counts its room posts (the number the
// start's refusal gives); the first sweep drops them with an audit line
// that names the agent, the sender and the time, never the text; a note
// with no room and a room post of this version are kept and delivered.
func TestQueueOfAnEarlierPreRelease(t *testing.T) {
	f := roomBroker(t, "suspended")
	code, out := f.postAs(t, "op@x", "room:core", "posted on this version", "k1", false)
	if code != http.StatusCreated {
		t.Fatalf("post %d %+v", code, out)
	}
	if rec := postNote(t, f.b, `{"to":"scratch","body":"a note with no room"}`); rec.Code != http.StatusOK {
		t.Fatalf("note %d %s", rec.Code, rec.Body)
	}
	cur := f.queued(t, "scratch")
	var post queuedMsg
	for _, m := range cur {
		if m.Room != nil {
			post = m
		}
	}
	if post.Room == nil {
		t.Fatalf("no room post queued: %+v", cur)
	}
	// Two files as the earlier pre-release wrote them: the room's local key
	// where the id now is.
	for i, key := range []string{"room:core", "dm:scratch/op@x"} {
		m := post
		m.ID = "00000000000000e" + string(rune('0'+i))
		m.Body = "secret text of an earlier pre-release"
		r := *post.Room
		r.Room = key
		m.Room = &r
		m.file = ""
		if _, err := f.b.queue.add(context.Background(), m, "manager"); err != nil {
			t.Fatal(err)
		}
	}
	c, err := ReadQueue(f.queueDir)
	if err != nil || len(c.Entries) != 4 || c.Earlier() != 2 {
		t.Fatalf("ReadQueue %+v %v", c, err)
	}
	f.setPhase("scratch", "running")
	f.b.deliverQueued(context.Background(), "scratch")
	settle(f.b)
	f.b.queueJobs.Wait()
	if n := f.b.queue.count("scratch"); n != 0 {
		t.Fatalf("%d left in the queue", n)
	}
	bodies := []string{}
	for _, o := range f.sentTo("scratch") {
		bodies = append(bodies, o.Body)
	}
	all := strings.Join(bodies, "\n---\n")
	if len(bodies) != 2 || !strings.Contains(all, "posted on this version") || !strings.Contains(all, "a note with no room") ||
		strings.Contains(all, "earlier pre-release") {
		t.Fatalf("delivered %q", bodies)
	}
	if got := f.stored(t, "room:core", out.Message.ID); got["scratch"] != msgstore.StateDelivered {
		t.Fatalf("the current post's state %v", got)
	}
	log := f.audit.String()
	if n := strings.Count(log, "queued by an earlier 2.0 pre-release"); n != 2 {
		t.Fatalf("%d drop lines in the audit:\n%s", n, log)
	}
	for _, want := range []string{"queue->agent:scratch", "queued_at", "user:op@x"} {
		if !strings.Contains(log, want) {
			t.Errorf("audit has no %q", want)
		}
	}
	if strings.Contains(log, "secret text") {
		t.Fatal("the audit holds a dropped message's text")
	}
	if c, err := ReadQueue(f.queueDir); err != nil || len(c.Entries) != 0 {
		t.Fatalf("after: %+v %v", c, err)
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
