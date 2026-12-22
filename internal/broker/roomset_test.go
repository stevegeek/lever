package broker

import (
	"crypto/ed25519"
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
	failed, err := rs.reconcile(reconcileArgs{
		Write:      f.write(now),
		IsOperator: func(l string) bool { return l == "op@x" },
		HasRows:    func(id string) (bool, bool) { return !slices.Contains(noRows, id), true },
		Server:     func(string) serverRec { return serverRec{Known: true} },
		Audit:      log.add,
	})
	if err != nil || len(failed) != 0 {
		t.Fatalf("reconcile: %v %v", err, failed)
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
	if failed, err := rs.reconcile(reconcileArgs{Write: w, IsOperator: func(l string) bool { return l == "op@x" }, Audit: log2.add}); err != nil || len(failed) != 0 {
		t.Fatal(err, failed)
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
	if failed, err := rs.reconcile(reconcileArgs{Write: w, IsOperator: func(l string) bool { return l == "op@x" }}); err != nil || len(failed) != 0 {
		t.Fatal(err, failed)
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
	w := f.write(rcT0)
	w.Page = true
	if _, _, err := f.recs.signOwn(w, r); err != nil {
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
			Agents: []identity.PartySpan{party("dev", rcT0, at.Add(30*time.Second))},
		}}}
	}
	set, _ := rooms.Standing(rooms.StandingConfig{Self: me, Manager: "dev"}, nil)
	changes, failed := planReconcile(set, own, nil, reconcileArgs{Write: f.write(rcAt(24 * time.Hour))})
	if len(failed) != 0 {
		t.Fatal(failed)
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

// B1: a named room with spawned-agent churn and long names stays under the
// size cap: the oldest closed spans go first, with an audit line, before
// the count bound is reached.
func TestRoomSetChurnSizeCap(t *testing.T) {
	f := newSfx(t)
	me := f.me.ID()
	slot := ids.NamedSlot("team")
	id := f.id(slot)
	name := func(i int) string { return fmt.Sprintf("agent-%033d", i) } // 40 bytes
	var prev *identity.Record
	var dropped []string
	for i := 0; i < 200; i++ {
		now := rcAt(time.Duration(i) * time.Minute)
		want := rooms.StandingRoom{ID: id, Slot: slot, Members: []ids.Party{agentP(me, "dev"), agentP(me, name(i))}}
		next, d, unpinned, err := standingRecord(prev, want, f.trust(), now)
		if err != nil || len(unpinned) != 0 {
			t.Fatal(err, unpinned)
		}
		dropped = append(dropped, d...)
		r, b, err := f.recs.signOwn(f.write(now), next)
		if err != nil {
			t.Fatalf("round %d: %v", i, err)
		}
		if len(b) > identity.MaxRecordBytes {
			t.Fatalf("round %d: %d bytes", i, len(b))
		}
		prev = r
	}
	if len(dropped) == 0 || partySpans(prev) >= identity.MaxPartySpans {
		t.Errorf("the size cap did not bind first: %d dropped, %d spans", len(dropped), partySpans(prev))
	}
	if dev := prev.PartySpans(agentP(me, "dev")); len(dev) != 1 || !dev[0].Open() || !dev[0].Since.Equal(rcT0) || !prev.PartyOpen(agentP(me, name(199))) {
		t.Errorf("open spans were dropped: %+v", dev)
	}
	// The oldest closed span went first.
	if prev.PartyAt(agentP(me, name(0)), rcT0) || !prev.PartyAt(agentP(me, name(198)), rcAt(198*time.Minute)) {
		t.Error("dropped spans out of order")
	}
	if !strings.Contains(dropped[0], "agent span in "+me) {
		t.Errorf("audit line: %q", dropped[0])
	}
}

// B1: a standing room's members are bounded by the record's open spans.
func TestRoomPartiesBound(t *testing.T) {
	if rooms.MaxRoomParties != identity.MaxOpenPartySpans {
		t.Fatalf("rooms.MaxRoomParties %d, identity.MaxOpenPartySpans %d", rooms.MaxRoomParties, identity.MaxOpenPartySpans)
	}
}

// S1: one unreadable file, one unsigned room and one unpinned member are
// failures for their rooms; the others are still reconciled.
func TestRoomSetReconcileFailsPerRoom(t *testing.T) {
	f := newSfx(t)
	me, peer := f.me.ID(), f.peer.ID()
	rs := f.roomSet(t, f.setConfig())
	f.reconcile(t, rs, rcT0)
	for _, slot := range []string{ids.NamedSlot("team"), ids.NamedSlot("ops")} {
		if _, err := rs.ensureRecord(f.write(rcT0), f.id(slot)); err != nil {
			t.Fatal(err)
		}
	}
	bad := f.id(ids.NamedSlot("ops"))
	os.Chmod(filepath.Join(f.dir, "own", bad+".json"), 0o640)

	// Config drops w and ops; the peer is no longer pinned.
	c := f.setConfig()
	c.Workers, c.Contacts = nil, nil
	c.Named = []rooms.StandingNamed{{Name: "team", Members: []string{"dev"}, People: []string{"op@x"}}}
	rs = f.roomSet(t, c)
	w := f.write(rcAt(time.Hour))
	w.Trust.Pins = nil
	remote := f.id(ids.RemoteSlot("dev", peer))
	before := f.rec(t, ids.RemoteSlot("dev", peer))
	var log auditLog
	failed, err := rs.reconcile(reconcileArgs{Write: w, Server: func(string) serverRec { return serverRec{Known: true} }, Audit: log.add})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]error{}
	for _, fl := range failed {
		got[fl.ID] = fl.Err
	}
	if len(failed) != 2 || got[bad] == nil || got[remote] == nil || !strings.Contains(got[remote].Error(), "not pinned") {
		t.Errorf("failures: %v", failed)
	}
	if !slices.Equal(log, auditLog{"update " + f.id(ids.NamedSlot("team"))}) {
		t.Errorf("the other rooms: %v", log)
	}
	if s := f.rec(t, ids.NamedSlot("team")).PartySpans(agentP(me, "w")); len(s) != 1 || s[0].Open() {
		t.Errorf("an agent span stayed open: %+v", s)
	}
	after, _ := f.recs.ownRecord(w.Trust, remote)
	if after.DigestHex() != before.DigestHex() {
		t.Error("an unpinned member's room changed")
	}
	// A new remote room for an unpinned instance is not made.
	g := newSfx(t)
	gw := g.write(rcT0)
	gw.Trust.Pins = nil
	failed, _ = g.roomSet(t, g.setConfig()).reconcile(reconcileArgs{Write: gw, Server: func(string) serverRec { return serverRec{Known: true} }})
	if len(failed) != 1 || failed[0].ID != g.id(ids.RemoteSlot("dev", g.peer.ID())) {
		t.Errorf("new room of an unpinned member: %v", failed)
	}
	if list, _ := g.recs.ownIDs(g.me.ID()); len(list) != 0 {
		t.Errorf("records made: %v", list)
	}
}

// B3: a room that becomes a tombstone at once does not count toward the
// retired cap, and "unknown" never means "no rows" or "no record".
func TestRoomSetRetiredCapAndUnknown(t *testing.T) {
	f := newSfx(t)
	me := f.me.ID()
	own := map[string]*identity.Record{}
	for i := 0; i < maxRetiredRooms; i++ {
		id := ids.Room(me, fmt.Sprintf("named/r%d", i))
		own[id] = &identity.Record{V: identity.RecordVersion, ID: id, Rev: 1, Time: rcAt(time.Hour), Cut: rcT0, Members: []identity.Member{{
			Instance: me, Span: identity.Span{Since: rcT0},
			Keys:   []identity.KeySpan{keySpan(f.me.PublicKey(), rcT0, time.Time{})},
			Agents: []identity.PartySpan{party("dev", rcT0, rcAt(time.Minute))},
		}}}
	}
	empty := ids.Room(me, "named/empty")
	own[empty] = &identity.Record{V: identity.RecordVersion, ID: empty, Rev: 1, Time: rcAt(time.Hour), Cut: rcT0, Members: []identity.Member{{
		Instance: me, Span: identity.Span{Since: rcT0},
		Keys:   []identity.KeySpan{keySpan(f.me.PublicKey(), rcT0, time.Time{})},
		Agents: []identity.PartySpan{party("dev", rcT0, time.Time{})},
	}}}
	set, _ := rooms.Standing(rooms.StandingConfig{Self: me, Manager: "dev"}, nil)
	a := reconcileArgs{Write: f.write(rcAt(24 * time.Hour)), HasRows: func(id string) (bool, bool) { return id != empty, true }}
	changes, failed := planReconcile(set, own, nil, a)
	if len(failed) != 0 || len(changes) != 1 || changes[0].ID != empty || changes[0].What != "tombstone" {
		for _, c := range changes {
			t.Errorf("cap with an empty room: %s %s", c.What, c.ID)
		}
	}
	// Unknown rows: retired, not a tombstone.
	a.HasRows = func(string) (bool, bool) { return false, false }
	changes, _ = planReconcile(set, own, nil, a)
	whats := map[string]int{}
	for _, c := range changes {
		whats[c.What]++
	}
	if whats["retire"] != 1 || whats["tombstone"] != 1 || changes[0].ID != empty {
		t.Errorf("unknown rows: %v", whats)
	}
}

// S4: a member instance added again starts a fresh entry: the server must
// not serve it the rows of the time it was out.
func TestRoomSetMemberAddedAgain(t *testing.T) {
	f := newSfx(t)
	peer := f.peer.ID()
	slot := ids.RemoteSlot("dev", peer)
	f.reconcile(t, f.roomSet(t, f.setConfig()), rcT0)
	c := f.setConfig()
	c.Remote = nil
	f.reconcile(t, f.roomSet(t, c), rcAt(time.Hour))
	var log []string
	failed, err := f.roomSet(t, f.setConfig()).reconcile(reconcileArgs{
		Write: f.write(rcAt(2 * time.Hour)), IsOperator: func(l string) bool { return l == "op@x" },
		Audit: func(what, id string, dropped []string) { log = append(log, dropped...) },
	})
	if err != nil || len(failed) != 0 {
		t.Fatal(err, failed)
	}
	r := f.rec(t, slot)
	pe, _ := r.Entry(peer)
	if !pe.Open() || !pe.Since.Equal(rcAt(2*time.Hour)) || len(pe.Keys) != 1 || len(pe.People) != 1 || r.PartyAt(userP(peer, "boss@p"), rcAt(30*time.Minute)) {
		t.Errorf("entry added again: %+v", pe)
	}
	if len(log) != 1 || !strings.Contains(log[0], "added again") {
		t.Errorf("audit: %v", log)
	}
}

// S7: a page room's tombstone (no name) that config does not want is left
// alone by reconcile.
func TestRoomSetLeavesPageTombstones(t *testing.T) {
	f := newSfx(t)
	id := ids.Room(f.me.ID(), "page/1")
	w := f.write(rcT0)
	w.Page = true
	tomb, _, err := f.recs.deleteOwn(w, id)
	if err != nil {
		t.Fatal(err)
	}
	c := f.setConfig()
	c.Remote = nil
	if log := f.reconcile(t, f.roomSet(t, c), rcAt(time.Hour)); len(log) != 0 {
		t.Errorf("reconcile touched a page tombstone: %v", log)
	}
	if r := f.rec(t, "page/1"); r.DigestHex() != tomb.DigestHex() {
		t.Error("the tombstone changed")
	}
}

// A clock that went back: a closing span ends at the previous record's
// time, so it keeps its history.
func TestRoomSetClockBack(t *testing.T) {
	f := newSfx(t)
	me := f.me.ID()
	rs := f.roomSet(t, f.setConfig())
	r0, err := rs.ensureRecord(f.write(rcT0), f.id(ids.NamedSlot("team")))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.recs.signOwn(f.write(rcAt(time.Hour)), cloneRecord(r0)); err != nil {
		t.Fatal(err)
	}
	c := f.setConfig()
	c.Remote = nil
	c.Named = []rooms.StandingNamed{{Name: "team", Members: []string{"dev"}, People: []string{"op@x"}}}
	f.reconcile(t, f.roomSet(t, c), rcAt(30*time.Minute)) // 30 minutes back
	r := f.rec(t, ids.NamedSlot("team"))
	if s := r.PartySpans(agentP(me, "w")); len(s) != 1 || !s[0].Until.Equal(rcAt(time.Hour)) || !r.Time.Equal(rcAt(time.Hour)) {
		t.Errorf("clock back: spans %+v, time %v", s, r.Time)
	}
}
