package chatserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
)

// pageBudget is what the messages of one page may take, encoded: the
// response cap less room for the envelope. One message always fits (16,000
// characters at six bytes each, and its states).
const pageBudget = MaxResponse - 4<<10

// roomAccess is the room a request touches and the store it lives in: the
// caller's own room, or a shared room of the server the caller is a member
// of.
type roomAccess struct {
	id    string
	store *msgstore.Store
	// shared is the shared room, nil for the caller's own room; me is the
	// caller's membership of it.
	shared *SharedRoom
	me     SharedMember
	// st is the shared store's tenant: its write lock and its quota.
	st *tenant
}

// roomOf is the request's room, refused unless it is a room id of the
// caller's instance, or a shared room the caller is a member of. No other
// instance's room is ever reachable, and a shared room answers a non-member
// as it answers a room that does not exist.
func (s *Server) roomOf(w http.ResponseWriter, r *http.Request, who Caller, ten *tenant) (roomAccess, bool) {
	id := r.PathValue("room")
	acc, status, word, why := s.accessTo(id, who, ten)
	if status != 0 {
		refuse(w, status, word, why)
		return roomAccess{}, false
	}
	return acc, true
}

// accessTo resolves room id for the caller; status is 0 when it may be
// touched.
func (s *Server) accessTo(id string, who Caller, ten *tenant) (acc roomAccess, status int, word, why string) {
	owner, ok := ids.RoomOwner(id)
	if !ok {
		return roomAccess{}, http.StatusBadRequest, WordBadRequest, "not a room id"
	}
	if owner == who.Instance {
		return roomAccess{id: id, store: ten.store}, 0, "", ""
	}
	if s.book != nil && owner == s.serverID {
		if sr, ok := s.book.get(id); ok {
			if me, ok := sr.member(who.Instance); ok {
				return roomAccess{id: id, store: s.sharedT.store, shared: &sr, me: me, st: s.sharedT}, 0, "", ""
			}
		}
		return roomAccess{}, http.StatusForbidden, WordForbidden, "not a room this instance may use"
	}
	return roomAccess{}, http.StatusForbidden, WordForbidden, "the room belongs to another instance"
}

// served reports whether the server serves the instance now.
func (s *Server) served(instance string) bool {
	s.tenantsMu.RLock()
	defer s.tenantsMu.RUnlock()
	_, ok := s.tenants[instance]
	return ok
}

// inRoom parses a party that a message of a shared room names (an addressee,
// or a recipient with a delivery state) and says whether it may be named
// there: a user or an allowed agent of a member instance.
func inRoom(w http.ResponseWriter, acc roomAccess, s, what string) (ids.Party, bool) {
	p, ok := ids.ParseParty(s)
	if !ok || p.Kind != ids.KindAgent && p.Kind != ids.KindUser {
		refuse(w, http.StatusBadRequest, WordBadRequest, what+" is not a party")
		return ids.Party{}, false
	}
	m, ok := acc.shared.member(p.Instance)
	if !ok || !m.allows(p) {
		refuse(w, http.StatusForbidden, WordForbidden, what+" is not allowed in this room")
		return ids.Party{}, false
	}
	return p, true
}

// party parses a party string of the caller's instance, of one of kinds.
// A party of another instance is forbidden; anything else malformed is a
// bad request.
func party(w http.ResponseWriter, who Caller, s, what string, kinds ...string) bool {
	p, ok := ids.ParseParty(s)
	if !ok {
		refuse(w, http.StatusBadRequest, WordBadRequest, what+" is not a party")
		return false
	}
	if p.Instance != who.Instance {
		refuse(w, http.StatusForbidden, WordForbidden, what+" is a party of another instance")
		return false
	}
	for _, k := range kinds {
		if p.Kind == k {
			return true
		}
	}
	refuse(w, http.StatusBadRequest, WordBadRequest, what+" is not a party of the right kind")
	return false
}

// messageID refuses an id that is not a message id of the caller.
func messageID(w http.ResponseWriter, who Caller, id, what string) bool {
	inst, ok := ids.MessageInstance(id)
	if !ok {
		refuse(w, http.StatusBadRequest, WordBadRequest, what+" is not a message id")
		return false
	}
	if inst != who.Instance {
		refuse(w, http.StatusForbidden, WordForbidden, what+" is a message id of another instance")
		return false
	}
	return true
}

