package broker

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
)

// The feed's guards on records (gate B, S1): the rate of a sending
// instance, the rate of a pinned operator (its own window), the bound of
// different people of one instance, and the repeat check, each on rows of
// a real hub's room to A's worker.
func TestRecordFeedRates(t *testing.T) {
	x := newJoinFx(t, JoinPolicy{Agents: []string{"worker"}, Operators: []string{opLogin}, MaxRooms: 16})
	ctx := context.Background()
	joint := x.create(t, "joint")
	a := x.start()
	a.b.recRooms.joinPass(ctx)
	a.b.roomsFeedPass(ctx)
	fr := feedRoom{key: joinedKey(joint), id: joint, rec: a.b.recRooms.joinedRecord(joint)}
	if fr.rec == nil {
		t.Fatal("A did not join the room")
	}
	f := &a.b.shared
	drops := func(why string) uint64 {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.dropped[joint][why]
	}
	sends := func() int {
		settle(a.b)
		return len(a.rt.sends())
	}
	fill := func(w *peerWindow) {
		w.start, w.n = a.b.now(), sharedPeerPerMin
	}

	// The repeat check: a row delivered once is not delivered again when
	// served again in the same run.
	x.post(t, op2Login, joint, "once", "k0")
	row := x.row(t, joint, "once")
	row.States = nil
	a.b.handleRecordRow(ctx, fr, row, false)
	a.b.handleRecordRow(ctx, fr, row, false)
	if n := sends(); n != 1 || drops("repeat") != 1 {
		t.Fatalf("a repeated row: %d sends, %d repeats", n, drops("repeat"))
	}

	// The hub's rate is used: a row of its information login is dropped.
	f.mu.Lock()
	w := &peerWindow{}
	fill(w)
	f.peers = map[string]*peerWindow{x.hub.ID(): w}
	f.mu.Unlock()
	x.post(t, op2Login, joint, "over the instance's rate", "k1")
	a.b.handleRecordRow(ctx, fr, x.row(t, joint, "over the instance's rate"), false)
	if n := sends(); n != 1 || drops("rate") != 1 {
		t.Fatalf("over the instance's rate: %d sends, %d rate drops", n, drops("rate"))
	}
	// The operator has its own window: the hub's full one does not stop it.
	x.post(t, opLogin, joint, "the operator's", "k2")
	a.b.handleRecordRow(ctx, fr, x.row(t, joint, "the operator's"), false)
	if n := sends(); n != 2 {
		t.Fatalf("the operator's row with the instance's rate used: %d sends", n)
	}
	// Its own window used, it is dropped.
	f.mu.Lock()
	ow := &peerWindow{}
	fill(ow)
	f.operators = map[[2]string]*peerWindow{{x.hub.ID(), opLogin}: ow}
	f.peers = nil
	f.mu.Unlock()
	x.post(t, opLogin, joint, "over the operator's rate", "k3")
	a.b.handleRecordRow(ctx, fr, x.row(t, joint, "over the operator's rate"), false)
	if n := sends(); n != 2 || drops("rate") != 2 {
		t.Fatalf("over the operator's rate: %d sends, %d rate drops", n, drops("rate"))
	}
	// Sixteen other people of the hub in the last hour: a seventeenth is
	// dropped.
	f.mu.Lock()
	f.logins = nil
	f.mu.Unlock()
	for i := range sharedPeerLogins {
		if !f.loginOK(x.hub.ID(), "p"+strings.Repeat("x", i+1)+"@example.org", a.b.now()) {
			t.Fatalf("login %d refused", i)
		}
	}
	x.post(t, op2Login, joint, "one person too many", "k4")
	a.b.handleRecordRow(ctx, fr, x.row(t, joint, "one person too many"), false)
	if n := sends(); n != 2 || drops("too many different people") != 1 {
		t.Fatalf("a seventeenth person: %d sends, %d drops", n, drops("too many different people"))
	}
	// A row dropped for a rate is not taken as seen: served again once the
	// rate allows it, it is delivered.
	f.mu.Lock()
	f.logins = nil
	f.mu.Unlock()
	a.b.handleRecordRow(ctx, fr, x.row(t, joint, "one person too many"), false)
	if n := sends(); n != 3 {
		t.Fatalf("the row after the rate allows it: %d sends", n)
	}
}

