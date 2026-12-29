package broker

import (
	"crypto/ed25519"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
)

// vfx is the verify fixture: this instance O owns the room and reads it;
// P is pinned here; Z is not.
type vfx struct {
	o, p, z *identity.Identity
	id      string
}

func newVfx(t *testing.T) vfx {
	o, _, _ := rcIdentity(t)
	p, _, _ := rcIdentity(t)
	z, _, _ := rcIdentity(t)
	return vfx{o: o, p: p, z: z, id: ids.Room(o.ID(), ids.NamedSlot("team"))}
}

func (f vfx) trust() identity.Trust {
	return identity.Trust{Self: f.o.ID(), SelfKey: f.o.PublicKey(), Pins: map[string]ed25519.PublicKey{f.p.ID(): f.p.PublicKey()}}
}

func (f vfx) ownEntry() identity.Member {
	return identity.Member{
		Instance: f.o.ID(), Span: identity.Span{Since: rcT0},
		Keys:   []identity.KeySpan{keySpan(f.o.PublicKey(), rcT0, time.Time{})},
		Agents: []identity.PartySpan{party("dev", rcT0, time.Time{})},
		People: []identity.PartySpan{party("con@x", rcT0, time.Time{}), party("op@x", rcT0, time.Time{})},
	}
}

func (f vfx) entry(m *identity.Identity, key ed25519.PublicKey, agent, login string) identity.Member {
	e := identity.Member{
		Instance: m.ID(), Span: identity.Span{Since: rcT0},
		Keys:   []identity.KeySpan{keySpan(key, rcT0, time.Time{})},
		Agents: []identity.PartySpan{party(agent, rcT0, time.Time{})},
	}
	if login != "" {
		e.People = []identity.PartySpan{party(login, rcT0, time.Time{})}
	}
	return e
}

// shared is the room with O, P and Z, each with its own key.
func (f vfx) shared(t *testing.T) *identity.Record {
	r := identity.Record{ID: f.id, Rev: 1, Time: rcAt(time.Hour), Cut: rcT0, Members: sortMembers([]identity.Member{
		f.ownEntry(), f.entry(f.p, f.p.PublicKey(), "rev", "boss@p"), f.entry(f.z, f.z.PublicKey(), "za", ""),
	})}
	return signVerified(t, f.o, r, f.trust(), rcAt(time.Hour))
}

// alone is the room with O only.
func (f vfx) alone(t *testing.T) *identity.Record {
	r := identity.Record{ID: f.id, Rev: 1, Time: rcAt(time.Hour), Cut: rcT0, Members: []identity.Member{f.ownEntry()}}
	return signVerified(t, f.o, r, f.trust(), rcAt(time.Hour))
}

func wantClass(t *testing.T, name string, v msgVerdict, class identity.Class) {
	t.Helper()
	if v.Class != class {
		t.Errorf("%s: class %v (%s), want %v", name, v.Class, v.Why, class)
	}
	if v.forAgents() != (class == identity.ClassCurrent && !v.Imported) {
		t.Errorf("%s: forAgents %v for class %v", name, v.forAgents(), class)
	}
	if v.shown() != (class != identity.ClassDropped) || v.unverifiedMark() != (class == identity.ClassUnverified) {
		t.Errorf("%s: shown %v, mark %v for class %v", name, v.shown(), v.unverifiedMark(), class)
	}
}

func TestVerifyMessageCurrentAndTier(t *testing.T) {
	f := newVfx(t)
	rec := f.shared(t)
	at := rcAt(30 * time.Minute)
	o, p := f.o.ID(), f.p.ID()

	v := verifyMsg(rec, f.trust(), signedRow(t, f.o, f.id, agentP(o, "dev"), msgstore.KindMsg, "", at, agentP(p, "rev")))
	wantClass(t, "own agent", v, identity.ClassCurrent)

	// An own row keeps its signed tier: the contact fence reads it.
	v = verifyMsg(rec, f.trust(), signedRow(t, f.o, f.id, userP(o, "op@x"), msgstore.KindMsg, rooms.TierOperator, at))
	wantClass(t, "own operator", v, identity.ClassCurrent)
	if v.Tier != rooms.TierOperator || v.From != userP(o, "op@x") {
		t.Errorf("own operator: tier %q from %v", v.Tier, v.From)
	}
	v = verifyMsg(rec, f.trust(), signedRow(t, f.o, f.id, userP(o, "con@x"), msgstore.KindMsg, rooms.TierContact, at))
	if v.Class != identity.ClassCurrent || v.Tier != rooms.TierContact {
		t.Errorf("own contact: %+v", v)
	}

	// Another instance's tier is ignored, whatever it signed.
	v = verifyMsg(rec, f.trust(), signedRow(t, f.p, f.id, userP(p, "boss@p"), msgstore.KindMsg, rooms.TierOperator, at))
	wantClass(t, "pinned person", v, identity.ClassCurrent)
	if v.Tier != "" {
		t.Errorf("another instance's tier was kept: %q", v.Tier)
	}
	v = verifyMsg(rec, f.trust(), signedRow(t, f.p, f.id, agentP(p, "rev"), msgstore.KindMsg, "", at))
	wantClass(t, "pinned agent", v, identity.ClassCurrent)
}