// post stores one signed message with its recipients' first delivery
// states. Every id and party in it must be the caller's; with the caller's
// key known, the signature must verify. The store numbers it and is
// idempotent on its id.
func (s *Server) post(w http.ResponseWriter, r *http.Request) {
	if s.cfg.RecordsRequired {
		s.postRecords(w, r)
		return
	}
	who, ten, ok := s.tenantOf(w, r)
	if !ok {
		return
	}
	acc, ok := s.roomOf(w, r, who, ten)
	if !ok {
		return
	}
	rm := acc.id
	var m msgstore.Message
	size, ok := decodeN(w, r, &m)
	if !ok {
		return
	}
	if m.Room != rm {
		refuse(w, http.StatusBadRequest, WordBadRequest, "the message names another room")
		return
	}
	if !messageID(w, who, m.ID, "the id") {
		return
	}
	if m.Imported {
		if acc.shared != nil {
			refuse(w, http.StatusBadRequest, WordBadRequest, "nothing is imported into a shared room")
			return
		}
		s.postImported(w, who, ten, m, size)
		return
	}
	switch m.Kind {
	case msgstore.KindMsg:
		if !party(w, who, m.From, "the sender", ids.KindAgent, ids.KindUser) {
			return
		}
		if acc.shared != nil {
			if _, ok := inRoom(w, acc, m.From, "the sender"); !ok {
				return
			}
		}
	case msgstore.KindSystem:
		if acc.shared != nil {
			refuse(w, http.StatusBadRequest, WordBadRequest, "a shared room takes messages only")
			return
		}
		if m.From != (ids.Party{Kind: ids.KindSystem, Instance: who.Instance}).String() {
			refuse(w, http.StatusBadRequest, WordBadRequest, "a system message is from the instance's system party")
			return
		}
	default:
		refuse(w, http.StatusBadRequest, WordBadRequest, "the kind must be msg or system")
		return
	}
	// A key is a person's idempotency key: only a user's post carries one.
	if m.Key != "" {
		if p, _ := ids.ParseParty(m.From); m.Kind != msgstore.KindMsg || p.Kind != ids.KindUser {
			refuse(w, http.StatusBadRequest, WordBadRequest, "only a user's message carries a key")
			return
		}
	}
	if acc.shared != nil && m.Tier != "" {
		refuse(w, http.StatusBadRequest, WordBadRequest, "a message in a shared room has no tier")
		return
	}
	switch m.Tier {
	case "", "operator", "contact":
	default:
		refuse(w, http.StatusBadRequest, WordBadRequest, "the tier must be operator, contact or none")
		return
	}
	if len(m.To) > msgstore.MaxParties || len(m.States) > msgstore.MaxParties {
		refuse(w, http.StatusBadRequest, WordBadRequest, fmt.Sprintf("a message names at most %d parties", msgstore.MaxParties))
		return
	}
	for _, p := range m.To {
		if acc.shared != nil {
			if _, ok := inRoom(w, acc, p, "an addressed party"); !ok {
				return
			}
		} else if !party(w, who, p, "an addressed party", ids.KindAgent, ids.KindUser) {
			return
		}
	}
	for p, st := range m.States {
		if acc.shared != nil {
			// Another instance's agent starts pending: its own broker moves it.
			pp, ok := inRoom(w, acc, p, "a recipient")
			if !ok {
				return
			}
			if pp.Kind != ids.KindAgent || pp.Instance != who.Instance && st != msgstore.StatePending {
				refuse(w, http.StatusBadRequest, WordBadRequest, "a recipient of another instance starts pending")
				return
			}
		} else if !party(w, who, p, "a recipient", ids.KindAgent) {
			return
		}
	}
	if who.Key != nil && !identity.VerifyMessage(who.Key, identity.MessageFields{
		ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text,
	}, m.Sig) {
		refuse(w, http.StatusForbidden, WordForbidden, "the signature does not verify")
		return
	}
	if acc.shared != nil {
		// The poster pays its post rate; the shared store pays its size.
		acc.st.write.Lock()
		defer acc.st.write.Unlock()
		// The room may have changed since the checks above (a member taken
		// out, an agent unlisted): a post that raced it is refused.
		if cur, ok := s.book.get(rm); !ok || !sameMembers(cur.Members, acc.shared.Members) {
			refuse(w, http.StatusConflict, WordConflict, "the room changed: try again")
			return
		}
		has, err := acc.store.HasRoom(rm)
		if err != nil {
			storeErr(w, "post", err)
			return
		}
		if !ten.charge(w, s.now(), true, int64(size), false) || !acc.st.charge(w, s.now(), true, int64(size), !has) {
			return
		}
	} else {
		ten.write.Lock()
		defer ten.write.Unlock()
		newRoom := false
		if ten.quota != nil {
			has, err := ten.store.HasRoom(rm)
			if err != nil {
				storeErr(w, "post", err)
				return
			}
			newRoom = !has
		}
		if !ten.charge(w, s.now(), true, int64(size), newRoom) {
			return
		}
	}
	stored, err := acc.store.Post(m)
	if errors.Is(err, msgstore.ErrKeyReused) {
		writeStatus(w, http.StatusConflict, ErrorAnswer{Error: WordKeyReused, Message: &stored})
		return
	}
	if err != nil {
		storeErr(w, "post", err)
		return
	}
	writeJSON(w, PostAnswer{Seq: stored.Seq})
}

