package broker

// The room set: the standing rooms config wants
// (rooms.Standing) and the owner's records of them (roomRecords). The
// standing questions are answered from the standing set, so they hold
// while the chat server is down; who may read which row is the record's.
//
//   - Lazy: a standing room's record is written just before its first row
//     that is not a system row (syncRecord). A system line goes only where
//     a record already exists and never makes one.
//     remote/ rooms are written at reconcile.
//   - Reconcile (at start, spawn, destroy, seal and config change) never
//     deletes and keeps the since of every unchanged member. A room config
//     no longer wants is retired: its agent and contact spans close, its
//     operators still read it. A retired room with no rows becomes a
//     tombstone; past maxRetiredRooms the room retired longest ago does.
//   - Reopen: when config wants a deleted id again its record starts anew
//     with cut kept, so no row of before the tombstone returns.
//
// A standing room's record has no name; a room made on the page always has
// one, which is how reconcile tells the two apart (standingRecordOf;
// signOwn enforces it). The broker's standing rooms (roomsnew.go) use it.

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/rooms"
)

// maxRetiredRooms bounds the retired rooms of an owner (the server's
// bound, 3.2).
const maxRetiredRooms = 256

// The bounds of the remote/ rooms a join's pattern makes for spawned
// agents, held wherever one is made or reopened (remoteUse.bound). At one
// the agent has no such room until a later reconcile finds space; it is no
// failure, and a room that exists is never taken away.
const (
	// maxRemotePerInstance is the live remote/ rooms with one instance at
	// which none is made for a spawned agent: that instance shows no more
	// of one owner (maxShownPerOwner).
	maxRemotePerInstance = maxShownPerOwner
	// maxRemoteSpawned is the live ones of spawned agents over all
	// instances.
	maxRemoteSpawned = 128
	// maxRemoteDeleted is the own tombstones kept (30 days each), and the
	// remote/ rooms that can still become one (live ones of spawned agents,
	// retired ones), at which none is made: spawn churn must not use up
	// what rooms made on the page need (maxTombstonesForNew). With
	// maxRetiredRooms retired and maxRemotePerInstance live, it still lets
	// 224 agents be destroyed in 30 days.
	maxRemoteDeleted = 512
)

// remoteUse is what the bounds of the remote/ rooms are checked against.
type remoteUse struct {
	live    map[string]int // live remote/ rooms by instance
	spawned int            // the live ones of spawned agents
	deleted int            // tombstones, and the rooms counted to become one
}

// remoteUseOf counts the own records under set.
func remoteUseOf(set *rooms.StandingSet, own map[string]*identity.Record) *remoteUse {
	u := &remoteUse{live: map[string]int{}}
	for id, rec := range own {
		room, wanted := set.Room(id)
		switch {
		case rec.Deleted:
			u.deleted++
		case wanted:
			if strings.HasPrefix(room.Slot, ids.SlotRemote) {
				u.add(room, false)
			}
		case standingRecordOf(rec) && slices.ContainsFunc(rec.Members, func(m identity.Member) bool { return m.Instance != set.Self() }):
			u.deleted++ // a retired remote/ room: no other standing room has another instance
		}
	}
	return u
}

// add counts the live remote/ room; reopened says it was a tombstone, which
// is counted already.
func (u *remoteUse) add(room rooms.StandingRoom, reopened bool) {
	u.live[remoteInstance(room.Slot)]++
	if room.Spawned {
		u.spawned++
		if !reopened {
			u.deleted++
		}
	}
}

// bound names the bound at which room is not made or reopened; "" when it
// may be. Only a spawned agent's room has any.
func (u *remoteUse) bound(room rooms.StandingRoom) string {
	switch {
	case !room.Spawned:
	case u.live[remoteInstance(room.Slot)] >= maxRemotePerInstance:
		return boundInstance
	case u.spawned >= maxRemoteSpawned:
		return boundSpawned
	case u.deleted >= maxRemoteDeleted:
		return boundDeleted
	}
	return ""
}

