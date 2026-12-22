package broker

// Rooms made on the page on room records (design 4.4, package W8). An
// operator makes a room with a random id, ids.Room(self, ids.PageSlot(r)),
// and every change (make, add, remove, rename, delete) is one rev of its
// record: signed here, written to the local file first (the truth), then
// put on the chat server. A crash or a failure between the two is healed by
// the repair (the records loop) or by the next post there (ensurePage). A
// delete is a signed tombstone, kept here 30 days; a room made again is a
// new id with its own cut, so no row of before returns.
//
// The record names the room (a page room always has a name: signOwn
// enforces it, and reconcile tells it from a standing room by it), the
// operator who made it is its first member, its members are this
// instance's agents and logins (who may be one is the page's table,
// bookMember), and on a hub other instances it pins, with their agents: the
// record is the membership, the server checks it at every PUT, and each
// member instance applies its own rules (W9). The room's key is
// "page:<hex>", the hex of its id, so the key and the id map both ways.
//
// A retired standing room (design 4.3: config no longer wants it; its
// operators still read it) is listed for operators as "rec:<hex>": they
// read it and nobody posts in it.

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/rooms"
)

const (
	// keyPage and keyRetired start the keys of a room made on the page and
	// of a retired standing room: the prefix and the 32 hex digits of the
	// room id after "<self>.r".
	keyPage    = "page:"
	keyRetired = "rec:"
)

// ownInfo is what the own-records index keeps of a live record.
type ownInfo struct {
	name string // "" for a standing room
	cut  time.Time
}

func isPageKey(k string) bool    { return strings.HasPrefix(k, keyPage) }
func isRetiredKey(k string) bool { return strings.HasPrefix(k, keyRetired) }

// isOwnKey reports a key whose room is an own record: standing, made on the
// page, or retired.
func isOwnKey(k string) bool { return isStandingKey(k) || isPageKey(k) || isRetiredKey(k) }

// keyID is the room id of an own key: a standing key's slot id, or the id
// a page or retired key names.
func (r *recordRooms) keyID(key string) (string, bool) {
	if id, ok := r.standingID(key); ok {
		return id, true
	}
	for _, pre := range []string{keyPage, keyRetired} {
		if h, ok := strings.CutPrefix(key, pre); ok {
			id := r.cfg.Self + ".r" + h
			if owner, valid := ids.RoomOwner(id); valid && owner == r.cfg.Self {
				return id, true
			}
		}
	}
	return "", false
}

// hexOf is the 32 hex digits of an own room id.
func (r *recordRooms) hexOf(id string) string { return strings.TrimPrefix(id, r.cfg.Self+".r") }

// rescan reads the own records again into the index (after a reconcile,
// which writes files without wrote). A write that ran meanwhile makes it
// read again, so it never puts back what a write replaced.
func (r *recordRooms) rescan() {
	for range 3 {
		r.mu.Lock()
		epoch := r.epoch
		r.mu.Unlock()
		all, err := r.rs.records.ownIDs(r.cfg.Self)
		if err != nil {
			r.b.log.Error("chat records: the own records do not list", "err", err)
			return
		}
		own := map[string]ownInfo{}
		for _, id := range all {
			if rec, err := r.record(id); err == nil && rec != nil && !rec.Deleted {
				own[id] = ownInfo{name: rec.Name, cut: rec.Cut}
			}
		}
		r.mu.Lock()
		if r.epoch == epoch {
			r.own = own
			r.mu.Unlock()
			return
		}
		r.mu.Unlock()
	}
}

// pageIDs is the live rooms made on the page, by cut then id, with their
// names.
func (r *recordRooms) pageIDs() ([]string, map[string]string) {
	r.mu.Lock()
	type one struct {
		id  string
		cut time.Time
	}
	var list []one
	names := map[string]string{}
	for id, in := range r.own {
		if in.name != "" {
			list = append(list, one{id, in.cut})
			names[id] = in.name
		}
	}
	r.mu.Unlock()
	slices.SortFunc(list, func(a, b one) int {
		if c := a.cut.Compare(b.cut); c != 0 {
			return c
		}
		return strings.Compare(a.id, b.id)
	})
	out := make([]string, len(list))
	for i, o := range list {
		out[i] = o.id
	}
	return out, names
}

