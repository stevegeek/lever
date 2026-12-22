package chatserver

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/msgstore"
)

// TestReadableTakesCurrentCut (B1): a past member is served an older
// record, but the current record's cut bounds its rows: a row before it is
// read by no one, the owner included. (Rows before a raised cut are also
// deleted, TestRaisedCut; this is the bound when they are not yet.)
func TestReadableTakesCurrentCut(t *testing.T) {
	f := newRFix(t, nil)
	_, rev2, _ := matrix(t, f)
	past := mustParseRec(t, rev2)
	cut := rt0.Add(150 * time.Second) // after "own" and "member", before "past"
	rv := roomView{v: viewPast, rec: past, b: bounds{cut: cut, lo: 0, hi: 3}}
	keep := readable(rv, f.p.ID())
	for _, c := range []struct {
		at   time.Duration
		seq  uint64
		want bool
	}{
		{time.Minute, 1, false},
		{2 * time.Minute, 2, false},
		{3 * time.Minute, 3, true},
		{3 * time.Minute, 4, false}, // numbered after its span closed
	} {
		if got := keep(msgstore.Message{Seq: c.seq, Time: rt0.Add(c.at)}); got != c.want {
			t.Errorf("row %d at +%v: %v", c.seq, c.at, got)
		}
	}
	owner := readable(roomView{v: viewOwner, rec: past, b: bounds{cut: cut, hi: ^uint64(0)}}, f.o.ID())
	if owner(msgstore.Message{Seq: 1, Time: rt0.Add(time.Minute)}) {
		t.Error("the owner reads a row before the current cut")
	}
}

// TestDatedBackAfterSpanClosed (S2): a row posted after a past member's
// span closed, dated back inside it, is not served to it; a row posted
// before a late member's span opened, dated ahead inside it, is not served
// to that member. The bounds survive a restart.
func TestDatedBackAfterSpanClosed(t *testing.T) {
	f := newRFix(t, nil)
	t4 := rt0.Add(4 * time.Minute)
	oe := ent(f.o, rt0, time.Time{}, "alpha")
	f.mustPut(f.o, sign(t, f.o, f.room, 1, rt0, rt0, oe, ent(f.m, rt0, time.Time{}, "beta"), ent(f.p, rt0, time.Time{}, "gamma")))
	f.clock = rt0.Add(3 * time.Minute)
	f.mustPost(f.m, f.text(f.m, "inside", agentP(f.m, "beta"), nil))
	// Posted before l joins, dated after its since.
	ahead := f.text(f.m, "ahead", agentP(f.m, "beta"), nil)
	ahead.Time = t4.Add(5 * time.Minute)
	ahead.Sig = f.m.SignMessage(identity.MessageFields{ID: ahead.ID, Room: ahead.Room, From: ahead.From, Kind: ahead.Kind, Time: ahead.Time, Text: ahead.Text})
	f.mustPost(f.m, ahead)
	f.clock = t4
	f.mustPut(f.o, sign(t, f.o, f.room, 2, t4, rt0, oe, ent(f.m, rt0, time.Time{}, "beta"), ent(f.p, rt0, t4, "gamma"),
		ent(f.l, t4, time.Time{}, "delta")))
	// Posted after p's span closed, dated back inside it.
	f.clock = t4.Add(time.Minute)
	back := f.text(f.m, "back", agentP(f.m, "beta"), nil)
	back.Time = t4.Add(-30 * time.Second)
	back.Sig = f.m.SignMessage(identity.MessageFields{ID: back.ID, Room: back.Room, From: back.From, Kind: back.Kind, Time: back.Time, Text: back.Text})
	f.mustPost(f.m, back)
	f.mustPost(f.m, f.text(f.m, "after", agentP(f.m, "beta"), nil))
	for range 2 {
		if got, _ := f.history(f.p, f.room); !slices.Equal(got, []string{"inside"}) {
			t.Fatalf("the past member reads %q", got)
		}
		if got, _ := f.history(f.l, f.room); !slices.Equal(got, []string{"after"}) {
			t.Fatalf("the late member reads %q", got)
		}
		if got, _ := f.history(f.o, f.room); len(got) != 4 {
			t.Fatalf("the owner reads %q", got)
		}
		f.start(nil)
	}
}

