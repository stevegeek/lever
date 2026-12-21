package broker

import (
	"crypto/ed25519"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/rooms"
)

// setConfig is the room set test's config: manager dev, worker w, operator
// op@x, contact con@x of w, named rooms team (dev, w, op@x) and ops (dev,
// op@x), and a join of the peer for dev with its operator boss@p.
func (f sfx) setConfig() rooms.StandingConfig {
	return rooms.StandingConfig{
		Self: f.me.ID(), Manager: "dev", Workers: []string{"w"}, Operators: []string{"op@x"},
		Contacts: map[string][]string{"con@x": {"w"}},
		Named: []rooms.StandingNamed{
			{Name: "team", Members: []string{"dev", "w"}, People: []string{"op@x"}},
			{Name: "ops", Members: []string{"dev"}, People: []string{"op@x"}},
		},
		Remote: []rooms.RemoteJoin{{Instance: f.peer.ID(), Agents: []string{"dev"}, Operators: []string{"boss@p"}}},
	}
}

func (f sfx) roomSet(t *testing.T, c rooms.StandingConfig) *roomSet {
	t.Helper()
	s, err := rooms.Standing(c, nil)
	if err != nil {
		t.Fatal(err)
	}
	return newRoomSet(s, f.recs)
}

func (f sfx) id(slot string) string { return ids.Room(f.me.ID(), slot) }

