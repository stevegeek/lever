package broker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/rooms"
	"github.com/stevegeek/lever/v2/internal/wire"
)

// told is the missed line on the last message delivered to slug, "" for
// none, after checking that the delivery is want's.
func (f queueFixture) told(t *testing.T, slug, want string) string {
	t.Helper()
	sent := f.sentTo(slug)
	if len(sent) == 0 {
		t.Fatalf("nothing sent to %s, want %q", slug, want)
	}
	lines := strings.Split(sent[len(sent)-1].Body, "\n")
	if lines[len(lines)-1] != want {
		t.Fatalf("the last message to %s is %q, want %q", slug, lines, want)
	}
	for _, l := range lines[1:] {
		if strings.HasPrefix(l, missedLinePrefix) {
			return l
		}
	}
	return ""
}

func missedWords(count string) string {
	return missedLinePrefix + count + " in this room; chat_history shows what was said]"
}

// An agent is told once of the messages it was not sent, whoever was
// addressed, and not of its own, of those it was sent, or of those it read.
func TestMissedMessagesToldOnce(t *testing.T) {
	f := roomBroker(t, "running")
	n := 0
	post := func(text string) {
		t.Helper()
		n++
		if code, out := f.postAs(t, "op@x", "room:core", text, "k"+strings.Repeat("x", n), false); code != 201 {
			t.Fatalf("post %q: %d %+v", text, code, out)
		}
	}
	expect := func(slug, last, want string) {
		t.Helper()
		if got := f.told(t, slug, last); got != want {
			t.Fatalf("%s was told %q, want %q", slug, got, want)
		}
	}
	post("@scratch first")
	expect("scratch", "@scratch first", "")
	post("@worker one")
	post("@worker two")
	expect("worker", "@worker two", "")
	post("@scratch what do you think?")
	expect("scratch", "@scratch what do you think?", missedWords("2 earlier messages"))
	post("@scratch and now?")
	expect("scratch", "@scratch and now?", "")

	// Its own post is not missed; one it was not sent after it is.
	if out := chatSendAs(t, f.b, "scratch", "core", "@worker I will look"); !out.OK {
		t.Fatalf("send %+v", out)
	}
	settle(f.b)
	post("@scratch thanks")
	expect("scratch", "@scratch thanks", "")
	post("@worker three")
	post("@scratch again")
	expect("scratch", "@scratch again", missedWords("1 earlier message"))

	// What it read itself is not missed.
	post("@worker four")
	if h, _ := historyAs(t, f.b, "scratch", wire.ChatHistoryRequest{Room: "core"}); h.Reason != "" {
		t.Fatalf("history %+v", h)
	}
	post("@scratch done?")
	expect("scratch", "@scratch done?", "")
	post("@worker five")
	if h, _ := historyAs(t, f.b, "scratch", wire.ChatHistoryRequest{Room: "core"}); h.Reason != "" {
		t.Fatalf("history %+v", h)
	}
	post("@worker six")
	post("@scratch end")
	expect("scratch", "@scratch end", missedWords("1 earlier message"))
}

// A message that waited in the queue tells of what came before it, and not
// of what came after.
func TestMissedMessagesQueued(t *testing.T) {
	f := roomBroker(t, "suspended")
	post := func(text, key string) {
		t.Helper()
		if code, out := f.postAs(t, "op@x", "room:core", text, key, false); code != 201 {
			t.Fatalf("post %q: %d %+v", text, code, out)
		}
	}
	post("@worker one", "k1")
	// An agent's message wakes nobody, so it waits.
	if out := chatSendAs(t, f.b, "worker", "core", "@scratch look"); !out.OK || len(out.QueuedFor) != 1 {
		t.Fatalf("send %+v", out)
	}
	post("@assistant two", "k2")
	// However busy the room was while it waited.
	for range missedLook + 5 {
		seedMsg(t, f.b, "room:core", rooms.User("op@x"), time.Now(), "@assistant", rooms.Agent("assistant"))
	}
	f.setPhase("scratch", "running")
	f.b.deliverQueued(context.Background(), "scratch")
	if got := f.told(t, "scratch", "@scratch look"); got != missedWords("1 earlier message") {
		t.Fatalf("told %q", got)
	}
}