// TestSpanNotReopened (S1): a span of another instance that the stored
// record holds closed is not opened again with its old since, nor moved;
// no span ends ahead of the server's clock, the owner's own included.
func TestSpanNotReopened(t *testing.T) {
	f := newRFix(t, nil)
	oe := ent(f.o, rt0, time.Time{}, "alpha")
	f.mustPut(f.o, sign(t, f.o, f.room, 1, rt0, rt0, oe, ent(f.m, rt0, time.Time{}, "beta")))
	t1 := rt0.Add(time.Hour)
	f.clock = t1
	f.mustPut(f.o, sign(t, f.o, f.room, 2, t1, rt0, oe, ent(f.m, rt0, t1, "beta")))
	f.clock = t1.Add(time.Hour)
	for _, c := range []struct {
		name string
		b    []byte
		want string
	}{
		{"reopened with its old since", sign(t, f.o, f.room, 3, f.clock, rt0, oe, ent(f.m, rt0, time.Time{}, "beta")), "not opened again"},
		{"its until moved", sign(t, f.o, f.room, 3, f.clock, rt0, oe, ent(f.m, rt0, t1.Add(30*time.Minute), "beta")), "not opened again"},
		{"an until ahead of the clock", sign(t, f.o, f.room, 3, f.clock, rt0, oe, ent(f.m, rt0, t1, "beta"),
			ent(f.l, f.clock, f.clock.Add(24*time.Hour), "delta")), "ahead"},
		{"the owner's party ends ahead", func() []byte {
			o2 := ent(f.o, rt0, time.Time{}, "alpha")
			o2.Agents = append(o2.Agents, identity.PartySpan{Name: "zeta", Span: identity.Span{Since: rt0, Until: f.clock.Add(time.Hour)}})
			return sign(t, f.o, f.room, 3, f.clock, rt0, o2, ent(f.m, rt0, t1, "beta"))
		}(), "ahead"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if a := f.put(f.o, c.b); a.code != 400 || !strings.Contains(string(a.body), c.want) {
				t.Fatalf("put = %d %s", a.code, a.body)
			}
		})
	}
	// A new span, from now, is a new read bound: accepted.
	f.mustPut(f.o, sign(t, f.o, f.room, 3, f.clock, rt0, oe, ent(f.m, f.clock, time.Time{}, "beta")))
}

// TestPastWriteFailsClosed (S8): a past member's record that cannot be
// written refuses the PUT and changes nothing; a past member whose record
// is lost is served nothing, never a later record.
func TestPastWriteFailsClosed(t *testing.T) {
	f := newRFix(t, nil)
	_, _, rev3 := matrix(t, f)
	f.clock = rt0.Add(8 * time.Minute)
	t8 := f.clock
	oe := ent(f.o, rt0, time.Time{}, "alpha", "op@example.com")
	closing := sign(t, f.o, f.room, 4, t8, rt0, oe, ent(f.m, rt0, t8, "beta"), ent(f.p, rt0, rt0.Add(4*time.Minute), "gamma"),
		ent(f.l, rt0.Add(4*time.Minute), time.Time{}, "delta"))
	write := writeRecordFile
	writeRecordFile = func(path string, b []byte) error {
		if strings.HasSuffix(path, pastSuffix) {
			return errors.New("disk full")
		}
		return write(path, b)
	}
	if a := f.put(f.o, closing); a.code != 500 {
		writeRecordFile = write
		t.Fatalf("put with a failed past write = %d %s", a.code, a.body)
	}
	writeRecordFile = write
	for _, by := range []*identity.Identity{f.o, f.m} {
		if a := do(t, f.s, who(by), "GET", "/v1/rooms/"+f.room, nil); !bytes.Equal(a.body, rev3) {
			t.Fatalf("after a refused write the record is %s", a.body)
		}
	}
	f.mustPut(f.o, closing)
	if a := do(t, f.s, who(f.m), "GET", "/v1/rooms/"+f.room, nil); !bytes.Equal(a.body, closing) {
		t.Fatalf("the past member gets %s", a.body)
	}
	// Its record lost: served nothing, before and after the next write.
	if err := os.Remove(f.s.tenant(f.o.ID()).recs.pastFile(f.room, f.m.ID())); err != nil {
		t.Fatal(err)
	}
	f.start(nil)
	f.clock = rt0.Add(9 * time.Minute)
	next := mustParseRec(t, closing)
	next.Rev, next.Time = 5, f.clock
	b, err := f.o.SignRoom(*next)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []string{"lost", "after the next write"} {
		if a := do(t, f.s, who(f.m), "GET", "/v1/rooms/"+f.room, nil); a.code != 404 {
			t.Fatalf("%s: the past member gets %d %s", step, a.code, a.body)
		}
		if got, a := f.history(f.m, f.room); a.code != 404 {
			t.Fatalf("%s: the past member reads %q", step, got)
		}
		f.mustPut(f.o, b)
	}
}

