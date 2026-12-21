package broker

// The room set (design 4.1 to 4.3): the standing rooms config wants
// (rooms.Standing) and the owner's records of them (roomRecords). The
// standing questions are answered from the standing set, so they hold
// while the chat server is down; who may read which row is the record's.
//
//   - Lazy: a standing room's record is written just before its first row
//     that is not a system row (ensureRecord). A system line goes only
//     where a record already exists (systemLineRecord) and never makes one.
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
// one, which is how reconcile tells the two apart. Not wired yet.

import (
	"bytes"
	"crypto/ed25519"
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

// roomSet is the standing rooms and their records. mu orders ensureRecord
// and reconcile, so each builds on the record the other wrote.
type roomSet struct {
	mu       sync.Mutex
	standing *rooms.StandingSet
	records  *roomRecords
}

func newRoomSet(standing *rooms.StandingSet, records *roomRecords) *roomSet {
	return &roomSet{standing: standing, records: records}
}

// ensureRecord returns the live record of the standing room id, writing it
// first when there is none or the id was deleted (a reopen keeps cut). The
// caller calls it just before a post that is not a system row.
func (rs *roomSet) ensureRecord(w ownWrite, id string) (*identity.Record, error) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	prev, err := rs.records.ownRecord(w.Trust, id)
	if err != nil {
		return nil, err
	}
	if prev != nil && !prev.Deleted {
		return prev, nil
	}
	want, ok := rs.standing.Room(id)
	if !ok {
		return nil, fmt.Errorf("chat records: %s is not a standing room", id)
	}
	next, _, err := standingRecord(prev, want, w.Trust, w.Now)
	if err != nil {
		return nil, err
	}
	r, _, err := rs.records.signOwn(w, next)
	return r, err
}

// systemLineRecord returns the record a system line in id is checked
// against, and whether the line may be written now: a live record exists
// and allows a system row of the owner at now. It never writes a record.
func (rs *roomSet) systemLineRecord(t identity.Trust, id string, now time.Time) (*identity.Record, bool) {
	r, err := rs.records.ownRecord(t, id)
	if err != nil || r == nil || r.Deleted {
		return nil, false
	}
	return r, r.SystemRowAllowed(t.Self, signedNow(now))
}

// reconcileArgs is what reconcile needs besides the room set.
type reconcileArgs struct {
	Write ownWrite // ServerRev is set per id from ServerRev below
	// IsOperator names this instance's operators now.
	IsOperator func(login string) bool
	// HasRows reports whether a room has rows on the server; nil: assume
	// it has.
	HasRows func(id string) bool
	// ServerRev is the server's rev of an id (0: none); nil: 0.
	ServerRev func(id string) uint64
	// Audit is told of each record a reconcile changes: what ("update",
	// "retire", "tombstone", "reopen", "new") and the spans dropped to keep
	// the record within its bounds (2.1), whose rows are hidden from then on.
	Audit func(what, id string, dropped []string)
}

// reconcile brings every own standing record in line with the standing set
// and writes each change, local file first.
func (rs *roomSet) reconcile(a reconcileArgs) error {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	t := a.Write.Trust
	ownIDs, err := rs.records.ownIDs(t.Self)
	if err != nil {
		return err
	}
	own := map[string]*identity.Record{}
	for _, id := range ownIDs {
		r, err := rs.records.ownRecord(t, id)
		if err != nil {
			return err
		}
		if r != nil {
			own[id] = r
		}
	}
	isOp := a.IsOperator
	if isOp == nil {
		isOp = func(string) bool { return false }
	}
	changes, err := planReconcile(rs.standing, own, t, isOp, a.Write.Now)
	if err != nil {
		return err
	}
	for _, c := range changes {
		if c.What == "retire" && a.HasRows != nil && !a.HasRows(c.ID) {
			c.What, c.Next, c.Dropped = "tombstone", identity.NewTombstone(c.ID, 1, signedNow(a.Write.Now), t.SelfKey), nil
		}
		w := a.Write
		w.ServerRev = 0
		if a.ServerRev != nil {
			w.ServerRev = a.ServerRev(c.ID)
		}
		if _, _, err := rs.records.signOwn(w, c.Next); err != nil {
			return fmt.Errorf("chat records: %s %s: %w", c.What, c.ID, err)
		}
		if a.Audit != nil {
			a.Audit(c.What, c.ID, c.Dropped)
		}
	}
	return nil
}

// recordChange is one record reconcile writes.
type recordChange struct {
	ID      string
	What    string // "update", "retire", "tombstone", "reopen" or "new"
	Next    identity.Record
	Dropped []string
}