// The bounds in words: a refused post, the audit log and doctor.
var (
	boundInstance = fmt.Sprintf("%d live remote rooms with one instance", maxRemotePerInstance)
	boundSpawned  = fmt.Sprintf("%d live remote rooms of spawned agents", maxRemoteSpawned)
	boundDeleted  = fmt.Sprintf("%d deleted rooms, kept or still to come", maxRemoteDeleted)
)

// remoteBoundError is a remote/ room not made because of a bound.
type remoteBoundError struct{ ID, Bound string }

func (e *remoteBoundError) Error() string {
	return fmt.Sprintf("chat records: %s is not made: the bound of %s is reached", e.ID, e.Bound)
}

// roomSet is the standing rooms and their records. mu orders syncRecord
// and reconcile, so each builds on the record the other wrote.
type roomSet struct {
	mu       sync.Mutex
	standing *rooms.StandingSet
	records  *roomRecords
	// fresh, when set, is the standing set as the registry is now (built
	// again when it changed). Every write takes it under mu, so no write
	// builds on a set older than a change that was acknowledged before the
	// write began.
	fresh func() *rooms.StandingSet
}

// refresh puts the set as it is now in place; the caller holds mu.
func (rs *roomSet) refresh() {
	if rs.fresh != nil {
		rs.standing = rs.fresh()
	}
}

func newRoomSet(standing *rooms.StandingSet, records *roomRecords) *roomSet {
	return &roomSet{standing: standing, records: records}
}

// syncRecord makes the record of the standing room id hold what the
// standing set wants now, the way reconcile would for this one room: it
// writes the first record (lazy: the caller calls it just before a row
// that is not a system row), reopens a deleted one, and updates a live one
// whose members changed. It returns the live record, its signed bytes,
// what it wrote ("new", "reopen" or "update"; "" when nothing), and the
// spans dropped to keep the record in its bounds (for the caller's audit).
// A room the set does not want, a member instance with no pin, a remote/
// room at a bound (*remoteBoundError; never a live one), or a write
// signOwn refuses is an error: the caller fails closed for the room. keep,
// when set, is given the live record before the set's lock is let go.
func (rs *roomSet) syncRecord(w ownWrite, id string, keep func(*identity.Record)) (rec *identity.Record, raw []byte, what string, dropped []string, err error) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	defer func() {
		// Under the set's lock: a reconcile that signs the next rev and
		// forgets the cached one cannot run between the write and keep,
		// so the cache never goes back a rev.
		if err == nil && keep != nil {
			keep(rec)
		}
	}()
	rs.refresh()
	if rs.standing == nil {
		return nil, nil, "", nil, fmt.Errorf("chat records: %s: no standing rooms", id)
	}
	prev, err := rs.records.ownRecord(w.Trust, id)
	if err != nil {
		return nil, nil, "", nil, err
	}
	want, ok := rs.standing.Room(id)
	if !ok {
		return nil, nil, "", nil, fmt.Errorf("chat records: %s is not a standing room now", id)
	}
	if want.Spawned && (prev == nil || prev.Deleted) {
		own, _, err := rs.ownRecords(w.Trust)
		if err != nil {
			return nil, nil, "", nil, err
		}
		if b := remoteUseOf(rs.standing, own).bound(want); b != "" {
			return nil, nil, "", nil, &remoteBoundError{ID: id, Bound: b}
		}
	}
	next, dropped, unpinned, err := standingRecord(prev, want, w.Trust, w.Now)
	if err != nil {
		return nil, nil, "", nil, err
	}
	if len(unpinned) > 0 {
		return nil, nil, "", nil, fmt.Errorf("chat records: %s: member instance %s is not pinned", id, strings.Join(unpinned, ", "))
	}
	switch {
	case prev == nil:
		what = "new"
	case prev.Deleted:
		what = "reopen"
	case sameContent(prev, &next):
		return prev, prev.Marshal(), "", nil, nil
	default:
		what = "update"
	}
	w.KeepLocal, w.Page, w.ImportCut = false, false, time.Time{}
	r, b, err := rs.records.signOwn(w, next)
	if err != nil {
		return nil, nil, "", nil, err
	}
	return r, b, what, dropped, nil
}

