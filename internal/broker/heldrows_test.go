package broker

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/msgstore"
)

// errNoAnswer is the runtime's answer for a container too slow to say whether
// its claude is ready.
var errNoAnswer = fmt.Errorf("no answer in time: %w", agentrt.ErrNotReady)

// heldFx is A joined to a room of the hub, with a runtime that answers each
// delivery with the next of fail (nil: delivered).
type heldFx struct {
	joinFx
	a     *chatFixture
	joint string
	fail  []error
	now   time.Time
}

func newHeldFx(t *testing.T, fail ...error) *heldFx {
	return newHeldFxWith(t, JoinPolicy{Agents: []string{"worker"}, Operators: []string{opLogin}, MaxRooms: 16}, fail...)
}

func newHeldFxWith(t *testing.T, policy JoinPolicy, fail ...error) *heldFx {
	x := &heldFx{joinFx: newJoinFx(t, policy), fail: fail}
	dir := filepath.Join(t.TempDir(), "sent")
	start := x.start
	x.start = func(opts ...configOpt) *chatFixture {
		return start(append([]configOpt{func(c *Config) { c.Chat.SentLedgerDir = dir }}, opts...)...)
	}
	x.joint = x.create(t, "joint")
	x.restart()
	return x
}

func (x *heldFx) restart() {
	x.a = x.start()
	x.now = time.Now()
	x.a.b.clock = func() time.Time { return x.now }
	x.a.rt.hook = func(context.Context, agentrt.MsgOpts) error {
		if len(x.fail) == 0 {
			return nil
		}
		err := x.fail[0]
		x.fail = x.fail[1:]
		return err
	}
	x.a.b.recRooms.joinPass(context.Background())
	x.pass(0)
}

// pass is one pass of the feed, d later.
func (x *heldFx) pass(d time.Duration) {
	x.now = x.now.Add(d)
	x.a.b.roomsFeedPass(context.Background())
	settle(x.a.b)
}

// texts is the last line of every try, in order.
func (x *heldFx) texts() []string {
	var out []string
	for _, o := range x.a.rt.sends() {
		out = append(out, o.Body[strings.LastIndex(o.Body, "\n")+1:])
	}
	return out
}

func (x *heldFx) want(t *testing.T, what string, texts ...string) {
	t.Helper()
	if got := x.texts(); !slices.Equal(got, texts) {
		t.Fatalf("%s: tries %q, want %q", what, got, texts)
	}
}

func (x *heldFx) state(t *testing.T, text, want string) {
	t.Helper()
	if st := x.workerState(t, x.joint, text); st != want {
		t.Fatalf("%q has state %q, want %q", text, st, want)
	}
}

// An agent that cannot take a message gets it later, once, with the ones
// that came meanwhile behind it.
func TestHeldRowsDeliveredInOrder(t *testing.T) {
	for _, err := range []error{errNoAnswer, agentrt.ErrNotReady, agentrt.ErrNotDelivered} {
		x := newHeldFx(t, err)
		x.post(t, opLogin, x.joint, "one", "k1")
		x.pass(0)
		x.post(t, op2Login, x.joint, "two", "k2")
		x.pass(5 * time.Second)
		x.want(t, "while it waits", "one")
		x.state(t, "one", msgstore.StatePending)
		x.state(t, "two", msgstore.StatePending)

		x.post(t, opLogin, x.joint, "three", "k3")
		x.pass(sharedNotReadyFor)
		x.want(t, "once it is ready", "one", "one", "two", "three")
		for _, s := range []string{"one", "two", "three"} {
			x.state(t, s, msgstore.StateDelivered)
		}
		x.pass(time.Minute)
		x.want(t, "afterwards", "one", "one", "two", "three")
		for _, o := range x.a.rt.sends() {
			if strings.Contains(o.Body, "could not be delivered") {
				t.Fatalf("a delivered message told of as lost: %s", o.Body)
			}
		}
	}
}