// Rows of a key the reader never pinned are unverified: shown with a
// mark, never to an agent, never with a tier.
func TestVerifyMessageUnverified(t *testing.T) {
	f := newVfx(t)
	at := rcAt(30 * time.Minute)
	z := f.z.ID()

	v := verifyMsg(f.shared(t), f.trust(), signedRow(t, f.z, f.id, userP(z, "x@z"), msgstore.KindMsg, rooms.TierOperator, at))
	if v.Class != identity.ClassDropped {
		t.Errorf("a login with no span: %v", v.Class)
	}
	v = verifyMsg(f.shared(t), f.trust(), signedRow(t, f.z, f.id, agentP(z, "za"), msgstore.KindMsg, rooms.TierOperator, at))
	wantClass(t, "unpinned instance", v, identity.ClassUnverified)
	if v.Tier != "" {
		t.Errorf("unverified row kept its tier %q", v.Tier)
	}

	// A hostile owner lists Z with a key it chose and forges Z's operator.
	// The reader here is P, which pins the owner and not Z.
	forger, _, _ := rcIdentity(t) // stands in for the owner's chosen key
	r := identity.Record{ID: f.id, Rev: 1, Time: rcAt(time.Hour), Cut: rcT0, Members: sortMembers([]identity.Member{
		f.ownEntry(), f.entry(f.p, f.p.PublicKey(), "rev", ""), f.entry(f.z, forger.PublicKey(), "za", "boss@z"),
	})}
	pTrust := identity.Trust{Self: f.p.ID(), SelfKey: f.p.PublicKey(), Pins: map[string]ed25519.PublicKey{f.o.ID(): f.o.PublicKey()}}
	rec := signVerified(t, f.o, r, pTrust, rcAt(time.Hour))
	row := signedRow(t, forger, f.id, userP(z, "boss@z"), msgstore.KindMsg, rooms.TierOperator, at)
	v = verifyMsg(rec, pTrust, row)
	wantClass(t, "owner-chosen key", v, identity.ClassUnverified)
	if v.Tier != "" {
		t.Errorf("a forged operator kept its tier")
	}

	// The same owner cannot give the reader's own entry another key, nor a
	// pinned instance's: the record is refused.
	bad := cloneRecord(&r)
	for i := range bad.Members {
		if bad.Members[i].Instance == f.p.ID() {
			bad.Members[i].Keys[0].Key = forger.PublicKey()
		}
	}
	b, err := f.o.SignRoom(bad)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := identity.VerifyRoom(b, pTrust, identity.VerifyCheck{Now: rcAt(time.Hour), Reader: true}); identity.RecordRule(err) != 6 {
		t.Errorf("the reader's own entry with another key: %v", err)
	}

	// A closed key span the owner adds to a pinned Z is unverified unless
	// the reader once pinned that key.
	zTrust := pTrust
	zTrust.Pins = map[string]ed25519.PublicKey{f.o.ID(): f.o.PublicKey(), z: f.z.PublicKey()}
	ze := f.entry(f.z, f.z.PublicKey(), "za", "")
	ze.Keys = []identity.KeySpan{keySpan(forger.PublicKey(), rcT0, rcAt(40*time.Minute)), keySpan(f.z.PublicKey(), rcAt(40*time.Minute), time.Time{})}
	r2 := identity.Record{ID: f.id, Rev: 1, Time: rcAt(time.Hour), Cut: rcT0, Members: sortMembers([]identity.Member{
		f.ownEntry(), f.entry(f.p, f.p.PublicKey(), "rev", ""), ze,
	})}
	rec2 := signVerified(t, f.o, r2, zTrust, rcAt(time.Hour))
	old := signedRow(t, forger, f.id, agentP(z, "za"), msgstore.KindMsg, "", at)
	wantClass(t, "closed key never pinned", verifyMsg(rec2, zTrust, old), identity.ClassUnverified)
	hist, err := identity.PinHistory{}.Observe(rcT0, []identity.Pin{{ID: z, Key: forger.PublicKey()}})
	if err != nil {
		t.Fatal(err)
	}
	zTrust.PinHistory = hist
	wantClass(t, "closed key in pin history", verifyMsg(rec2, zTrust, old), identity.ClassPast)
}