// ownRecords is every own record that reads, by id, and those that do not.
func (rs *roomSet) ownRecords(t identity.Trust) (map[string]*identity.Record, []roomFailure, error) {
	ownIDs, err := rs.records.ownIDs(t.Self)
	if err != nil {
		return nil, nil, err
	}
	own := map[string]*identity.Record{}
	var failed []roomFailure
	for _, id := range ownIDs {
		switch r, err := rs.records.ownRecord(t, id); {
		case err != nil:
			failed = append(failed, roomFailure{ID: id, Err: err})
		case r != nil:
			own[id] = r
		}
	}
	return own, failed, nil
}

// reconcileArgs is what reconcile needs besides the room set.
type reconcileArgs struct {
	// Write is the identity, trust and time of every write; its Server,
	// KeepLocal, ImportCut and Page are ignored (Server comes from below).
	Write ownWrite
	// IsOperator names this instance's operators now.
	IsOperator func(login string) bool
	// HasRows reports whether a room has rows on the server, and whether
	// that is known. Unknown counts as having rows: only a known "no rows"
	// makes a retired room a tombstone. nil: every room has rows. It is
	// called under the set's lock, so it must not wait on the network: the
	// broker asks the server before the pass and answers from that.
	HasRows func(id string) (has, known bool)
	// Server is the server's record of an id (serverRec). nil: unknown for
	// every id, so no record is written for an id with no local file.
	Server func(id string) serverRec
	// NeedServer refuses every write whose server record is unknown, with
	// or without a local file (errServerUnknown): a write is then never
	// signed above a server that is ahead without that being seen. The
	// broker sets it; the room is a failure, tried again later.
	NeedServer bool
	// Audit is told of each record a reconcile changes: what ("update",
	// "retire", "tombstone", "reopen", "new") and the spans dropped to keep
	// the record within its bounds (2.1), whose rows are hidden from then on.
	Audit func(what, id string, dropped []string)
	// Bounded is given, under the set's lock, the remote/ rooms not made and
	// the bound of each (remoteUse.bound), once per reconcile.
	Bounded func(map[string]string)
}

// reconcile brings every own standing record in line with the standing set
// and writes each change, local file first. It goes room by room: a room
// whose file does not read, whose next record cannot be made or signed, or
// whose member instance is not pinned is a failure, and the other rooms
// are still done. It returns the failures, sorted by id; the error is for
// a records directory that does not list. The signed bytes are not
// returned: the repair pass puts each local record the server lacks
// or holds at a lower rev.
func (rs *roomSet) reconcile(a reconcileArgs) ([]roomFailure, error) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.refresh()
	if rs.standing == nil {
		return nil, errors.New("chat records: no standing rooms")
	}
	t := a.Write.Trust
	own, failed, err := rs.ownRecords(t)
	if err != nil {
		return nil, err
	}
	unreadable := map[string]bool{}
	for _, f := range failed {
		unreadable[f.ID] = true
	}
	changes, planFailed, bounded := planReconcile(rs.standing, own, unreadable, a)
	failed = append(failed, planFailed...)
	if a.Bounded != nil {
		a.Bounded(bounded)
	}
	for _, c := range changes {
		w := a.Write
		w.Server, w.KeepLocal, w.ImportCut, w.Page = serverRec{}, false, time.Time{}, false
		if a.Server != nil {
			w.Server = a.Server(c.ID)
		}
		if a.NeedServer && !w.Server.Known {
			failed = append(failed, roomFailure{ID: c.ID, Err: fmt.Errorf("%s: %w: %s", c.What, errServerUnknown, c.ID)})
			continue
		}
		if _, _, err := rs.records.signOwn(w, c.Next); err != nil {
			failed = append(failed, roomFailure{ID: c.ID, Err: fmt.Errorf("%s: %w", c.What, err)})
			continue
		}
		if a.Audit != nil {
			a.Audit(c.What, c.ID, c.Dropped)
		}
	}
	slices.SortStableFunc(failed, func(x, y roomFailure) int { return strings.Compare(x.ID, y.ID) })
	return failed, nil
}

