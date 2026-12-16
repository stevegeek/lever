package chatserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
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