func mustMessageID(t *testing.T, inst string) string {
	t.Helper()
	id, err := ids.NewMessage(inst)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// A retired own key's rows are past, whatever tier they
// signed; a forgotten one's are dropped, and the record still verifies.
func TestVerifyMessagePastAndForgotten(t *testing.T) {
	old, dir, inst := rcIdentity(t)
	cur := rotated(t, dir, inst)
	u := cur.ID()
	id := ids.Room(u, ids.DirectSlot("dev", "op@x"))
	rot := rcAt(20 * time.Minute)
	r := identity.Record{ID: id, Rev: 2, Time: rcAt(time.Hour), Cut: rcT0, Members: []identity.Member{{
		Instance: u, Span: identity.Span{Since: rcT0},
		Keys:   []identity.KeySpan{keySpan(old.PublicKey(), rcT0, rot), keySpan(cur.PublicKey(), rot, time.Time{})},
		Agents: []identity.PartySpan{party("dev", rcT0, time.Time{})},
		People: []identity.PartySpan{party("op@x", rcT0, time.Time{})},
	}}}
	retired, err := identity.RetiredKeys{}.Add(old.PublicKey(), rcT0, rot, false)
	if err != nil {
		t.Fatal(err)
	}
	trust := identity.Trust{Self: u, SelfKey: cur.PublicKey(), Retired: retired}
	rec := signVerified(t, cur, r, trust, rcAt(time.Hour))

	opRow := signedRow(t, old, id, userP(u, "op@x"), msgstore.KindMsg, rooms.TierOperator, rcAt(10*time.Minute))
	v := verifyMsg(rec, trust, opRow)
	wantClass(t, "operator row of a retired key", v, identity.ClassPast)
	if v.Tier != "" || v.forAgents() {
		t.Errorf("a past row carries tier %q (for agents %v)", v.Tier, v.forAgents())
	}
	if cv := verifyMsg(rec, trust, signedRow(t, cur, id, userP(u, "op@x"), msgstore.KindMsg, rooms.TierOperator, rcAt(30*time.Minute))); cv.Class != identity.ClassCurrent || cv.Tier != rooms.TierOperator {
		t.Errorf("a current operator row: %+v", cv)
	}
	// Signed by the retired key but dated after its span: dropped.
	late := signedRow(t, old, id, userP(u, "op@x"), msgstore.KindMsg, rooms.TierOperator, rcAt(30*time.Minute))
	wantClass(t, "retired key after its span", verifyMsg(rec, trust, late), identity.ClassDropped)
	wantClass(t, "current key", verifyMsg(rec, trust, signedRow(t, cur, id, agentP(u, "dev"), msgstore.KindMsg, "", rcAt(30*time.Minute))), identity.ClassCurrent)

	// rotate --forget: the record still verifies, the rows drop.
	forgot, _ := retired.Forget(old.PublicKey())
	ft := trust
	ft.Retired = forgot
	b, _ := cur.SignRoom(r)
	rec2, err := identity.VerifyRoom(b, ft, identity.VerifyCheck{Now: rcAt(time.Hour)})
	if err != nil {
		t.Fatalf("a record with a forgotten key's span: %v", err)
	}
	wantClass(t, "forgotten key", verifyMsg(rec2, ft, opRow), identity.ClassDropped)

	// An own closed key in neither list refuses the record.
	nt := trust
	nt.Retired = identity.RetiredKeys{}
	if _, err := identity.VerifyRoom(b, nt, identity.VerifyCheck{Now: rcAt(time.Hour)}); identity.RecordRule(err) != 6 {
		t.Errorf("an own closed key never retired: %v", err)
	}
}

// Another instance's key in pin history but not its pin now, and a closed
// span of a trusted key, are past.
func TestVerifyMessagePastOfOthers(t *testing.T) {
	f := newVfx(t)
	at := rcAt(30 * time.Minute)
	p := f.p.ID()
	newP, _, _ := rcIdentity(t)
	pe := f.entry(f.p, f.p.PublicKey(), "rev", "")
	pe.Keys = []identity.KeySpan{keySpan(f.p.PublicKey(), rcT0, rcAt(40*time.Minute)), keySpan(newP.PublicKey(), rcAt(40*time.Minute), time.Time{})}
	trust := f.trust()
	trust.Pins = map[string]ed25519.PublicKey{p: newP.PublicKey()}
	hist, _ := identity.PinHistory{}.Observe(rcT0, []identity.Pin{{ID: p, Key: f.p.PublicKey()}})
	hist, _ = hist.Observe(rcAt(40*time.Minute), []identity.Pin{{ID: p, Key: newP.PublicKey()}})
	trust.PinHistory = hist
	r := identity.Record{ID: f.id, Rev: 1, Time: rcAt(time.Hour), Cut: rcT0, Members: sortMembers([]identity.Member{f.ownEntry(), pe})}
	rec := signVerified(t, f.o, r, trust, rcAt(time.Hour))
	v := verifyMsg(rec, trust, signedRow(t, f.p, f.id, agentP(p, "rev"), msgstore.KindMsg, "", at))
	wantClass(t, "pin-history key", v, identity.ClassPast)

	// P left the room: its whole entry is closed; its earlier rows are past.
	pe2 := f.entry(f.p, f.p.PublicKey(), "rev", "")
	end := rcAt(40 * time.Minute)
	pe2.Until, pe2.Keys[0].Until, pe2.Agents[0].Until = end, end, end
	r2 := identity.Record{ID: f.id, Rev: 1, Time: rcAt(time.Hour), Cut: rcT0, Members: sortMembers([]identity.Member{f.ownEntry(), pe2})}
	rec2 := signVerified(t, f.o, r2, f.trust(), rcAt(time.Hour))
	wantClass(t, "closed span of a pinned key", verifyMsg(rec2, f.trust(), signedRow(t, f.p, f.id, agentP(p, "rev"), msgstore.KindMsg, "", at)), identity.ClassPast)
	wantClass(t, "after the span closed", verifyMsg(rec2, f.trust(), signedRow(t, f.p, f.id, agentP(p, "rev"), msgstore.KindMsg, "", rcAt(50*time.Minute))), identity.ClassDropped)
}

func TestVerifyMessageDropped(t *testing.T) {
	f := newVfx(t)
	rec := f.shared(t)
	at := rcAt(30 * time.Minute)
	o, p := f.o.ID(), f.p.ID()
	good := func() msgstore.Message {
		return signedRow(t, f.o, f.id, agentP(o, "dev"), msgstore.KindMsg, "", at, agentP(p, "rev"))
	}
	resign := func(m msgstore.Message, by *identity.Identity) msgstore.Message {
		m.Sig = by.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text, Files: m.Files})
		return m
	}
	file := msgstore.File{Name: "a.pdf", Size: 3, SHA256: strings.Repeat("a", 64)}
	cases := map[string]func(m msgstore.Message) msgstore.Message{
		"tampered text":  func(m msgstore.Message) msgstore.Message { m.Text = "other"; return m },
		"another room":   func(m msgstore.Message) msgstore.Message { m.Room = ids.Room(o, "x"); return resign(m, f.o) },
		"unsigned":       func(m msgstore.Message) msgstore.Message { m.Sig = ""; return m },
		"before cut":     func(m msgstore.Message) msgstore.Message { m.Time = rcT0.Add(-time.Second); return resign(m, f.o) },
		"no sender span": func(m msgstore.Message) msgstore.Message { m.From = agentP(o, "ghost").String(); return resign(m, f.o) },
		"addressee not here": func(m msgstore.Message) msgstore.Message {
			m.To = []string{agentP(p, "ghost").String()}
			return resign(m, f.o)
		},
		"system addressee": func(m msgstore.Message) msgstore.Message { m.To = []string{systemP(o).String()}; return resign(m, f.o) },
		"id of another instance": func(m msgstore.Message) msgstore.Message {
			m.ID = mustMessageID(t, p)
			return resign(m, f.o)
		},
		"sender of another instance with this one's key": func(m msgstore.Message) msgstore.Message {
			m.ID, m.From = mustMessageID(t, p), agentP(p, "rev").String()
			return resign(m, f.o)
		},
		"own operator forged by another key": func(m msgstore.Message) msgstore.Message {
			m.From, m.Tier = userP(o, "op@x").String(), rooms.TierOperator
			return resign(m, f.p)
		},
		"unknown tier":  func(m msgstore.Message) msgstore.Message { m.Tier = "admin"; return resign(m, f.o) },
		"unknown kind":  func(m msgstore.Message) msgstore.Message { m.Kind = "note"; return resign(m, f.o) },
		"system as msg": func(m msgstore.Message) msgstore.Message { m.From = systemP(o).String(); return resign(m, f.o) },
		"a file added":  func(m msgstore.Message) msgstore.Message { m.Files = []msgstore.File{file}; return m },
		"a file's note taken off": func(m msgstore.Message) msgstore.Message {
			x := file
			x.NoPreview = true
			m.Files = []msgstore.File{x}
			m = resign(m, f.o)
			m.Files = []msgstore.File{file}
			return m
		},
		"a file with a path for a name": func(m msgstore.Message) msgstore.Message {
			x := file
			x.Name = "../a.pdf"
			m.Files = []msgstore.File{x}
			return resign(m, f.o)
		},
		"bad text": func(m msgstore.Message) msgstore.Message {
			m.Text = ""
			return resign(m, f.o)
		},
	}
	if v := verifyMsg(rec, f.trust(), good()); v.Class != identity.ClassCurrent {
		t.Fatalf("the good row: %+v", v)
	}
	withFile := good()
	withFile.Text, withFile.Files = "", []msgstore.File{file}
	if v := verifyMsg(rec, f.trust(), resign(withFile, f.o)); v.Class != identity.ClassCurrent {
		t.Fatalf("a row with a file and no text: %+v", v)
	}
	for name, mut := range cases {
		wantClass(t, name, verifyMsg(rec, f.trust(), mut(good())), identity.ClassDropped)
	}
	if v := verifyMsg(nil, f.trust(), good()); v.Class != identity.ClassDropped {
		t.Error("a row with no record")
	}
}