// recordChange is one record reconcile writes.
type recordChange struct {
	ID      string
	What    string // "update", "retire", "tombstone", "reopen" or "new"
	Next    identity.Record
	Dropped []string
}

// planReconcile is reconcile's decision, with no I/O but a's callbacks:
// for each own standing record (no name) the next record config wants, a
// retire for one config no longer wants (a tombstone when the server is
// known to hold no rows of it), a new or reopened record for a remote/
// room, and tombstones for the retired rooms past maxRetiredRooms, the one
// retired longest ago first. A room that becomes a tombstone at once does
// not count toward the cap. A record that would not change is left alone.
// A deleted standing id is reopened lazily, by syncRecord, unless it is a
// remote/ room. Ids in unreadable are left alone (never written anew). A
// room whose next record cannot be made is a failure; one with a member
// instance that is not pinned is a failure as well, and is written (with
// that entry left as it was, so its own spans still close) only when it
// has a live record. bounded is the remote/ rooms of spawned agents not made,
// each with its bound (remoteUse.bound).
func planReconcile(set *rooms.StandingSet, own map[string]*identity.Record, unreadable map[string]bool, a reconcileArgs) (out []recordChange, failed []roomFailure, bounded map[string]string) {
	t := a.Write.Trust
	now := signedNow(a.Write.Now)
	isOperator := a.IsOperator
	if isOperator == nil {
		isOperator = func(string) bool { return false }
	}
	hasRows := func(id string) bool {
		if a.HasRows == nil {
			return true
		}
		has, known := a.HasRows(id)
		return has || !known
	}
	bounded = map[string]string{}
	fail := func(id string, err error) { failed = append(failed, roomFailure{ID: id, Err: err}) }
	want := func(id, what string, prev *identity.Record, room rooms.StandingRoom) {
		next, dropped, unpinned, err := standingRecord(prev, room, t, now)
		if err != nil {
			fail(id, fmt.Errorf("%s: %w", what, err))
			return
		}
		if len(unpinned) > 0 {
			if prev == nil || prev.Deleted {
				fail(id, fmt.Errorf("%s: member instance %s is not pinned", what, strings.Join(unpinned, ", ")))
				return // not made without its member
			}
			fail(id, fmt.Errorf("%s: member instance %s is not pinned: its entry is left as it was", what, strings.Join(unpinned, ", ")))
		}
		if prev == nil || prev.Deleted || !sameContent(prev, &next) {
			out = append(out, recordChange{id, what, next, dropped})
		}
	}
	use := remoteUseOf(set, own)
	makeRemote := func(what string, prev *identity.Record, room rooms.StandingRoom) {
		if b := use.bound(room); b != "" {
			bounded[room.ID] = b
			return
		}
		use.add(room, prev != nil)
		want(room.ID, what, prev, room)
	}
	type retired struct {
		id string
		at time.Time
	}
	var ret []retired
	for _, id := range slices.Sorted(maps.Keys(own)) {
		prev := own[id]
		if !standingRecordOf(prev) {
			continue // a room made on the page
		}
		room, wanted := set.Room(id)
		switch {
		case prev.Deleted:
			if wanted && strings.HasPrefix(room.Slot, ids.SlotRemote) {
				makeRemote("reopen", prev, room)
			}
		case wanted:
			// A retired remote/ room wanted again included: its record is
			// live and counted (remoteUseOf), so no bound holds it back.
			want(id, "update", prev, room)
		default:
			next, dropped := retireRecord(prev, t, isOperator, now)
			switch {
			case sameContent(prev, &next):
				ret = append(ret, retired{id, retiredAt(prev)})
			case !hasRows(id):
				out = append(out, recordChange{ID: id, What: "tombstone", Next: identity.NewTombstone(id, 1, now, t.SelfKey)})
			default:
				out = append(out, recordChange{id, "retire", next, dropped})
				ret = append(ret, retired{id, now})
			}
		}
	}
	for _, r := range set.Rooms() {
		if _, ok := own[r.ID]; !ok && !unreadable[r.ID] && strings.HasPrefix(r.Slot, ids.SlotRemote) {
			makeRemote("new", nil, r)
		}
	}
	if len(ret) > maxRetiredRooms {
		slices.SortFunc(ret, func(a, b retired) int {
			if c := a.at.Compare(b.at); c != 0 {
				return c
			}
			return strings.Compare(a.id, b.id)
		})
		for _, r := range ret[:len(ret)-maxRetiredRooms] {
			out = slices.DeleteFunc(out, func(c recordChange) bool { return c.ID == r.id })
			out = append(out, recordChange{ID: r.id, What: "tombstone", Next: identity.NewTombstone(r.id, 1, now, t.SelfKey)})
		}
	}
	return out, failed, bounded
}

