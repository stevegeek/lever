package broker

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/rooms"
)

// sfx is a record store of this instance me, with peer pinned.
type sfx struct {
	me, peer *identity.Identity
	recs     *roomRecords
	dir      string
}

func newSfx(t *testing.T) sfx {
	me, _, _ := rcIdentity(t)
	peer, _, _ := rcIdentity(t)
	dir := filepath.Join(t.TempDir(), "chat-records")
	recs, err := openRoomRecords(dir)
	if err != nil {
		t.Fatal(err)
	}
	return sfx{me: me, peer: peer, recs: recs, dir: dir}
}

func (f sfx) trust() identity.Trust {
	return identity.Trust{Self: f.me.ID(), SelfKey: f.me.PublicKey(), Pins: map[string]ed25519.PublicKey{f.peer.ID(): f.peer.PublicKey()}}
}

func (f sfx) write(now time.Time) ownWrite {
	return ownWrite{Me: f.me, Trust: f.trust(), Now: now, Server: serverRec{Known: true}}
}

// direct is a standing direct room of this instance.
func (f sfx) direct() rooms.StandingRoom {
	slot := ids.DirectSlot("dev", "op@x")
	me := f.me.ID()
	return rooms.StandingRoom{ID: ids.Room(me, slot), Slot: slot, Members: []ids.Party{agentP(me, "dev"), userP(me, "op@x")}}
}

// remote is a remote/ room with the peer's operator.
func (f sfx) remote() rooms.StandingRoom {
	slot := ids.RemoteSlot("dev", f.peer.ID())
	me := f.me.ID()
	return rooms.StandingRoom{ID: ids.Room(me, slot), Slot: slot, Members: []ids.Party{agentP(me, "dev"), userP(f.peer.ID(), "boss@p")}}
}

func (f sfx) sign(t *testing.T, w ownWrite, want rooms.StandingRoom) *identity.Record {
	t.Helper()
	prev, err := f.recs.ownRecord(w.Trust, want.ID)
	if err != nil {
		t.Fatal(err)
	}
	next, _, _, err := standingRecord(prev, want, w.Trust, w.Now)
	if err != nil {
		t.Fatal(err)
	}
	r, _, err := f.recs.signOwn(w, next)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRecordStoreFilesAndModes(t *testing.T) {
	f := newSfx(t)
	r := f.sign(t, f.write(rcT0), f.direct())
	for _, d := range []string{f.dir, filepath.Join(f.dir, "own")} {
		fi, err := os.Stat(d)
		if err != nil || fi.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v %v", d, fi.Mode(), err)
		}
	}
	p := filepath.Join(f.dir, "own", r.ID+".json")
	fi, err := os.Stat(p)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("record file: %v", err)
	}
	ents, _ := os.ReadDir(filepath.Join(f.dir, "own"))
	if len(ents) != 1 {
		t.Errorf("left a temporary file: %d entries", len(ents))
	}
	got, err := f.recs.ownRecord(f.trust(), r.ID)
	if err != nil || got == nil || got.DigestHex() != r.DigestHex() {
		t.Fatalf("read back: %v", err)
	}
	if list, _ := f.recs.ownIDs(f.me.ID()); len(list) != 1 || list[0] != r.ID {
		t.Errorf("ownIDs = %v", list)
	}
	if r, err := f.recs.ownRecord(f.trust(), ids.Room(f.me.ID(), "none")); r != nil || err != nil {
		t.Errorf("a missing record: %v %v", r, err)
	}
	if _, err := f.recs.ownRecord(f.trust(), ids.Room(f.peer.ID(), "x")); err == nil {
		t.Error("read a record of another owner")
	}

	// Edited by hand, group-readable, or a symlink: refused.
	b, _ := os.ReadFile(p)
	if err := os.WriteFile(p, append([]byte(nil), b[:len(b)-2]...), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.recs.ownRecord(f.trust(), r.ID); !errors.Is(err, errRecordFile) {
		t.Errorf("a torn file: %v", err)
	}
	os.WriteFile(p, b, 0o600)
	os.Chmod(p, 0o640)
	if _, err := f.recs.ownRecord(f.trust(), r.ID); err == nil {
		t.Error("a group-readable file was read")
	}
	os.Remove(p)
	other := filepath.Join(t.TempDir(), "x.json")
	os.WriteFile(other, b, 0o600)
	os.Symlink(other, p)
	if _, err := f.recs.ownRecord(f.trust(), r.ID); err == nil {
		t.Error("a symlink was followed")
	}
	// A loose directory is refused at open.
	os.Chmod(f.dir, 0o750)
	if _, err := openRoomRecords(f.dir); err == nil {
		t.Error("a group-readable records directory was opened")
	}
}

