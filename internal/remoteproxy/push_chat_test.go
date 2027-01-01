package remoteproxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/webpush"
)

var t0 = time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second) // generous: -race under load
	for time.Now().Before(deadline) {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

type triggerEnv struct {
	p     *Push
	g     *gate
	fs    *fakeSender
	chat  *fakeChat
	lines *lockedLines
	now   time.Time
	sched []string
}

// newTriggerEnv: operator op@x and contact c@x (agents [w1], see [w2]), with
// the fake broker chat.
func newTriggerEnv(t *testing.T, mods ...func(*Config)) *triggerEnv {
	t.Helper()
	page := newPageHub(t)
	e := &triggerEnv{fs: &fakeSender{}, chat: newFakeChat(), lines: &lockedLines{}, now: t0}
	cfg, p := pushConfig(t, page, e.fs, e.lines)
	cfg.Chat = e.chat
	cfg.Handles = map[string]string{chatOp: "op", "c@x": "client"}
	for _, m := range mods {
		m(&cfg)
	}
	e.g = newTestHandler(cfg).(*gate)
	e.p = p
	p.now = func() time.Time { return e.now }
	return e
}

// check decides (login, room) with page as the room's newest page.
func (e *triggerEnv) check(login, room string, page ChatPage, catchUp bool) error {
	e.chat.setPage(login, room, page)
	return e.p.check(context.Background(), login, room, nil, catchUp, func(r string, after time.Duration) {
		e.sched = append(e.sched, fmt.Sprintf("%s %s", r, after))
	})
}

// open is login's read route in room, with Run's store of the mark.
func (e *triggerEnv) open(login, room string) {
	e.p.opened(login, room)
	for len(e.p.opens) > 0 {
		o := <-e.p.opens
		e.p.store.SetOpened(o.login, o.room)
	}
}

// agentPost is w1's post to the whole room.
func agentPost(id string, at time.Time) ChatMessage {
	return ChatMessage{ID: id, Kind: "msg", FromKind: "agent", From: "w1", Text: "secret text", Time: at}
}

// unread is a page of ms, all unread.
func unread(ms ...ChatMessage) ChatPage { return ChatPage{Messages: ms, Unread: len(ms)} }

func TestCheckPushesANewMessageWithoutText(t *testing.T) {
	e := newTriggerEnv(t)
	e.p.store.Add(chatOp, sub("op"))
	e.p.store.SetMark(chatOp, roomOpW1, PushMark{ID: "m0", At: t0.Add(-time.Minute)})
	if err := e.check(chatOp, roomOpW1, unread(agentPost("m1", t0)), false); err != nil {
		t.Fatal(err)
	}
	sent := e.fs.all()
	if len(sent) != 1 || !strings.HasSuffix(sent[0], ` {"v":1,"room":"`+roomOpW1+`"}`) || strings.Contains(sent[0], "secret") {
		t.Fatalf("sent %v", sent)
	}
	if m, _ := e.p.store.Mark(chatOp, roomOpW1); m.ID != "m1" || !m.At.Equal(t0) {
		t.Fatalf("mark %+v", m)
	}
	// The same message again: no second push.
	if err := e.check(chatOp, roomOpW1, unread(agentPost("m1", t0)), false); err != nil || len(e.fs.all()) != 1 {
		t.Fatalf("a second push for one message: %v %v", err, e.fs.all())
	}
}

// A room of another owner pushes once before the login opened it, then
// nothing until it does. The mark still moves, so nothing pushes later for
// what came before.
func TestCheckOnePushForAnUnopenedForeignRoom(t *testing.T) {
	e := newTriggerEnv(t)
	e.p.store.Add(chatOp, sub("op"))
	e.p.store.SetMark(chatOp, roomCore, PushMark{ID: "m0", At: t0.Add(-time.Minute)})
	e.p.setForeign(chatOp, map[string]bool{roomCore: true})
	// What pushes nothing anywhere spends no knock.
	quiet := []ChatMessage{agentPost("a1", t0.Add(-9*time.Second)), agentPost("a2", t0.Add(-8*time.Second)), agentPost("a3", t0.Add(-7*time.Second))}
	quiet[0].Unverified, quiet[1].Past, quiet[2].To = true, true, []string{"w2"}
	for _, m := range quiet {
		if err := e.check(chatOp, roomCore, unread(m), false); err != nil || len(e.fs.all()) != 0 {
			t.Fatalf("%s pushed: %v %v", m.ID, err, e.fs.all())
		}
	}
	if err := e.check(chatOp, roomCore, unread(agentPost("m0a", t0.Add(-time.Second))), false); err != nil || len(e.fs.all()) != 1 {
		t.Fatalf("no knock: %v %v", err, e.fs.all())
	}
	e.now = t0.Add(2 * time.Minute) // past the room's slot
	if err := e.check(chatOp, roomCore, unread(agentPost("m1", t0)), false); err != nil || len(e.fs.all()) != 1 || len(e.sched) != 0 {
		t.Fatalf("a second push for an unopened room: %v %v %v", err, e.fs.all(), e.sched)
	}
	if m, _ := e.p.store.Mark(chatOp, roomCore); m.ID != "m1" {
		t.Fatalf("mark %+v", m)
	}
	// The chat server's read mark does not open it: the server
	// or the owner could set it.
	page := unread(agentPost("m2", t0.Add(time.Second)))
	page.Read = "m1"
	if err := e.check(chatOp, roomCore, page, false); err != nil || len(e.fs.all()) != 1 {
		t.Fatalf("pushed on the server's read mark: %v %v", err, e.fs.all())
	}
	// The login's own read route on this page does.
	e.open(chatOp, roomCore)
	if !e.p.store.Opened(chatOp, roomCore) {
		t.Fatal("the opened mark is not stored")
	}
	if err := e.check(chatOp, roomCore, unread(agentPost("m3", t0.Add(2*time.Second))), false); err != nil || len(e.fs.all()) != 2 {
		t.Fatalf("no push once opened: %v %v", err, e.fs.all())
	}
	// A room no longer listed forgets it; a room not of another owner is
	// never recorded.
	e.p.setForeign(chatOp, map[string]bool{})
	e.open(chatOp, roomCore)
	if e.p.store.Opened(chatOp, roomCore) {
		t.Fatal("an opened mark outlived its listing, or a room of this instance was recorded")
	}
}

// Who a message pushes for: a mention of the login's handle, by anyone but
// itself, or an agent's post to the whole room. Never a post addressed to
// others, a person's post to the whole room, or a
// system line.
func TestCheckPushesOnlyMessagesForTheLogin(t *testing.T) {
	at := t0
	msg := func(fromKind, from string, to []string, mod func(*ChatMessage)) ChatMessage {
		at = at.Add(time.Second)
		m := ChatMessage{ID: fmt.Sprint("m", at.Unix()), Kind: "msg", FromKind: fromKind, From: from, To: to, Text: "x", Time: at}
		if mod != nil {
			mod(&m)
		}
		return m
	}
	for _, c := range []struct {
		name string
		m    ChatMessage
		push bool
	}{
		{"an agent to the whole room", msg("agent", "w1", nil, nil), true},
		{"an agent mentions the login", msg("agent", "w1", []string{"w2", "op"}, nil), true},
		{"a contact mentions the login", msg("user", "client", []string{"op"}, nil), true},
		{"an agent to another agent", msg("agent", "w1", []string{"w2"}, nil), false},
		{"a person to the whole room", msg("user", "client", nil, nil), false},
		{"the login's own post", msg("user", "op", []string{"op"}, func(m *ChatMessage) { m.Mine = true }), false},
		{"a system line", msg("system", "", nil, func(m *ChatMessage) { m.Kind = "system" }), false},
		{"another instance's agent", msg("remote", "w9", nil, func(m *ChatMessage) { m.Instance = "lab" }), true},
		{"a past row", msg("remote", "w9", []string{"op"}, func(m *ChatMessage) { m.Instance, m.Past = "lab", true }), false},
		{"an unverified row", msg("remote", "w9", []string{"op"}, func(m *ChatMessage) { m.Instance, m.Unverified = "lab", true }), false},
	} {
		e := newTriggerEnv(t)
		e.p.store.Add(chatOp, sub("op"))
		e.p.store.SetMark(chatOp, roomCore, PushMark{ID: "m0", At: t0})
		if err := e.check(chatOp, roomCore, unread(c.m), false); err != nil {
			t.Fatal(err)
		}
		if got := len(e.fs.all()) == 1; got != c.push {
			t.Errorf("%s: pushed %v, want %v", c.name, got, c.push)
		}
		if m, _ := e.p.store.Mark(chatOp, roomCore); m.ID != c.m.ID {
			t.Errorf("%s: mark %+v", c.name, m)
		}
	}
}

// A shared room (finding 4.6): an agent of another instance answering the
// whole room pushes for a member as this instance's agent does, and does
// not spend the "waiting" slot of a local agent of that name; a person of
// that instance, or a remote agent addressing others, does not push.
func TestPushForRemoteMessage(t *testing.T) {
	remote := func(from, person string, to []string) ChatMessage {
		return ChatMessage{ID: "m1", Kind: "msg", FromKind: "remote", From: from, Person: person, Instance: "other", To: to, Text: "x", Time: t0.Add(time.Second)}
	}
	for _, c := range []struct {
		name string
		m    ChatMessage
		push bool
	}{
		{"a remote agent to the whole room", remote("w1", "", nil), true},
		{"a remote agent mentions the login", remote("w1", "", []string{"op"}), true},
		{"a remote agent to another agent", remote("w1", "", []string{"w2"}), false},
		{"a remote person to the whole room", remote("", "p@x", nil), false},
	} {
		e := newTriggerEnv(t)
		e.p.store.Add(chatOp, sub("op"))
		e.p.store.SetMark(chatOp, roomCore, PushMark{ID: "m0", At: t0})
		if err := e.check(chatOp, roomCore, unread(c.m), false); err != nil {
			t.Fatal(err)
		}
		if got := len(e.fs.all()) == 1; got != c.push {
			t.Errorf("%s: pushed %v, want %v", c.name, got, c.push)
		}
		if wait, _ := e.p.takeSlot(chatOp, "w1"); wait != 0 {
			t.Errorf("%s: the remote agent spent the local agent's slot", c.name)
		}
	}
}

// A message at or before the login's read mark never pushes, nor does a
// page with nothing unread.
func TestCheckNoPushWhenRead(t *testing.T) {
	e := newTriggerEnv(t)
	e.p.store.Add(chatOp, sub("op"))
	e.p.store.SetMark(chatOp, roomOpW1, PushMark{ID: "m0", At: t0.Add(-time.Minute)})
	page := ChatPage{Messages: []ChatMessage{agentPost("m1", t0)}}
	if err := e.check(chatOp, roomOpW1, page, false); err != nil {
		t.Fatal(err)
	}
	page = ChatPage{Messages: []ChatMessage{agentPost("m2", t0.Add(time.Second)), agentPost("m3", t0.Add(2*time.Second))}, Read: "m3", Unread: 1}
	if err := e.check(chatOp, roomOpW1, page, false); err != nil {
		t.Fatal(err)
	}
	if len(e.fs.all()) != 0 {
		t.Fatal("pushed a message the login has read")
	}
	if m, _ := e.p.store.Mark(chatOp, roomOpW1); m.ID != "m3" {
		t.Fatalf("mark %+v, want moved to m3", m)
	}
}

// A room the login may not read is no push and no mark, whatever an event
// said.
func TestCheckRoomTheLoginMayNotRead(t *testing.T) {
	e := newTriggerEnv(t)
	e.p.store.Add("c@x", sub("c"))
	e.chat.setPage(chatOp, roomOpW1, unread(agentPost("m1", t0)))
	if err := e.p.check(context.Background(), "c@x", roomOpW1, nil, false, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.p.store.Mark("c@x", roomOpW1); ok || len(e.fs.all()) != 0 {
		t.Fatalf("a push or a mark for a room the contact is not in: %v", e.fs.all())
	}
	e.chat.histErr = errors.New("broker down")
	if err := e.p.check(context.Background(), "c@x", roomCW1, nil, false, nil); !errors.Is(err, errCheck) {
		t.Fatalf("a failed read: %v, want errCheck", err)
	}
}

// A message's time is its sender's word: one dated ahead does not silence
// the ones after it, and nothing pushes twice, after a restart, once the
// marked message is gone, or when the server shows older rows again.
func TestCheckGoesByTheServersOrder(t *testing.T) {
	e := newTriggerEnv(t)
	e.p.store.Add(chatOp, sub("op"))
	e.p.store.SetMark(chatOp, roomCore, PushMark{ID: "m0", At: t0.Add(-time.Minute)})
	step := func(what string, pushes int, ms ...ChatMessage) {
		t.Helper()
		last := ms[len(ms)-1]
		e.now = e.now.Add(2 * time.Minute) // past the room's slot
		for range 2 {
			e.chat.setPage(chatOp, roomCore, unread(ms...))
			if err := e.p.check(context.Background(), chatOp, roomCore, &last, false, nil); err != nil || len(e.fs.all()) != pushes {
				t.Fatalf("%s: %d pushes, want %d (%v)", what, len(e.fs.all()), pushes, err)
			}
		}
	}
	ahead := agentPost("m1", t0.Add(12*time.Minute))
	m2, m3, m4 := agentPost("m2", t0.Add(3*time.Minute)), agentPost("m3", t0.Add(5*time.Minute)), agentPost("m4", t0.Add(9*time.Minute))
	step("one dated ahead", 1, ahead)
	step("an honest one after it", 2, ahead, m2)
	step("one more", 3, ahead, m2, m3)
	// The proxy starts again on the stored marks.
	again, err := OpenPushStore(filepath.Dir(e.p.store.path), []string{chatOp, "c@x"})
	if err != nil {
		t.Fatal(err)
	}
	e.p.store = again
	step("after a restart", 3, ahead, m2, m3)
	// The marked message is gone: what is older does not push again.
	step("older rows, renumbered", 3, agentPost("m0", t0.Add(-time.Minute)), m2)
	// A mark on a message dated ahead that is then cleared away.
	e.p.store.SetMark(chatOp, roomCore, nextMark(PushMark{}, agentPost("m9", e.now.Add(10*time.Minute)), t0.Add(8*time.Minute)))
	step("after a clear", 4, m4)
	// A backdated message pushes, and the mark's time stays: with that message
	// gone, the one before it is not new again.
	step("a backdated one", 5, m4, agentPost("m5", t0))
	step("which then goes", 5, m4)
}

func TestCheckCatchUp(t *testing.T) {
	e := newTriggerEnv(t)
	e.p.store.Add(chatOp, sub("op"))
	// First sight on a catch-up: the mark only.
	if err := e.check(chatOp, roomOpW1, unread(agentPost("m1", t0)), true); err != nil || len(e.fs.all()) != 0 {
		t.Fatalf("first sight: %v %v", err, e.fs.all())
	}
	// A newer message stored while the stream was down: pushed.
	if err := e.check(chatOp, roomOpW1, unread(agentPost("m2", t0.Add(time.Minute))), true); err != nil || len(e.fs.all()) != 1 {
		t.Fatalf("a missed message: %v %v", err, e.fs.all())
	}
}

func TestCheckCatchUpEmptyChatThenMessage(t *testing.T) {
	e := newTriggerEnv(t)
	e.p.store.Add(chatOp, sub("op"))
	if err := e.check(chatOp, roomOpW1, ChatPage{}, true); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.p.store.Mark(chatOp, roomOpW1); !ok {
		t.Fatal("an empty room left no mark")
	}
	if err := e.check(chatOp, roomOpW1, unread(agentPost("m1", t0)), true); err != nil || len(e.fs.all()) != 1 {
		t.Fatalf("the first message of a seen empty room: %v %v", err, e.fs.all())
	}
}

func TestCheckCatchUpSkipsOldMessages(t *testing.T) {
	e := newTriggerEnv(t)
	e.p.store.Add(chatOp, sub("op"))
	e.p.store.SetMark(chatOp, roomOpW1, PushMark{ID: "m0", At: t0.Add(-3 * time.Hour)})
	if err := e.check(chatOp, roomOpW1, unread(agentPost("m1", t0.Add(-2*time.Hour))), true); err != nil || len(e.fs.all()) != 0 {
		t.Fatalf("an old message pushed on a catch-up: %v %v", err, e.fs.all())
	}
	if m, _ := e.p.store.Mark(chatOp, roomOpW1); m.ID != "m1" {
		t.Fatalf("mark %+v", m)
	}
}

func TestCheckCoalescesPerLoginAndRoom(t *testing.T) {
	e := newTriggerEnv(t)
	e.p.store.Add(chatOp, sub("op"))
	e.p.store.SetMark(chatOp, roomOpW1, PushMark{ID: "m0", At: t0.Add(-time.Minute)})
	_ = e.check(chatOp, roomOpW1, unread(agentPost("m1", t0)), false)
	e.now = t0.Add(10 * time.Second)
	_ = e.check(chatOp, roomOpW1, unread(agentPost("m1", t0), agentPost("m2", t0.Add(5*time.Second))), false)
	if n := len(e.fs.all()); n != 1 {
		t.Fatalf("%d pushes within the slot", n)
	}
	if len(e.sched) != 1 || e.sched[0] != roomOpW1+" 50s" {
		t.Fatalf("trailing check %v", e.sched)
	}
	if m, _ := e.p.store.Mark(chatOp, roomOpW1); m.ID != "m1" {
		t.Fatalf("the held message moved the mark: %+v", m)
	}
	// The agent's own "waiting" push is held back by the message push.
	if wait, _ := e.p.takeSlot(chatOp, "w1"); wait <= 0 {
		t.Fatal("the agent's slot was not taken")
	}
}

func TestCheckFailedMarkFreesTheSlot(t *testing.T) {
	e := newTriggerEnv(t)
	e.p.store.Add(chatOp, sub("op"))
	e.p.store.SetMark(chatOp, roomOpW1, PushMark{ID: "m0", At: t0.Add(-time.Minute)})
	if err := os.Chmod(e.p.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(e.p.dir, 0o700) })
	if err := e.check(chatOp, roomOpW1, unread(agentPost("m1", t0)), false); !errors.Is(err, errCheck) {
		t.Fatalf("a failed mark: %v, want errCheck", err)
	}
	if len(e.fs.all()) != 0 {
		t.Fatal("pushed without a stored mark")
	}
	os.Chmod(e.p.dir, 0o700)
	e.now = t0.Add(time.Second)
	if err := e.check(chatOp, roomOpW1, unread(agentPost("m1", t0)), false); err != nil || len(e.fs.all()) != 1 || len(e.sched) != 0 {
		t.Fatalf("the retry: %v, sent %v, scheduled %v: the failed write kept the slot", err, e.fs.all(), e.sched)
	}
}

func TestPushReadsOfARevokedLoginAreEmpty(t *testing.T) {
	e := newTriggerEnv(t)
	rev := &revocation{}
	e.g.cfg.LoginCurrent = rev.current
	rev.revoke(chatOp)
	e.chat.setPage(chatOp, roomOpW1, unread(agentPost("m1", t0)))
	got, err := e.g.pushRooms(context.Background(), chatOp)
	if err != nil || len(got) != 0 {
		t.Fatalf("%v %v", got, err)
	}
	if page, err := e.g.pushHistory(context.Background(), chatOp, roomOpW1); err != nil || len(page.Messages) != 0 {
		t.Fatalf("%v %v", page, err)
	}
	e.g.cfg.Chat = nil
	if _, err := e.g.pushRooms(context.Background(), "c@x"); err == nil {
		t.Fatal("no backend answered")
	}
}

func TestNotifyDeletesGoneAndKeepsFailed(t *testing.T) {
	e := newTriggerEnv(t)
	e.p.store.Add(chatOp, sub("gone"))
	e.p.store.Add(chatOp, sub("busy"))
	e.fs.err = func(s webpush.Subscription) error {
		if strings.HasSuffix(s.Endpoint, "/gone") {
			return &webpush.HTTPError{Status: 410}
		}
		return &webpush.HTTPError{Status: 500}
	}
	e.p.notify(context.Background(), chatOp, "w1", false)
	subs := e.p.store.Subs(chatOp)
	if len(subs) != 1 || !strings.HasSuffix(subs[0].Endpoint, "/busy") {
		t.Fatalf("subs %v", subs)
	}
	b, _ := json.Marshal(e.lines.all())
	if !strings.Contains(string(b), string(DecisionPushGone)) || !strings.Contains(string(b), string(DecisionPushFailed)) ||
		strings.Contains(string(b), "/fcm/send/") {
		t.Fatalf("audit %s", b)
	}
	sum := ReadPushSummary(e.p.dir)
	if sum.Last == nil || sum.Last.Host != "fcm.googleapis.com" {
		t.Fatalf("status %+v", sum.Last)
	}
}

// TestNotifySendsConcurrently: the sends to a login's subscriptions are all
// under way at once: each waits until the last one has begun.
func TestNotifySendsConcurrently(t *testing.T) {
	e := newTriggerEnv(t)
	for i := range maxSubsPerLogin {
		e.p.store.Add(chatOp, sub(fmt.Sprint("s", i)))
	}
	var begun atomic.Int32
	all := make(chan struct{})
	e.fs.hook = func(ctx context.Context) {
		if begun.Add(1) == maxSubsPerLogin {
			close(all)
		}
		select {
		case <-all:
		case <-ctx.Done():
			t.Error("a send ended before the others began: they ran one by one")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	e.p.notify(ctx, chatOp, "w1", false)
	if n := len(e.fs.all()); n != maxSubsPerLogin {
		t.Fatalf("%d sends", n)
	}
}

func TestNotifyShutdownCapsTheSends(t *testing.T) {
	e := newTriggerEnv(t)
	e.p.store.Add(chatOp, sub("slow"))
	e.p.shutdownGrace = 50 * time.Millisecond
	entered := make(chan struct{})
	e.fs.hook = func(c context.Context) {
		close(entered)
		select {
		case <-c.Done():
		case <-time.After(5 * time.Second):
			t.Error("the send outlived the shutdown cap")
		}
	}
	done := make(chan struct{})
	go func() { e.p.notify(context.Background(), chatOp, "w1", false); close(done) }()
	<-entered
	start := time.Now()
	e.p.stop()
	<-done
	if d := time.Since(start); d > time.Second {
		t.Fatalf("notify returned %v after the shutdown", d)
	}
}

// A sent push is audited with the status the push service answered.
func TestPushSentRecordsTheServicesStatus(t *testing.T) {
	e := newTriggerEnv(t)
	e.fs.status = http.StatusAccepted
	e.p.store.Add(chatOp, sub("op"))
	e.p.store.SetMark(chatOp, "w1", PushMark{ID: "m0", At: t0.Add(-time.Minute)})
	_ = e.check(chatOp, roomOpW1, unread(agentPost("m1", t0)), false)
	var sent []AuditLine
	for _, l := range e.lines.all() {
		if l.Decision == DecisionPushSent {
			sent = append(sent, l)
		}
	}
	if len(sent) != 1 || sent[0].Status != http.StatusAccepted {
		t.Fatalf("push-sent lines %+v, want one with status 202", sent)
	}
}

// TestSchedulerKeepsACatchUpFlag: an event for a key that a catch-up pass
// already waits for does not turn that pass into a plain check.
func TestSchedulerKeepsACatchUpFlag(t *testing.T) {
	q := newPushScheduler(context.Background(), &Push{debounce: time.Millisecond}, chatOp)
	q.add("", 0, true)
	q.add("", 0, false)
	q.add("w1", 0, false)
	if !q.catch[""] || q.catch["w1"] {
		t.Fatalf("catch %v", q.catch)
	}
}

func TestSchedulerRetryBackoffDoubles(t *testing.T) {
	p := &Push{debounce: time.Millisecond, backoffMin: 100 * time.Millisecond, backoffMax: 350 * time.Millisecond}
	q := newPushScheduler(context.Background(), p, chatOp)
	for i, want := range []time.Duration{100, 200, 350, 350} {
		start := time.Now()
		q.retry("k", false)
		q.mu.Lock()
		got := q.due["k"].Sub(start)
		delete(q.due, "k")
		q.mu.Unlock()
		if d := got - want*time.Millisecond; d < 0 || d > 30*time.Millisecond {
			t.Errorf("retry %d waits %v, want %v", i+1, got, want*time.Millisecond)
		}
	}
}

// A failed room list is retried, a bounded number of times, and a success
// resets the count.
func TestSchedulerRetriesAFailedRoomList(t *testing.T) {
	e := newTriggerEnv(t)
	e.p.store.Add(chatOp, sub("op"))
	e.p.debounce, e.p.backoffMin, e.p.backoffMax = time.Millisecond, time.Millisecond, time.Millisecond
	q := newPushScheduler(context.Background(), e.p, chatOp)
	run := func(fail bool) bool {
		e.chat.mu.Lock()
		e.chat.roomsErr = nil
		if fail {
			e.chat.roomsErr = errors.New("broker down")
		}
		e.chat.mu.Unlock()
		q.mu.Lock()
		q.due[""] = time.Now().Add(-time.Millisecond)
		q.mu.Unlock()
		q.runDue()
		q.mu.Lock()
		defer q.mu.Unlock()
		_, again := q.due[""]
		return again
	}
	if !run(true) {
		t.Fatal("a failed check was not retried")
	}
	if run(false) {
		t.Fatal("a successful check was scheduled again")
	}
	for i := range maxCheckRetries {
		if !run(true) {
			t.Fatalf("failure %d after a success was not retried: the count was not reset", i+1)
		}
	}
	if run(true) {
		t.Fatal("the retries did not stop")
	}
}

// A pass over every room checks only the rooms the login is a member of:
// an operator reads every room, but is pushed only for its own.
func TestSchedulerChecksOnlyTheLoginsRooms(t *testing.T) {
	e := newTriggerEnv(t)
	e.p.store.Add(chatOp, sub("op"))
	rs, _ := e.chat.Rooms(context.Background(), chatOp)
	rs[2].CanPost = false // core: read by rule 6 only
	e.chat.setRooms(chatOp, rs)
	for _, room := range []string{roomOpW1, roomCore} {
		e.p.store.SetMark(chatOp, room, PushMark{ID: "m0", At: t0.Add(-time.Minute)})
		e.chat.setPage(chatOp, room, unread(agentPost("m-"+room, t0)))
	}
	q := newPushScheduler(context.Background(), e.p, chatOp)
	q.mu.Lock()
	q.due[""] = time.Now().Add(-time.Millisecond)
	q.mu.Unlock()
	q.runDue()
	sent := e.fs.all()
	if len(sent) != 1 || !strings.Contains(sent[0], roomOpW1) {
		t.Fatalf("pushes %v, want one for the operator's own room", sent)
	}
}

type runEnv struct {
	*triggerEnv
	cancel context.CancelFunc
	done   chan struct{}
}

// startRun runs the push and the chat events, after before, once the
// first catch-up of every subscribed login has set its marks.
func startRun(t *testing.T, before func(e *runEnv), mods ...func(*Config)) *runEnv {
	t.Helper()
	e := &runEnv{triggerEnv: newTriggerEnv(t, mods...)}
	e.now = time.Now()
	e.p.backoffMin, e.p.backoffMax, e.p.debounce = 10*time.Millisecond, 50*time.Millisecond, 10*time.Millisecond
	e.g.events.backoffMin, e.g.events.backoffMax = 10*time.Millisecond, 20*time.Millisecond
	if before != nil {
		before(e)
	}
	ctx, cancel := context.WithCancel(context.Background())
	e.cancel, e.done = cancel, make(chan struct{})
	evDone := make(chan struct{})
	go func() { e.p.Run(ctx); close(e.done) }()
	go func() { RunChatEvents(ctx, e.g); close(evDone) }()
	t.Cleanup(func() { cancel(); <-e.done; <-evDone })
	eventually(t, "the backend stream", func() bool { return e.chat.streams.Load() >= 1 })
	return e
}

func (e *runEnv) waitMark(t *testing.T, login, room, id string) {
	t.Helper()
	eventually(t, "mark "+id, func() bool { m, ok := e.p.store.Mark(login, room); return ok && m.ID == id })
}

// sentinel posts, as the operator, into its room with w2 (n seconds after
// now, so each is newer) and waits for its mark. Events reach the
// scheduler in order, and its checks run in room order, so any check an
// earlier event for the room with w1 caused has run by then: a test
// asserts that nothing happened without a sleep.
func (e *runEnv) sentinel(t *testing.T, id string, n int) {
	t.Helper()
	m := ChatMessage{ID: id, Kind: "msg", FromKind: "user", From: "op", Mine: true, Text: "x", Time: time.Now().Add(time.Duration(n) * time.Second)}
	e.chat.setPage(chatOp, roomOpW2, ChatPage{Messages: []ChatMessage{m}})
	e.chat.events <- ChatEvent{Kind: ChatEventMessage, Room: roomOpW2, ID: id, FromKind: "user"}
	e.waitMark(t, chatOp, roomOpW2, id)
}

// A message event for a room pushes once; a system line never; the push
// reads the room, so an event is only a hint.
func TestRunPushesOnAMessageEvent(t *testing.T) {
	e := startRun(t, func(e *runEnv) { e.p.store.Add(chatOp, sub("op")) })
	e.waitMark(t, chatOp, roomOpW1, "") // the catch-up baseline
	e.chat.setPage(chatOp, roomOpW1, unread(agentPost("m2", time.Now())))
	e.chat.events <- ChatEvent{Kind: ChatEventMessage, Room: roomOpW1, ID: "m2", FromKind: "system"}
	e.chat.events <- ChatEvent{Kind: ChatEventRead, Room: roomOpW1, ID: "m2", FromKind: "user"}
	e.sentinel(t, "s1", 1)
	if n := len(e.fs.all()); n != 0 {
		t.Fatalf("%d pushes for a system line or a read", n)
	}
	e.chat.events <- ChatEvent{Kind: ChatEventMessage, Room: roomOpW1, ID: "m2", FromKind: "agent"}
	eventually(t, "the push", func() bool { return len(e.fs.all()) == 1 })
	e.chat.events <- ChatEvent{Kind: ChatEventMessage, Room: roomOpW1, ID: "m2", FromKind: "agent"}
	e.sentinel(t, "s2", 2)
	if n := len(e.fs.all()); n != 1 {
		t.Fatalf("%d pushes for one message", n)
	}
}

// An event of a room the login is not a member of reads nothing: an
// operator reads every room, but is pushed only for its own; a system line
// there reads the login's room list again, and then the new room pushes.
func TestRunChecksOnlyMemberRooms(t *testing.T) {
	e := startRun(t, func(e *runEnv) {
		e.p.store.Add(chatOp, sub("op"))
		rs, _ := e.chat.Rooms(context.Background(), chatOp)
		e.chat.setRooms(chatOp, rs[:2]) // not core
	})
	e.waitMark(t, chatOp, roomOpW1, "")
	e.chat.setPage(chatOp, roomCore, unread(agentPost("m1", time.Now())))
	before := len(e.chat.got())
	e.chat.events <- ChatEvent{Kind: ChatEventMessage, Room: roomCore, ID: "m1", FromKind: "agent"}
	e.sentinel(t, "s1", 1)
	for _, c := range e.chat.got()[before:] {
		if strings.Contains(c, roomCore) {
			t.Fatalf("a room the operator is not in was read: %v", c)
		}
	}
	// The operator is added to core: the broker's system line, then a post.
	rs, _ := e.chat.Rooms(context.Background(), chatOp)
	core := newFakeChat().rooms[chatOp][2]
	e.chat.setRooms(chatOp, append(rs, core))
	e.chat.setPage(chatOp, roomCore, unread(agentPost("m3", time.Now().Add(time.Second))))
	e.chat.events <- ChatEvent{Kind: ChatEventMessage, Room: roomCore, ID: "m2", FromKind: "system"}
	eventually(t, "the push", func() bool { return len(e.fs.all()) == 1 })
	e.waitMark(t, chatOp, roomCore, "m3")
}

// A reload (the broker stream back) runs the catch-up: a message stored
// while it was down is pushed.
func TestRunReloadCatchesUp(t *testing.T) {
	e := startRun(t, func(e *runEnv) { e.p.store.Add(chatOp, sub("op")) })
	e.waitMark(t, chatOp, roomOpW1, "")
	e.chat.setPage(chatOp, roomOpW1, unread(agentPost("m4", time.Now())))
	e.chat.end <- struct{}{}
	eventually(t, "the catch-up push", func() bool { return len(e.fs.all()) == 1 })
	e.waitMark(t, chatOp, roomOpW1, "m4")
}

// TestRunWaitsForInFlightSends: Run returns only after every check, so a
// shutdown never cuts a send.
func TestRunWaitsForInFlightSends(t *testing.T) {
	entered := make(chan struct{}, 1)
	var finished atomic.Bool
	e := startRun(t, func(e *runEnv) {
		e.p.store.Add(chatOp, sub("op"))
		e.fs.hook = func(context.Context) {
			entered <- struct{}{}
			time.Sleep(200 * time.Millisecond)
			finished.Store(true)
		}
	})
	e.waitMark(t, chatOp, roomOpW1, "")
	e.chat.setPage(chatOp, roomOpW1, unread(agentPost("m2", time.Now())))
	e.chat.events <- ChatEvent{Kind: ChatEventMessage, Room: roomOpW1, ID: "m2", FromKind: "agent"}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("no send")
	}
	e.cancel()
	<-e.done
	if !finished.Load() {
		t.Fatal("Run returned while a send was under way")
	}
}

func TestRunEndsOnShutdown(t *testing.T) {
	e := startRun(t, func(e *runEnv) { e.p.store.Add(chatOp, sub("op")); e.p.store.Add("c@x", sub("c")) })
	e.cancel()
	select {
	case <-e.done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after shutdown")
	}
}