// A delivery that may have arrived is never made again.
func TestHeldRowsNotAfterAnUnknownDelivery(t *testing.T) {
	x := newHeldFx(t, agentrt.ErrDeliveryUnknown)
	x.post(t, opLogin, x.joint, "one", "k1")
	x.pass(0)
	x.pass(time.Minute)
	x.want(t, "after an unknown end", "one")
	x.state(t, "one", msgstore.StateFailed)
}

// A message given up shows as failed to its sender, and the agent hears of
// it with its next message in the room, once.
func TestHeldRowsGivenUp(t *testing.T) {
	never := make([]error, 100)
	for i := range never {
		never[i] = agentrt.ErrNotReady
	}
	x := newHeldFx(t, never...)
	x.post(t, opLogin, x.joint, "one", "k1")
	x.pass(0)
	for range 11 {
		x.pass(time.Minute)
	}
	x.state(t, "one", msgstore.StateFailed)
	n := len(x.texts())
	x.fail = nil
	x.pass(time.Minute)
	if len(x.texts()) != n {
		t.Fatal("a message given up was tried again")
	}
	// The pass's clock is ahead of the server's, inside the skew no more.
	x.now = time.Now()
	x.a.b.shared.notReady = nil
	x.post(t, opLogin, x.joint, "two", "k2")
	x.post(t, opLogin, x.joint, "three", "k3")
	x.pass(0)
	s := x.a.rt.sends()
	if len(s) != n+2 {
		t.Fatalf("%d tries, want %d", len(s), n+2)
	}
	const line = "\n[lever: 1 earlier message to you in this room could not be delivered; ask for it again]\n"
	if !strings.Contains(s[n].Body, line) || strings.Contains(s[n+1].Body, "could not be delivered") {
		t.Fatalf("told of the lost message:\n%s\n%s", s[n].Body, s[n+1].Body)
	}
}

// With join.read_all the agent can read a message given up: it is told so
// once, and not to ask for it again.
func TestHeldRowsGivenUpReadAll(t *testing.T) {
	never := make([]error, 100)
	for i := range never {
		never[i] = agentrt.ErrNotReady
	}
	x := newHeldFxWith(t, JoinPolicy{Agents: []string{"worker"}, Operators: []string{opLogin}, MaxRooms: 16, ReadAll: true}, never...)
	x.post(t, opLogin, x.joint, "one", "k1")
	x.pass(0)
	if !x.a.b.shared.holds("worker", x.row(t, x.joint, "one").ID) {
		t.Fatal("the row does not wait")
	}
	for range 30 {
		x.pass(sharedNotReadyFor)
	}
	x.state(t, "one", msgstore.StateFailed)
	n := len(x.texts())
	x.fail, x.now, x.a.b.shared.notReady = nil, time.Now(), nil
	x.post(t, opLogin, x.joint, "two", "k2")
	x.pass(0)
	s := x.a.rt.sends()
	if len(s) != n+1 || !strings.Contains(s[n].Body, missedWords("1 earlier message")) || strings.Contains(s[n].Body, "could not be delivered") {
		t.Fatalf("told: %+v", s[n:])
	}
}

// Held messages are in memory. After a restart an information row is still
// pending and is delivered; an operator's is marked failed.
func TestHeldRowsAfterRestart(t *testing.T) {
	x := newHeldFx(t, agentrt.ErrNotReady)
	x.post(t, opLogin, x.joint, "an operator's", "k1")
	x.post(t, op2Login, x.joint, "information", "k2")
	x.pass(0)
	x.want(t, "before", "an operator's")
	x.restart()
	x.want(t, "after", "information")
	x.state(t, "an operator's", msgstore.StateFailed)
	x.state(t, "information", msgstore.StateDelivered)
}

// No more than heldRowsMax rows wait for one agent.
func TestHeldRowsBounded(t *testing.T) {
	x := newHeldFx(t)
	f := &x.a.b.shared
	f.held = map[string][]*foreignRow{"worker": make([]*foreignRow, heldRowsMax)}
	f.notReady = map[string]time.Time{"worker": x.now}
	x.post(t, opLogin, x.joint, "one too many", "k1")
	x.pass(0)
	x.want(t, "past the bound")
	x.state(t, "one too many", msgstore.StateFailed)
}