// postImported stores one row of old hub history (plan 5.2): an ordinary
// write by the room's owner, from a user or an agent of the caller, with
// no kind, tier, key, addressees or states, and with the caller's key
// known, a signature in the import form. The store numbers it and is
// idempotent on its id, so an import run again stores nothing twice.
func (s *Server) postImported(w http.ResponseWriter, who Caller, ten *tenant, m msgstore.Message, size int) {
	if !party(w, who, m.From, "the sender", ids.KindAgent, ids.KindUser) {
		return
	}
	if m.Kind != "" || m.Tier != "" || m.Key != "" || len(m.To) != 0 || len(m.States) != 0 {
		refuse(w, http.StatusBadRequest, WordBadRequest, "an imported row has no kind, tier, key, addressees or states")
		return
	}
	if who.Key != nil && !identity.VerifyImport(who.Key, identity.ImportFields{
		ID: m.ID, Room: m.Room, From: m.From, Time: m.Time, Text: m.Text,
	}, m.Sig) {
		refuse(w, http.StatusForbidden, WordForbidden, "the signature does not verify")
		return
	}
	ten.write.Lock()
	defer ten.write.Unlock()
	newRoom := false
	if ten.quota != nil {
		has, err := ten.store.HasRoom(m.Room)
		if err != nil {
			storeErr(w, "post", err)
			return
		}
		newRoom = !has
	}
	if !ten.charge(w, s.now(), true, int64(size), newRoom) {
		return
	}
	stored, err := ten.store.Post(m)
	if err != nil {
		storeErr(w, "post", err)
		return
	}
	writeJSON(w, PostAnswer{Seq: stored.Seq})
}

// history answers a page of a room by sequence number: before, after and
// limit, each at most once, nothing else. The page is trimmed to fit the
// response cap, and More is then set.
func (s *Server) history(w http.ResponseWriter, r *http.Request) {
	if s.cfg.RecordsRequired {
		s.historyRecords(w, r)
		return
	}
	who, ten, ok := s.tenantOf(w, r)
	if !ok {
		return
	}
	acc, ok := s.roomOf(w, r, who, ten)
	if !ok || !noBody(w, r) {
		return
	}
	rm := acc.id
	before, after, limit, ok := pageQuery(r.URL)
	if !ok {
		refuse(w, http.StatusBadRequest, WordBadRequest, "the query takes before, after and limit (1 to 200), each once")
		return
	}
	msgs, more, err := acc.store.Page(rm, before, after, limit)
	if err != nil {
		storeErr(w, "history", err)
		return
	}
	forward := after != 0 && before == 0
	msgs, trimmed := trimPage(msgs, forward)
	if msgs == nil {
		msgs = []msgstore.Message{}
	}
	writeJSON(w, Page{Messages: msgs, More: more || trimmed})
}

// pageQuery parses the history query strictly: decimal numbers, each key
// once, no other key. limit 0 (absent) means the most.
func pageQuery(u *url.URL) (before, after uint64, limit int, ok bool) {
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return 0, 0, 0, false
	}
	num := func(k string, max uint64) (uint64, bool) {
		v, there := q[k]
		if !there {
			return 0, true
		}
		// Plain decimal: no sign, no leading zero, so one number has one
		// spelling.
		if len(v) != 1 || v[0] == "" || v[0][0] < '0' || v[0][0] > '9' || len(v[0]) > 1 && v[0][0] == '0' {
			return 0, false
		}
		n, err := strconv.ParseUint(v[0], 10, 64)
		return n, err == nil && n <= max
	}
	for k := range q {
		if k != "before" && k != "after" && k != "limit" {
			return 0, 0, 0, false
		}
	}
	b, ok1 := num("before", ^uint64(0))
	a, ok2 := num("after", ^uint64(0))
	l, ok3 := num("limit", MaxPage)
	if !ok1 || !ok2 || !ok3 {
		return 0, 0, 0, false
	}
	if _, there := q["limit"]; there && l == 0 {
		return 0, 0, 0, false
	}
	return b, a, int(l), true
}

// trimPage keeps what fits pageBudget: the oldest of a page read forward,
// the newest of one read back. trimmed says messages were dropped.
func trimPage(msgs []msgstore.Message, forward bool) ([]msgstore.Message, bool) {
	size := 0
	fits := func(m msgstore.Message) bool {
		b, err := json.Marshal(m)
		if err != nil {
			return false
		}
		if size+len(b)+1 > pageBudget {
			return false
		}
		size += len(b) + 1
		return true
	}
	if forward {
		for i, m := range msgs {
			if !fits(m) {
				return msgs[:i], true
			}
		}
		return msgs, false
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		if !fits(msgs[i]) {
			return msgs[i+1:], true
		}
	}
	return msgs, false
}

