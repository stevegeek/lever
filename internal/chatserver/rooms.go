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

// room is the request's room, refused unless it is a room id of the
// caller's instance. In 2.0 no other instance may touch a room.
func room(w http.ResponseWriter, r *http.Request, who Caller) (string, bool) {
	id := r.PathValue("room")
	owner, ok := ids.RoomOwner(id)
	if !ok {
		refuse(w, http.StatusBadRequest, WordBadRequest, "not a room id")
		return "", false
	}
	if owner != who.Instance {
		refuse(w, http.StatusForbidden, WordForbidden, "the room belongs to another instance")
		return "", false
	}
	return id, true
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
	rm, ok := room(w, r, who)
	if !ok {
		return
	}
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
		s.postImported(w, who, ten, m, size)
		return
	}
	switch m.Kind {
	case msgstore.KindMsg:
		if !party(w, who, m.From, "the sender", ids.KindAgent, ids.KindUser) {
			return
		}
	case msgstore.KindSystem:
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
		if !party(w, who, p, "an addressed party", ids.KindAgent, ids.KindUser) {
			return
		}
	}
	for p := range m.States {
		if !party(w, who, p, "a recipient", ids.KindAgent) {
			return
		}
	}
	if who.Key != nil && !identity.VerifyMessage(who.Key, identity.MessageFields{
		ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text,
	}, m.Sig) {
		refuse(w, http.StatusForbidden, WordForbidden, "the signature does not verify")
		return
	}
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
	stored, err := ten.store.Post(m)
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
	rm, ok := room(w, r, who)
	if !ok || !noBody(w, r) {
		return
	}
	before, after, limit, ok := pageQuery(r.URL)
	if !ok {
		refuse(w, http.StatusBadRequest, WordBadRequest, "the query takes before, after and limit (1 to 200), each once")
		return
	}
	msgs, more, err := ten.store.Page(rm, before, after, limit)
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
	rm, ok := room(w, r, who)
	if !ok {
		return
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
		if !party(w, who, mk.Reader, "the reader", ids.KindAgent, ids.KindUser) || !messageID(w, who, mk.Upto, "upto") {
			return
		}
		if !ten.charge(w, s.now(), false, int64(size), false) {
			return
		}
		err = ten.store.MarkRead(rm, mk.Reader, mk.Upto)
	case MarkDelivery:
		if mk.Reader != "" || mk.Upto != "" {
			refuse(w, http.StatusBadRequest, WordBadRequest, "a delivery state takes id, party and state only")
			return
		}
		if !messageID(w, who, mk.ID, "the id") || !party(w, who, mk.Party, "the recipient", ids.KindAgent) {
			return
		}
		if !msgstore.ValidState(mk.State) {
			refuse(w, http.StatusBadRequest, WordBadRequest, "not a delivery state")
			return
		}
		if !ten.charge(w, s.now(), false, int64(size), false) {
			return
		}
		err = ten.store.SetState(rm, mk.ID, mk.Party, mk.State)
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
		owner, ok := ids.RoomOwner(rm)
		if !ok {
			refuse(w, http.StatusBadRequest, WordBadRequest, "not a room id")
			return
		}
		if owner != who.Instance {
			refuse(w, http.StatusForbidden, WordForbidden, "a room belongs to another instance")
			return
		}
		if _, dup := out.Rooms[rm]; dup {
			refuse(w, http.StatusBadRequest, WordBadRequest, "a room named twice")
			return
		}
		sum, err := ten.store.Summary(rm, req.Reader)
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
