package chatserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
)

// page is room's page as by reads it, numbers and epoch included.
func (f *rfix) page(by *identity.Identity, room string) Page {
	f.t.Helper()
	a := do(f.t, f.s, who(by), "GET", postPath(room), nil)
	if a.code != 200 {
		f.t.Fatalf("history = %d %s", a.code, a.body)
	}
	var p Page
	if err := json.Unmarshal(a.body, &p); err != nil {
		f.t.Fatal(err)
	}
	return p
}

// epochOf is the epoch of the fixture's room in by's list.
func (f *rfix) epochOf(by *identity.Identity) uint64 {
	f.t.Helper()
	l, a := f.list(by, f.o, "")
	if a.code != 200 || len(l.Rooms) != 1 {
		f.t.Fatalf("list = %d %s", a.code, a.body)
	}
	return l.Rooms[0].Epoch
}

// postAt posts a message of by dated at, and answers the post's answer.
func (f *rfix) postAt(by *identity.Identity, from string, at time.Time) (PostAnswer, answer) {
	f.t.Helper()
	m := f.msg(by, f.room, from, nil, nil)
	m.Time = at
	m.Sig = by.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind, Time: m.Time, Text: m.Text})
	a := f.post(by, m)
	var pa PostAnswer
	if a.code == 200 {
		if err := json.Unmarshal(a.body, &pa); err != nil {
			f.t.Fatal(err)
		}
	}
	return pa, a
}

// TestEpochs (gate A S2): every answer that carries numbers carries the
// caller's epoch. A member closed and opened again has its numbers restart
// under a new epoch; the owner's epoch holds until the room is deleted and
// made again. Epochs hold across a restart.
func TestEpochs(t *testing.T) {
	f := newRFix(t, nil)
	oe := ent(f.o, rt0, time.Time{}, "alpha", "op@example.com")
	f.mustPut(f.o, sign(t, f.o, f.room, 1, rt0, rt0, oe, ent(f.m, rt0, time.Time{}, "beta")))
	f.clock = rt0.Add(time.Minute)
	for range 3 {
		f.mustPost(f.o, f.msg(f.o, f.room, agentP(f.o, "alpha"), nil, nil))
	}
	eo, em := f.epochOf(f.o), f.epochOf(f.m)
	if eo == 0 || em == 0 || eo == em {
		t.Fatalf("epochs owner %d, member %d", eo, em)
	}
	pa, a := f.postAt(f.m, agentP(f.m, "beta"), f.clock)
	if a.code != 200 || pa.Seq != 4 || pa.Epoch != em {
		t.Fatalf("the member's post = %d %s", a.code, a.body)
	}
	if p := f.page(f.o, f.room); p.Epoch != eo {
		t.Fatalf("the owner's page epoch %d, want %d", p.Epoch, eo)
	}

	// Closed, then opened again: its numbers restart, under a new epoch;
	// the owner's go on.
	f.clock = rt0.Add(2 * time.Minute)
	f.mustPut(f.o, sign(t, f.o, f.room, 2, f.clock, rt0, oe, ent(f.m, rt0, f.clock, "beta")))
	if got := f.epochOf(f.m); got != em {
		t.Fatalf("a past member's epoch %d, want its span's %d", got, em)
	}
	f.clock = rt0.Add(3 * time.Minute)
	f.mustPut(f.o, sign(t, f.o, f.room, 3, f.clock, rt0, oe, ent(f.m, f.clock, time.Time{}, "beta")))
	em2 := f.epochOf(f.m)
	if em2 == 0 || em2 == em {
		t.Fatalf("the member's epoch after a new span: %d (was %d)", em2, em)
	}
	pa, a = f.postAt(f.m, agentP(f.m, "beta"), f.clock)
	if a.code != 200 || pa.Seq != 1 || pa.Epoch != em2 {
		t.Fatalf("the member's first post of its new span = %d %s", a.code, a.body)
	}
	if p := f.page(f.m, f.room); p.Epoch != em2 || len(p.Messages) != 1 || p.Messages[0].Seq != 1 {
		t.Fatalf("the member's page: %+v", p)
	}
	if got := f.epochOf(f.o); got != eo {
		t.Fatalf("the owner's epoch moved: %d, was %d", got, eo)
	}
	sum := do(t, f.s, who(f.m), "POST", "/v1/summary", SummaryRequest{Reader: agentP(f.m, "beta"), Rooms: []string{f.room}})
	var sa SummaryAnswer
	if sum.code != 200 || json.Unmarshal(sum.body, &sa) != nil || sa.Rooms[f.room].Epoch != em2 {
		t.Fatalf("summary = %d %s", sum.code, sum.body)
	}

	// A restart keeps them.
	f.start(nil)
	if f.epochOf(f.o) != eo || f.epochOf(f.m) != em2 {
		t.Fatal("a restart moved an epoch")
	}

	// Deleted and made again: every number restarts, the owner's epoch too.
	f.clock = rt0.Add(4 * time.Minute)
	f.mustPut(f.o, tombstone(t, f.o, f.room, 4, f.clock))
	f.clock = rt0.Add(5 * time.Minute)
	f.mustPut(f.o, sign(t, f.o, f.room, 5, f.clock, f.clock, ent(f.o, f.clock, time.Time{}, "alpha"), ent(f.m, f.clock, time.Time{}, "beta")))
	if got := f.epochOf(f.o); got == 0 || got == eo {
		t.Fatalf("the owner's epoch after a remake: %d (was %d)", got, eo)
	}
	if got := f.epochOf(f.m); got == 0 || got == em2 {
		t.Fatalf("the member's epoch after a remake: %d (was %d)", got, em2)
	}
	if pa, a := f.postAt(f.o, agentP(f.o, "alpha"), f.clock); a.code != 200 || pa.Seq != 1 {
		t.Fatalf("the owner's first post after a remake = %d %s", a.code, a.body)
	}
}