// mark moves a read mark of one of the caller's parties, or the delivery
// state of one of the caller's agents on one of its messages.
func (s *Server) mark(w http.ResponseWriter, r *http.Request) {
	if s.cfg.RecordsRequired {
		s.markRecords(w, r)
		return
	}
	who, ten, ok := s.tenantOf(w, r)
	if !ok {
		return
	}
	acc, ok := s.roomOf(w, r, who, ten)
	if !ok {
		return
	}
	rm := acc.id
	// In a shared room the message a mark names may be another instance's.
	msgOK := func(id, what string) bool {
		if acc.shared != nil {
			if !ids.ValidMessage(id) {
				refuse(w, http.StatusBadRequest, WordBadRequest, what+" is not a message id")
				return false
			}
			return true
		}
		return messageID(w, who, id, what)
	}
	var mk Mark
	size, ok := decodeN(w, r, &mk)
	if !ok {
		return
	}
	var err error
	switch mk.Kind {
	case MarkRead:
		if mk.ID != "" || mk.Party != "" || mk.State != "" {
			refuse(w, http.StatusBadRequest, WordBadRequest, "a read mark takes reader and upto only")
			return
		}
		if !party(w, who, mk.Reader, "the reader", ids.KindAgent, ids.KindUser) || !msgOK(mk.Upto, "upto") {
			return
		}
		if !ten.charge(w, s.now(), false, int64(size), false) {
			return
		}
		err = acc.store.MarkRead(rm, mk.Reader, mk.Upto)
	case MarkDelivery:
		if mk.Reader != "" || mk.Upto != "" {
			refuse(w, http.StatusBadRequest, WordBadRequest, "a delivery state takes id, party and state only")
			return
		}
		if !msgOK(mk.ID, "the id") || !party(w, who, mk.Party, "the recipient", ids.KindAgent) {
			return
		}
		if !msgstore.ValidState(mk.State) {
			refuse(w, http.StatusBadRequest, WordBadRequest, "not a delivery state")
			return
		}
		if !ten.charge(w, s.now(), false, int64(size), false) {
			return
		}
		err = acc.store.SetState(rm, mk.ID, mk.Party, mk.State)
	default:
		refuse(w, http.StatusBadRequest, WordBadRequest, "the kind must be read or delivery")
		return
	}
	if err != nil {
		storeErr(w, "mark", err)
		return
	}
	writeJSON(w, struct{}{})
}

// summary answers, for one of the caller's parties and up to
// MaxSummaryRooms of the caller's rooms, each room's unread count and its
// last messages' ids. No text.
func (s *Server) summary(w http.ResponseWriter, r *http.Request) {
	if s.cfg.RecordsRequired {
		s.summaryRecords(w, r)
		return
	}
	who, ten, ok := s.tenantOf(w, r)
	if !ok {
		return
	}
	var req SummaryRequest
	if !decode(w, r, &req) {
		return
	}
	if !party(w, who, req.Reader, "the reader", ids.KindAgent, ids.KindUser) {
		return
	}
	if len(req.Rooms) > MaxSummaryRooms {
		refuse(w, http.StatusBadRequest, WordBadRequest, fmt.Sprintf("at most %d rooms", MaxSummaryRooms))
		return
	}
	out := SummaryAnswer{Rooms: make(map[string]Summary, len(req.Rooms))}
	for _, rm := range req.Rooms {
		acc, status, word, why := s.accessTo(rm, who, ten)
		if status != 0 {
			refuse(w, status, word, why)
			return
		}
		if _, dup := out.Rooms[rm]; dup {
			refuse(w, http.StatusBadRequest, WordBadRequest, "a room named twice")
			return
		}
		sum, err := acc.store.Summary(rm, req.Reader)
		if err != nil {
			storeErr(w, "summary", err)
			return
		}
		since := sum.OtherSinceOwn
		if len(since) > MaxSinceOwn {
			since = since[len(since)-MaxSinceOwn:]
		}
		out.Rooms[rm] = Summary{Unread: sum.Unread, Read: sum.Read, LastOwn: sum.LastOwn, LastOther: sum.LastOther,
			OtherSinceOwn: since}
	}
	writeJSON(w, out)
}

// The routes of messages and marks with records required (design 3.1).
// Every room is reached through its record, in its owner's store; a room
// with no record is not found. The owner's write lock is held from the
// record check to the store's write, so a record change cannot race a
// post or a mark.

// roomView is the caller's stand in a room: the record it is served, the
// owner's store, and the bounds of the rows it may read.
type roomView struct {
	id    string
	owner *tenant
	v     view
	rec   *identity.Record
	b     bounds
}

// seqOff is what the caller's sequence numbers are less than the store's:
// a member's numbers start after the room's top when its span opened, so
// they do not tell how many rows came before it.
func (rv roomView) seqOff() uint64 {
	if rv.v == viewOwner {
		return 0
	}
	return rv.b.lo
}

// relative is m as the caller is served it: its number less seqOff, or 0
// for a row before the caller's first bound.
func (rv roomView) relative(m msgstore.Message) msgstore.Message {
	if off := rv.seqOff(); m.Seq > off {
		m.Seq -= off
	} else {
		m.Seq = 0
	}
	return m
}

// resolve is the request's room for who, or answers the refusal: 400 for an
// id that is not a room id, 404 for a room with no record or one where the
// caller has no entry, 403 for a past member when open is set (a write).
func (s *Server) resolve(w http.ResponseWriter, id string, who Caller, write bool) (roomView, bool) {
	t, ok := s.ownerOf(w, id)
	if !ok {
		return roomView{}, false
	}
	v, rec, _, bd, err := t.recs.served(id, who.Instance, s.now())
	switch {
	case err != nil:
		slog.Error("chat server: read a record", "err", err)
		refuse(w, http.StatusInternalServerError, WordStore, "")
		return roomView{}, false
	case v == viewNone:
		refuse(w, http.StatusNotFound, WordNotFound, "")
		return roomView{}, false
	case write && v == viewPast:
		refuse(w, http.StatusForbidden, WordForbidden, "this instance's span in the room is closed")
		return roomView{}, false
	case write && rec.Deleted:
		refuse(w, http.StatusGone, WordDeleted, "the room is deleted")
		return roomView{}, false
	}
	return roomView{id: id, owner: t, v: v, rec: rec, b: bd}, true
}

