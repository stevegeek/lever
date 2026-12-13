package remoteproxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/webpush"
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
func newTriggerEnv(t *testing.T) *triggerEnv {
	t.Helper()
	page := newPageHub(t)
	e := &triggerEnv{fs: &fakeSender{}, chat: newFakeChat(), lines: &lockedLines{}, now: t0}
	cfg, p := pushConfig(t, page, e.fs, e.lines)
	cfg.Chat = e.chat
	e.g = newTestHandler(cfg).(*gate)
	e.p = p
	p.now = func() time.Time { return e.now }
	return e
}

func (e *triggerEnv) check(login, agent string, s ChatAgentSummary, catchUp bool) error {
	return e.p.check(context.Background(), login, agent, s, catchUp, func(a string, after time.Duration) {
		e.sched = append(e.sched, fmt.Sprintf("%s %s", a, after))
	})
}

func unread(id string, at time.Time) ChatAgentSummary {
	return ChatAgentSummary{Unread: 1, LastOther: at, LastID: id}
}

func TestCheckPushesANewMessageWithoutText(t *testing.T) {
	e := newTriggerEnv(t)
	e.p.store.Add(chatOp, sub("op"))
	e.p.store.SetMark(chatOp, "w1", PushMark{ID: "m0", At: t0.Add(-time.Minute)})
	if err := e.check(chatOp, "w1", unread("m1", t0), false); err != nil {
		t.Fatal(err)
	}
	sent := e.fs.all()
	if len(sent) != 1 || !strings.HasSuffix(sent[0], ` {"v":1,"agent":"w1"}`) {
		t.Fatalf("sent %v", sent)
	}
	if m, _ := e.p.store.Mark(chatOp, "w1"); m.ID != "m1" || !m.At.Equal(t0) {
		t.Fatalf("mark %+v", m)
	}
	// The same message again: no second push.
	if err := e.check(chatOp, "w1", unread("m1", t0), false); err != nil || len(e.fs.all()) != 1 {
		t.Fatalf("a second push for one message: %v %v", err, e.fs.all())
	}
}

// A read chat moves the mark without a push.
func TestCheckNoPushWhenRead(t *testing.T) {
	e := newTriggerEnv(t)
	e.p.store.Add(chatOp, sub("op"))
	e.p.store.SetMark(chatOp, "w1", PushMark{ID: "m0", At: t0.Add(-time.Minute)})
	if err := e.check(chatOp, "w1", ChatAgentSummary{LastOther: t0, LastID: "m1"}, false); err != nil {
		t.Fatal(err)
	}
	if len(e.fs.all()) != 0 {
		t.Fatal("pushed a message the login has read")
	}
	if m, _ := e.p.store.Mark(chatOp, "w1"); m.ID != "m1" {
		t.Fatalf("mark %+v, want moved to m1", m)
	}
}

func TestCheckCatchUp(t *testing.T) {
	e := newTriggerEnv(t)
	e.p.store.Add(chatOp, sub("op"))
	// First sight on a catch-up: the mark only.
	if err := e.check(chatOp, "w1", unread("m1", t0), true); err != nil || len(e.fs.all()) != 0 {
		t.Fatalf("first sight: %v %v", err, e.fs.all())
	}
	// A newer message stored while the stream was down: pushed.
	if err := e.check(chatOp, "w1", unread("m2", t0.Add(time.Minute)), true); err != nil || len(e.fs.all()) != 1 {
		t.Fatalf("a missed message: %v %v", err, e.fs.all())
	}
}

func TestCheckCatchUpEmptyChatThenMessage(t *testing.T) {
	e := newTriggerEnv(t)
	e.p.store.Add(chatOp, sub("op"))
	if err := e.check(chatOp, "w1", ChatAgentSummary{}, true); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.p.store.Mark(chatOp, "w1"); !ok {
		t.Fatal("an empty chat left no mark")
	}
	if err := e.check(chatOp, "w1", unread("m1", t0), true); err != nil || len(e.fs.all()) != 1 {
		t.Fatalf("the first message of a seen empty chat: %v %v", err, e.fs.all())
	}
}

func TestCheckCatchUpSkipsOldMessages(t *testing.T) {
	e := newTriggerEnv(t)
	e.p.store.Add(chatOp, sub("op"))
	e.p.store.SetMark(chatOp, "w1", PushMark{ID: "m0", At: t0.Add(-3 * time.Hour)})
	if err := e.check(chatOp, "w1", unread("m1", t0.Add(-2*time.Hour)), true); err != nil || len(e.fs.all()) != 0 {
		t.Fatalf("an old message pushed on a catch-up: %v %v", err, e.fs.all())
	}
	if m, _ := e.p.store.Mark(chatOp, "w1"); m.ID != "m1" {
		t.Fatalf("mark %+v", m)
	}
}