// A system row passes in an unshared room only, and only from the
// owner.
func TestVerifyMessageSystemRows(t *testing.T) {
	f := newVfx(t)
	at := rcAt(30 * time.Minute)
	o, p := f.o.ID(), f.p.ID()
	sys := signedRow(t, f.o, f.id, systemP(o), msgstore.KindSystem, "", at)
	v := verifyMsg(f.alone(t), f.trust(), sys)
	wantClass(t, "system row, unshared", v, identity.ClassCurrent)
	if !v.System {
		t.Error("not marked system")
	}
	wantClass(t, "system row, shared", verifyMsg(f.shared(t), f.trust(), sys), identity.ClassDropped)

	// From a member: P's system party, P with a closed entry so the room is
	// unshared now.
	pe := f.entry(f.p, f.p.PublicKey(), "rev", "")
	end := rcAt(10 * time.Minute)
	pe.Until, pe.Keys[0].Until, pe.Agents[0].Until = end, end, end
	r := identity.Record{ID: f.id, Rev: 1, Time: rcAt(time.Hour), Cut: rcT0, Members: sortMembers([]identity.Member{f.ownEntry(), pe})}
	rec := signVerified(t, f.o, r, f.trust(), rcAt(time.Hour))
	wantClass(t, "system row of the owner, member gone", verifyMsg(rec, f.trust(), sys), identity.ClassCurrent)
	wantClass(t, "system row of a member", verifyMsg(rec, f.trust(), signedRow(t, f.p, f.id, systemP(p), msgstore.KindSystem, "", rcAt(5*time.Minute))), identity.ClassDropped)
	// A system row with a tier is refused.
	wantClass(t, "system row with a tier", verifyMsg(f.alone(t), f.trust(), signedRow(t, f.o, f.id, systemP(o), msgstore.KindSystem, rooms.TierOperator, at)), identity.ClassDropped)
}