// openParty parses a party string that a message names and requires an
// open span of it in rec: an agent or a user of any member instance.
func openParty(w http.ResponseWriter, rec *identity.Record, s, what string, kinds ...string) (ids.Party, bool) {
	p, ok := ids.ParseParty(s)
	if !ok || !slices.Contains(kinds, p.Kind) {
		refuse(w, http.StatusBadRequest, WordBadRequest, what+" is not a party of the right kind")
		return ids.Party{}, false
	}
	if !rec.PartyOpen(p) {
		refuse(w, http.StatusForbidden, WordForbidden, what+" has no open span in the room's record")
		return ids.Party{}, false
	}
	return p, true
}

// lineOverhead is what a stored line may hold beyond its request's body
// (the room, the time, the top, the field names), so a guest's count is
// never below the bytes its lines hold; a scan counts the lines exactly.
const lineOverhead = 256

// guestCharge checks, for a write of who in the owner's store, the owner's
// store bound, a guest's share and the poster's hourly rate, in that order,
// so a refused write counts nothing. Caller holds the owner's write lock.
func (s *Server) guestCharge(w http.ResponseWriter, rv roomView, who Caller, ten *tenant, post bool, n int64) bool {
	now := s.now()
	if !rv.owner.fits(w, now) {
		return false
	}
	if who.Instance != rv.owner.instance && rv.owner.guests != nil {
		pm, am := rv.owner.guestBounds()
		if !rv.owner.guests.allow(w, who.Instance, n+lineOverhead, now, pm, am) {
			return false
		}
	}
	return ten.rate(w, now, post, n)
}

// guestCount adds an accepted write of n bytes to the owner's store size
// and, for a guest, to its share.
func (s *Server) guestCount(rv roomView, who Caller, n int64) {
	if rv.owner.quota != nil {
		rv.owner.grow(n)
	}
	if who.Instance != rv.owner.instance && rv.owner.guests != nil {
		rv.owner.guests.add(rv.id, who.Instance, n+lineOverhead, s.now())
	}
}