func (f sfx) rec(t *testing.T, slot string) *identity.Record {
	t.Helper()
	r, err := f.recs.ownRecord(f.trust(), f.id(slot))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// auditLog collects reconcile's audit calls.
type auditLog []string

func (a *auditLog) add(what, id string, dropped []string) {
	*a = append(*a, what+" "+id)
}

func (f sfx) reconcile(t *testing.T, rs *roomSet, now time.Time, noRows ...string) auditLog {
	t.Helper()
	var log auditLog
	err := rs.reconcile(reconcileArgs{
		Write:      f.write(now),
		IsOperator: func(l string) bool { return l == "op@x" },
		HasRows:    func(id string) bool { return !slices.Contains(noRows, id) },
		Audit:      log.add,
	})
	if err != nil {
		t.Fatal(err)
	}
	return log
}

func TestRoomSetLazy(t *testing.T) {
	f := newSfx(t)
	rs := f.roomSet(t, f.setConfig())
	direct := f.id(ids.DirectSlot("dev", "op@x"))
	if _, ok := rs.systemLineRecord(f.trust(), direct, rcT0); ok {
		t.Error("a system line allowed with no record")
	}
	if list, _ := f.recs.ownIDs(f.me.ID()); len(list) != 0 {
		t.Errorf("a system line or a read made records: %v", list)
	}
	r, err := rs.ensureRecord(f.write(rcT0), direct)
	if err != nil {
		t.Fatal(err)
	}
	if r.Rev != 1 || !r.Cut.Equal(rcT0) || !r.PartyOpen(agentP(f.me.ID(), "dev")) || !r.PartyOpen(userP(f.me.ID(), "op@x")) {
		t.Errorf("first record: %+v", r)
	}
	if again, _ := rs.ensureRecord(f.write(rcAt(time.Hour)), direct); again.Rev != 1 {
		t.Errorf("ensureRecord wrote again: rev %d", again.Rev)
	}
	if _, ok := rs.systemLineRecord(f.trust(), direct, rcAt(time.Minute)); !ok {
		t.Error("a system line refused where a record exists")
	}
	// The remote room is shared: no system line there.
	f.reconcile(t, rs, rcAt(time.Minute))
	if _, ok := rs.systemLineRecord(f.trust(), f.id(ids.RemoteSlot("dev", f.peer.ID())), rcAt(2*time.Minute)); ok {
		t.Error("a system line allowed in a shared room")
	}
	if _, err := rs.ensureRecord(f.write(rcT0), f.id(ids.DirectSlot("w", "nobody@x"))); err == nil {
		t.Error("a record made for a room config does not want")
	}
}

func TestRoomSetReconcile(t *testing.T) {
	f := newSfx(t)
	me, peer := f.me.ID(), f.peer.ID()
	rs := f.roomSet(t, f.setConfig())
	remote := ids.RemoteSlot("dev", peer)

	// At start: only the remote room is written; the rest wait for a post.
	if log := f.reconcile(t, rs, rcT0); !slices.Equal(log, auditLog{"new " + f.id(remote)}) {
		t.Errorf("first reconcile: %v", log)
	}
	rr := f.rec(t, remote)
	if pe, ok := rr.Entry(peer); !ok || !pe.OpenKey().Equal(f.peer.PublicKey()) || !rr.PartyOpen(userP(peer, "boss@p")) {
		t.Errorf("remote room: %+v", rr.Members)
	}
	t1 := rcAt(time.Hour)
	for _, slot := range []string{ids.NamedSlot("team"), ids.NamedSlot("ops"), ids.DirectSlot("w", "con@x"), ids.AgentsSlot("w"), ids.DirectSlot("dev", "op@x")} {
		if _, err := rs.ensureRecord(f.write(t1), f.id(slot)); err != nil {
			t.Fatal(err)
		}
	}
	// Idempotent.
	if log := f.reconcile(t, rs, rcAt(2*time.Hour)); len(log) != 0 {
		t.Errorf("second reconcile changed %v", log)
	}

	// Config changes: w leaves team, ops goes, con@x now lists dev.
	c := f.setConfig()
	c.Named = []rooms.StandingNamed{{Name: "team", Members: []string{"dev"}, People: []string{"op@x"}}}
	c.Workers = nil
	c.Contacts = map[string][]string{"con@x": {"dev"}}
	rs = f.roomSet(t, c)
	t3 := rcAt(3 * time.Hour)
	log := f.reconcile(t, rs, t3, f.id(ids.AgentsSlot("w")))
	want := auditLog{
		"update " + f.id(ids.NamedSlot("team")),
		"retire " + f.id(ids.NamedSlot("ops")),
		"retire " + f.id(ids.DirectSlot("w", "con@x")),
		"tombstone " + f.id(ids.AgentsSlot("w")),
	}
	slices.Sort(log)
	slices.Sort(want)
	if !slices.Equal(log, want) {
		t.Errorf("config change: %v, want %v", log, want)
	}
	team := f.rec(t, ids.NamedSlot("team"))
	if s := team.PartySpans(agentP(me, "dev")); len(s) != 1 || !s[0].Since.Equal(t1) || !s[0].Open() {
		t.Errorf("an unchanged member lost its since: %+v", s)
	}
	if s := team.PartySpans(agentP(me, "w")); len(s) != 1 || !s[0].Until.Equal(t3) {
		t.Errorf("the worker's span: %+v", s)
	}
	ops := f.rec(t, ids.NamedSlot("ops"))
	if ops.Deleted || ops.PartyOpen(agentP(me, "dev")) || !ops.PartyOpen(userP(me, "op@x")) {
		t.Errorf("retired ops: agents must close, operators stay: %+v", ops.Members)
	}
	dm := f.rec(t, ids.DirectSlot("w", "con@x"))
	if dm.PartyOpen(userP(me, "con@x")) || dm.PartyOpen(agentP(me, "w")) {
		t.Errorf("retired direct room keeps a contact or agent: %+v", dm.Members)
	}
	if !f.rec(t, ids.AgentsSlot("w")).Deleted {
		t.Error("a retired room with no rows was not deleted")
	}
	// Never deletes a room with rows; retiring again changes nothing.
	if log := f.reconcile(t, rs, rcAt(4*time.Hour)); len(log) != 0 {
		t.Errorf("reconcile of a retired set changed %v", log)
	}

	// Config wants w again: the retired direct room reopens its spans at
	// reconcile, the deleted agents room on its next post, with cut kept.
	rs = f.roomSet(t, f.setConfig())
	t5 := rcAt(5 * time.Hour)
	log = f.reconcile(t, rs, t5)
	if !slices.Contains(log, "update "+f.id(ids.DirectSlot("w", "con@x"))) || slices.Contains(log, "reopen "+f.id(ids.AgentsSlot("w"))) {
		t.Errorf("want again: %v", log)
	}
	dm = f.rec(t, ids.DirectSlot("w", "con@x"))
	if s := dm.PartySpans(userP(me, "con@x")); len(s) != 2 || !s[0].Until.Equal(t3) || !s[1].Since.Equal(t5) {
		t.Errorf("contact spans after a return: %+v", s)
	}
	tomb := f.rec(t, ids.AgentsSlot("w"))
	ag, err := rs.ensureRecord(f.write(rcAt(6*time.Hour)), f.id(ids.AgentsSlot("w")))
	if err != nil {
		t.Fatal(err)
	}
	if ag.Deleted || !ag.Cut.Equal(tomb.Cut) || ag.Rev != tomb.Rev+1 || ag.PartyAt(agentP(me, "w"), t1) {
		t.Errorf("reopen: %+v", ag)
	}

	// The peer's pin changes: its key span closes, the new one opens.
	newPeer, _, _ := rcIdentity(t)
	w := f.write(rcAt(7 * time.Hour))
	w.Trust.Pins = map[string]ed25519.PublicKey{peer: newPeer.PublicKey()}
	w.Trust.PinHistory, _ = identity.PinHistory{}.Observe(rcT0, []identity.Pin{{ID: peer, Key: f.peer.PublicKey()}})
	var log2 auditLog
	if err := rs.reconcile(reconcileArgs{Write: w, IsOperator: func(l string) bool { return l == "op@x" }, Audit: log2.add}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(log2, auditLog{"update " + f.id(remote)}) {
		t.Errorf("pin change: %v", log2)
	}
	rr, _ = f.recs.ownRecord(w.Trust, f.id(remote))
	pe, _ := rr.Entry(peer)
	if len(pe.Keys) != 2 || !pe.Keys[0].Until.Equal(w.Now) || !pe.OpenKey().Equal(newPeer.PublicKey()) {
		t.Errorf("peer keys after the pin change: %+v", pe.Keys)
	}

	// The join goes: the remote room retires and the peer's entry closes.
	c = f.setConfig()
	c.Remote = nil
	rs = f.roomSet(t, c)
	w.Now = rcAt(8 * time.Hour)
	if err := rs.reconcile(reconcileArgs{Write: w, IsOperator: func(l string) bool { return l == "op@x" }}); err != nil {
		t.Fatal(err)
	}
	rr, _ = f.recs.ownRecord(w.Trust, f.id(remote))
	if pe, _ := rr.Entry(peer); pe.Open() || len(rr.OpenInstances()) != 1 {
		t.Errorf("a retired remote room keeps the peer: %+v", rr.Members)
	}
}

// A page room (a record with a name) is never touched by reconcile.
func TestRoomSetLeavesPageRooms(t *testing.T) {
	f := newSfx(t)
	me := f.me.ID()
	id := ids.Room(me, "page/"+fmt.Sprint(1))
	r := identity.Record{ID: id, Name: "chat", Cut: rcT0, Members: []identity.Member{{
		Instance: me, Span: identity.Span{Since: rcT0},
		Keys:   []identity.KeySpan{keySpan(f.me.PublicKey(), rcT0, time.Time{})},
		Agents: []identity.PartySpan{party("dev", rcT0, time.Time{})},
	}}}
	if _, _, err := f.recs.signOwn(f.write(rcT0), r); err != nil {
		t.Fatal(err)
	}
	c := f.setConfig()
	c.Remote = nil
	if log := f.reconcile(t, f.roomSet(t, c), rcAt(time.Hour)); len(log) != 0 {
		t.Errorf("reconcile touched a page room: %v", log)
	}
}

// Past maxRetiredRooms the room retired longest ago becomes a tombstone.
func TestPlanReconcileRetiredCap(t *testing.T) {
	f := newSfx(t)
	me := f.me.ID()
	own := map[string]*identity.Record{}
	var oldest string
	for i := 0; i <= maxRetiredRooms; i++ {
		id := ids.Room(me, fmt.Sprintf("named/r%d", i))
		at := rcAt(time.Duration(maxRetiredRooms-i) * time.Minute)
		if i == maxRetiredRooms {
			oldest = id
		}
		own[id] = &identity.Record{V: identity.RecordVersion, ID: id, Rev: 1, Time: at, Cut: rcT0, Members: []identity.Member{{
			Instance: me, Span: identity.Span{Since: rcT0},
			Keys:   []identity.KeySpan{keySpan(f.me.PublicKey(), rcT0, time.Time{})},
			Agents: []identity.PartySpan{party("dev", rcT0, rcAt(-time.Second+time.Minute))},
		}}}
	}
	set, _ := rooms.Standing(rooms.StandingConfig{Self: me, Manager: "dev"}, nil)
	changes, err := planReconcile(set, own, f.trust(), func(string) bool { return false }, rcAt(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 1 || changes[0].ID != oldest || changes[0].What != "tombstone" || !changes[0].Next.Deleted {
		for _, c := range changes {
			t.Errorf("cap: %s %s", c.What, c.ID)
		}
	}
}

// pruneRecord keeps a record in bounds by dropping the closed spans that
// ended first.
func TestPruneRecord(t *testing.T) {
	f := newSfx(t)
	me := f.me.ID()
	m := identity.Member{Instance: me, Span: identity.Span{Since: rcT0}}
	for i := 0; i < identity.MaxKeySpans+1; i++ {
		k, _, _ := ed25519.GenerateKey(nil)
		m.Keys = append(m.Keys, keySpan(k, rcAt(time.Duration(i)*time.Hour), rcAt(time.Duration(i+1)*time.Hour)))
	}
	m.Keys[len(m.Keys)-1].Until = time.Time{}
	for i := 0; i < identity.MaxPartySpans+1; i++ {
		m.Agents = append(m.Agents, party(fmt.Sprintf("a%03d", i), rcAt(time.Duration(i)*time.Minute), rcAt(time.Duration(i+1)*time.Minute)))
	}
	r := identity.Record{Members: []identity.Member{m}}
	dropped := pruneRecord(&r)
	got := r.Members[0]
	if len(dropped) != 2 || len(got.Keys) != identity.MaxKeySpans || len(got.Agents) != identity.MaxPartySpans {
		t.Fatalf("dropped %v; %d keys, %d agents", dropped, len(got.Keys), len(got.Agents))
	}
	if got.Keys[0].Since.Equal(rcT0) || got.Agents[0].Name != "a001" {
		t.Errorf("did not drop the oldest: key since %v, agent %s", got.Keys[0].Since, got.Agents[0].Name)
	}
}