// TestTombstoneCrashKeepsBounds (gate A S5): a tombstone PUT that stops
// between the views and the record leaves the old record with views that
// hold no bound for its open members. At the next start such a member is
// bounded from the room's top, under a new epoch, and never reads a row
// posted before it joined, dated ahead into its span.
func TestTombstoneCrashKeepsBounds(t *testing.T) {
	f := newRFix(t, nil)
	oe := ent(f.o, rt0, time.Time{}, "alpha")
	f.mustPut(f.o, sign(t, f.o, f.room, 1, rt0, rt0, oe, ent(f.m, rt0, time.Time{}, "beta")))
	f.clock = rt0.Add(time.Minute)
	// Dated 4 minutes ahead, inside the skew: after l joins.
	if _, a := f.postAt(f.m, agentP(f.m, "beta"), rt0.Add(5*time.Minute)); a.code != 200 {
		t.Fatalf("post = %d %s", a.code, a.body)
	}
	f.clock = rt0.Add(2 * time.Minute)
	f.mustPut(f.o, sign(t, f.o, f.room, 2, f.clock, rt0, oe, ent(f.m, rt0, time.Time{}, "beta"),
		ent(f.l, f.clock, time.Time{}, "delta")))
	if p := f.page(f.l, f.room); len(p.Messages) != 0 {
		t.Fatalf("the late member reads %+v", p.Messages)
	}
	el := f.epochOf(f.l)

	f.clock = rt0.Add(3 * time.Minute)
	recs := f.s.tenant(f.o.ID()).recs
	write := writeRecordFile
	writeRecordFile = func(path string, b []byte) error {
		if path == recs.currentFile(f.room) {
			return errors.New("stopped")
		}
		return write(path, b)
	}
	if a := f.put(f.o, tombstone(t, f.o, f.room, 3, f.clock)); a.code != 500 {
		writeRecordFile = write
		t.Fatalf("a tombstone whose record write fails = %d %s", a.code, a.body)
	}
	writeRecordFile = write
	f.start(nil)
	if p := f.page(f.l, f.room); len(p.Messages) != 0 {
		t.Fatalf("after the stop the late member reads %+v", p.Messages)
	}
	if f.epochOf(f.l) == el {
		t.Fatal("the late member's bound moved and its epoch did not")
	}
	el = f.epochOf(f.l)
	f.start(nil)
	if f.epochOf(f.l) != el {
		t.Fatal("a start after the views were written again moved the epoch")
	}
}