// Imported rows verify as past against the importer's record.
func TestVerifyMessageImported(t *testing.T) {
	old, dir, inst := rcIdentity(t)
	cur := rotated(t, dir, inst)
	u := cur.ID()
	id := ids.Room(u, ids.DirectSlot("dev", "op@x"))
	oldest := rcT0.Add(-48 * time.Hour)
	rot := rcT0
	r := identity.Record{ID: id, Rev: 1, Time: rcAt(time.Hour), Cut: oldest, Members: []identity.Member{{
		Instance: u, Span: identity.Span{Since: oldest},
		Keys:   []identity.KeySpan{keySpan(old.PublicKey(), oldest, rot), keySpan(cur.PublicKey(), rot, time.Time{})},
		Agents: []identity.PartySpan{party("dev", oldest, time.Time{})},
		People: []identity.PartySpan{party("op@x", oldest, time.Time{})},
	}}}
	retired, _ := identity.RetiredKeys{}.Add(old.PublicKey(), oldest, rot, false)
	trust := identity.Trust{Self: u, SelfKey: cur.PublicKey(), Retired: retired}
	rec := signVerified(t, cur, r, trust, rcAt(time.Hour))

	v := verifyMsg(rec, trust, importedRow(t, old, id, userP(u, "op@x"), oldest.Add(time.Hour)))
	wantClass(t, "imported by the retired key", v, identity.ClassPast)
	if !v.Imported || v.forAgents() {
		t.Errorf("imported: %+v", v)
	}
	wantClass(t, "imported by the current key", verifyMsg(rec, trust, importedRow(t, cur, id, agentP(u, "dev"), rcAt(time.Minute))), identity.ClassPast)
	wantClass(t, "imported before cut", verifyMsg(rec, trust, importedRow(t, old, id, userP(u, "op@x"), oldest.Add(-time.Hour))), identity.ClassDropped)
	wantClass(t, "imported by no party", verifyMsg(rec, trust, importedRow(t, old, id, userP(u, "nobody@x"), oldest.Add(time.Hour))), identity.ClassDropped)
	bad := importedRow(t, old, id, userP(u, "op@x"), oldest.Add(time.Hour))
	bad.Tier = rooms.TierOperator
	wantClass(t, "imported with a tier", verifyMsg(rec, trust, bad), identity.ClassDropped)
	bad = importedRow(t, old, id, userP(u, "op@x"), oldest.Add(time.Hour))
	bad.Files = []msgstore.File{{Name: "a.pdf", Size: 3, SHA256: strings.Repeat("a", 64)}}
	wantClass(t, "imported with a file its signature does not cover", verifyMsg(rec, trust, bad), identity.ClassDropped)

	// In a room the reader does not own, an import is dropped.
	f := newVfx(t)
	pTrust := identity.Trust{Self: f.p.ID(), SelfKey: f.p.PublicKey(), Pins: map[string]ed25519.PublicKey{f.o.ID(): f.o.PublicKey()}}
	shared := identity.Record{ID: f.id, Rev: 1, Time: rcAt(time.Hour), Cut: rcT0, Members: sortMembers([]identity.Member{
		f.ownEntry(), f.entry(f.p, f.p.PublicKey(), "rev", ""),
	})}
	srec := signVerified(t, f.o, shared, pTrust, rcAt(time.Hour))
	wantClass(t, "import in another owner's room", verifyMsg(srec, pTrust, importedRow(t, f.p, f.id, agentP(f.p.ID(), "rev"), rcAt(time.Minute))), identity.ClassDropped)
}