// postRecords stores one signed message (3.1): the owner and open members
// post; a past member is refused, anyone else does not find the room. The
// sender is an open party of the caller (or the owner's system party in a
// room with no other open instance, 2.4), every addressee and recipient an
// open party, the time inside the clock's skew and not before cut, the
// signature the caller's pinned key's.
func (s *Server) postRecords(w http.ResponseWriter, r *http.Request) {
	who, ten, ok := s.tenantOf(w, r)
	if !ok {
		return
	}
	id := r.PathValue("room")
	owner, ok := s.ownerOf(w, id)
	if !ok {
		return
	}
	var m msgstore.Message
	size, ok := decodeN(w, r, &m)
	if !ok {
		return
	}
	owner.write.Lock()
	defer owner.write.Unlock()
	rv, ok := s.resolve(w, id, who, true)
	if !ok {
		return
	}
	rec := rv.rec
	if m.Room != id {
		refuse(w, http.StatusBadRequest, WordBadRequest, "the message names another room")
		return
	}
	if !messageID(w, who, m.ID, "the id") {
		return
	}
	key := s.pinKey(who.Instance)
	if key == nil {
		refuse(w, http.StatusForbidden, WordForbidden, "the server pins no key of this instance")
		return
	}
	if m.Time.Before(rec.Cut) {
		refuse(w, http.StatusBadRequest, WordBadRequest, "the message is older than the room's cut")
		return
	}
	if m.Imported {
		// 2.4: imported rows only in a room the caller owns, from one of
		// its parties with a span that holds the row's time.
		if rv.v != viewOwner {
			refuse(w, http.StatusForbidden, WordForbidden, "only the room's owner imports")
			return
		}
		if !party(w, who, m.From, "the sender", ids.KindAgent, ids.KindUser) {
			return
		}
		if p, _ := ids.ParseParty(m.From); !rec.PartyAt(p, m.Time) {
			refuse(w, http.StatusForbidden, WordForbidden, "the sender has no span that holds the row's time")
			return
		}
		if m.Time.After(s.now().Add(identity.RecordSkew)) {
			refuse(w, http.StatusBadRequest, WordBadRequest, "an imported row is not dated ahead of the server's clock")
			return
		}
		if m.Kind != "" || m.Tier != "" || m.Key != "" || len(m.To) != 0 || len(m.States) != 0 {
			refuse(w, http.StatusBadRequest, WordBadRequest, "an imported row has no kind, tier, key, addressees or states")
			return
		}
		if !identity.VerifyImport(key, identity.ImportFields{ID: m.ID, Room: m.Room, From: m.From, Time: m.Time, Text: m.Text}, m.Sig) {
			refuse(w, http.StatusForbidden, WordForbidden, "the signature does not verify")
			return
		}
		s.storePost(w, rv, who, ten, m, size)
		return
	}
	if d := s.now().Sub(m.Time); d > identity.RecordSkew || d < -identity.RecordSkew {
		refuse(w, http.StatusBadRequest, WordBadRequest, "the message's time is outside the server's clock skew")
		return
	}
	switch m.Kind {
	case msgstore.KindMsg:
		if !party(w, who, m.From, "the sender", ids.KindAgent, ids.KindUser) {
			return
		}
		if p, _ := ids.ParseParty(m.From); !rec.PartyOpen(p) {
			refuse(w, http.StatusForbidden, WordForbidden, "the sender has no open span in the room's record")
			return
		}
	case msgstore.KindSystem:
		if m.From != (ids.Party{Kind: ids.KindSystem, Instance: who.Instance}).String() {
			refuse(w, http.StatusBadRequest, WordBadRequest, "a system message is from the instance's system party")
			return
		}
		if !rec.SystemRowAllowed(who.Instance, m.Time) {
			refuse(w, http.StatusForbidden, WordForbidden, "a system row is the owner's, in a room with no other open instance")
			return
		}
	default:
		refuse(w, http.StatusBadRequest, WordBadRequest, "the kind must be msg or system")
		return
	}
	if m.Key != "" {
		if p, _ := ids.ParseParty(m.From); m.Kind != msgstore.KindMsg || p.Kind != ids.KindUser {
			refuse(w, http.StatusBadRequest, WordBadRequest, "only a user's message carries a key")
			return
		}
	}
	// The tier is signed and carries no meaning here (1.4).
	switch m.Tier {
	case "", "operator", "contact":
	default:
		refuse(w, http.StatusBadRequest, WordBadRequest, "the tier must be operator, contact or none")
		return
	}
	if len(m.To) > msgstore.MaxParties || len(m.States) > msgstore.MaxParties {
		refuse(w, http.StatusBadRequest, WordBadRequest, fmt.Sprintf("a message names at most %d parties", msgstore.MaxParties))
		return
	}
	for _, p := range m.To {
		if _, ok := openParty(w, rec, p, "an addressed party", ids.KindAgent, ids.KindUser); !ok {
			return
		}
	}
	for p, st := range m.States {
		pp, ok := openParty(w, rec, p, "a recipient", ids.KindAgent)
		if !ok {
			return
		}
		// Another instance's agent starts pending: its own broker moves it.
		if pp.Instance != who.Instance && st != msgstore.StatePending {
			refuse(w, http.StatusBadRequest, WordBadRequest, "a recipient of another instance starts pending")
			return
		}
	}
	if !identity.VerifyMessage(key, identity.MessageFields{
		ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text,
	}, m.Sig) {
		refuse(w, http.StatusForbidden, WordForbidden, "the signature does not verify")
		return
	}
	s.storePost(w, rv, who, ten, m, size)
}

// testHookPostChecked, when set, runs in postRecords after every check and
// before the store's write, with the owner's store.
var testHookPostChecked func(owner *tenant)

// storePost charges and stores a checked post. Caller holds the owner's
// write lock.
func (s *Server) storePost(w http.ResponseWriter, rv roomView, who Caller, ten *tenant, m msgstore.Message, size int) {
	if !s.guestCharge(w, rv, who, ten, true, int64(size)) {
		return
	}
	if testHookPostChecked != nil {
		testHookPostChecked(rv.owner)
	}
	stored, err := rv.owner.store.Post(m)
	if errors.Is(err, msgstore.ErrKeyReused) {
		stored = rv.relative(stored)
		writeStatus(w, http.StatusConflict, ErrorAnswer{Error: WordKeyReused, Message: &stored})
		return
	}
	if err != nil {
		storeErr(w, "post", err)
		return
	}
	s.guestCount(rv, who, int64(size))
	rel := rv.relative(stored)
	if rel.Seq == 0 {
		// A replay of a post stored before the caller's current bound (a
		// span closed and opened again since): it has no number the
		// caller may see, and seq 0 would read as a broken server.
		refuse(w, http.StatusConflict, WordConflict, "the message was stored before this instance's current span in the room")
		return
	}
	writeJSON(w, PostAnswer{Seq: rel.Seq, Epoch: rv.b.epoch})
}

// readable is the rows a caller may read in a room (3.1): none dated
// before the current record's cut, whoever reads (the record a past member
// is served may hold an older one); the owner every other row; a member
// the rows inside the span of its entry and numbered after the room's top
// when the span opened; a past member those of them numbered up to the
// top when its span closed. Nil for none.
func readable(rv roomView, who string) func(msgstore.Message) bool {
	cut := rv.rec.Cut
	if rv.b.cut.After(cut) {
		cut = rv.b.cut
	}
	switch rv.v {
	case viewOwner:
		return func(m msgstore.Message) bool { return !m.Time.Before(cut) }
	case viewMember, viewPast:
		e, ok := rv.rec.Entry(who)
		if !ok || rv.rec.Deleted {
			return nil // a member removed by a deletion: the rows are gone
		}
		lo, hi := rv.b.lo, rv.b.hi
		return func(m msgstore.Message) bool {
			return m.Seq > lo && m.Seq <= hi && !m.Time.Before(cut) && e.Holds(m.Time)
		}
	}
	return nil
}