// pageKeys is the keys of the live rooms made on the page, in pageIDs'
// order.
func (r *recordRooms) pageKeys() []string {
	idList, _ := r.pageIDs()
	out := make([]string, len(idList))
	for i, id := range idList {
		out[i] = keyPage + r.hexOf(id)
	}
	return out
}

// retiredKeys is the keys of the live standing records the standing set
// does not want now, by id: retired rooms, which operators still read.
func (r *recordRooms) retiredKeys() []string {
	s := r.set()
	r.mu.Lock()
	var list []string
	for id, in := range r.own {
		if in.name == "" {
			list = append(list, id)
		}
	}
	r.mu.Unlock()
	slices.Sort(list)
	var out []string
	for _, id := range list {
		if s != nil {
			if _, wanted := s.Room(id); wanted {
				continue
			}
		}
		out = append(out, keyRetired+r.hexOf(id))
	}
	return out
}

// pageRecord is the live record of the room made on the page key; false
// for any other key.
func (r *recordRooms) pageRecord(key string) (*identity.Record, bool) {
	if !isPageKey(key) {
		return nil, false
	}
	id, ok := r.keyID(key)
	if !ok {
		return nil, false
	}
	rec, err := r.record(id)
	if err != nil || rec == nil || rec.Deleted || rec.Name == "" {
		return nil, false
	}
	return rec, true
}

// memberOK reports whether p may be a member of a room made on the page
// now (bookMember: the page's table), and was so when its span opened at
// since: a spawned agent created after since is another agent of that
// name, not the one added.
func (r *recordRooms) memberOK(p rooms.Party, since time.Time) bool {
	created, word := r.b.bookMember(p)
	return word == "" && !created.After(since)
}

// ownParties is the parties of rec's own entry with an open span that may
// be members now, agents then people, each with its span's start.
func (r *recordRooms) ownParties(rec *identity.Record) ([]rooms.Party, map[rooms.Party]time.Time) {
	m, ok := rec.Entry(r.cfg.Self)
	if !ok || !m.Open() {
		return nil, nil
	}
	var out []rooms.Party
	since := map[rooms.Party]time.Time{}
	add := func(p rooms.Party, s identity.PartySpan) {
		if s.Open() && r.memberOK(p, s.Since) {
			out = append(out, p)
			since[p] = s.Since
		}
	}
	for _, a := range m.Agents {
		add(rooms.Agent(a.Name), a)
	}
	for _, l := range m.People {
		add(rooms.User(l.Name), l)
	}
	return out, since
}

func (r *recordRooms) pageMembers(key string) ([]rooms.Party, bool) {
	rec, ok := r.pageRecord(key)
	if !ok {
		return nil, false
	}
	m, _ := r.ownParties(rec)
	if m == nil {
		m = []rooms.Party{}
	}
	return m, true
}

func (r *recordRooms) pageMember(key string, p rooms.Party) bool {
	m, _ := r.pageMembers(key)
	return slices.Contains(m, normLocal(p))
}

// pageMay is May for a room made on the page: a member posts and reads; an
// operator reads every one.
func (r *recordRooms) pageMay(p rooms.Party, act rooms.Action, key string) bool {
	if act != rooms.Post && act != rooms.Read {
		return false
	}
	p = normLocal(p)
	m, ok := r.pageMembers(key)
	switch {
	case !ok:
		return false
	case slices.Contains(m, p):
		return true
	}
	return act == rooms.Read && p.Kind == rooms.KindUser && r.table.Tier(p.Name) == rooms.TierOperator
}

// retiredRecord is the live record of the retired standing room key.
func (r *recordRooms) retiredRecord(key string) (*identity.Record, bool) {
	if !isRetiredKey(key) {
		return nil, false
	}
	id, ok := r.keyID(key)
	if !ok {
		return nil, false
	}
	if s := r.set(); s != nil {
		if _, wanted := s.Room(id); wanted {
			return nil, false
		}
	}
	rec, err := r.record(id)
	if err != nil || rec == nil || rec.Deleted || rec.Name != "" {
		return nil, false
	}
	return rec, true
}