// Past the look the count is a least number; a room the agent is not in and
// a server that is down give no line.
func TestMissedMessagesBounds(t *testing.T) {
	f := roomBroker(t, "running")
	ctx, at := context.Background(), time.Now().Add(-time.Hour)
	for i := range missedLook + 10 {
		seedMsg(t, f.b, "room:core", rooms.User("op@x"), at.Add(time.Duration(i)*time.Second), "@worker", rooms.Agent("worker"))
	}
	n, more := f.b.missed(ctx, "room:core", rooms.Agent("scratch"), 0)
	if n != missedLook || !more {
		t.Fatalf("missed %d, more %v", n, more)
	}
	if l := f.b.missedLine(ctx, "room:core", rooms.Agent("scratch"), 0); !strings.Contains(l, " at least 50 earlier messages ") {
		t.Fatalf("line %q", l)
	}
	if l := f.b.missedLine(ctx, "room:club", rooms.Agent("assistant"), 0); l != "" {
		t.Fatalf("a room it is not in: %q", l)
	}
	chatOf(t, f.b).setFail(errors.New("down"))
	if l := f.b.missedLine(ctx, "room:core", rooms.Agent("scratch"), 0); l != "" {
		t.Fatalf("with the server down: %q", l)
	}
}

// Only what chat_history would show the agent is counted: nothing from
// before it joined, and no contact's post while it is fenced.
func TestMissedMessagesOnlyReadable(t *testing.T) {
	f := roomBroker(t, "running")
	ctx, now, scratch := context.Background(), time.Now(), rooms.Agent("scratch")
	for i := range 3 {
		seedMsg(t, f.b, "room:core", rooms.User("op@x"), now.Add(time.Duration(i-3)*time.Hour), "@worker", rooms.Agent("worker"))
	}
	f.b.joins = fixedJoins{"room:core agent:scratch": now.Add(-90 * time.Minute)}
	if n, more := f.b.missed(ctx, "room:core", scratch, 0); n != 1 || more {
		t.Fatalf("after the join: missed %d, more %v", n, more)
	}
	seedMsg(t, f.b, "room:club", rooms.User("op@x"), now.Add(-2*time.Minute), "@worker", rooms.Agent("worker"))
	seedMsg(t, f.b, "room:club", rooms.User("c@x"), now.Add(-time.Minute), "@worker", rooms.Agent("worker"))
	f.b.contactSession = func(string) error { return errors.New("stale") }
	if n, _ := f.b.missed(ctx, "room:club", scratch, 0); n != 1 {
		t.Fatalf("fenced: missed %d", n)
	}
	f.b.contactSession = func(string) error { return nil }
	if n, _ := f.b.missed(ctx, "room:club", scratch, 0); n != 2 {
		t.Fatalf("fresh: missed %d", n)
	}
}

// A message from another instance tells of the gap before it too, once.
func TestMissedMessagesForeign(t *testing.T) {
	x := newJoinFx(t, JoinPolicy{Agents: []string{"scratch", "worker"}, Operators: []string{opLogin}, MaxRooms: 16})
	ctx := context.Background()
	raw, _ := json.Marshal(RoomCreateRequest{Login: opLogin, Name: "joint", Shared: []RoomInstance{{Instance: x.a.ID(), Agents: []string{"scratch", "worker"}}}})
	rec := callOperator(t, x.hb, http.MethodPost, PathOperatorRoomsCreate, string(raw))
	var joint ChatRoom
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &joint) != nil {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	a := x.start()
	a.b.recRooms.joinPass(ctx)
	a.b.roomsFeedPass(ctx)
	// scratch answers the hub's operator: worker is not sent it.
	if out := chatSendAs(t, a.b, "scratch", joint.ID, "@op@relay a word"); !out.OK || len(out.DeliveredTo) != 0 {
		t.Fatalf("send %+v", out)
	}
	settle(a.b)
	last := func(text, idem string) string {
		t.Helper()
		x.post(t, opLogin, joint.ID, text, idem)
		a.b.roomsFeedPass(ctx)
		settle(a.b)
		for _, o := range a.rt.sends() {
			if o.To == "agent:worker" && strings.HasSuffix(o.Body, "\n"+text) {
				return o.Body
			}
		}
		t.Fatalf("%q not delivered to worker: %+v", text, a.rt.sends())
		return ""
	}
	if body := last("hello", "k1"); !strings.Contains(body, "\n"+missedWords("1 earlier message")+"\n") {
		t.Fatalf("no line: %q", body)
	}
	if body := last("again", "k2"); strings.Contains(body, missedLinePrefix) {
		t.Fatalf("told twice: %q", body)
	}
}