func TestCheckCoalescesPerLoginAndAgent(t *testing.T) {
	e := newTriggerEnv(t)
	e.p.store.Add(chatOp, sub("op"))
	e.p.store.SetMark(chatOp, "w1", PushMark{ID: "m0", At: t0.Add(-time.Minute)})
	_ = e.check(chatOp, "w1", unread("m1", t0), false)
	e.now = t0.Add(10 * time.Second)
	_ = e.check(chatOp, "w1", unread("m2", t0.Add(5*time.Second)), false)
	if n := len(e.fs.all()); n != 1 {
		t.Fatalf("%d pushes within the slot", n)
	}
	if len(e.sched) != 1 || e.sched[0] != "w1 50s" {
		t.Fatalf("trailing check %v", e.sched)
	}
	if m, _ := e.p.store.Mark(chatOp, "w1"); m.ID != "m1" {
		t.Fatalf("the held message moved the mark: %+v", m)
	}
}

func TestCheckFailedMarkFreesTheSlot(t *testing.T) {
	e := newTriggerEnv(t)
	e.p.store.Add(chatOp, sub("op"))
	e.p.store.SetMark(chatOp, "w1", PushMark{ID: "m0", At: t0.Add(-time.Minute)})
	if err := os.Chmod(e.p.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(e.p.dir, 0o700) })
	if err := e.check(chatOp, "w1", unread("m1", t0), false); !errors.Is(err, errCheck) {
		t.Fatalf("a failed mark: %v, want errCheck", err)
	}
	if len(e.fs.all()) != 0 {
		t.Fatal("pushed without a stored mark")
	}
	os.Chmod(e.p.dir, 0o700)
	e.now = t0.Add(time.Second)
	if err := e.check(chatOp, "w1", unread("m1", t0), false); err != nil || len(e.fs.all()) != 1 || len(e.sched) != 0 {
		t.Fatalf("the retry: %v, sent %v, scheduled %v: the failed write kept the slot", err, e.fs.all(), e.sched)
	}
}

