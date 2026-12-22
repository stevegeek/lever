package broker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/rooms"
)

// fakeRecordSource is a chat server's records of one owner, by id.
type fakeRecordSource map[string][]byte

func (f fakeRecordSource) List(_ context.Context, self string) (map[string]ServerTriple, error) {
	out := map[string]ServerTriple{}
	for id, b := range f {
		if r, err := identity.ParseRecord(b); err == nil {
			out[id] = ServerTriple{Rev: r.Rev, Digest: r.DigestHex()}
		}
	}
	return out, nil
}

func (f fakeRecordSource) Get(_ context.Context, id string) ([]byte, error) { return f[id], nil }

// rvFx is a local records directory and a server's, both of me.
type rvFx struct {
	sfx
	srv *roomRecords
	src fakeRecordSource
}

func newRvFx(t *testing.T) rvFx {
	f := newSfx(t)
	srv, err := openRoomRecords(filepath.Join(t.TempDir(), "server-records"))
	if err != nil {
		t.Fatal(err)
	}
	return rvFx{sfx: f, srv: srv, src: fakeRecordSource{}}
}

func (f rvFx) input(now time.Time) RecordsInput {
	return RecordsInput{RecordsDir: f.dir, Identity: f.me, Source: f.src, Now: now}
}

// signIn signs want as the next record in recs with me's key, and returns
// its bytes.
func signIn(t *testing.T, recs *roomRecords, me *identity.Identity, self string, want rooms.StandingRoom, now time.Time) []byte {
	t.Helper()
	tr := identity.Trust{Self: self, SelfKey: me.PublicKey()}
	prev, err := recs.ownRecord(tr, want.ID)
	if err != nil {
		t.Fatal(err)
	}
	next, _, _, err := standingRecord(prev, want, tr, now)
	if err != nil {
		t.Fatal(err)
	}
	_, b, err := recs.signOwn(ownWrite{Me: me, Trust: tr, Now: now, Server: serverRec{Known: true}, KeepLocal: true}, next)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// wider is the direct room with one more login of this instance.
func (f rvFx) wider() rooms.StandingRoom {
	r := f.direct()
	r.Members = append(slices.Clone(r.Members), userP(f.me.ID(), "op2@x"))
	return r
}

func diffsOf(t *testing.T, in RecordsInput) []RecordDiff {
	t.Helper()
	d, err := RecordsDiff(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestRecordsDiffNone(t *testing.T) {
	f := newRvFx(t)
	if d := diffsOf(t, f.input(rcT0)); len(d) != 0 {
		t.Fatalf("empty: %+v", d)
	}
	b := signIn(t, f.recs, f.me, f.me.ID(), f.direct(), rcT0)
	id := f.direct().ID
	f.src[id] = b
	if d := diffsOf(t, f.input(rcAt(time.Minute))); len(d) != 0 {
		t.Fatalf("the same record: %+v", d)
	}
	// A local record ahead of the server is the repair's, not a difference.
	signIn(t, f.recs, f.me, f.me.ID(), f.wider(), rcAt(time.Minute))
	if d := diffsOf(t, f.input(rcAt(2*time.Minute))); len(d) != 0 {
		t.Fatalf("local ahead: %+v", d)
	}
}

func TestRecordsDiffServerAhead(t *testing.T) {
	f := newRvFx(t)
	signIn(t, f.recs, f.me, f.me.ID(), f.direct(), rcT0)
	signIn(t, f.srv, f.me, f.me.ID(), f.direct(), rcT0)
	f.src[f.direct().ID] = signIn(t, f.srv, f.me, f.me.ID(), f.wider(), rcAt(time.Hour))
	d := diffsOf(t, f.input(rcAt(2*time.Hour)))
	if len(d) != 1 || d[0].Why != DiffServerAhead || d[0].Local != 1 || d[0].Server != 2 || !d[0].HasLocal || d[0].Refused != "" {
		t.Fatalf("diff %+v", d)
	}
	if want := []string{"login " + f.me.ID() + "/op2@x"}; !slices.Equal(d[0].Adds, want) || len(d[0].Removes) != 0 {
		t.Fatalf("adds %v removes %v", d[0].Adds, d[0].Removes)
	}
}

func TestRecordsDiffSameRevOtherContent(t *testing.T) {
	f := newRvFx(t)
	signIn(t, f.recs, f.me, f.me.ID(), f.wider(), rcT0)
	f.src[f.direct().ID] = signIn(t, f.srv, f.me, f.me.ID(), f.direct(), rcT0)
	d := diffsOf(t, f.input(rcAt(time.Hour)))
	if len(d) != 1 || d[0].Why != DiffSameRev || d[0].Local != 1 || d[0].Server != 1 {
		t.Fatalf("diff %+v", d)
	}
	if want := []string{"login " + f.me.ID() + "/op2@x"}; !slices.Equal(d[0].Removes, want) || len(d[0].Adds) != 0 {
		t.Fatalf("adds %v removes %v", d[0].Adds, d[0].Removes)
	}
}

func TestRecordsDiffServerOnlyAndAccept(t *testing.T) {
	f := newRvFx(t)
	id := f.direct().ID
	f.src[id] = signIn(t, f.srv, f.me, f.me.ID(), f.direct(), rcT0)
	// A record of another owner is never listed.
	f.src[ids.Room(f.peer.ID(), "x")] = f.src[id]
	in := f.input(rcAt(time.Hour))
	d := diffsOf(t, in)
	if len(d) != 1 || d[0].ID != id || d[0].Why != DiffServerOnly || d[0].HasLocal || d[0].Server != 1 || len(d[0].Adds) != 3 {
		t.Fatalf("diff %+v", d)
	}
	// A live room with no local file: accept wants --force (S7).
	res, err := AcceptServer(in, d)
	if err != nil || len(res) != 1 || !errors.Is(res[0].Err, errServerOnlyLive) {
		t.Fatalf("accept without force: %+v %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(f.dir, "own", id+".json")); err == nil {
		t.Fatal("a refused accept wrote the local file")
	}
	in.Force = true
	res, err = AcceptServer(in, d)
	if err != nil || len(res) != 1 || res[0].Err != nil || res[0].Rev != 1 || res[0].Note == "" {
		t.Fatalf("accept: %+v %v", res, err)
	}
	got, _ := os.ReadFile(filepath.Join(f.dir, "own", id+".json"))
	if !bytes.Equal(got, f.src[id]) {
		t.Fatal("the local file is not the server's record")
	}
	if d := diffsOf(t, in); len(d) != 0 {
		t.Fatalf("after accept: %+v", d)
	}
}

func TestRecordsAcceptServerAhead(t *testing.T) {
	f := newRvFx(t)
	id := f.direct().ID
	signIn(t, f.recs, f.me, f.me.ID(), f.direct(), rcT0)
	signIn(t, f.srv, f.me, f.me.ID(), f.direct(), rcT0)
	f.src[id] = signIn(t, f.srv, f.me, f.me.ID(), f.wider(), rcAt(time.Hour))
	in := f.input(rcAt(2 * time.Hour))
	res, err := AcceptServer(in, diffsOf(t, in))
	if err != nil || len(res) != 1 || res[0].Err != nil {
		t.Fatalf("accept: %+v %v", res, err)
	}
	r, err := f.recs.ownRecord(f.trust(), id)
	if err != nil || r == nil || r.Rev != 2 || !r.PartyOpen(userP(f.me.ID(), "op2@x")) {
		t.Fatalf("local after accept: %+v %v", r, err)
	}
	if d := diffsOf(t, in); len(d) != 0 {
		t.Fatalf("after accept: %+v", d)
	}
}

func TestRecordsKeepLocal(t *testing.T) {
	f := newRvFx(t)
	id := f.direct().ID
	signIn(t, f.recs, f.me, f.me.ID(), f.direct(), rcT0)
	signIn(t, f.srv, f.me, f.me.ID(), f.direct(), rcT0)
	signIn(t, f.srv, f.me, f.me.ID(), f.wider(), rcAt(time.Hour))
	f.src[id] = signIn(t, f.srv, f.me, f.me.ID(), f.direct(), rcAt(2*time.Hour))
	now := rcAt(3 * time.Hour)
	in := f.input(now)
	d := diffsOf(t, in)
	if len(d) != 1 || d[0].Server != 3 {
		t.Fatalf("diff %+v", d)
	}
	res, err := KeepLocal(in, d)
	if err != nil || len(res) != 1 || res[0].Err != nil || res[0].Rev != 4 {
		t.Fatalf("keep-local: %+v %v", res, err)
	}
	b, err := os.ReadFile(filepath.Join(f.dir, "own", id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	srvRec, _ := identity.ParseRecord(f.src[id])
	// A reader whose floor is the server's record takes it.
	r, err := identity.VerifyRoom(b, f.trust(), identity.VerifyCheck{Now: now, Floor: srvRec})
	if err != nil || r.Rev != 4 || r.PartyOpen(userP(f.me.ID(), "op2@x")) {
		t.Fatalf("the kept record: %+v %v", r, err)
	}
	// The repair's comparison: the server is not ahead, so it puts it.
	if err := aheadOf(serverRec{Known: true, Rev: srvRec.Rev, Digest: srvRec.DigestHex()}, r); err != nil {
		t.Fatal(err)
	}
	if d := diffsOf(t, in); len(d) != 0 {
		t.Fatalf("after keep-local: %+v", d)
	}
}

// A server tombstone has a later cut: keep-local raises the local cut to
// it, so a reader whose floor is the tombstone takes the reopened room.
func TestRecordsKeepLocalOverTombstone(t *testing.T) {
	f := newRvFx(t)
	id := f.direct().ID
	signIn(t, f.recs, f.me, f.me.ID(), f.direct(), rcT0)
	signIn(t, f.srv, f.me, f.me.ID(), f.direct(), rcT0)
	tr := identity.Trust{Self: f.me.ID(), SelfKey: f.me.PublicKey()}
	_, tomb, err := f.srv.deleteOwn(ownWrite{Me: f.me, Trust: tr, Now: rcAt(time.Hour), Server: serverRec{Known: true}}, id)
	if err != nil {
		t.Fatal(err)
	}
	f.src[id] = tomb
	now := rcAt(2 * time.Hour)
	in := f.input(now)
	d := diffsOf(t, in)
	if len(d) != 1 || !d[0].ServerDeleted || d[0].LocalDeleted {
		t.Fatalf("diff %+v", d)
	}
	res, err := KeepLocal(in, d)
	if err != nil || res[0].Err != nil {
		t.Fatalf("keep-local: %+v %v", res, err)
	}
	b, _ := os.ReadFile(filepath.Join(f.dir, "own", id+".json"))
	floor, _ := identity.ParseRecord(tomb)
	r, err := identity.VerifyRoom(b, f.trust(), identity.VerifyCheck{Now: now, Floor: floor})
	if err != nil || r.Deleted || !r.Cut.Equal(floor.Cut) || !r.PartyOpen(agentP(f.me.ID(), "dev")) {
		t.Fatalf("the kept record: %+v %v", r, err)
	}
}

// A server record of an own id signed with a key that is not this
// instance's is shown and refused.
func TestRecordsAcceptRefusesForeignSignature(t *testing.T) {
	f := newRvFx(t)
	id := f.direct().ID
	signIn(t, f.recs, f.me, f.me.ID(), f.direct(), rcT0)
	// The server's rev 2 carries the signature of the peer's own record.
	signIn(t, f.srv, f.me, f.me.ID(), f.direct(), rcT0)
	mine, err := identity.ParseRecord(signIn(t, f.srv, f.me, f.me.ID(), f.wider(), rcAt(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	peerRecs, err := openRoomRecords(filepath.Join(t.TempDir(), "peer"))
	if err != nil {
		t.Fatal(err)
	}
	slot := ids.DirectSlot("dev", "op@x")
	theirs, err := identity.ParseRecord(signIn(t, peerRecs, f.peer, f.peer.ID(),
		rooms.StandingRoom{ID: ids.Room(f.peer.ID(), slot), Slot: slot, Members: []ids.Party{agentP(f.peer.ID(), "dev")}}, rcT0))
	if err != nil {
		t.Fatal(err)
	}
	mine.Sig = theirs.Sig
	f.src[id] = mine.Marshal()
	in := f.input(rcAt(2 * time.Hour))
	d := diffsOf(t, in)
	if len(d) != 1 || !strings.Contains(d[0].Refused, "does not verify") {
		t.Fatalf("diff %+v", d)
	}
	before, _ := os.ReadFile(filepath.Join(f.dir, "own", id+".json"))
	res, err := AcceptServer(in, d)
	if err != nil || len(res) != 1 || res[0].Err == nil {
		t.Fatalf("accept: %+v %v", res, err)
	}
	after, _ := os.ReadFile(filepath.Join(f.dir, "own", id+".json"))
	if !bytes.Equal(before, after) {
		t.Fatal("a refused accept changed the local file")
	}
}

// keep-local of an id the server holds with no local file deletes it, with
// --force only: a tombstone above the server's verified rev, cut now, so
// the server's old rows never come back (S7, gate C S1).
func TestRecordsKeepLocalServerOnlyDeletes(t *testing.T) {
	f := newRvFx(t)
	id := f.direct().ID
	signIn(t, f.srv, f.me, f.me.ID(), f.direct(), rcT0)
	f.src[id] = signIn(t, f.srv, f.me, f.me.ID(), f.wider(), rcAt(time.Hour))
	now := rcAt(2 * time.Hour)
	in := f.input(now)
	// Without --force nothing is written: keeping "no record" deletes it.
	res, err := KeepLocal(in, diffsOf(t, in))
	if err != nil || len(res) != 1 || !errors.Is(res[0].Err, errServerOnlyDelete) {
		t.Fatalf("keep-local without force: %+v %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(f.dir, "own", id+".json")); err == nil {
		t.Fatal("a refused keep-local wrote the local file")
	}
	in.Force = true
	res, err = KeepLocal(in, diffsOf(t, in))
	if err != nil || len(res) != 1 || res[0].Err != nil || res[0].Rev != 3 {
		t.Fatalf("keep-local: %+v %v", res, err)
	}
	r, err := f.recs.ownRecord(f.trust(), id)
	if err != nil || r == nil || !r.Deleted || r.Rev != 3 || !r.Cut.Equal(signedNow(now)) {
		t.Fatalf("local after keep-local: %+v %v", r, err)
	}
	floor, _ := identity.ParseRecord(f.src[id])
	b, _ := os.ReadFile(filepath.Join(f.dir, "own", id+".json"))
	if _, err := identity.VerifyRoom(b, f.trust(), identity.VerifyCheck{Now: now, Floor: floor}); err != nil {
		t.Fatalf("a reader with the server's record as floor: %v", err)
	}
}

// listedRecordSource is fakeRecordSource with the list's revs replaced: a
// server whose list and records disagree.
type listedRecordSource struct {
	fakeRecordSource
	rev map[string]uint64
}

func (l listedRecordSource) List(ctx context.Context, self string) (map[string]ServerTriple, error) {
	out, _ := l.fakeRecordSource.List(ctx, self)
	for id, r := range l.rev {
		out[id] = ServerTriple{Rev: r, Digest: "00"}
	}
	return out, nil
}

// B1, first attack: a hostile server serves an own id at the rev bound with
// a signature this instance never made. keep-local must not sign above
// that number (it would close the id for good): it signs at the local rev
// plus one and says why.
func TestRecordsKeepLocalIgnoresUnsignedRev(t *testing.T) {
	f := newRvFx(t)
	id := f.direct().ID
	signIn(t, f.recs, f.me, f.me.ID(), f.direct(), rcT0)
	signIn(t, f.srv, f.me, f.me.ID(), f.direct(), rcT0)
	forged, err := identity.ParseRecord(signIn(t, f.srv, f.me, f.me.ID(), f.wider(), rcAt(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	forged.Rev = identity.MaxRev - 1
	forged.Sig = bytes.Repeat([]byte{7}, 64)
	f.src[id] = forged.Marshal()
	now := rcAt(2 * time.Hour)
	in := f.input(now)
	d := diffsOf(t, in)
	if len(d) != 1 || d[0].Server != identity.MaxRev-1 || !strings.Contains(d[0].Refused, "does not verify") {
		t.Fatalf("diff %+v", d)
	}
	res, err := AcceptServer(in, d)
	if err != nil || res[0].Err == nil {
		t.Fatalf("accept of a forged record: %+v %v", res, err)
	}
	res, err = KeepLocal(in, d)
	if err != nil || len(res) != 1 || res[0].Err != nil || res[0].Rev != 2 || !strings.Contains(res[0].Note, "is not used") {
		t.Fatalf("keep-local: %+v %v", res, err)
	}
	// The id still has room to change.
	r, err := f.recs.ownRecord(f.trust(), id)
	if err != nil || r == nil || r.Rev != 2 || r.PartyOpen(userP(f.me.ID(), "op2@x")) {
		t.Fatalf("local after keep-local: %+v %v", r, err)
	}
	signIn(t, f.recs, f.me, f.me.ID(), f.wider(), rcAt(3*time.Hour))
}

// B1, second attack: the list says rev 10 and the server serves a genuine
// older record of this instance (rev 1, the same cut) while the local file
// is at rev 3. Accept must not roll the local truth back, and keep-local
// signs above the local rev, not the older one.
func TestRecordsAcceptRefusesOlderGenuine(t *testing.T) {
	f := newRvFx(t)
	id := f.direct().ID
	old := signIn(t, f.recs, f.me, f.me.ID(), f.direct(), rcT0)
	signIn(t, f.recs, f.me, f.me.ID(), f.wider(), rcAt(time.Minute))
	signIn(t, f.recs, f.me, f.me.ID(), f.direct(), rcAt(2*time.Minute))
	src := listedRecordSource{fakeRecordSource{id: old}, map[string]uint64{id: 10}}
	in := f.input(rcAt(time.Hour))
	in.Source = src
	d := diffsOf(t, in)
	if len(d) != 1 || d[0].Why != DiffServerAhead || d[0].Server != 1 || d[0].Local != 3 || !strings.Contains(d[0].Refused, "below the floor") {
		t.Fatalf("diff %+v", d)
	}
	before, _ := os.ReadFile(filepath.Join(f.dir, "own", id+".json"))
	res, err := AcceptServer(in, d)
	if err != nil || len(res) != 1 || res[0].Err == nil {
		t.Fatalf("accept of an older record: %+v %v", res, err)
	}
	after, _ := os.ReadFile(filepath.Join(f.dir, "own", id+".json"))
	if !bytes.Equal(before, after) {
		t.Fatal("a refused accept changed the local file")
	}
	res, err = KeepLocal(in, d)
	if err != nil || res[0].Err != nil || res[0].Rev != 4 {
		t.Fatalf("keep-local: %+v %v", res, err)
	}
}

// B1 at the broker: a first record of an id the server holds is signed
// above the server's rev only when this instance signed that rev; a forged
// record at the rev bound, or a bare list number, refuses the write.
func TestFirstRecordNeedsSignedServerRev(t *testing.T) {
	f := newRvFx(t)
	id := f.direct().ID
	genuine := signIn(t, f.srv, f.me, f.me.ID(), f.direct(), rcT0)
	forged, _ := identity.ParseRecord(genuine)
	forged.Rev = identity.MaxRev - 1
	forged.Sig = bytes.Repeat([]byte{7}, 64)
	tr := f.trust()
	if s := ownSigned(tr, id, forged.Marshal()); !s.Known || s.Signed || s.Rev != identity.MaxRev-1 {
		t.Fatalf("forged: %+v", s)
	}
	if s := ownSigned(tr, ids.Room(f.me.ID(), "other"), genuine); s.Signed {
		t.Fatalf("another id's record: %+v", s)
	}
	next, _, _, _ := standingRecord(nil, f.direct(), tr, rcAt(time.Hour))
	w := f.write(rcAt(time.Hour))
	for _, srv := range []serverRec{ownSigned(tr, id, forged.Marshal()), {Known: true, Rev: 5}} {
		w.Server = srv
		if _, _, err := f.recs.signOwn(w, next); !errors.Is(err, errServerUnsigned) {
			t.Fatalf("server %+v: %v", srv, err)
		}
	}
	w.Server = ownSigned(tr, id, genuine)
	r, _, err := f.recs.signOwn(w, next)
	if err != nil || r.Rev != 2 {
		t.Fatalf("over a signed rev: %+v %v", r, err)
	}
}

// Gate C S1, hostile server: it lists own ids with records this instance
// never signed. keep-local writes nothing for them, so own/ does not fill.
func TestRecordsKeepLocalServerOnlyUnsignedWritesNothing(t *testing.T) {
	f := newRvFx(t)
	genuine, err := identity.ParseRecord(signIn(t, f.srv, f.me, f.me.ID(), f.direct(), rcT0))
	if err != nil {
		t.Fatal(err)
	}
	for i := range 40 {
		forged := *genuine
		forged.ID = ids.Room(f.me.ID(), fmt.Sprintf("forged%02d", i))
		forged.Sig = bytes.Repeat([]byte{7}, 64)
		f.src[forged.ID] = forged.Marshal()
	}
	in := f.input(rcAt(time.Hour))
	in.Force = true
	d := diffsOf(t, in)
	if len(d) != 40 {
		t.Fatalf("diffs %d", len(d))
	}
	if p := d[0].Plan(true, true); !strings.HasPrefix(p, "nothing") {
		t.Fatalf("plan %q", p)
	}
	res, err := KeepLocal(in, d)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res {
		if !errors.Is(r.Err, errServerOnlyUnsigned) {
			t.Fatalf("%+v", r)
		}
	}
	if n, err := f.recs.countFiles(); err != nil || n != 0 {
		t.Fatalf("own/ holds %d files: %v", n, err)
	}
}

// Gate C S1: keep-local deletes at most keepLocalDeletesPerRun rooms in
// one run, and none once keepLocalDeletesPerDay tombstones are recent.
func TestRecordsKeepLocalDeleteBounds(t *testing.T) {
	f := newRvFx(t)
	base := f.direct()
	for i := range keepLocalDeletesPerRun + 4 {
		r := base
		r.Slot = ids.NamedSlot(fmt.Sprintf("room%02d", i))
		r.ID = ids.Room(f.me.ID(), r.Slot)
		f.src[r.ID] = signIn(t, f.srv, f.me, f.me.ID(), r, rcT0)
	}
	in := f.input(rcAt(time.Hour))
	in.Force = true
	res, err := KeepLocal(in, diffsOf(t, in))
	if err != nil {
		t.Fatal(err)
	}
	done, refused := 0, 0
	for _, r := range res {
		switch {
		case r.Err == nil:
			done++
		case strings.Contains(r.Err.Error(), "not deleted: at most"):
			refused++
		default:
			t.Fatalf("%+v", r)
		}
	}
	if done != keepLocalDeletesPerRun || refused != 4 {
		t.Fatalf("done %d refused %d", done, refused)
	}
	// The day's bound counts the tombstones already signed.
	tr := f.trust()
	for i := range keepLocalDeletesPerDay {
		id := ids.Room(f.me.ID(), fmt.Sprintf("gone%02d", i))
		if _, _, err := f.recs.signOwn(ownWrite{Me: f.me, Trust: tr, Now: rcAt(time.Hour), Server: serverRec{Known: true}},
			identity.NewTombstone(id, 1, signedNow(rcAt(time.Hour)), f.me.PublicKey())); err != nil {
			t.Fatal(err)
		}
	}
	res, err = KeepLocal(in, diffsOf(t, in))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res {
		if r.Err == nil || !strings.Contains(r.Err.Error(), "in 24 hours") {
			t.Fatalf("over the day's bound: %+v", r)
		}
	}
}