// retiredMay is May for a retired room: an operator reads it; nobody posts.
func (r *recordRooms) retiredMay(p rooms.Party, act rooms.Action, key string) bool {
	_, ok := r.retiredRecord(key)
	return ok && act == rooms.Read && p.Kind == rooms.KindUser && r.table.Tier(p.Name) == rooms.TierOperator
}

// retiredMembers is the operators whose spans the retire kept open.
func (r *recordRooms) retiredMembers(key string) ([]rooms.Party, bool) {
	rec, ok := r.retiredRecord(key)
	if !ok {
		return nil, false
	}
	out := []rooms.Party{}
	if m, ok := rec.Entry(r.cfg.Self); ok {
		for _, l := range m.People {
			if l.Open() && r.table.Tier(l.Name) == rooms.TierOperator {
				out = append(out, rooms.User(l.Name))
			}
		}
	}
	return out, true
}

// roomName is the name the page and the envelope give an own room that is
// not standing: a page room's record name, or a retired room's words.
func (r *recordRooms) roomName(key string) (string, bool) {
	if rec, ok := r.pageRecord(key); ok {
		return rec.Name, true
	}
	if isRetiredKey(key) {
		h := strings.TrimPrefix(key, keyRetired)
		return "retired room " + h[:min(8, len(h))], true
	}
	if id, ok := strings.CutPrefix(key, keyJoined); ok {
		return foreignRoomName(id), true
	}
	if rest, ok := strings.CutPrefix(key, keyRemote); ok {
		// remote/<agent>/<instance>: the pinned instance by its local name.
		if _, inst, ok := strings.Cut(rest, "/"); ok {
			return "remote " + r.pins.name(inst), true
		}
	}
	return "", false
}

// otherMembers is the agents of the other member instances of the room
// key (own or of another owner), from its record, each with its instance and the local name config
// gives it (never the other instance's own word): information for the page.
func (r *recordRooms) otherMembers(key string) []ChatMember {
	rec, err := r.record(r.b.roomID(key))
	if err != nil || rec == nil || rec.Deleted {
		return nil
	}
	var out []ChatMember
	for _, m := range rec.Members {
		if m.Instance == r.cfg.Self || !m.Open() {
			continue
		}
		label := r.pins.name(m.Instance)
		for _, a := range m.Agents {
			if a.Open() {
				out = append(out, ChatMember{Kind: string(rooms.KindAgent), Name: a.Name, Instance: m.Instance, InstanceName: label})
			}
		}
	}
	return out
}

// otherInstances is the open member instances of rec other than this one,
// with their open agents.
func (r *recordRooms) otherInstances(rec *identity.Record) map[string][]string {
	out := map[string][]string{}
	for _, m := range rec.Members {
		if m.Instance == r.cfg.Self || !m.Open() {
			continue
		}
		agents := []string{}
		for _, a := range m.Agents {
			if a.Open() {
				agents = append(agents, a.Name)
			}
		}
		out[m.Instance] = agents
	}
	return out
}

// ensurePage is ensure for a room made on the page: its record is not
// written here (only an operator's change writes it), but a record the
// server lacks or holds at a lower rev is put first, so a crash between
// the file and the PUT heals at the next post. A server ahead of the local
// file refuses, as for a standing room.
func (r *recordRooms) ensurePage(ctx context.Context, key string) error {
	id, ok := r.keyID(key)
	if !ok {
		return fmt.Errorf("chat records: %s is not a room made on the page", key)
	}
	if _, ok := r.pageRecord(key); !ok {
		return fmt.Errorf("chat records: %s has no live record", id)
	}
	return r.putIfBehind(ctx, id)
}