// remoteInstance is the pinned instance of a remote/ slot.
func remoteInstance(slot string) string { return slot[strings.LastIndex(slot, "/")+1:] }

// standingRecordOf reports whether r is a standing room's record: one with
// no name. A room made on the page always has a name (signOwn refuses one
// without when ownWrite.Page is set, and every page write sets it),
// so reconcile never retires a page room. A tombstone has no name either
// way; a deleted id config does not want is left alone, so a page room's
// tombstone is never touched.
func standingRecordOf(r *identity.Record) bool { return r.Name == "" }

// retiredAt is when a retired room was retired: the latest end of a span
// in it (retiring closes its agent spans), else its time. A re-sign moves
// the time, not this.
func retiredAt(r *identity.Record) time.Time {
	var at time.Time
	for _, m := range r.Members {
		for _, l := range [][]identity.PartySpan{m.Agents, m.People} {
			for _, p := range l {
				if p.Until.After(at) {
					at = p.Until
				}
			}
		}
		if m.Until.After(at) {
			at = m.Until
		}
	}
	if at.IsZero() {
		return r.Time
	}
	return at
}

// sameContent reports whether next holds what prev holds, rev, time and
// signature aside.
func sameContent(prev, next *identity.Record) bool {
	a, b := *prev, *next
	a.Rev, a.Time, a.Sig = 0, time.Time{}, nil
	b.Rev, b.Time, b.Sig = 0, time.Time{}, nil
	return bytes.Equal(a.SigningBytes(), b.SigningBytes())
}

// partyWant is who an entry should hold: agent slugs and logins.
type partyWant struct{ agents, people map[string]bool }

func newPartyWant() *partyWant {
	return &partyWant{agents: map[string]bool{}, people: map[string]bool{}}
}

// standingRecord is the next record of a standing room: from nothing (cut
// now), from a tombstone (a reopen: cut kept, nothing of before), or from
// its live record (unchanged members keep their spans). Rev and time are
// signOwn's to set. unpinned lists the wanted member instances with no
// pin: their entries are left as they were (nextRecord).
func standingRecord(prev *identity.Record, want rooms.StandingRoom, t identity.Trust, now time.Time) (identity.Record, []string, []string, error) {
	w := map[string]*partyWant{t.Self: newPartyWant()}
	for _, p := range want.Members {
		pw := w[p.Instance]
		if pw == nil {
			pw = newPartyWant()
			w[p.Instance] = pw
		}
		switch p.Kind {
		case ids.KindAgent:
			pw.agents[p.Name] = true
		case ids.KindUser:
			pw.people[p.Name] = true
		default:
			return identity.Record{}, nil, nil, fmt.Errorf("chat records: %s: a member is not an agent or a person", want.ID)
		}
	}
	r, dropped, unpinned := nextRecord(prev, want.ID, w, t, now)
	return r, dropped, unpinned, nil
}