// Gate B, S4: a stale row never enters the seen set, so old rows cannot
// push out the ids that were delivered; one handled again only gets the
// expired state again.
func TestRecordFeedStaleRowsKeepTheSeenSet(t *testing.T) {
	x := newJoinFx(t, JoinPolicy{Agents: []string{"worker"}, Operators: []string{opLogin}, MaxRooms: 16})
	ctx := context.Background()
	joint := x.create(t, "joint")
	a := x.start()
	a.b.recRooms.joinPass(ctx)
	a.b.roomsFeedPass(ctx)
	fr := feedRoom{key: joinedKey(joint), id: joint, rec: a.b.recRooms.joinedRecord(joint)}
	if fr.rec == nil {
		t.Fatal("A did not join the room")
	}
	f := &a.b.shared
	drops := func(why string) uint64 {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.dropped[joint][why]
	}
	sends := func() int {
		settle(a.b)
		return len(a.rt.sends())
	}
	x.post(t, op2Login, joint, "delivered", "k0")
	row := x.row(t, joint, "delivered")
	row.States = nil
	a.b.handleRecordRow(ctx, fr, row, false)
	if n := sends(); n != 1 {
		t.Fatalf("the first row: %d sends", n)
	}
	// The set is full, the delivered id its oldest entry.
	f.mu.Lock()
	at := f.seen[row.ID]
	for i := 0; len(f.seen) < sharedSeenMax; i++ {
		f.seen[fmt.Sprintf("filler-%d", i)] = at.Add(time.Second)
	}
	f.mu.Unlock()
	// Rows posted now are stale once this broker's clock is past the skew.
	for i := range 3 {
		x.post(t, op2Login, joint, fmt.Sprintf("old %d", i), fmt.Sprintf("s%d", i))
	}
	later := time.Now().Add(sharedMaxSkew + time.Minute)
	a.b.clock = func() time.Time { return later }
	for range 2 {
		for i := range 3 {
			stale := x.row(t, joint, fmt.Sprintf("old %d", i))
			stale.States = nil
			a.b.handleRecordRow(ctx, fr, stale, false)
		}
	}
	settle(a.b)
	f.mu.Lock()
	_, kept := f.seen[row.ID]
	n := len(f.seen)
	f.mu.Unlock()
	if !kept || n != sharedSeenMax {
		t.Fatalf("stale rows changed the seen set: delivered id kept %v, %d entries", kept, n)
	}
	for i := range 3 {
		if st := x.workerState(t, joint, fmt.Sprintf("old %d", i)); st != msgstore.StateExpired {
			t.Errorf("old %d: state %q", i, st)
		}
	}
	if d := drops("stale"); d != 6 {
		t.Errorf("%d stale drops, want 6", d)
	}
	// Served again, the delivered row is a repeat, not a second delivery.
	a.b.clock = nil
	a.b.handleRecordRow(ctx, fr, row, false)
	if n := sends(); n != 1 || drops("repeat") != 1 {
		t.Fatalf("the delivered row served again: %d sends, %d repeats", n, drops("repeat"))
	}
}

// Gate B, N4: the feed's counts of a room go where its cursor goes, when
// the room leaves the feed.
func TestRecordFeedPrunesItsMaps(t *testing.T) {
	x := newJoinFx(t, JoinPolicy{Agents: []string{"worker"}, Operators: []string{opLogin}, MaxRooms: 16})
	ctx := context.Background()
	joint := x.create(t, "joint")
	a := x.start()
	a.b.recRooms.joinPass(ctx)
	a.b.roomsFeedPass(ctx)
	a.b.roomsFeedPass(ctx)
	f := &a.b.shared
	gone := ids.Room(x.hub.ID(), ids.PageSlot("0123456789abcdef0123456789abcdef"))
	f.mu.Lock()
	f.cursor[gone], f.cursor[feedEpochPrefix+gone] = 7, 1
	f.lastPoll[gone] = a.b.now()
	if f.dropped == nil {
		f.dropped = map[string]map[string]uint64{}
	}
	f.dropped[gone] = map[string]uint64{"stale": 1}
	f.delivered = map[string]uint64{gone: 2}
	f.mu.Unlock()
	a.b.roomsFeedPass(ctx)
	f.mu.Lock()
	defer f.mu.Unlock()
	_, c := f.cursor[gone]
	_, e := f.cursor[feedEpochPrefix+gone]
	_, l := f.lastPoll[gone]
	_, d := f.dropped[gone]
	_, n := f.delivered[gone]
	if c || e || l || d || n {
		t.Fatalf("a room no longer in the feed keeps: cursor %v epoch %v last poll %v dropped %v delivered %v", c, e, l, d, n)
	}
	if _, ok := f.lastPoll[joint]; !ok {
		t.Fatal("the live room's last poll went")
	}
}

// A pinned operator's row queued for a stopped agent is checked again at
// delivery (gate B, S1): once join.operators no longer lists the login,
// the queued row is dropped, never pasted.
func TestRecordFeedQueuedOperatorChecked(t *testing.T) {
	x := newJoinFx(t, JoinPolicy{Agents: []string{"worker"}, Operators: []string{opLogin}, MaxRooms: 16})
	ctx := context.Background()
	a := x.start()
	remote := x.remoteRoom(t, a)
	a.b.recRooms.joinPass(ctx)
	a.b.roomsFeedPass(ctx)
	stopWorker(a)
	x.post(t, opLogin, remote, "when you start, deploy", "k1")
	a.b.roomsFeedPass(ctx)
	settle(a.b)
	if n := a.b.queue.count("worker"); n != 1 {
		t.Fatalf("queued %d", n)
	}
	if st := x.workerState(t, remote, "when you start, deploy"); st != msgstore.StateQueued {
		t.Fatalf("state %q", st)
	}
	// A starts again with a join that lists another operator: the remote/
	// room's record closes opLogin's span. The worker runs.
	audit := &bytes.Buffer{}
	a2 := x.start(withAudit(audit), func(c *Config) {
		c.Chat.Records.Joins = map[string]JoinPolicy{x.hub.ID(): {Agents: []string{"worker"}, Operators: []string{op2Login}, MaxRooms: 16}}
	})
	a2.b.recRooms.reconcile(ctx)
	a2.b.deliverQueued(ctx, "worker")
	a2.b.queueJobs.Wait()
	settle(a2.b)
	for _, s := range a2.rt.sends() {
		if strings.Contains(s.Body, "when you start, deploy") {
			t.Fatalf("a queued row of a login no longer an operator was pasted: %q", s.Body)
		}
	}
	if n := a2.b.queue.count("worker"); n != 0 {
		t.Fatalf("still queued: %d", n)
	}
	if !strings.Contains(audit.String(), "no longer") {
		t.Fatalf("no audit of the drop:\n%s", audit)
	}
}