// TestTombstoneServedToPastMembers (N3): a deletion serves the tombstone to
// every member, past ones too, and keeps no past record; across a restart.
func TestTombstoneServedToPastMembers(t *testing.T) {
	f := newRFix(t, nil)
	matrix(t, f)
	f.clock = rt0.Add(8 * time.Minute)
	tomb := tombstone(t, f.o, f.room, 4, f.clock)
	f.mustPut(f.o, tomb)
	for range 2 {
		for _, by := range []*identity.Identity{f.m, f.p, f.l} {
			if a := do(t, f.s, who(by), "GET", "/v1/rooms/"+f.room, nil); !bytes.Equal(a.body, tomb) {
				t.Fatalf("a removed member gets %d %s", a.code, a.body)
			}
		}
		if a := do(t, f.s, who(f.x), "GET", "/v1/rooms/"+f.room, nil); a.code != 404 {
			t.Fatalf("a stranger gets %d", a.code)
		}
		if left, _ := filepath.Glob(filepath.Join(f.dir, storeDir, f.o.ID(), recordsDir, "*"+pastSuffix)); len(left) != 0 {
			t.Fatalf("past records kept: %q", left)
		}
		f.start(nil)
	}
	// An old tombstone is refused: it would leave before its time.
	f.clock = rt0.Add(time.Hour)
	if a := f.put(f.o, tombstone(t, f.o, f.room, 5, rt0.Add(30*time.Minute))); a.code != 400 {
		t.Fatalf("a tombstone dated back = %d %s", a.code, a.body)
	}
}

// TestRestartDropsTombstoneRows: rows left in the store behind a tombstone
// (a stop between the record and the rows) are gone after a restart.
func TestRestartDropsTombstoneRows(t *testing.T) {
	f := newRFix(t, nil)
	f.mustPut(f.o, f.shared(1, rt0))
	f.clock = rt0.Add(time.Minute)
	f.mustPut(f.o, tombstone(t, f.o, f.room, 2, f.clock))
	st := f.s.tenant(f.o.ID()).store
	if _, err := st.Post(f.msg(f.o, f.room, agentP(f.o, "alpha"), nil, nil)); err != nil {
		t.Fatal(err)
	}
	f.start(nil)
	if has, _ := f.s.tenant(f.o.ID()).store.HasRoom(f.room); has {
		t.Fatal("rows behind a tombstone survived a restart")
	}
}

// TestUnservedInstanceInRecord: an instance the server stops serving while
// a record names it open: the record stays served to the others, a write
// that keeps it open is refused, one that closes its span is accepted.
func TestUnservedInstanceInRecord(t *testing.T) {
	f := newRFix(t, nil)
	oe := ent(f.o, rt0, time.Time{}, "alpha")
	f.mustPut(f.o, sign(t, f.o, f.room, 1, rt0, rt0, oe, ent(f.m, rt0, time.Time{}, "beta"), ent(f.x, rt0, time.Time{}, "eps")))
	f.pins = []identity.Pin{f.o.Pin(), f.m.Pin()}
	f.start(nil)
	f.clock = rt0.Add(time.Minute)
	f.mustPost(f.m, f.msg(f.m, f.room, agentP(f.m, "beta"), nil, nil))
	if got, _ := f.history(f.m, f.room); len(got) != 1 {
		t.Fatalf("the member reads %q", got)
	}
	keep := sign(t, f.o, f.room, 2, f.clock, rt0, oe, ent(f.m, rt0, time.Time{}, "beta"), ent(f.x, rt0, time.Time{}, "eps"))
	if a := f.put(f.o, keep); a.code != 403 {
		t.Fatalf("a record that keeps it open = %d %s", a.code, a.body)
	}
	f.mustPut(f.o, sign(t, f.o, f.room, 2, f.clock, rt0, oe, ent(f.m, rt0, time.Time{}, "beta"), ent(f.x, rt0, f.clock, "eps")))
}