// TestGuestReadsBounded (gate A S3): a member's reads in rooms other
// instances own are bounded each minute, summary rooms counted one by
// one; the owner's reads of its own rooms are not counted, and the bound
// comes back the next minute.
func TestGuestReadsBounded(t *testing.T) {
	f := newRFix(t, nil)
	f.mustPut(f.o, f.shared(1, rt0))
	f.clock = rt0.Add(time.Minute)
	rooms := make([]string, MaxSummaryRooms)
	for i := range rooms {
		rooms[i] = ids.Room(f.o.ID(), ids.NamedSlot(fmt.Sprintf("room%d", i)))
	}
	sum := func(by *identity.Identity, party string, rs []string) answer {
		return do(t, f.s, who(by), "POST", "/v1/summary", SummaryRequest{Reader: party, Rooms: rs})
	}
	n := 0
	for ; n*MaxSummaryRooms+MaxSummaryRooms <= guestReadsPerMinute; n++ {
		if a := sum(f.m, agentP(f.m, "beta"), rooms); a.code != 200 {
			t.Fatalf("summary %d = %d %s", n, a.code, a.body)
		}
	}
	if a := sum(f.m, agentP(f.m, "beta"), rooms); a.code != 429 || a.word() != WordQuota {
		t.Fatalf("a summary over the bound = %d %s", a.code, a.body)
	}
	if a := sum(f.m, agentP(f.m, "beta"), rooms[:guestReadsPerMinute-n*MaxSummaryRooms]); a.code != 200 {
		t.Fatalf("a summary of the rest = %d %s", a.code, a.body)
	}
	for _, path := range []string{postPath(f.room), "/v1/rooms/" + f.room, "/v1/rooms?owner=" + f.o.ID()} {
		if a := do(t, f.s, who(f.m), "GET", path, nil); a.code != 429 {
			t.Fatalf("%s over the bound = %d %s", path, a.code, a.body)
		}
	}
	// The owner reads its own rooms freely.
	for range 2 {
		if a := sum(f.o, agentP(f.o, "alpha"), rooms); a.code != 200 {
			t.Fatalf("the owner's summary = %d %s", a.code, a.body)
		}
	}
	f.clock = f.clock.Add(time.Minute)
	if a := do(t, f.s, who(f.m), "GET", postPath(f.room), nil); a.code != 200 {
		t.Fatalf("the next minute = %d %s", a.code, a.body)
	}
}

// TestRestartDropsRowsBeforeCut (gate A N1): rows before a live record's
// cut left in the store (a stop between the record and the rows) are gone
// after a restart.
func TestRestartDropsRowsBeforeCut(t *testing.T) {
	f := newRFix(t, nil)
	f.mustPut(f.o, f.shared(1, rt0))
	f.clock = rt0.Add(2 * time.Minute)
	cut := rt0.Add(time.Minute)
	f.mustPut(f.o, sign(t, f.o, f.room, 2, f.clock, cut, ent(f.o, cut, time.Time{}, "alpha"), ent(f.m, cut, time.Time{}, "beta")))
	st := f.s.tenant(f.o.ID()).store
	old := f.msg(f.o, f.room, agentP(f.o, "alpha"), nil, nil)
	old.Time = rt0.Add(30 * time.Second)
	if _, err := st.Post(old); err != nil {
		t.Fatal(err)
	}
	f.start(nil)
	if _, ok, err := f.s.tenant(f.o.ID()).store.Message(f.room, old.ID); err != nil || ok {
		t.Fatalf("a row before the cut survived a restart: %v %v", ok, err)
	}
}

// TestReplayBeforeBound (gate A N5): a replay of a post stored before the
// caller's current bound (dated ahead into a span opened since) has no
// number the caller may see: refused as a conflict, never answered with
// seq 0.
func TestReplayBeforeBound(t *testing.T) {
	f := newRFix(t, nil)
	oe := ent(f.o, rt0, time.Time{}, "alpha")
	f.mustPut(f.o, sign(t, f.o, f.room, 1, rt0, rt0, oe, ent(f.m, rt0, time.Time{}, "beta")))
	f.clock = rt0.Add(time.Minute)
	ahead := f.msg(f.m, f.room, agentP(f.m, "beta"), nil, nil)
	ahead.Time = rt0.Add(5 * time.Minute)
	ahead.Sig = f.m.SignMessage(identity.MessageFields{ID: ahead.ID, Room: ahead.Room, From: ahead.From, To: ahead.To, Kind: ahead.Kind, Time: ahead.Time, Text: ahead.Text})
	f.mustPost(f.m, ahead)
	f.clock = rt0.Add(2 * time.Minute)
	f.mustPut(f.o, sign(t, f.o, f.room, 2, f.clock, rt0, oe, ent(f.m, rt0, f.clock, "beta")))
	f.clock = rt0.Add(3 * time.Minute)
	f.mustPut(f.o, sign(t, f.o, f.room, 3, f.clock, rt0, oe, ent(f.m, f.clock, time.Time{}, "beta")))
	if a := f.post(f.m, ahead); a.code != 409 || a.word() != WordConflict {
		t.Fatalf("a replay from before the bound = %d %s", a.code, a.body)
	}
}