// planReconcile is reconcile's decision, with no I/O: for each own standing
// record (no name) the next record config wants, a retire for one config
// no longer wants, a new or reopened record for a remote/ room, and
// tombstones for the retired rooms past maxRetiredRooms, oldest first. A
// record that would not change is left alone. A deleted standing id is
// reopened lazily, by ensureRecord, unless it is a remote/ room.
func planReconcile(set *rooms.StandingSet, own map[string]*identity.Record, t identity.Trust, isOperator func(string) bool, now time.Time) ([]recordChange, error) {
	now = signedNow(now)
	var out []recordChange
	type retired struct {
		id string
		at time.Time
	}
	var ret []retired
	for _, id := range slices.Sorted(maps.Keys(own)) {
		prev := own[id]
		if prev.Name != "" {
			continue // a room made on the page
		}
		want, wanted := set.Room(id)
		switch {
		case prev.Deleted:
			if wanted && strings.HasPrefix(want.Slot, ids.SlotRemote) {
				next, dropped, err := standingRecord(prev, want, t, now)
				if err != nil {
					return nil, err
				}
				out = append(out, recordChange{id, "reopen", next, dropped})
			}
		case wanted:
			next, dropped, err := standingRecord(prev, want, t, now)
			if err != nil {
				return nil, err
			}
			if !sameContent(prev, &next) {
				out = append(out, recordChange{id, "update", next, dropped})
			}
		default:
			next, dropped := retireRecord(prev, t, isOperator, now)
			if sameContent(prev, &next) {
				ret = append(ret, retired{id, prev.Time})
			} else {
				out = append(out, recordChange{id, "retire", next, dropped})
				ret = append(ret, retired{id, now})
			}
		}
	}
	for _, r := range set.Rooms() {
		if _, ok := own[r.ID]; !ok && strings.HasPrefix(r.Slot, ids.SlotRemote) {
			next, dropped, err := standingRecord(nil, r, t, now)
			if err != nil {
				return nil, err
			}
			out = append(out, recordChange{r.ID, "new", next, dropped})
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
	return out, nil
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
// signOwn's to set.
func standingRecord(prev *identity.Record, want rooms.StandingRoom, t identity.Trust, now time.Time) (identity.Record, []string, error) {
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
			return identity.Record{}, nil, fmt.Errorf("chat records: %s: a member is not an agent or a person", want.ID)
		}
	}
	return nextRecord(prev, want.ID, w, t, now)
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
// open key; an instance no longer wanted is closed. Spans close at now; a
// span opened at now and closed at now is removed (it holds no instant).
func nextRecord(prev *identity.Record, id string, want map[string]*partyWant, t identity.Trust, now time.Time) (identity.Record, []string, error) {
	now = signedNow(now)
	var r identity.Record
	switch {
	case prev == nil:
		r = identity.Record{ID: id, Cut: now}
	case prev.Deleted:
		r = identity.Record{ID: id, Cut: prev.Cut}
	default:
		r = cloneRecord(prev)
	}
	r.V = identity.RecordVersion
	have := map[string]bool{}
	for _, m := range r.Members {
		have[m.Instance] = true
	}
	for inst := range want {
		if !have[inst] {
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
			key = t.Pins[m.Instance]
			if len(key) != ed25519.PublicKeySize {
				return identity.Record{}, nil, fmt.Errorf("chat records: %s: member instance %s is not pinned", id, m.Instance)
			}
		}
		if pw == nil {
			pw = newPartyWant()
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
		m.Until = time.Time{}
		m.Keys = syncKey(m.Keys, key, keyAt)
	}
	// An entry closed at the instant it opened holds nothing: remove it.
	r.Members = slices.DeleteFunc(r.Members, func(m identity.Member) bool {
		return !m.Open() && !m.Until.After(m.Since)
	})
	slices.SortFunc(r.Members, func(a, b identity.Member) int { return strings.Compare(a.Instance, b.Instance) })
	return r, pruneRecord(&r), nil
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

// pruneRecord keeps r within the bounds of 2.1 by dropping the closed spans
// that ended first: key spans per entry, party spans of all entries, and
// closed entries. Rows of a dropped span are hidden, not removed. It
// returns a line per dropped span for the audit log.
func pruneRecord(r *identity.Record) []string {
	var dropped []string
	for i := range r.Members {
		m := &r.Members[i]
		for len(m.Keys) > identity.MaxKeySpans {
			dropped = append(dropped, fmt.Sprintf("key span of %s ending %s", m.Instance, identity.FormatSignedTime(m.Keys[0].Until)))
			m.Keys = m.Keys[1:]
		}
	}
	for {
		total := 0
		oi, oj, okind := -1, -1, ""
		var oldest time.Time
		for i, m := range r.Members {
			total += len(m.Agents) + len(m.People)
			for kind, l := range map[string][]identity.PartySpan{"agent": m.Agents, "person": m.People} {
				for j, p := range l {
					if !p.Open() && (oi < 0 || p.Until.Before(oldest) || p.Until.Equal(oldest) && (i < oi || i == oi && kind < okind)) {
						oi, oj, okind, oldest = i, j, kind, p.Until
					}
				}
			}
		}
		if total <= identity.MaxPartySpans || oi < 0 {
			break
		}
		m := &r.Members[oi]
		dropped = append(dropped, fmt.Sprintf("%s span in %s ending %s", okind, m.Instance, identity.FormatSignedTime(oldest)))
		if okind == "agent" {
			m.Agents = slices.Delete(m.Agents, oj, oj+1)
		} else {
			m.People = slices.Delete(m.People, oj, oj+1)
		}
	}
	for len(r.Members) > identity.MaxEntries {
		oi := -1
		for i, m := range r.Members {
			if !m.Open() && (oi < 0 || m.Until.Before(r.Members[oi].Until)) {
				oi = i
			}
		}
		if oi < 0 {
			break
		}
		dropped = append(dropped, fmt.Sprintf("entry of %s ending %s", r.Members[oi].Instance, identity.FormatSignedTime(r.Members[oi].Until)))
		r.Members = slices.Delete(r.Members, oi, oi+1)
	}
	return dropped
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