// TestRecordRacesPostUnderLock (S9): the owner's lock is held from the
// record check of a post to its store write, so no record write runs in
// between. Without the lock this test fails.
func TestRecordRacesPostUnderLock(t *testing.T) {
	f := newRFix(t, nil)
	f.mustPut(f.o, f.shared(1, rt0))
	f.clock = rt0.Add(time.Minute)
	ran, locked := 0, 0
	testHookPostChecked = func(owner *tenant) {
		ran++
		if owner.write.TryLock() {
			owner.write.Unlock()
			return
		}
		locked++
	}
	t.Cleanup(func() { testHookPostChecked = nil })
	f.mustPost(f.m, f.msg(f.m, f.room, agentP(f.m, "beta"), nil, nil))
	f.mustPost(f.o, f.msg(f.o, f.room, agentP(f.o, "alpha"), nil, nil))
	if ran != 2 || locked != 2 {
		t.Fatalf("the hook ran %d times, under the lock %d", ran, locked)
	}
}

// TestGuestMarksCounted (B2): marks hold store bytes and count to the
// member that writes them, through a rescan too; a member that writes only
// marks stops at its share, and its real bytes in the store stay inside
// it, while the owner still posts.
func TestGuestMarksCounted(t *testing.T) {
	guestBounds(t, 8<<10, 64<<10)
	f := newRFix(t, nil)
	f.mustPut(f.o, f.shared(1, rt0))
	beta := agentP(f.m, "beta")
	mark := func(mk Mark) answer { return do(t, f.s, who(f.m), "POST", "/v1/rooms/"+f.room+"/marks", mk) }
	var refused answer
	for i := 0; i < 200 && refused.code == 0; i++ {
		f.clock = f.clock.Add(time.Second)
		row := f.msg(f.o, f.room, agentP(f.o, "alpha"), []string{beta}, map[string]string{beta: msgstore.StatePending})
		f.mustPost(f.o, row)
		for _, mk := range []Mark{
			{Kind: MarkDelivery, ID: row.ID, Party: beta, State: msgstore.StateQueued},
			{Kind: MarkDelivery, ID: row.ID, Party: beta, State: msgstore.StateDelivered},
			{Kind: MarkRead, Reader: beta, Upto: row.ID},
		} {
			if a := mark(mk); a.code != 200 {
				refused = a
				break
			}
		}
	}
	if refused.code != 507 || refused.word() != WordFull {
		t.Fatalf("marks to the share = %d %s", refused.code, refused.body)
	}
	counted, _ := f.guestBytes(f.m.ID())
	g := f.s.tenant(f.o.ID()).guests
	if err := g.scan(f.s.tenant(f.o.ID()).recs.liveRooms(), f.clock); err != nil {
		t.Fatal(err)
	}
	scanned, _ := f.guestBytes(f.m.ID())
	if scanned == 0 || scanned > counted || scanned > guestPosterMax {
		t.Fatalf("counted %d, scanned %d, share %d", counted, scanned, guestPosterMax)
	}
	// A rescan at the bound does not free it.
	f.clock = f.clock.Add(guestRescanEvery)
	if a := mark(Mark{Kind: MarkRead, Reader: beta, Upto: msgID(f.o.ID(), f.seq)}); a.code == 200 {
		if again, _ := f.guestBytes(f.m.ID()); again > guestPosterMax {
			t.Fatalf("after a rescan the member holds %d", again)
		}
	}
	if a := f.post(f.o, f.msg(f.o, f.room, agentP(f.o, "alpha"), nil, nil)); a.code != 200 {
		t.Fatalf("the owner's post = %d %s", a.code, a.body)
	}
}

// TestGuestsCleanStop (S5): guests.json is written at a clean stop and read
// at the next start; one not written clean (a crash) is scanned again.
func TestGuestsCleanStop(t *testing.T) {
	f := newRFix(t, nil)
	f.mustPut(f.o, f.shared(1, rt0))
	for range 3 {
		f.mustPost(f.m, f.msg(f.m, f.room, agentP(f.m, "beta"), nil, nil))
	}
	mine, _ := f.guestBytes(f.m.ID())
	// A crash: the counts written last are not clean, and are inflated
	// here to show the scan replaces them.
	g := f.s.tenant(f.o.ID()).guests
	g.mu.Lock()
	g.rooms[f.room][f.m.ID()] = 1 << 30
	g.mu.Unlock()
	if err := g.save(false, f.clock); err != nil {
		t.Fatal(err)
	}
	f.s.tenant(f.o.ID()).guests = nil // Close writes nothing
	f.start(nil)
	if got, _ := f.guestBytes(f.m.ID()); got == 0 || got > mine {
		t.Fatalf("after a crash %d, counted %d", got, mine)
	}
}