// retireRecord is the record of a room config no longer wants: its agents
// and every login of this instance that is not an operator now are closed,
// as is every other instance's entry; its operators keep reading it.
func retireRecord(prev *identity.Record, t identity.Trust, isOperator func(string) bool, now time.Time) (identity.Record, []string) {
	pw := newPartyWant()
	if m, ok := prev.Entry(t.Self); ok {
		for _, p := range m.People {
			if p.Open() && isOperator(p.Name) {
				pw.people[p.Name] = true
			}
		}
	}
	r, dropped, _ := nextRecord(prev, prev.ID, map[string]*partyWant{t.Self: pw}, t, now) // only the own entry is wanted: no pin needed
	return r, dropped
}

// nextRecord is the record of id that holds exactly want (instance ->
// parties), built on prev. This instance's entry is always open, with its
// key in memory: an older open key is closed at its rotation time when
// retired.json has it. Another wanted instance gets its current pin as its
// open key; an instance no longer wanted is closed. A closed entry wanted
// again starts afresh at now, its old spans dropped (their rows hidden):
// the server serves an instance the rows from its entry's since, and must
// not serve it the rows of the time it was out. A wanted instance with no
// pin is not added, and its entry is left as it was; it is returned in
// unpinned. Spans close at now (never before prev's time: a clock that
// went back); a span opened at now and closed at now is removed (it holds
// no instant). dropped has an audit line per span dropped.
func nextRecord(prev *identity.Record, id string, want map[string]*partyWant, t identity.Trust, now time.Time) (r identity.Record, dropped, unpinned []string) {
	now = signedNow(now)
	switch {
	case prev == nil:
		r = identity.Record{ID: id, Cut: now}
	case prev.Deleted:
		r = identity.Record{ID: id, Cut: prev.Cut}
	default:
		r = cloneRecord(prev)
	}
	if prev != nil && now.Before(prev.Time) {
		now = prev.Time
	}
	r.V = identity.RecordVersion
	have := map[string]bool{}
	for _, m := range r.Members {
		have[m.Instance] = true
	}
	pinOf := func(inst string) ed25519.PublicKey {
		if k := t.Pins[inst]; len(k) == ed25519.PublicKeySize {
			return k
		}
		return nil
	}
	for _, inst := range slices.Sorted(maps.Keys(want)) {
		switch {
		case have[inst]:
		case inst != t.Self && pinOf(inst) == nil:
			unpinned = append(unpinned, inst)
		default:
			r.Members = append(r.Members, identity.Member{Instance: inst, Span: identity.Span{Since: now}})
		}
	}
	for i := range r.Members {
		m := &r.Members[i]
		pw := want[m.Instance]
		var key ed25519.PublicKey
		keyAt := now
		switch {
		case m.Instance == t.Self:
			key = t.SelfKey
			if old := m.OpenKey(); old != nil && !bytes.Equal(old, key) {
				if rk, ok := t.Retired.Lookup(old); ok && !rk.Until.After(now) {
					keyAt = rk.Until
				}
			}
		case pw != nil:
			if key = pinOf(m.Instance); key == nil {
				if !slices.Contains(unpinned, m.Instance) {
					unpinned = append(unpinned, m.Instance)
				}
				continue // left as it was
			}
		}
		if pw == nil {
			pw = newPartyWant()
		}
		if key != nil && !m.Open() {
			// Added again: a fresh entry from now.
			dropped = append(dropped, fmt.Sprintf("entry of %s ending %s (added again)", m.Instance, identity.FormatSignedTime(m.Until)))
			*m = identity.Member{Instance: m.Instance, Span: identity.Span{Since: now}}
		}
		m.Agents = syncParties(m.Agents, pw.agents, now)
		m.People = syncParties(m.People, pw.people, now)
		if key == nil {
			// Not wanted: close the entry.
			m.Keys = syncKey(m.Keys, nil, now)
			if m.Open() {
				m.Until = now
			}
			continue
		}
		m.Keys = syncKey(m.Keys, key, keyAt)
	}
	// An entry closed at the instant it opened holds nothing: remove it.
	r.Members = slices.DeleteFunc(r.Members, func(m identity.Member) bool {
		return !m.Open() && !m.Until.After(m.Since)
	})
	slices.SortFunc(r.Members, func(a, b identity.Member) int { return strings.Compare(a.Instance, b.Instance) })
	slices.Sort(unpinned)
	return r, append(dropped, pruneRecord(&r)...), unpinned
}