// putIfBehind puts the local record of id when the server lacks it or
// holds a lower rev, asking the server first when what it holds is not
// known since the start.
func (r *recordRooms) putIfBehind(ctx context.Context, id string) error {
	if err := r.aheadFailure(id); err != nil {
		return err
	}
	rec, err := r.record(id)
	if err != nil {
		return err
	}
	if rec == nil {
		return fmt.Errorf("chat records: %s has no record", id)
	}
	srv := r.serverOf(id)
	if !srv.Known {
		if srv = r.serverRecOf(ctx, id); !srv.Known {
			return fmt.Errorf("%w: %s", errServerUnknown, id)
		}
		r.serverHas(id, srv, true)
	}
	if err := aheadOf(srv, rec); err != nil {
		r.fail(id, err)
		return err
	}
	if srv.Rev < rec.Rev {
		if err := r.put(ctx, rec.Marshal()); err != nil {
			r.serverUnknown(id)
			r.fail(id, fmt.Errorf("%w: %w", errNotPut, err))
			return err
		}
		r.serverHas(id, serverRec{Known: true, Rev: rec.Rev, Digest: rec.DigestHex()}, false)
	}
	r.ok(id)
	return nil
}

// closedFor reports whether a delivery state for agent to in the own room
// id has no one to record: the room has no live record, or to's span in it
// is closed. The server refuses such a mark; it is not kept to retry.
func (r *recordRooms) closedFor(id string, to rooms.Party) bool {
	if !r.onRecords(id) {
		return false
	}
	rec, err := r.record(id)
	if err != nil {
		return false // tried again: the file may read later
	}
	return rec == nil || rec.Deleted || !rec.PartyOpen(r.idParty(to))
}

// pageWant is a room made on the page as a change leaves it: its name,
// this instance's agents and logins, and the other instances' agents.
type pageWant struct {
	name   string
	agents []string
	people []string
	others map[string][]string
	delete bool
}

// parties is w's own members as parties, agents then people.
func (w pageWant) parties() []rooms.Party {
	var out []rooms.Party
	for _, a := range w.agents {
		out = append(out, rooms.Agent(a))
	}
	for _, l := range w.people {
		out = append(out, rooms.User(l))
	}
	return out
}

// wantOf is rec as a pageWant: the own parties that may be members now
// (one that may not is dropped at the change: the prune of the book), and
// the other instances.
func (r *recordRooms) wantOf(rec *identity.Record) pageWant {
	w := pageWant{name: rec.Name, others: r.otherInstances(rec)}
	ps, _ := r.ownParties(rec)
	for _, p := range ps {
		if p.Kind == rooms.KindAgent {
			w.agents = append(w.agents, p.Name)
		} else {
			w.people = append(w.people, p.Name)
		}
	}
	return w
}

// errPageGone is a change of a room made on the page that has no live
// record.
var errPageGone = errors.New("chat records: no such room made on the page")

