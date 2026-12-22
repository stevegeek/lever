package chatserver

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
)

// guestBounds sets the guest bounds for a test, small enough to reach.
func guestBounds(t *testing.T, poster, all int64) {
	t.Helper()
	p, a := guestPosterMax, guestAllMax
	guestPosterMax, guestAllMax = poster, all
	t.Cleanup(func() { guestPosterMax, guestAllMax = p, a })
}

// TestGuestBoundsDefaults: one poster holds at most 32 MiB of an owner's
// store, all posters 128 MiB, half the default store.
func TestGuestBoundsDefaults(t *testing.T) {
	if guestPosterMax != 32<<20 || guestAllMax != 128<<20 || guestAllMax*2 != DefaultQuota.Store {
		t.Fatalf("guest bounds %d %d, store %d", guestPosterMax, guestAllMax, DefaultQuota.Store)
	}
}

// TestDefaultRoomsQuota: the default rooms quota counts live and retired
// rooms, so it is the record cap, not below what a broker keeps.
func TestDefaultRoomsQuota(t *testing.T) {
	if DefaultQuota.Rooms != MaxLiveRecords {
		t.Fatalf("default rooms %d, record cap %d", DefaultQuota.Rooms, MaxLiveRecords)
	}
}

// fillAs posts as by until the server refuses, and answers the refusal.
func (f *rfix) fillAs(by *identity.Identity, from string) answer {
	f.t.Helper()
	for i := 0; i < 10000; i++ {
		if a := f.post(by, f.msg(by, f.room, from, nil, nil)); a.code != 200 {
			return a
		}
	}
	f.t.Fatal("never refused")
	return answer{}
}

func (f *rfix) guestBytes(inst string) (mine, all int64) {
	return f.s.tenant(f.o.ID()).guests.totals(inst)
}

// TestGuestShare (B4): a member that reaches its share of an owner's store
// is refused, posts and marks alike, while the owner still posts.
func TestGuestShare(t *testing.T) {
	guestBounds(t, 8<<10, 64<<10)
	f := newRFix(t, nil)
	f.mustPut(f.o, f.shared(1, rt0))
	a := f.fillAs(f.m, agentP(f.m, "beta"))
	if a.code != 507 || a.word() != WordFull || !strings.Contains(string(a.body), "your share of this owner's store is full") {
		t.Fatalf("at the share = %d %s", a.code, a.body)
	}
	if mine, _ := f.guestBytes(f.m.ID()); mine > guestPosterMax || mine < guestPosterMax-2<<10 {
		t.Fatalf("the member holds %d", mine)
	}
	if a := f.post(f.o, f.msg(f.o, f.room, agentP(f.o, "alpha"), nil, nil)); a.code != 200 {
		t.Fatalf("the owner's post = %d %s", a.code, a.body)
	}
	// A mark counts too: past the share, it is refused.
	mk := Mark{Kind: MarkRead, Reader: agentP(f.m, "beta"), Upto: msgID(f.o.ID(), f.seq)}
	guestBounds(t, 0, 64<<10)
	if a := do(t, f.s, who(f.m), "POST", "/v1/rooms/"+f.room+"/marks", mk); a.code != 507 {
		t.Fatalf("a mark past the share = %d %s", a.code, a.body)
	}
}

// TestGuestsTogether (B4): all guests together stop at their bound, before
// each reaches its own.
func TestGuestsTogether(t *testing.T) {
	guestBounds(t, 8<<10, 12<<10)
	f := newRFix(t, nil)
	f.mustPut(f.o, sign(t, f.o, f.room, 1, rt0, rt0, ent(f.o, rt0, time.Time{}, "alpha"), ent(f.m, rt0, time.Time{}, "beta"),
		ent(f.l, rt0, time.Time{}, "delta")))
	f.fillAs(f.m, agentP(f.m, "beta"))
	a := f.fillAs(f.l, agentP(f.l, "delta"))
	if a.code != 507 || a.word() != WordFull {
		t.Fatalf("the second guest = %d %s", a.code, a.body)
	}
	mine, all := f.guestBytes(f.l.ID())
	if mine >= guestPosterMax-2<<10 || all > guestAllMax {
		t.Fatalf("the second guest holds %d, all %d", mine, all)
	}
	if a := f.post(f.o, f.msg(f.o, f.room, agentP(f.o, "alpha"), nil, nil)); a.code != 200 {
		t.Fatalf("the owner's post = %d %s", a.code, a.body)
	}
}