func TestRecordStoreRevAndCut(t *testing.T) {
	f := newSfx(t)
	want := f.direct()
	r1 := f.sign(t, f.write(rcT0), want)
	if r1.Rev != 1 || !r1.Cut.Equal(rcT0) || !r1.Time.Equal(rcT0) {
		t.Fatalf("first record: rev %d cut %v", r1.Rev, r1.Cut)
	}
	// The same content again: a new rev, the spans kept.
	r2 := f.sign(t, f.write(rcAt(time.Hour)), want)
	if r2.Rev != 2 || !sameContent(r1, r2) {
		t.Errorf("second record: rev %d, same %v", r2.Rev, sameContent(r1, r2))
	}
	// Above a server rev that is higher than the local file's: only by
	// the operator's choice.
	w := f.write(rcAt(2 * time.Hour))
	w.Server.Rev = 10
	w.KeepLocal = true
	if r3 := f.sign(t, w, want); r3.Rev != 11 {
		t.Errorf("above the server: rev %d", r3.Rev)
	}
	// cut never moves back.
	back := cloneRecord(r2)
	back.Cut = rcT0.Add(-time.Hour)
	for i := range back.Members {
		back.Members[i].Since = back.Cut
	}
	if _, _, err := f.recs.signOwn(f.write(rcAt(3*time.Hour)), back); identity.RecordRule(err) != 8 {
		t.Errorf("cut moved back: %v", err)
	}

	// No local file, but the server holds the id: cut must be now.
	g := newSfx(t)
	w = g.write(rcAt(time.Hour))
	w.Server.Rev, w.Server.Signed = 4, true // a rev this instance signed before it lost its state
	old := identity.Record{ID: g.direct().ID, Cut: rcT0, Members: []identity.Member{{
		Instance: g.me.ID(), Span: identity.Span{Since: rcT0},
		Keys: []identity.KeySpan{keySpan(g.me.PublicKey(), rcT0, time.Time{})},
	}}}
	if r, _, err := g.recs.signOwn(w, old); err == nil {
		t.Errorf("a lost local file took an old cut: %v", r.Cut)
	}
	if r := g.sign(t, w, g.direct()); r.Rev != 5 || !r.Cut.Equal(rcAt(time.Hour)) {
		t.Errorf("after lost state: rev %d cut %v", r.Rev, r.Cut)
	}

	// The trust must be this identity's.
	w = f.write(rcAt(4 * time.Hour))
	w.Trust.SelfKey = f.peer.PublicKey()
	if _, _, err := f.recs.signOwn(w, cloneRecord(r2)); err == nil {
		t.Error("signed with another identity's trust")
	}
}