// writePage makes one change of the room made on the page id, under pageMu:
// change gets the room as it is (nil for a new id) and answers it as the
// change leaves it, or a refusal; then the record is signed and written to
// the local file, done runs (the change counts), and the record is put on
// the server. A put that fails leaves the change standing here, failed for
// the room until the repair or the next post there puts it. fresh is a new
// id: its server state is taken as empty (128 random bits); any other
// change needs the server's state, so nothing is signed above a server that
// is ahead.
func (r *recordRooms) writePage(ctx context.Context, id string, fresh bool, change func(prev *identity.Record) (pageWant, *refusal), done func()) (*identity.Record, *refusal) {
	r.pageMu.Lock()
	defer r.pageMu.Unlock()
	unavailable := func(err error) *refusal {
		r.b.audit("rooms", "broker", "error", "room made on the page "+id+": "+err.Error())
		return roomRefusal(http.StatusServiceUnavailable, ReasonRoomUnavailable, "the room's record cannot be written now; nothing changed")
	}
	prev, err := r.record(id)
	if err != nil {
		return nil, unavailable(err)
	}
	srv := serverRec{Known: true}
	switch {
	case fresh && prev != nil:
		return nil, unavailable(errors.New("a new room's id is taken"))
	case !fresh && (prev == nil || prev.Deleted || prev.Name == ""):
		return nil, refusedNoPageRoom
	case !fresh:
		if err := r.aheadFailure(id); err != nil {
			return nil, unavailable(err)
		}
		if srv = r.serverOf(id); !srv.Known {
			if srv = r.serverRecOf(ctx, id); !srv.Known {
				return nil, unavailable(fmt.Errorf("%w: %s", errServerUnknown, id))
			}
			r.serverHas(id, srv, true)
		}
	}
	want, rf := change(prev)
	if rf != nil {
		return nil, rf
	}
	now := r.b.now()
	var next identity.Record
	if want.delete {
		next = identity.NewTombstone(id, 1, signedNow(now), r.trustNow().SelfKey)
	} else {
		var unpinned []string
		next, _, unpinned = nextRecord(prev, id, r.wantMap(want), r.trustNow(), now)
		if len(unpinned) > 0 {
			return nil, roomRefusal(http.StatusBadRequest, ReasonRoomBadMember, "an instance this one does not pin: "+strings.Join(unpinned, ", "))
		}
		next.Name = want.name
	}
	w := r.write(srv)
	w.Page, w.Now = true, now // the time the spans start at: never before cut
	rec, _, err := r.rs.records.signOwn(w, next)
	if err != nil {
		r.forget(id)
		if errors.Is(err, errServerAhead) {
			r.fail(id, err)
		}
		return nil, unavailable(err)
	}
	r.wrote(rec)
	what := "update"
	switch {
	case prev == nil:
		what = "new"
	case rec.Deleted:
		what = "tombstone"
	}
	r.audit(what, id, nil)
	if done != nil {
		done()
	}
	if err := r.put(ctx, rec.Marshal()); err != nil {
		r.serverUnknown(id)
		r.fail(id, fmt.Errorf("%w: %w", errNotPut, err))
		return rec, nil
	}
	r.serverHas(id, serverRec{Known: true, Rev: rec.Rev, Digest: rec.DigestHex()}, false)
	r.ok(id)
	return rec, nil
}

// prunePages closes, in every live room made on the page, the spans of
// members that may no longer be members (a destroyed, sealed or removed
// agent; a login that is no operator or listed contact now), as the book's
// prune did at start and at each destroy: one called again later joins
// again, from then. It runs after each reconcile, under pageMu; a room
// whose server state is not known is left for the next pass.
func (r *recordRooms) prunePages(server func(id string) serverRec) []roomFailure {
	idList, _ := r.pageIDs()
	var failed []roomFailure
	for _, id := range idList {
		// Read under pageMu: a change that ran since the list is built on.
		r.pageMu.Lock()
		rec, err := r.record(id)
		if err != nil || rec == nil || rec.Deleted || rec.Name == "" {
			r.pageMu.Unlock()
			continue
		}
		want := r.wantOf(rec)
		now := r.b.now()
		next, _, _ := nextRecord(rec, id, r.wantMap(want), r.trustNow(), now)
		next.Name = rec.Name
		if sameContent(rec, &next) {
			r.pageMu.Unlock()
			continue
		}
		srv := server(id)
		if !srv.Known {
			r.pageMu.Unlock()
			failed = append(failed, roomFailure{ID: id, Err: fmt.Errorf("prune: %w: %s", errServerUnknown, id)})
			continue
		}
		w := r.write(srv)
		w.Page, w.Now = true, now
		out, _, err := r.rs.records.signOwn(w, next)
		r.pageMu.Unlock()
		if err != nil {
			r.forget(id)
			failed = append(failed, roomFailure{ID: id, Err: fmt.Errorf("prune: %w", err)})
			continue
		}
		r.wrote(out)
		r.audit("prune", id, nil)
	}
	return failed
}

// wantMap is w as nextRecord's want.
func (r *recordRooms) wantMap(w pageWant) map[string]*partyWant {
	self := newPartyWant()
	for _, a := range w.agents {
		self.agents[a] = true
	}
	for _, l := range w.people {
		self.people[strings.ToLower(l)] = true
	}
	all := map[string]*partyWant{r.cfg.Self: self}
	for inst, agents := range w.others {
		pw := newPartyWant()
		for _, a := range agents {
			pw.agents[a] = true
		}
		all[inst] = pw
	}
	return all
}

// pinned is the pinned instances, sorted.
func (r *recordRooms) pinned() []string {
	return slices.Sorted(maps.Keys(r.trustNow().Pins))
}