// A queued message the agent cannot take waits in its place.
func TestQueuedSendNotTakenWaits(t *testing.T) {
	for _, err := range []error{errNoAnswer, agentrt.ErrNotDelivered, agentrt.ErrQuestion, errPaneWait} {
		if !notTaken(err) {
			t.Errorf("%v: taken for a delivery", err)
		}
	}
	for _, err := range []error{agentrt.ErrDeliveryUnknown, agentrt.ErrNotRunning, errors.New("other")} {
		if notTaken(err) {
			t.Errorf("%v: would be sent again", err)
		}
	}
	x := newHeldFx(t, errNoAnswer)
	ctx := context.Background()
	cn, slug, _, _ := x.a.b.identity("worker")
	if _, err := x.a.b.enqueue(ctx, queuedSend{caller: operatorActor, to: "agent:worker", recipientCN: cn, slug: slug,
		kind: "operator-note", phase: agentrt.PhaseSuspended, body: "queued"}); err != nil {
		t.Fatal(err)
	}
	if n := x.a.b.deliverQueued(ctx, slug); n != 0 || x.a.b.queue.count(slug) != 1 {
		t.Fatalf("sent %d, %d waiting", n, x.a.b.queue.count(slug))
	}
	if n := x.a.b.deliverQueued(ctx, slug); n != 0 || len(x.texts()) != 1 {
		t.Fatalf("tried again at once: %d tries", len(x.texts()))
	}
	x.now = x.now.Add(time.Minute)
	if n := x.a.b.deliverQueued(ctx, slug); n != 1 || x.a.b.queue.count(slug) != 0 {
		t.Fatalf("the second pass sent %d, %d waiting", n, x.a.b.queue.count(slug))
	}
}

// An agent that never takes its queued message is asked less and less often,
// and the message is given up in the end.
func TestQueuedSendGivenUp(t *testing.T) {
	q := newMsgQueue(MessageQueueConfig{Dir: t.TempDir()})
	now := time.Now()
	var waited time.Duration
	for i := 1; i < queueTries; i++ {
		if q.refusedBy("w", now) {
			t.Fatalf("given up at try %d", i)
		}
		if !q.backsOff("w", now) {
			t.Fatalf("no wait after try %d", i)
		}
		step := q.notTaken["w"].until.Sub(now)
		if step < time.Minute || step > queueBackoffMax {
			t.Fatalf("waits %s after try %d", step, i)
		}
		now, waited = now.Add(step), waited+step
		if q.backsOff("w", now) {
			t.Fatal("still waits when the wait is over")
		}
	}
	if !q.refusedBy("w", now) || q.backsOff("w", now) {
		t.Fatal("the last try is not the last")
	}
	if waited < time.Hour {
		t.Fatalf("given up after %s", waited)
	}
	q.refusedBy("w", now)
	if q.takes("w"); q.backsOff("w", now) {
		t.Fatal("waits after a start")
	}
}

// A message whose agent's state cannot be read waits too.
func TestHeldRowsWhenTheStateIsUnknown(t *testing.T) {
	x := newHeldFx(t)
	x.post(t, op2Login, x.joint, "one", "k1")
	x.a.fleet.listErr = errors.New("slow")
	x.pass(0)
	x.want(t, "with no state")
	x.state(t, "one", msgstore.StatePending)
	x.a.fleet.listErr = nil
	x.pass(sharedNotReadyFor)
	x.want(t, "with one", "one")
	x.state(t, "one", msgstore.StateDelivered)
}

// A held message is for the life of the agent it was sent to.
func TestHeldRowsNotForALaterLife(t *testing.T) {
	x := newHeldFx(t, agentrt.ErrNotReady)
	x.post(t, op2Login, x.joint, "one", "k1")
	x.pass(0)
	x.a.b.shared.held["worker"][0].gen = "an earlier one"
	x.pass(sharedNotReadyFor)
	x.want(t, "to the next life", "one")
	x.state(t, "one", msgstore.StateFailed)
}