// historyRecords answers a page of a room, the rows the caller may read.
func (s *Server) historyRecords(w http.ResponseWriter, r *http.Request) {
	who, ten, ok := s.tenantOf(w, r)
	if !ok || !noBody(w, r) {
		return
	}
	before, after, limit, ok := pageQuery(r.URL)
	if !ok {
		refuse(w, http.StatusBadRequest, WordBadRequest, "the query takes before, after and limit (1 to 200), each once")
		return
	}
	if owner, ok := ids.RoomOwner(r.PathValue("room")); ok && !s.chargeRoomRead(w, who, ten, owner) {
		return
	}
	rv, ok := s.resolve(w, r.PathValue("room"), who, false)
	if !ok {
		return
	}
	keep := readable(rv, who.Instance)
	msgs := []msgstore.Message{}
	more := false
	forward := after != 0 && before == 0
	if keep != nil {
		// The caller's numbers are relative (seqOff); the store's are not.
		off := rv.seqOff()
		if after != 0 {
			after = satAdd(after, off)
		}
		if before != 0 {
			before = satAdd(before, off)
		}
		var err error
		if msgs, more, err = pageWhere(rv.owner.store, rv.id, before, after, limit, forward, rv.b, keep); err != nil {
			storeErr(w, "history", err)
			return
		}
		for i := range msgs {
			msgs[i] = rv.relative(msgs[i])
		}
	}
	msgs, trimmed := trimPage(msgs, forward)
	if msgs == nil {
		msgs = []msgstore.Message{}
	}
	writeJSON(w, Page{Messages: msgs, More: more || trimmed, Epoch: rv.b.epoch})
}

// satAdd is a+b, at most the largest uint64.
func satAdd(a, b uint64) uint64 {
	if a > math.MaxUint64-b {
		return math.MaxUint64
	}
	return a + b
}

// maxPagesWhere bounds the store pages one history request reads.
const maxPagesWhere = 8

// pageWhere is store.Page with only the rows keep takes, read inside the
// numbers bd allows: the store never pages below or above them. A page
// whose rows keep all refuses moves on in the direction it reads, so a
// page that says more lie beyond it is never empty; after maxPagesWhere
// pages of nothing it answers an empty page with nothing more, so one
// request never reads a whole room.
func pageWhere(st *msgstore.Store, room string, before, after uint64, limit int, forward bool, bd bounds, keep func(msgstore.Message) bool) ([]msgstore.Message, bool, error) {
	if after < bd.lo {
		after = bd.lo
	}
	if !forward {
		// Back: before is always set, so Page keeps reading back.
		if before == 0 || bd.hi < math.MaxUint64 && before > bd.hi+1 {
			before = satAdd(bd.hi, 1)
		}
	}
	for range maxPagesWhere {
		msgs, more, err := st.Page(room, before, after, limit)
		if err != nil {
			return nil, false, err
		}
		if forward && len(msgs) > 0 && msgs[0].Seq > bd.hi {
			return nil, false, nil
		}
		kept := make([]msgstore.Message, 0, len(msgs))
		for _, m := range msgs {
			if keep(m) {
				kept = append(kept, m)
			}
		}
		if len(kept) > 0 || !more || len(msgs) == 0 {
			if forward && len(msgs) > 0 && msgs[len(msgs)-1].Seq >= bd.hi {
				more = false
			}
			return kept, more && len(kept) > 0, nil
		}
		if forward {
			after = msgs[len(msgs)-1].Seq
		} else {
			before = msgs[0].Seq
		}
	}
	return []msgstore.Message{}, false, nil
}

