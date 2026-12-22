package broker

import (
	"bytes"
	"context"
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
	// keep-local has nothing to keep.
	res, err := KeepLocal(in, d)
	if err != nil || len(res) != 1 || res[0].Err == nil || !strings.Contains(res[0].Err.Error(), "no local record") {
		t.Fatalf("keep-local of a server-only id: %+v %v", res, err)
	}
	res, err = AcceptServer(in, d)
	if err != nil || len(res) != 1 || res[0].Err != nil || res[0].Rev != 1 {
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