// syncParties closes the open spans of names not wanted and opens a span
// for each wanted name with none, in (name, since) order.
func syncParties(list []identity.PartySpan, want map[string]bool, now time.Time) []identity.PartySpan {
	var out []identity.PartySpan
	open := map[string]bool{}
	lastEnd := map[string]time.Time{}
	for _, p := range list {
		if p.Open() {
			if want[p.Name] {
				open[p.Name] = true
				out = append(out, p)
				continue
			}
			if !now.After(p.Since) {
				continue
			}
			p.Until = now
		}
		if p.Until.After(lastEnd[p.Name]) {
			lastEnd[p.Name] = p.Until
		}
		out = append(out, p)
	}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if want[name] && !open[name] {
			since := now
			if lastEnd[name].After(since) { // a clock that went back
				since = lastEnd[name]
			}
			out = append(out, identity.PartySpan{Name: name, Span: identity.Span{Since: since}})
		}
	}
	slices.SortStableFunc(out, func(a, b identity.PartySpan) int {
		if c := strings.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return a.Since.Compare(b.Since)
	})
	return out
}

// syncKey makes key the open key span from at, closing another open key
// there; a nil key closes the open span only.
func syncKey(keys []identity.KeySpan, key ed25519.PublicKey, at time.Time) []identity.KeySpan {
	out := slices.Clone(keys)
	n := len(out)
	if n > 0 && out[n-1].Open() {
		if key != nil && bytes.Equal(out[n-1].Key, key) {
			return out
		}
		if at.After(out[n-1].Since) {
			out[n-1].Until = at
		} else {
			out = out[:n-1] // it held no instant
		}
	}
	if key == nil {
		return out
	}
	if n := len(out); n > 0 && out[n-1].Until.After(at) {
		at = out[n-1].Until
	}
	return append(out, identity.KeySpan{Key: slices.Clone(key), Span: identity.Span{Since: at}})
}

// pruneRecord keeps r within the bounds of 2.1 by dropping closed spans,
// the one that ended first each time: key spans per entry, party spans of
// all entries, closed entries, and then, while the record would sign to
// more than MaxRecordBytes, any of these. Open spans are never dropped: a
// record whose open spans alone pass a bound fails to sign. Rows of a
// dropped span are hidden, not removed. It returns a line per dropped span
// for the audit log.
func pruneRecord(r *identity.Record) []string {
	var dropped []string
	for i := range r.Members {
		m := &r.Members[i]
		for len(m.Keys) > identity.MaxKeySpans && !m.Keys[0].Open() {
			dropped = append(dropped, dropSpan(r, closedSpan{at: m.Keys[0].Until, entry: i, kind: "key"}))
		}
	}
	for partySpans(r) > identity.MaxPartySpans {
		v, ok := oldestClosed(r, "agent", "person")
		if !ok {
			break
		}
		dropped = append(dropped, dropSpan(r, v))
	}
	for len(r.Members) > identity.MaxEntries {
		v, ok := oldestClosed(r, "entry")
		if !ok {
			break
		}
		dropped = append(dropped, dropSpan(r, v))
	}
	for signedSize(r) > identity.MaxRecordBytes {
		v, ok := oldestClosed(r, "entry", "key", "agent", "person")
		if !ok {
			break
		}
		dropped = append(dropped, dropSpan(r, v))
	}
	return dropped
}