// markRecords moves a read mark of an open party of the caller, or the
// delivery state of an open agent of the caller on a row that addresses it
// (the store holds a state only for a recipient the row was posted with).
// A past member is refused; anyone else does not find the room.
func (s *Server) markRecords(w http.ResponseWriter, r *http.Request) {
	who, ten, ok := s.tenantOf(w, r)
	if !ok {
		return
	}
	id := r.PathValue("room")
	owner, ok := s.ownerOf(w, id)
	if !ok {
		return
	}
	var mk Mark
	size, ok := decodeN(w, r, &mk)
	if !ok {
		return
	}
	owner.write.Lock()
	defer owner.write.Unlock()
	rv, ok := s.resolve(w, id, who, true)
	if !ok {
		return
	}
	msgOK := func(mid, what string) bool {
		if !ids.ValidMessage(mid) {
			refuse(w, http.StatusBadRequest, WordBadRequest, what+" is not a message id")
			return false
		}
		return true
	}
	switch mk.Kind {
	case MarkRead:
		if mk.ID != "" || mk.Party != "" || mk.State != "" {
			refuse(w, http.StatusBadRequest, WordBadRequest, "a read mark takes reader and upto only")
			return
		}
		if !party(w, who, mk.Reader, "the reader", ids.KindAgent, ids.KindUser) || !msgOK(mk.Upto, "upto") {
			return
		}
		if _, ok := openParty(w, rv.rec, mk.Reader, "the reader", ids.KindAgent, ids.KindUser); !ok {
			return
		}
	case MarkDelivery:
		if mk.Reader != "" || mk.Upto != "" {
			refuse(w, http.StatusBadRequest, WordBadRequest, "a delivery state takes id, party and state only")
			return
		}
		if !msgOK(mk.ID, "the id") || !party(w, who, mk.Party, "the recipient", ids.KindAgent) {
			return
		}
		if _, ok := openParty(w, rv.rec, mk.Party, "the recipient", ids.KindAgent); !ok {
			return
		}
		if !msgstore.ValidState(mk.State) {
			refuse(w, http.StatusBadRequest, WordBadRequest, "not a delivery state")
			return
		}
	default:
		refuse(w, http.StatusBadRequest, WordBadRequest, "the kind must be read or delivery")
		return
	}
	// The row the mark names must be one the caller reads: a row before its
	// bound is answered as one the room does not hold.
	target := mk.Upto
	if mk.Kind == MarkDelivery {
		target = mk.ID
	}
	row, there, err := rv.owner.store.Message(id, target)
	if err != nil {
		storeErr(w, "mark", err)
		return
	}
	if keep := readable(rv, who.Instance); !there || keep == nil || !keep(row) {
		storeErr(w, "mark", fmt.Errorf("%w: the room holds no message %s", msgstore.ErrInvalid, target))
		return
	}
	if !s.guestCharge(w, rv, who, ten, false, int64(size)) {
		return
	}
	if mk.Kind == MarkRead {
		err = rv.owner.store.MarkRead(id, mk.Reader, mk.Upto)
	} else {
		err = rv.owner.store.SetState(id, mk.ID, mk.Party, mk.State)
	}
	if err != nil {
		storeErr(w, "mark", err)
		return
	}
	s.guestCount(rv, who, int64(size))
	writeJSON(w, struct{}{})
}

// summaryRecords answers the summary of rooms of any owner for one of the
// caller's parties. A room where the caller has no open span (no record, a
// tombstone, a past member, no entry) is left out, not refused. A member's
// summary counts only the rows it reads (readable): no field tells of a
// row before its bound.
func (s *Server) summaryRecords(w http.ResponseWriter, r *http.Request) {
	who, ten, ok := s.tenantOf(w, r)
	if !ok {
		return
	}
	var req SummaryRequest
	if !decode(w, r, &req) {
		return
	}
	if !party(w, who, req.Reader, "the reader", ids.KindAgent, ids.KindUser) {
		return
	}
	if len(req.Rooms) > MaxSummaryRooms {
		refuse(w, http.StatusBadRequest, WordBadRequest, fmt.Sprintf("at most %d rooms", MaxSummaryRooms))
		return
	}
	seen := make(map[string]bool, len(req.Rooms))
	for _, rm := range req.Rooms {
		if !ids.ValidRoom(rm) {
			refuse(w, http.StatusBadRequest, WordBadRequest, "not a room id")
			return
		}
		if seen[rm] {
			refuse(w, http.StatusBadRequest, WordBadRequest, "a room named twice")
			return
		}
		seen[rm] = true
	}
	foreign := 0
	for _, rm := range req.Rooms {
		if owner, _ := ids.RoomOwner(rm); owner != who.Instance {
			foreign++
		}
	}
	if !ten.chargeReads(w, s.now(), foreign) {
		return
	}
	out := SummaryAnswer{Rooms: make(map[string]Summary, len(req.Rooms))}
	now := s.now()
	for _, rm := range req.Rooms {
		owner, _ := ids.RoomOwner(rm)
		t := s.tenant(owner)
		if t == nil || t.recs == nil {
			continue
		}
		v, rec, _, bd, err := t.recs.served(rm, who.Instance, now)
		if err != nil {
			slog.Error("chat server: read a record", "err", err)
			refuse(w, http.StatusInternalServerError, WordStore, "")
			return
		}
		if (v != viewOwner && v != viewMember) || rec.Deleted {
			continue
		}
		keep := readable(roomView{id: rm, owner: t, v: v, rec: rec, b: bd}, who.Instance)
		if keep == nil {
			continue
		}
		sum, err := t.store.SummaryWhere(rm, req.Reader, keep)
		if err != nil {
			storeErr(w, "summary", err)
			return
		}
		since := sum.OtherSinceOwn
		if len(since) > MaxSinceOwn {
			since = since[len(since)-MaxSinceOwn:]
		}
		out.Rooms[rm] = Summary{Unread: sum.Unread, Read: sum.Read, LastOwn: sum.LastOwn, LastOther: sum.LastOther,
			OtherSinceOwn: since, Epoch: bd.epoch}
	}
	writeJSON(w, out)
}