// TestGuestBoundsSmallStore (S7): a store configured below the default
// bounds its guests at an eighth each and half together.
func TestGuestBoundsSmallStore(t *testing.T) {
	f := newRFix(t, nil)
	q := DefaultQuota
	q.Store = 64 << 10
	f.start(map[string]Quota{f.o.ID(): q})
	if p, a := f.s.tenant(f.o.ID()).guestBounds(); p != 8<<10 || a != 32<<10 {
		t.Fatalf("bounds %d, %d", p, a)
	}
	if p, a := f.s.tenant(f.m.ID()).guestBounds(); p != guestPosterMax || a != guestAllMax {
		t.Fatalf("default bounds %d, %d", p, a)
	}
	f.mustPut(f.o, f.shared(1, rt0))
	a := f.fillAs(f.m, agentP(f.m, "beta"))
	if a.code != 507 || a.word() != WordFull || !strings.Contains(string(a.body), "share") {
		t.Fatalf("at the share = %d %s", a.code, a.body)
	}
	if mine, _ := f.guestBytes(f.m.ID()); mine > 8<<10 {
		t.Fatalf("the member holds %d", mine)
	}
	if a := f.post(f.o, f.msg(f.o, f.room, agentP(f.o, "alpha"), nil, nil)); a.code != 200 {
		t.Fatalf("the owner's post = %d %s", a.code, a.body)
	}
}

// TestPageWhereBounded (S10): one history request reads a bounded number
// of store pages, whatever lies before a member's bound.
func TestPageWhereBounded(t *testing.T) {
	f := newRFix(t, nil)
	f.mustPut(f.o, f.shared(1, rt0))
	st := f.s.tenant(f.o.ID()).store
	for range 3 * maxPagesWhere {
		f.mustPost(f.o, f.msg(f.o, f.room, agentP(f.o, "alpha"), nil, nil))
	}
	reads := 0
	none := func(msgstore.Message) bool { reads++; return false }
	got, more, err := pageWhere(st, f.room, 0, 0, 1, false, bounds{hi: ^uint64(0)}, none)
	if err != nil || len(got) != 0 || more || reads != maxPagesWhere {
		t.Fatalf("got %d, more %v, %d rows read, %v", len(got), more, reads, err)
	}
}

// TestRequestsOffWithRecords (S6): with records required, a server that
// takes connection requests still refuses an unpinned key at the
// handshake, and counts it.
func TestRequestsOffWithRecords(t *testing.T) {
	srvID, a, stranger := newIdentity(t), newIdentity(t), newIdentity(t)
	dir := t.TempDir()
	srv, err := Listen(Config{StateDir: dir, Listen: "127.0.0.1:0", Server: srvID, Pins: []identity.Pin{a.Pin()},
		Requests: true, RecordsRequired: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done; _ = srv.Close() })
	f := &centralFixture{srv: srv, addr: srv.Addr().String(), self: srvID, dir: dir}
	refusedOnce(t, f, stranger)
}

// refusedOnce dials f as id until the server has counted id's key as
// refused, and fails if any dial gets an answer.
func refusedOnce(t *testing.T, f *centralFixture, id *identity.Identity) {
	t.Helper()
	want := keyDigest(id.PublicKey())
	counted := func() bool {
		for _, k := range f.srv.refused.list() {
			if k.Key == want {
				return true
			}
		}
		return false
	}
	deadline := time.Now().Add(10 * time.Second)
	for !counted() {
		if time.Now().After(deadline) {
			t.Fatal("the key was never counted")
		}
		if c, err := f.dial(t, id, nil, nil); err == nil {
			if _, code, err := hello(c); err == nil {
				t.Fatalf("an unpinned key got an answer %d", code)
			}
			c.Close()
		}
		for i := 0; i < 20 && !counted(); i++ {
			time.Sleep(10 * time.Millisecond)
		}
	}
}