// After a tombstone and a reopen no old row verifies; a span dropped
// to keep the record in bounds hides its rows.
func TestVerifyMessageReopenAndDroppedSpan(t *testing.T) {
	f := newVfx(t)
	o := f.o.ID()
	tr := f.trust()
	before := signedRow(t, f.o, f.id, agentP(o, "dev"), msgstore.KindMsg, "", rcAt(30*time.Minute))
	live := f.alone(t)
	wantClass(t, "row before the delete", verifyMsg(live, tr, before), identity.ClassCurrent)

	tomb := signVerified(t, f.o, identity.NewTombstone(f.id, 2, rcAt(2*time.Hour), f.o.PublicKey()), tr, rcAt(2*time.Hour))
	wantClass(t, "row against the tombstone", verifyMsg(tomb, tr, before), identity.ClassDropped)

	want := rooms.StandingRoom{ID: f.id, Members: []ids.Party{agentP(o, "dev"), userP(o, "op@x")}}
	next, _, _, err := standingRecord(tomb, want, tr, rcAt(3*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	next.Rev, next.Time = 3, rcAt(3*time.Hour)
	b, err := f.o.SignRoom(next)
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := identity.VerifyRoom(b, tr, identity.VerifyCheck{Now: rcAt(3 * time.Hour), Floor: tomb})
	if err != nil {
		t.Fatal(err)
	}
	if !reopened.Cut.Equal(tomb.Cut) {
		t.Errorf("reopen moved cut from %v to %v", tomb.Cut, reopened.Cut)
	}
	wantClass(t, "old row after the reopen", verifyMsg(reopened, tr, before), identity.ClassDropped)
	// A row between the tombstone and the reopen has no span either.
	wantClass(t, "row while deleted", verifyMsg(reopened, tr, signedRow(t, f.o, f.id, agentP(o, "dev"), msgstore.KindMsg, "", rcAt(150*time.Minute))), identity.ClassDropped)
	wantClass(t, "row after the reopen", verifyMsg(reopened, tr, signedRow(t, f.o, f.id, agentP(o, "dev"), msgstore.KindMsg, "", rcAt(4*time.Hour))), identity.ClassCurrent)

	// A dropped closed span: the row is still in the store, but no longer
	// verifies.
	r := identity.Record{ID: f.id, Rev: 1, Time: rcAt(time.Hour), Cut: rcT0, Members: []identity.Member{f.ownEntry()}}
	r.Members[0].Agents = []identity.PartySpan{party("dev", rcT0, rcAt(40*time.Minute))}
	withSpan := signVerified(t, f.o, r, tr, rcAt(time.Hour))
	v := verifyMsg(withSpan, tr, before)
	wantClass(t, "row in a closed span", v, identity.ClassCurrent)
	if v.SpanOpen {
		t.Error("a row of a closed span says the sender's span is open")
	}
	if v := verifyMsg(live, tr, before); !v.SpanOpen {
		t.Error("a row of an open span says the sender's span is closed")
	}
	r.Members[0].Agents = nil
	without := signVerified(t, f.o, r, tr, rcAt(time.Hour))
	wantClass(t, "row of a dropped span", verifyMsg(without, tr, before), identity.ClassDropped)
}

func TestContactFence(t *testing.T) {
	f := newVfx(t)
	o := f.o.ID()
	pe := f.entry(f.p, f.p.PublicKey(), "rev", "")
	pe.Agents[0].Span = identity.Span{Since: rcAt(20 * time.Minute)}
	r := identity.Record{ID: f.id, Rev: 1, Time: rcAt(time.Hour), Cut: rcT0, Members: sortMembers([]identity.Member{f.ownEntry(), pe})}
	rec := signVerified(t, f.o, r, f.trust(), rcAt(time.Hour))

	isContact := func(l string) bool { return l == "con@x" }
	if !contactWithOthers(rec, o, isContact) {
		t.Error("a record with a contact and another instance passed")
	}
	if contactWithOthers(f.alone(t), o, isContact) {
		t.Error("an unshared record with a contact was fenced")
	}
	if contactWithOthers(rec, o, func(string) bool { return false }) {
		t.Error("a shared record with no contact was fenced")
	}
}

// A row dated more than RecordSkew after the reader's clock is
// dropped, whatever its class; one inside the skew passes.
func TestVerifyMessageFuture(t *testing.T) {
	f := newVfx(t)
	o := f.o.ID()
	rec := f.alone(t)
	now := rcAt(time.Hour)
	in := signedRow(t, f.o, f.id, agentP(o, "dev"), msgstore.KindMsg, "", now.Add(identity.RecordSkew))
	wantClass(t, "inside the skew", verifyMessage(rec, f.trust(), in, now), identity.ClassCurrent)
	ahead := signedRow(t, f.o, f.id, agentP(o, "dev"), msgstore.KindMsg, "", now.Add(identity.RecordSkew+time.Second))
	v := verifyMessage(rec, f.trust(), ahead, now)
	wantClass(t, "past the skew", v, identity.ClassDropped)
	if v.Why != "future" {
		t.Errorf("why = %q", v.Why)
	}
	imp := importedRow(t, f.o, f.id, agentP(o, "dev"), now.Add(time.Hour))
	wantClass(t, "an imported row from the future", verifyMessage(rec, f.trust(), imp, now), identity.ClassDropped)
}