func TestRecordStoreTombstoneAndReopen(t *testing.T) {
	f := newSfx(t)
	want := f.direct()
	f.sign(t, f.write(rcT0), want)
	tomb, _, err := f.recs.deleteOwn(f.write(rcAt(time.Hour)), want.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !tomb.Deleted || tomb.Rev != 2 || !tomb.Cut.Equal(tomb.Time) || len(tomb.Members) != 1 {
		t.Fatalf("tombstone: %+v", tomb)
	}
	rs := newRoomSet(mustStandingOf(t, f.me.ID(), want), f.recs)
	r, err := ensureRecord(rs, f.write(rcAt(2*time.Hour)), want.ID)
	if err != nil {
		t.Fatal(err)
	}
	if r.Deleted || r.Rev != 3 || !r.Cut.Equal(tomb.Cut) {
		t.Errorf("reopen: deleted %v rev %d cut %v (tombstone cut %v)", r.Deleted, r.Rev, r.Cut, tomb.Cut)
	}
	m, _ := r.Entry(f.me.ID())
	if !m.Since.Equal(rcAt(2*time.Hour)) || !r.PartyAt(agentP(f.me.ID(), "dev"), rcAt(2*time.Hour)) || r.PartyAt(agentP(f.me.ID(), "dev"), rcAt(30*time.Minute)) {
		t.Errorf("reopen spans: %+v", m)
	}
}

func TestRecordStoreResignAndExpiry(t *testing.T) {
	f := newSfx(t)
	f.sign(t, f.write(rcT0), f.direct())
	shared := f.sign(t, f.write(rcT0), f.remote())
	gone := ids.Room(f.me.ID(), ids.NamedSlot("gone"))
	if _, _, err := f.recs.deleteOwn(f.write(rcT0), gone); err != nil {
		t.Fatal(err)
	}
	tr := f.trust()
	due, _, err := f.recs.resignDue(tr, rcAt(22*time.Hour))
	if err != nil || len(due) != 0 {
		t.Errorf("due at 22h: %v %v", due, err)
	}
	due, _, _ = f.recs.resignDue(tr, rcAt(23*time.Hour))
	if len(due) != 1 || due[0] != shared.ID {
		t.Errorf("due at 23h: %v (want only the shared room)", due)
	}
	// Re-signing is the same content at a new rev and time.
	r := f.sign(t, f.write(rcAt(23*time.Hour)), f.remote())
	if r.Rev != shared.Rev+1 || !sameContent(shared, r) {
		t.Errorf("re-sign changed content or rev %d", r.Rev)
	}
	if due, _, _ = f.recs.resignDue(tr, rcAt(24*time.Hour)); len(due) != 0 {
		t.Errorf("due right after a re-sign: %v", due)
	}

	exp, _, _ := f.recs.expiredTombstones(tr, rcAt(30*24*time.Hour))
	if len(exp) != 0 {
		t.Errorf("a tombstone expired at 30 days: %v", exp)
	}
	exp, _, _ = f.recs.expiredTombstones(tr, rcAt(31*24*time.Hour))
	if len(exp) != 1 || exp[0] != gone {
		t.Fatalf("expired: %v", exp)
	}
	if err := f.recs.removeOwn(tr, shared.ID, rcAt(31*24*time.Hour)); err == nil {
		t.Error("removed a live record")
	}
	if err := f.recs.removeOwn(tr, gone, rcAt(31*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if r, _ := f.recs.ownRecord(tr, gone); r != nil {
		t.Error("the tombstone is still there")
	}
	// A new record for that id: no local file, the server's rev: cut now.
	w := f.write(rcAt(32 * 24 * time.Hour))
	w.Server.Rev, w.Server.Signed = 1, true
	want := rooms.StandingRoom{ID: gone, Slot: ids.NamedSlot("gone"), Members: []ids.Party{agentP(f.me.ID(), "dev")}}
	if r := f.sign(t, w, want); r.Rev != 2 || !r.Cut.Equal(w.Now) {
		t.Errorf("after the tombstone went: rev %d cut %v", r.Rev, r.Cut)
	}
}

// A record signed before a key rotation is still read as the truth, and
// the next record closes the old key at its rotation time.
func TestRecordStoreKeyRotation(t *testing.T) {
	old, dir, inst := rcIdentity(t)
	recs, err := openRoomRecords(filepath.Join(t.TempDir(), "r"))
	if err != nil {
		t.Fatal(err)
	}
	me := old.ID()
	slot := ids.DirectSlot("dev", "op@x")
	want := rooms.StandingRoom{ID: ids.Room(me, slot), Slot: slot, Members: []ids.Party{agentP(me, "dev"), userP(me, "op@x")}}
	tr := identity.Trust{Self: me, SelfKey: old.PublicKey()}
	next, _, _, _ := standingRecord(nil, want, tr, rcT0)
	if _, _, err := recs.signOwn(ownWrite{Me: old, Trust: tr, Now: rcT0, Server: serverRec{Known: true}}, next); err != nil {
		t.Fatal(err)
	}
	cur := rotated(t, dir, inst)
	rot := rcAt(time.Hour)
	retired, _ := identity.RetiredKeys{}.Add(old.PublicKey(), rcT0, rot, false)
	tr2 := identity.Trust{Self: me, SelfKey: cur.PublicKey(), Retired: retired}
	prev, err := recs.ownRecord(tr2, want.ID)
	if err != nil || prev == nil {
		t.Fatalf("the old record after rotation: %v", err)
	}
	if _, err := recs.ownRecord(identity.Trust{Self: me, SelfKey: cur.PublicKey()}, want.ID); !errors.Is(err, errRecordFile) {
		t.Errorf("an old key not in retired.json was trusted: %v", err)
	}
	next, _, _, _ = standingRecord(prev, want, tr2, rcAt(2*time.Hour))
	r, _, err := recs.signOwn(ownWrite{Me: cur, Trust: tr2, Now: rcAt(2 * time.Hour)}, next)
	if err != nil {
		t.Fatal(err)
	}
	m, _ := r.Entry(me)
	if len(m.Keys) != 2 || !m.Keys[0].Until.Equal(rot) || !m.Keys[1].Since.Equal(rot) || !m.Keys[1].Key.Equal(cur.PublicKey()) {
		t.Errorf("keys after rotation: %+v", m.Keys)
	}
	if !m.Agents[0].Since.Equal(rcT0) {
		t.Errorf("rotation moved a party's since: %v", m.Agents[0].Since)
	}
}

func mustStandingOf(t *testing.T, self string, want ...rooms.StandingRoom) *rooms.StandingSet {
	t.Helper()
	// A set whose direct room is dev and op@x: Standing builds it from
	// config; the test rooms all use that shape.
	s, err := rooms.Standing(rooms.StandingConfig{Self: self, Manager: "dev", Operators: []string{"op@x"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range want {
		if _, ok := s.Room(w.ID); !ok {
			t.Fatalf("the standing set has no %s", w.Slot)
		}
	}
	return s
}

// B2: a server record newer than the local file, or another one at its
// rev, is refused unless the operator chose to keep the local one.
func TestRecordStoreServerAhead(t *testing.T) {
	f := newSfx(t)
	want := f.direct()
	r1 := f.sign(t, f.write(rcT0), want)
	next, _, _, _ := standingRecord(r1, want, f.trust(), rcAt(time.Hour))

	w := f.write(rcAt(time.Hour))
	w.Server.Rev = 3
	_, _, err := f.recs.signOwn(w, next)
	var ahead *serverAheadError
	if !errors.Is(err, errServerAhead) || !errors.As(err, &ahead) || ahead.Local != 1 || ahead.Server != 3 || ahead.ID != want.ID {
		t.Fatalf("server ahead: %v", err)
	}
	// The same rev with other content: a rollback as well.
	w.Server = serverRec{Known: true, Rev: 1, Digest: strings.Repeat("0", 64)}
	if _, _, err := f.recs.signOwn(w, next); !errors.Is(err, errServerAhead) {
		t.Errorf("equal rev, other digest: %v", err)
	}
	// The same rev and digest, or an unknown server: the local file holds.
	w.Server.Digest = r1.DigestHex()
	r2, _, err := f.recs.signOwn(w, next)
	if err != nil || r2.Rev != 2 {
		t.Fatalf("equal rev, same digest: %v", err)
	}
	w.Server, w.Now = serverRec{}, rcAt(2*time.Hour)
	if r3, _, err := f.recs.signOwn(w, next); err != nil || r3.Rev != 3 {
		t.Fatalf("unknown server with a local file: %v", err)
	}
	// The operator's choice signs above the server.
	w.Server, w.KeepLocal, w.Now = serverRec{Known: true, Rev: 9}, true, rcAt(3*time.Hour)
	if r4, _, err := f.recs.signOwn(w, next); err != nil || r4.Rev != 10 {
		t.Fatalf("keep local: %v", err)
	}

	// No local file and an unknown server: refused.
	g := newSfx(t)
	gw := g.write(rcT0)
	gw.Server = serverRec{}
	n, _, _, _ := standingRecord(nil, g.direct(), g.trust(), rcT0)
	if _, _, err := g.recs.signOwn(gw, n); !errors.Is(err, errServerUnknown) {
		t.Errorf("no local file, unknown server: %v", err)
	}
	if _, err := ensureRecord(newRoomSet(mustStandingOf(t, g.me.ID(), g.direct()), g.recs), gw, g.direct().ID); !errors.Is(err, errServerUnknown) {
		t.Errorf("a lazy record with an unknown server: %v", err)
	}

	// Reconcile never signs above the server, whatever its Write says.
	c := rooms.StandingConfig{Self: f.me.ID(), Manager: "other", Operators: []string{"op@x"}}
	set, _ := rooms.Standing(c, nil)
	rs := newRoomSet(set, f.recs)
	rw := f.write(rcAt(4 * time.Hour))
	rw.KeepLocal = true
	failed, err := rs.reconcile(reconcileArgs{Write: rw, Server: func(string) serverRec { return serverRec{Known: true, Rev: 50} }})
	if err != nil || len(failed) != 1 || failed[0].ID != want.ID || !errors.Is(failed[0].Err, errServerAhead) {
		t.Errorf("reconcile above the server: %v %v", err, failed)
	}
}

// S3: an id's first record has cut now (or the import cut), whatever the
// caller set and whatever the server says.
func TestRecordStoreFirstCut(t *testing.T) {
	f := newSfx(t)
	want := f.direct()
	now := rcAt(time.Hour)
	next, _, _, _ := standingRecord(nil, want, f.trust(), now)
	next.Cut = rcT0 // a caller that set an old cut
	r, _, err := f.recs.signOwn(f.write(now), next)
	if err != nil || !r.Cut.Equal(now) {
		t.Fatalf("first record: %v cut %v", err, r.Cut)
	}

	// The importer's cut: before now, and only for an id the server lacks.
	g := newSfx(t)
	oldest := rcT0
	imp := identity.Record{ID: want.ID, Members: []identity.Member{{
		Instance: g.me.ID(), Span: identity.Span{Since: oldest},
		Keys:   []identity.KeySpan{keySpan(g.me.PublicKey(), oldest, time.Time{})},
		Agents: []identity.PartySpan{party("dev", oldest, time.Time{})},
	}}}
	imp.ID = g.direct().ID
	w := g.write(now)
	w.ImportCut = oldest
	w.Server.Rev = 2
	if _, _, err := g.recs.signOwn(w, imp); err == nil {
		t.Error("an import cut on an id the server holds")
	}
	w.Server.Rev = 0
	r, _, err = g.recs.signOwn(w, imp)
	if err != nil || !r.Cut.Equal(oldest) {
		t.Fatalf("import cut: %v", err)
	}
}

// S7: a standing write has no name and a page write has one; a tombstone
// has none either way.
func TestRecordStoreNameRule(t *testing.T) {
	f := newSfx(t)
	next, _, _, _ := standingRecord(nil, f.direct(), f.trust(), rcT0)
	named := next
	named.Name = "team"
	if _, _, err := f.recs.signOwn(f.write(rcT0), named); err == nil {
		t.Error("a standing write with a name")
	}
	pw := f.write(rcT0)
	pw.Page = true
	if _, _, err := f.recs.signOwn(pw, next); err == nil {
		t.Error("a page write with no name")
	}
	if _, _, err := f.recs.signOwn(pw, named); err != nil {
		t.Errorf("a page write with a name: %v", err)
	}
	pw.Now = rcAt(time.Hour)
	if _, _, err := f.recs.deleteOwn(pw, next.ID); err != nil {
		t.Errorf("a page room's tombstone: %v", err)
	}
}

// Nits: a crash's temporary files go at open, the local file count is
// bounded, a clock that went back does not move time back, and one
// unreadable file does not hide the others from a pass.
func TestRecordStoreHousekeeping(t *testing.T) {
	f := newSfx(t)
	own := filepath.Join(f.dir, "own")
	tmp := filepath.Join(own, tempPrefix+"123"+tempSuffix)
	if err := os.WriteFile(tmp, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openRoomRecords(f.dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(tmp); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a temporary file stayed: %v", err)
	}

	// Clock back: the time stays the previous record's.
	r1 := f.sign(t, f.write(rcAt(time.Hour)), f.direct())
	if r2 := f.sign(t, f.write(rcT0), f.direct()); !r2.Time.Equal(r1.Time) || r2.Rev != 2 {
		t.Errorf("clock back: time %v rev %d", r2.Time, r2.Rev)
	}

	// One unreadable file: the pass lists the others and names it.
	shared := f.sign(t, f.write(rcAt(time.Hour)), f.remote())
	os.Chmod(filepath.Join(own, f.direct().ID+".json"), 0o640)
	due, failed, err := f.recs.resignDue(f.trust(), rcAt(25*time.Hour))
	if err != nil || len(due) != 1 || due[0] != shared.ID || len(failed) != 1 || failed[0].ID != f.direct().ID {
		t.Errorf("resignDue with an unreadable file: %v %v %v", due, failed, err)
	}
	os.Chmod(filepath.Join(own, f.direct().ID+".json"), 0o600)

	// The file bound.
	for i := 0; i < maxOwnRecords; i++ {
		if err := os.WriteFile(filepath.Join(own, fmt.Sprintf("x%d.json", i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	gone := rooms.StandingRoom{ID: ids.Room(f.me.ID(), ids.NamedSlot("new")), Slot: ids.NamedSlot("new"), Members: []ids.Party{agentP(f.me.ID(), "dev")}}
	n, _, _, _ := standingRecord(nil, gone, f.trust(), rcAt(2*time.Hour))
	if _, _, err := f.recs.signOwn(f.write(rcAt(2*time.Hour)), n); err == nil {
		t.Error("a new record past the file bound")
	}
	// An existing record is still written.
	f.sign(t, f.write(rcAt(3*time.Hour)), f.direct())
}