// TestGuestsKeptAndRebuilt: guests.json survives a restart; with it gone,
// a scan of the rooms counts the guests' messages again; a tombstone
// drops a room's count.
func TestGuestsKeptAndRebuilt(t *testing.T) {
	f := newRFix(t, nil)
	f.mustPut(f.o, f.shared(1, rt0))
	for range 5 {
		f.mustPost(f.m, f.msg(f.m, f.room, agentP(f.m, "beta"), nil, nil))
	}
	f.mustPost(f.o, f.msg(f.o, f.room, agentP(f.o, "alpha"), nil, nil))
	mine, all := f.guestBytes(f.m.ID())
	if mine == 0 || all != mine {
		t.Fatalf("counted %d of %d", mine, all)
	}
	f.start(nil)
	if m2, _ := f.guestBytes(f.m.ID()); m2 != mine {
		t.Fatalf("after a restart %d, before %d", m2, mine)
	}
	if err := os.Remove(filepath.Join(f.dir, storeDir, f.o.ID(), guestsFile)); err != nil {
		t.Fatal(err)
	}
	f.start(nil)
	if m3, all3 := f.guestBytes(f.m.ID()); m3 < mine*9/10 || m3 > mine*11/10 || all3 != m3 {
		t.Fatalf("scanned %d (all %d), counted %d", m3, all3, mine)
	}
	f.clock = rt0.Add(time.Minute)
	f.mustPut(f.o, tombstone(t, f.o, f.room, 2, f.clock))
	if m4, _ := f.guestBytes(f.m.ID()); m4 != 0 {
		t.Fatalf("after a tombstone %d", m4)
	}
}

// TestGuestRescanAtBound: a poster at its bound makes the server count the
// store again (rows rotated away free their share), at most every 10
// minutes.
func TestGuestRescanAtBound(t *testing.T) {
	f := newRFix(t, nil)
	f.mustPut(f.o, f.shared(1, rt0))
	f.mustPost(f.m, f.msg(f.m, f.room, agentP(f.m, "beta"), nil, nil))
	g := f.s.tenant(f.o.ID()).guests
	inflate := func() {
		g.mu.Lock()
		g.rooms[f.room][f.m.ID()] = guestPosterMax
		g.mu.Unlock()
	}
	inflate()
	if a := f.post(f.m, f.msg(f.m, f.room, agentP(f.m, "beta"), nil, nil)); a.code != 200 {
		t.Fatalf("after a rescan = %d %s", a.code, a.body)
	}
	inflate()
	if a := f.post(f.m, f.msg(f.m, f.room, agentP(f.m, "beta"), nil, nil)); a.code != 507 {
		t.Fatalf("a second rescan at once = %d %s", a.code, a.body)
	}
	f.clock = f.clock.Add(guestRescanEvery)
	if a := f.post(f.m, f.msg(f.m, f.room, agentP(f.m, "beta"), nil, nil)); a.code != 200 {
		t.Fatalf("a rescan later = %d %s", a.code, a.body)
	}
}

// solo is a record of a new room of f.o with the owner alone, at the clock.
func (f *rfix) solo(n int, rev uint64) []byte {
	id := ids.Room(f.o.ID(), ids.NamedSlot(fmt.Sprintf("s%d", n)))
	return sign(f.t, f.o, id, rev, f.clock, rt0, ent(f.o, rt0, time.Time{}, "alpha"))
}

// recordBounds sets the record bounds for a test, so it reaches them with
// few synced writes; TestRecordBoundsDefaults checks the real ones.
func recordBounds(t *testing.T, live, tombs, writes int) {
	t.Helper()
	l, tb, w := liveRecordsMax, tombstonesMax, recordWritesMax
	liveRecordsMax, tombstonesMax, recordWritesMax = live, tombs, writes
	t.Cleanup(func() { liveRecordsMax, tombstonesMax, recordWritesMax = l, tb, w })
}

// TestRecordBoundsDefaults (3.2): the server applies the bounds of the
// design, and a rotation re-sign of every live and retired record fits
// the record writes of one hour.
func TestRecordBoundsDefaults(t *testing.T) {
	if liveRecordsMax != 512 || tombstonesMax != 1024 || recordWritesMax != 600 || MaxLiveRecords > MaxRecordWrites {
		t.Fatalf("bounds %d live, %d tombstones, %d writes", liveRecordsMax, tombstonesMax, recordWritesMax)
	}
}