func TestPushSummaryOfARevokedLoginIsEmpty(t *testing.T) {
	e := newTriggerEnv(t)
	rev := &revocation{}
	e.g.cfg.LoginCurrent = rev.current
	rev.revoke(chatOp)
	got, err := e.g.pushSummary(context.Background(), chatOp)
	if err != nil || len(got) != 0 {
		t.Fatalf("%v %v", got, err)
	}
	e.g.cfg.Chat = nil
	if _, err := e.g.pushSummary(context.Background(), "c@x"); err == nil {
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
	e.p.notify(context.Background(), chatOp, "w1")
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

// TestNotifySendsConcurrently: five slow subscriptions take about one send
// time, not five.
func TestNotifySendsConcurrently(t *testing.T) {
	e := newTriggerEnv(t)
	for i := range maxSubsPerLogin {
		e.p.store.Add(chatOp, sub(fmt.Sprint("s", i)))
	}
	e.fs.hook = func(context.Context) { time.Sleep(200 * time.Millisecond) }
	start := time.Now()
	e.p.notify(context.Background(), chatOp, "w1")
	if d := time.Since(start); d > 600*time.Millisecond {
		t.Fatalf("notify took %v for %d subscriptions: the sends ran one by one", d, maxSubsPerLogin)
	}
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
	go func() { e.p.notify(context.Background(), chatOp, "w1"); close(done) }()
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
	_ = e.check(chatOp, "w1", unread("m1", t0), false)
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

// A failed summary is retried, a bounded number of times, and a success
// resets the count.
func TestSchedulerRetriesAFailedSummary(t *testing.T) {
	e := newTriggerEnv(t)
	e.p.store.Add(chatOp, sub("op"))
	e.p.debounce, e.p.backoffMin, e.p.backoffMax = time.Millisecond, time.Millisecond, time.Millisecond
	q := newPushScheduler(context.Background(), e.p, chatOp)
	run := func(fail bool) bool {
		e.chat.mu.Lock()
		e.chat.sumErr = nil
		if fail {
			e.chat.sumErr = errors.New("broker down")
		}
		e.chat.mu.Unlock()
		q.mu.Lock()
		q.due["w1"] = time.Now().Add(-time.Millisecond)
		q.mu.Unlock()
		q.runDue()
		q.mu.Lock()
		defer q.mu.Unlock()
		_, again := q.due["w1"]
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

// An agent the summary does not name gets no check, whatever the event said.
func TestSchedulerChecksOnlyTheSummarysAgents(t *testing.T) {
	e := newTriggerEnv(t)
	e.p.store.Add("c@x", sub("c"))
	e.p.store.SetMark("c@x", "w2", PushMark{ID: "m0", At: t0.Add(-time.Minute)})
	e.p.store.SetMark("c@x", "w1", PushMark{ID: "m0", At: t0.Add(-time.Minute)})
	q := newPushScheduler(context.Background(), e.p, "c@x")
	q.mu.Lock()
	q.due["w2"] = time.Now().Add(-time.Millisecond)
	q.due["boss"] = time.Now().Add(-time.Millisecond)
	q.mu.Unlock()
	q.runDue()
	if n := len(e.fs.all()); n != 0 {
		t.Fatalf("%d pushes for agents outside the login's chats", n)
	}
	q.mu.Lock()
	q.due["w1"] = time.Now().Add(-time.Millisecond)
	q.mu.Unlock()
	q.runDue()
	if n := len(e.fs.all()); n != 1 {
		t.Fatalf("%d pushes for the login's own chat, want 1", n)
	}
}

type runEnv struct {
	*triggerEnv
	cancel context.CancelFunc
	done   chan struct{}
}

// startRun runs the push and the chat events, after before, once the
// first catch-up of every subscribed login has set its marks.
func startRun(t *testing.T, before func(e *runEnv)) *runEnv {
	t.Helper()
	e := &runEnv{triggerEnv: newTriggerEnv(t)}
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

func (e *runEnv) waitMark(t *testing.T, login, agent, id string) {
	t.Helper()
	eventually(t, "mark "+id, func() bool { m, ok := e.p.store.Mark(login, agent); return ok && m.ID == id })
}

// sentinel sends chatOp a read of w2 (n seconds after now, so each is
// newer) and waits for its mark. Events reach the scheduler in order, and
// its checks run in name order, so any check an earlier event for w1 caused
// has run by then: a test asserts that nothing happened without a sleep.
func (e *runEnv) sentinel(t *testing.T, id string, n int) {
	t.Helper()
	e.chat.setSummary(chatOp, "w2", ChatAgentSummary{LastOther: time.Now().Add(time.Duration(n) * time.Second), LastID: id})
	e.chat.events <- ChatEvent{Kind: ChatEventRead, Login: chatOp, Agent: "w2", ID: id}
	e.waitMark(t, chatOp, "w2", id)
}

// A message event from an agent pushes once; one from the person never.
func TestRunPushesOnAnAgentMessageEvent(t *testing.T) {
	e := startRun(t, func(e *runEnv) { e.p.store.Add(chatOp, sub("op")) })
	e.waitMark(t, chatOp, "w1", "m-op") // the catch-up baseline
	e.chat.setSummary(chatOp, "w1", unread("m2", time.Now()))
	e.chat.events <- ChatEvent{Kind: ChatEventMessage, Login: "c@x", Agent: "w1", ID: "m2", FromAgent: true} // another login's
	e.chat.events <- ChatEvent{Kind: ChatEventMessage, Login: chatOp, Agent: "w1", ID: "m2"}                 // the person's own
	e.sentinel(t, "s1", 1)
	if n := len(e.fs.all()); n != 0 {
		t.Fatalf("%d pushes for an event that was not an agent's message to this login", n)
	}
	e.chat.events <- ChatEvent{Kind: ChatEventMessage, Login: chatOp, Agent: "w1", ID: "m2", FromAgent: true}
	eventually(t, "the push", func() bool { return len(e.fs.all()) == 1 })
	e.chat.events <- ChatEvent{Kind: ChatEventMessage, Login: chatOp, Agent: "w1", ID: "m2", FromAgent: true}
	e.sentinel(t, "s2", 2)
	if n := len(e.fs.all()); n != 1 {
		t.Fatalf("%d pushes for one message", n)
	}
}

// A read moves the mark without a push.
func TestRunReadMovesTheMark(t *testing.T) {
	e := startRun(t, func(e *runEnv) { e.p.store.Add(chatOp, sub("op")) })
	e.waitMark(t, chatOp, "w1", "m-op")
	e.chat.setSummary(chatOp, "w1", ChatAgentSummary{LastOther: time.Now(), LastID: "m3"})
	e.chat.events <- ChatEvent{Kind: ChatEventRead, Login: chatOp, Agent: "w1", ID: "m3"}
	e.waitMark(t, chatOp, "w1", "m3")
	if n := len(e.fs.all()); n != 0 {
		t.Fatalf("%d pushes for a read", n)
	}
}

// A reload (the broker stream back) runs the catch-up: a message stored
// while it was down is pushed.
func TestRunReloadCatchesUp(t *testing.T) {
	e := startRun(t, func(e *runEnv) { e.p.store.Add(chatOp, sub("op")) })
	e.waitMark(t, chatOp, "w1", "m-op")
	e.chat.setSummary(chatOp, "w1", unread("m4", time.Now()))
	e.chat.end <- struct{}{}
	eventually(t, "the catch-up push", func() bool { return len(e.fs.all()) == 1 })
	e.waitMark(t, chatOp, "w1", "m4")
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
	e.waitMark(t, chatOp, "w1", "m-op")
	e.chat.setSummary(chatOp, "w1", unread("m2", time.Now()))
	e.chat.events <- ChatEvent{Kind: ChatEventMessage, Login: chatOp, Agent: "w1", ID: "m2", FromAgent: true}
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