// closedSpan names one closed span of a record: an entry, or a key, agent
// or person span (index span) of entry.
type closedSpan struct {
	at          time.Time // its until
	entry, span int
	kind        string // "entry", "key", "agent" or "person"
}

// oldestClosed is the closed span of the kinds asked that ended first.
// Ties go to the earlier entry (instance order), then to the kind in the
// order asked, then to the earlier span in the list: the choice is the
// same on every run.
func oldestClosed(r *identity.Record, kinds ...string) (closedSpan, bool) {
	var best closedSpan
	found := false
	consider := func(c closedSpan) {
		if !found || c.at.Before(best.at) {
			best, found = c, true
		}
	}
	for i, m := range r.Members {
		for _, kind := range kinds {
			if kind == "entry" {
				if !m.Open() {
					consider(closedSpan{at: m.Until, entry: i, kind: kind})
				}
				continue
			}
			var spans []identity.Span
			switch kind {
			case "key":
				for _, k := range m.Keys {
					spans = append(spans, k.Span)
				}
			case "agent":
				for _, p := range m.Agents {
					spans = append(spans, p.Span)
				}
			case "person":
				for _, p := range m.People {
					spans = append(spans, p.Span)
				}
			}
			for j, sp := range spans {
				if !sp.Open() {
					consider(closedSpan{at: sp.Until, entry: i, span: j, kind: kind})
				}
			}
		}
	}
	return best, found
}

// dropSpan removes c from r and returns its audit line.
func dropSpan(r *identity.Record, c closedSpan) string {
	m := &r.Members[c.entry]
	line := fmt.Sprintf("%s span in %s ending %s", c.kind, m.Instance, identity.FormatSignedTime(c.at))
	switch c.kind {
	case "entry":
		line = fmt.Sprintf("entry of %s ending %s", m.Instance, identity.FormatSignedTime(c.at))
		r.Members = slices.Delete(r.Members, c.entry, c.entry+1)
	case "key":
		m.Keys = slices.Delete(m.Keys, c.span, c.span+1)
	case "agent":
		m.Agents = slices.Delete(m.Agents, c.span, c.span+1)
	case "person":
		m.People = slices.Delete(m.People, c.span, c.span+1)
	}
	return line
}

func partySpans(r *identity.Record) int {
	n := 0
	for _, m := range r.Members {
		n += len(m.Agents) + len(m.People)
	}
	return n
}

// signedSize is the length r will have once signed: the largest rev, a
// signature, and a time in the signed form (whose length is fixed).
func signedSize(r *identity.Record) int {
	c := *r
	c.V, c.Rev, c.Time, c.Sig = identity.RecordVersion, identity.MaxRev, c.Cut, make([]byte, ed25519.SignatureSize)
	return len(c.Marshal())
}

// cloneRecord is a deep copy of r, without its signature.
func cloneRecord(r *identity.Record) identity.Record {
	out := *r
	out.Sig = nil
	out.Members = make([]identity.Member, len(r.Members))
	for i, m := range r.Members {
		m.Keys = slices.Clone(m.Keys)
		for j := range m.Keys {
			m.Keys[j].Key = slices.Clone(m.Keys[j].Key)
		}
		m.Agents = slices.Clone(m.Agents)
		m.People = slices.Clone(m.People)
		out.Members[i] = m
	}
	return out
}