// TestTombstoneFlood (S4): an owner keeps at most its bound of tombstones;
// the next is refused until one is 30 days old, and is then removed.
func TestTombstoneFlood(t *testing.T) {
	recordBounds(t, 16, 24, 600)
	f := newRFix(t, nil)
	for i := 0; i < tombstonesMax; i++ {
		id := ids.Room(f.o.ID(), ids.NamedSlot(fmt.Sprintf("t%d", i)))
		f.mustPut(f.o, tombstone(t, f.o, id, 1, f.clock))
	}
	f.clock = f.clock.Add(time.Hour)
	next := ids.Room(f.o.ID(), ids.NamedSlot("next"))
	if a := f.put(f.o, tombstone(t, f.o, next, 1, f.clock)); a.code != 507 {
		t.Fatalf("tombstone %d = %d %s", tombstonesMax+1, a.code, a.body)
	}
	// Live rooms are counted apart.
	f.mustPut(f.o, f.solo(0, 1))
	f.clock = rt0.Add(TombstoneKeep + 4*time.Hour)
	f.mustPut(f.o, tombstone(t, f.o, next, 1, f.clock))
	if live, tombs := f.s.tenant(f.o.ID()).recs.counts(f.clock); live != 1 || tombs != 1 {
		t.Fatalf("after 30 days: %d live, %d tombstones", live, tombs)
	}
	left, err := filepath.Glob(filepath.Join(f.dir, storeDir, f.o.ID(), recordsDir, "*"+recSuffix))
	if err != nil || len(left) != 2 {
		t.Fatalf("records left on disk: %d %v", len(left), err)
	}
	views, _ := filepath.Glob(filepath.Join(f.dir, storeDir, f.o.ID(), recordsDir, "*"+viewsSuffix))
	if len(views) != 2 {
		t.Fatalf("views left on disk: %d", len(views))
	}
}

// TestRecordWriteRate (3.2): a rotation re-sign of every live record fits
// the record writes of an hour; the next write of the hour is refused.
func TestRecordWriteRate(t *testing.T) {
	recordBounds(t, 20, 1024, 25)
	f := newRFix(t, nil)
	for i := 0; i < liveRecordsMax; i++ {
		f.mustPut(f.o, f.solo(i, 1))
	}
	f.clock = f.clock.Add(time.Hour)
	for i := 0; i < liveRecordsMax; i++ {
		f.mustPut(f.o, f.solo(i, 2))
	}
	for i := liveRecordsMax; i < recordWritesMax; i++ {
		f.mustPut(f.o, f.solo(i%liveRecordsMax, uint64(3+i)))
	}
	if a := f.put(f.o, f.solo(0, 9999)); a.code != 429 || a.word() != WordQuota {
		t.Fatalf("write %d of the hour = %d %s", recordWritesMax+1, a.code, a.body)
	}
}

// TestRoomCapsUnderChurn (3.2): at the room bound a new one is refused; a
// deleted room frees its place, worker after worker.
func TestRoomCapsUnderChurn(t *testing.T) {
	recordBounds(t, 24, 1024, 600)
	f := newRFix(t, nil)
	for i := 0; i < liveRecordsMax; i++ {
		f.mustPut(f.o, f.solo(i, 1))
	}
	f.clock = f.clock.Add(time.Hour)
	if a := f.put(f.o, f.solo(liveRecordsMax, 1)); a.code != 507 || a.word() != WordFull {
		t.Fatalf("room %d = %d %s", liveRecordsMax+1, a.code, a.body)
	}
	for w := 0; w < 20; w++ {
		old := ids.Room(f.o.ID(), ids.NamedSlot(fmt.Sprintf("s%d", w)))
		f.mustPut(f.o, tombstone(t, f.o, old, 2, f.clock))
		f.mustPut(f.o, f.solo(liveRecordsMax+w, 1))
		if a := f.put(f.o, f.solo(liveRecordsMax+w+1, 1)); a.code != 507 {
			t.Fatalf("churn %d: a room past the cap = %d", w, a.code)
		}
	}
}

// TestQuotaRooms: quota.rooms bounds an instance's own rooms that are not
// deleted. A new room above it is refused; a new rev of a room it has is
// not; a deletion frees one.
func TestQuotaRooms(t *testing.T) {
	f := newRFix(t, nil)
	q := DefaultQuota
	q.Rooms = 2
	f.start(map[string]Quota{f.o.ID(): q})
	oe := ent(f.o, rt0, time.Time{}, "alpha")
	room := func(name string) string { return ids.Room(f.o.ID(), ids.NamedSlot(name)) }
	f.mustPut(f.o, sign(t, f.o, room("one"), 1, rt0, rt0, oe))
	f.mustPut(f.o, sign(t, f.o, room("two"), 1, rt0, rt0, oe))
	a := f.put(f.o, sign(t, f.o, room("three"), 1, rt0, rt0, oe))
	if a.code != 507 || a.word() != WordFull || !strings.Contains(string(a.body), "quota of 2 rooms") {
		t.Fatalf("a room above the quota = %d %s", a.code, a.body)
	}
	f.mustPut(f.o, sign(t, f.o, room("two"), 2, rt0, rt0, oe))
	f.mustPut(f.o, tombstone(t, f.o, room("one"), 2, rt0))
	f.mustPut(f.o, sign(t, f.o, room("three"), 1, rt0, rt0, oe))
	// Another instance's quota is its own.
	me := ent(f.m, rt0, time.Time{}, "beta")
	for _, n := range []string{"a", "b", "c"} {
		f.mustPut(f.m, sign(t, f.m, ids.Room(f.m.ID(), ids.NamedSlot(n)), 1, rt0, rt0, me))
	}
}
