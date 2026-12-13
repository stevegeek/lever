package broker

// The page's room routes on the 0600 operator socket (plan 4.8): make a
// page room, add or remove a member, delete a room, and list who may be
// added. The remote proxy passes the login it verified; the broker checks,
// in this order, and refuses with one word: (1) the login is an operator;
// (2) the room, when one is named, is a page room (a configured room
// answers config-room, a room of two the same as an unknown room); (3) a
// new name is well formed and free; (4) each party may be a member (3.9);
// (5) the caps: 64 page rooms, 64 members, 60 changes an hour for the
// login; then a contact's new reach is confirmed; (6) the book is written.
// Only then does the change count and its system line go into the room.

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/rooms"
)

// roomChangesPerHour is 3.6's limit on an operator's room changes.
const roomChangesPerHour = 60

// RoomCreateRequest is the body of POST PathOperatorRoomsCreate. Agents
// are agent names, People logins; the caller is the first member. Confirm
// answers ReasonRoomConfirm.
type RoomCreateRequest struct {
	Login   string   `json:"login"`
	Name    string   `json:"name"`
	Agents  []string `json:"agents,omitempty"`
	People  []string `json:"people,omitempty"`
	Confirm bool     `json:"confirm,omitempty"`
}

// RoomMemberRequest is the body of POST PathOperatorRoomsAdd and
// PathOperatorRoomsRemove: exactly one of Agent and Person. Room is the
// room's id.
type RoomMemberRequest struct {
	Login   string `json:"login"`
	Room    string `json:"room"`
	Agent   string `json:"agent,omitempty"`
	Person  string `json:"person,omitempty"`
	Confirm bool   `json:"confirm,omitempty"`
}

// RoomDeleteRequest is the body of POST PathOperatorRoomsDelete.
type RoomDeleteRequest struct {
	Login string `json:"login"`
	Room  string `json:"room"`
}

// RoomCandidate is one party an operator may add to a page room.
type RoomCandidate struct {
	Kind   string `json:"kind"`             // agent | user
	Name   string `json:"name,omitempty"`   // an agent's name
	Label  string `json:"label,omitempty"`  // a spawned agent's label
	Role   string `json:"role,omitempty"`   // manager | worker | spawned
	Handle string `json:"handle,omitempty"` // a person's handle
	Tier   string `json:"tier,omitempty"`
	Login  string `json:"login,omitempty"` // the reader is an operator
}

// RoomCandidatesResponse answers GET PathOperatorRoomsCands.
type RoomCandidatesResponse struct {
	Agents []RoomCandidate `json:"agents"`
	People []RoomCandidate `json:"people"`
}

// openRoomBook opens the book in dir ("" : none, as with the state
// directory inside the tree). A book that cannot be opened leaves the
// broker with none: no page room exists, the routes answer 503, and the
// join bound holds every agent and contact in a shared room to what was
// said after this start (bookJoins).
func (b *Broker) openRoomBook(dir string) {
	b.bookSince = time.Now()
	if dir == "" {
		return
	}
	b.bookWanted = true
	k, err := openBook(dir)
	if err != nil {
		b.log.Error("room book: page rooms are off", "err", err)
		b.audit("rooms", "broker", "error", "room book: "+err.Error())
		return
	}
	k.member = b.bookMember
	k.configured = func(name string) bool {
		return slices.ContainsFunc(b.roomsCfg.Named, func(n rooms.Named) bool { return n.Name == name })
	}
	b.book = k
}

// startRoomBook runs once the rooms table exists: the start-up prune of
// page room members, the join times of configured rooms, and one line for
// each page room a configured room hides.
func (b *Broker) startRoomBook() {
	if b.book == nil || b.rooms == nil {
		return
	}
	lines, err := b.book.prune()
	for _, l := range lines {
		b.audit("rooms", "broker", "allow", l)
	}
	if err != nil {
		b.log.Error("room book: the prune was not written; the table drops those members anyway", "err", err)
	}
	members := map[string][]rooms.Party{}
	for _, n := range b.roomsCfg.Named {
		key := rooms.NamedRoom(n.Name)
		ms, _ := b.rooms.Members(key)
		for _, m := range ms {
			if m.Kind == rooms.KindAgent || b.rooms.Tier(m.Name) == rooms.TierContact {
				members[key] = append(members[key], m)
			}
		}
	}
	if err := b.book.syncJoins(members); err != nil {
		b.log.Error("room book: join times were not written", "err", err)
	}
	for _, name := range b.book.hidden() {
		b.log.Warn("room book: lever.yaml declares a room with this page room's name; the page room is hidden until it is removed from lever.yaml", "room", name)
	}
}

// bookJoins is the join bound readRoom applies (plan 3.9): to agents and
// contacts, in configured and page rooms; never to operators or rooms of
// two.
type bookJoins struct{ b *Broker }

func (j bookJoins) joined(room string, p rooms.Party) (time.Time, bool) {
	b := j.b
	if p.Kind == rooms.KindUser && b.rooms.Tier(p.Name) != rooms.TierContact {
		return time.Time{}, false
	}
	if !strings.HasPrefix(room, "room:") && !strings.HasPrefix(room, "page:") {
		return time.Time{}, false
	}
	if b.book == nil {
		return b.bookSince, true
	}
	return b.book.joined(room, p)
}

// bookMember is 3.9's table of who may be a member of a page room, checked
// at the add and at every look: the manager or a config worker; a spawned
// agent that is active and not sealed (with its record's creation time);
// an operator login; a contact that remote.room_contacts lists.
func (b *Broker) bookMember(p rooms.Party) (time.Time, string) {
	switch p.Kind {
	case rooms.KindAgent:
		if p.Name == b.managerSlug || slices.Contains(b.roomsCfg.Workers, p.Name) {
			return time.Time{}, ""
		}
		rec, ok := b.workers.record(p.Name)
		if !ok || rec.State != AgentActive || b.sealedAgent(p.Name) {
			return time.Time{}, ReasonRoomBadMember
		}
		return rec.CreatedAt, ""
	case rooms.KindUser:
		switch b.rooms.Tier(p.Name) {
		case rooms.TierOperator:
			return time.Time{}, ""
		case rooms.TierContact:
			if slices.ContainsFunc(b.roomsCfg.RoomContacts, func(l string) bool { return strings.EqualFold(l, p.Name) }) {
				return time.Time{}, ""
			}
			return time.Time{}, ReasonRoomContactBarred
		}
	}
	return time.Time{}, ReasonRoomBadMember
}

// personHandle reports whether name is a person's handle: a spawned agent
// may not take it (plan 3.2).
func (b *Broker) personHandle(name string) bool {
	for _, h := range b.roomsCfg.Handles {
		if h == name {
			return true
		}
	}
	return false
}

// roomOperator is step 1: the login's tier, from lever.yaml, is operator.
func (b *Broker) roomOperator(login string) *refusal {
	if login == "" || b.rooms == nil || b.rooms.Tier(login) != rooms.TierOperator {
		return roomRefusal(http.StatusForbidden, ReasonRoomNotAllowed, "only an operator changes rooms")
	}
	return nil
}

// pageRoomFor is step 2: the room id names a page room that exists now. A
// configured room answers config-room; anything else, a room of two
// included, no-room.
func (b *Broker) pageRoomFor(id string) (string, *refusal) {
	key, ok := b.roomKey(id, b.rooms.AllRooms())
	switch {
	case ok && strings.HasPrefix(key, "page:"):
		return key, nil
	case ok && strings.HasPrefix(key, "room:"):
		return "", roomRefusal(http.StatusConflict, ReasonRoomConfig, "This room is set in lever.yaml.")
	}
	return "", refusedNoPageRoom
}

// roomRate is step 5's limit, checked before the write and counted only
// after it.
func (b *Broker) roomRate(login string) *refusal {
	if !b.roomChanges.fits(strings.ToLower(login), b.now(), 0, roomChangesPerHour, 0) {
		return roomRefusal(http.StatusTooManyRequests, ReasonRoomRate, fmt.Sprintf("at most %d room changes an hour", roomChangesPerHour))
	}
	return nil
}

// partyWords is how a system line or a confirm names a party: an agent's
// name, a person's handle, or for an operator reading a confirm, the
// login of a person with none.
func (b *Broker) partyWords(p rooms.Party, logins bool) string {
	if h := b.partyName(p); h != "" {
		return h
	}
	if logins {
		return p.Name
	}
	if t := b.rooms.Tier(p.Name); t == rooms.TierContact {
		return "a contact"
	}
	return "an operator"
}

// confirmNote is the question the page asks before a contact gains reach
// (plan 4.8), or "" when nobody does: a contact is added, or an agent is
// added to a room that holds a contact. r is the room as it would be.
func (b *Broker) confirmNote(r bookRoom, added []rooms.Party) string {
	var contacts, agents []string
	for _, m := range r.Members {
		if m.Party.Kind == rooms.KindAgent {
			agents = append(agents, m.Party.Name)
		} else if b.rooms.Tier(m.Party.Name) == rooms.TierContact {
			contacts = append(contacts, b.partyWords(m.Party, true))
		}
	}
	if len(contacts) == 0 {
		return ""
	}
	var addsContact, addsAgent bool
	for _, p := range added {
		if p.Kind == rooms.KindAgent {
			addsAgent = true
		} else if b.rooms.Tier(p.Name) == rooms.TierContact {
			addsContact = true
		}
	}
	if !addsContact && !addsAgent {
		return ""
	}
	every := "no agent yet"
	if len(agents) > 0 {
		every = "every agent in this room: " + strings.Join(agents, ", ")
	}
	who := strings.Join(contacts, ", ")
	if addsContact {
		return fmt.Sprintf("%s (contact) will be able to message %s, and will not see earlier messages.", who, every)
	}
	return fmt.Sprintf("%s (contact) reads this room and can message %s.", who, every)
}

func (b *Broker) needConfirm(r bookRoom, added []rooms.Party, confirmed bool) *refusal {
	if note := b.confirmNote(r, added); note != "" && !confirmed {
		return roomRefusal(http.StatusConflict, ReasonRoomConfirm, note)
	}
	return nil
}

// roomSystem writes one fixed sentence into a room after a change; the
// change stands if it cannot be written (chat may be down).
func (b *Broker) roomSystem(ctx context.Context, key, text string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), chatCallTimeout)
	defer cancel()
	if err := b.postSystem(ctx, key, text); err != nil {
		b.audit("rooms", "broker", "error", "system line in "+roomKind(key)+" room: "+err.Error())
	}
}

// markJoined moves p's read mark to the room's newest message, so a member
// added now has nothing unread from before its join (the join bound for
// the counts). Best effort: the counts are the server's, information only.
func (b *Broker) markJoined(ctx context.Context, key string, p rooms.Party) {
	if b.chatOn() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), chatCallTimeout)
	defer cancel()
	id := b.roomID(key)
	msgs, _, err := b.chat.History(ctx, id, 0, 0, 1)
	if err != nil || len(msgs) == 0 {
		return
	}
	newest := msgs[len(msgs)-1]
	if am, ok := b.acceptMessage(id, newest); ok {
		_ = b.chat.Mark(ctx, id, chatclient.Mark{Kind: chatserver.MarkRead, Reader: b.fullParty(p), Upto: am.ID})
	}
}

func (b *Broker) writeRoomRefusal(w http.ResponseWriter, login, what string, rf *refusal) {
	b.audit("rooms", chatActor(login), "deny", what+": "+rf.word)
	writeChatRefusal(w, rf)
}

// bookOn is the book, or a 503.
func (b *Broker) bookOn(w http.ResponseWriter, login, what string) bool {
	// Room ids need the chat identity: with no chat there is no page room
	// to name.
	if b.book == nil || b.chatID == nil || b.rooms == nil {
		b.writeRoomRefusal(w, login, what, roomRefusal(http.StatusServiceUnavailable, ReasonRoomUnavailable, "there is no room book, or chat is off"))
		return false
	}
	return true
}

// pageRoomView is a page room as its maker's answer shows it.
func (b *Broker) pageRoomView(key string) ChatRoom {
	cr := ChatRoom{ID: b.roomID(key), Name: b.roomName(key), Kind: "page", Source: "page", CanPost: true, CanChange: true,
		Contacts: b.rooms.HoldsContact(key), Members: []ChatMember{}}
	members, _ := b.rooms.Members(key)
	for _, m := range members {
		cm := ChatMember{Kind: string(m.Kind)}
		if m.Kind == rooms.KindAgent {
			cm.Name = m.Name
		} else {
			cm.Handle, cm.Tier, cm.Login = b.rooms.Handle(m), b.rooms.Tier(m.Name), m.Name
		}
		cr.Members = append(cr.Members, cm)
	}
	return cr
}

func (b *Broker) handleOperatorRoomsCreate(w http.ResponseWriter, r *http.Request) {
	var req RoomCreateRequest
	if err := decodeStrict(w, r, smallBodyLimit*4, &req); err != nil {
		b.writeRoomRefusal(w, "", "create", roomRefusal(http.StatusBadRequest, ReasonBadRequest, "bad request"))
		return
	}
	if rf := b.roomOperator(req.Login); rf != nil {
		b.writeRoomRefusal(w, req.Login, "create", rf)
		return
	}
	if !b.bookOn(w, req.Login, "create") {
		return
	}
	var members []rooms.Party
	for _, a := range req.Agents {
		members = append(members, rooms.Agent(a))
	}
	for _, l := range req.People {
		members = append(members, rooms.User(l))
	}
	room, rf := b.book.create(req.Login, req.Name, members, func(nr bookRoom) *refusal {
		if rf := b.roomRate(req.Login); rf != nil {
			return rf
		}
		return b.needConfirm(nr, members, req.Confirm)
	})
	if rf != nil {
		b.writeRoomRefusal(w, req.Login, "create", rf)
		return
	}
	b.roomChanges.take(strings.ToLower(req.Login), b.now(), 0, 0, 0)
	b.audit("rooms", chatActor(req.Login), "allow", "made page room "+room.Name, "members", len(room.Members))
	b.roomSystem(r.Context(), room.Key, b.partyWords(rooms.User(req.Login), false)+" made this room")
	writeJSONStatus(w, http.StatusCreated, b.pageRoomView(room.Key))
}

// memberParty is the one party of a member request.
func memberParty(req RoomMemberRequest) (rooms.Party, bool) {
	switch {
	case req.Agent != "" && req.Person == "":
		return rooms.Agent(req.Agent), true
	case req.Person != "" && req.Agent == "":
		return rooms.User(req.Person), true
	}
	return rooms.Party{}, false
}

func (b *Broker) handleOperatorRoomsAdd(w http.ResponseWriter, r *http.Request) {
	b.roomMember(w, r, true)
}

func (b *Broker) handleOperatorRoomsRemove(w http.ResponseWriter, r *http.Request) {
	b.roomMember(w, r, false)
}

func (b *Broker) roomMember(w http.ResponseWriter, r *http.Request, add bool) {
	what := map[bool]string{true: "add", false: "remove"}[add]
	var req RoomMemberRequest
	err := decodeStrict(w, r, smallBodyLimit, &req)
	p, one := memberParty(req)
	if err != nil || !one {
		b.writeRoomRefusal(w, req.Login, what, roomRefusal(http.StatusBadRequest, ReasonBadRequest, "bad request: name one agent or one person"))
		return
	}
	if rf := b.roomOperator(req.Login); rf != nil {
		b.writeRoomRefusal(w, req.Login, what, rf)
		return
	}
	if !b.bookOn(w, req.Login, what) {
		return
	}
	key, rf := b.pageRoomFor(req.Room)
	if rf != nil {
		b.writeRoomRefusal(w, req.Login, what, rf)
		return
	}
	last := func(nr bookRoom) *refusal {
		if rf := b.roomRate(req.Login); rf != nil {
			return rf
		}
		if add {
			return b.needConfirm(nr, []rooms.Party{p}, req.Confirm)
		}
		return nil
	}
	if add {
		rf = b.book.add(req.Login, key, p, last)
	} else {
		rf = b.book.remove(req.Login, key, p, last)
	}
	if rf != nil {
		b.writeRoomRefusal(w, req.Login, what, rf)
		return
	}
	b.roomChanges.take(strings.ToLower(req.Login), b.now(), 0, 0, 0)
	b.audit("rooms", chatActor(req.Login), "allow", what+" "+boundedLogin(p.String())+" in page room "+b.roomName(key))
	by := b.partyWords(rooms.User(req.Login), false)
	if add {
		b.markJoined(r.Context(), key, p)
		b.roomSystem(r.Context(), key, by+" added "+b.partyWords(p, false))
	} else {
		b.roomSystem(r.Context(), key, by+" removed "+b.partyWords(p, false))
	}
	writeJSON(w, b.pageRoomView(key))
}

func (b *Broker) handleOperatorRoomsDelete(w http.ResponseWriter, r *http.Request) {
	var req RoomDeleteRequest
	if err := decodeStrict(w, r, smallBodyLimit, &req); err != nil {
		b.writeRoomRefusal(w, req.Login, "delete", roomRefusal(http.StatusBadRequest, ReasonBadRequest, "bad request"))
		return
	}
	if rf := b.roomOperator(req.Login); rf != nil {
		b.writeRoomRefusal(w, req.Login, "delete", rf)
		return
	}
	if !b.bookOn(w, req.Login, "delete") {
		return
	}
	key, rf := b.pageRoomFor(req.Room)
	if rf != nil {
		b.writeRoomRefusal(w, req.Login, "delete", rf)
		return
	}
	name := b.roomName(key)
	if rf := b.book.delete(req.Login, key, func(bookRoom) *refusal { return b.roomRate(req.Login) }); rf != nil {
		b.writeRoomRefusal(w, req.Login, "delete", rf)
		return
	}
	b.roomChanges.take(strings.ToLower(req.Login), b.now(), 0, 0, 0)
	b.audit("rooms", chatActor(req.Login), "allow", "deleted page room "+name)
	w.WriteHeader(http.StatusNoContent)
}

// handleOperatorRoomsCandidates lists who an operator may add: agents that
// pass 3.9's table, operators, and contacts on remote.room_contacts.
func (b *Broker) handleOperatorRoomsCandidates(w http.ResponseWriter, r *http.Request) {
	login := r.URL.Query().Get("login")
	if rf := b.roomOperator(login); rf != nil {
		b.writeRoomRefusal(w, login, "candidates", rf)
		return
	}
	out := RoomCandidatesResponse{Agents: []RoomCandidate{}, People: []RoomCandidate{}}
	out.Agents = append(out.Agents, RoomCandidate{Kind: string(rooms.KindAgent), Name: b.managerSlug, Role: "manager"})
	for _, wk := range b.roomsCfg.Workers {
		out.Agents = append(out.Agents, RoomCandidate{Kind: string(rooms.KindAgent), Name: wk, Role: "worker"})
	}
	for _, rec := range b.workers.recordList() {
		if _, word := b.bookMember(rooms.Agent(rec.Name)); word == "" && rec.Name != b.managerSlug && !slices.Contains(b.roomsCfg.Workers, rec.Name) {
			out.Agents = append(out.Agents, RoomCandidate{Kind: string(rooms.KindAgent), Name: rec.Name, Label: rec.Label, Role: "spawned"})
		}
	}
	people := slices.Clone(b.roomsCfg.Operators)
	people = append(people, b.roomsCfg.RoomContacts...)
	for _, l := range people {
		p := rooms.User(l)
		if _, word := b.bookMember(p); word != "" {
			continue
		}
		out.People = append(out.People, RoomCandidate{Kind: string(rooms.KindUser), Handle: b.rooms.Handle(p), Tier: b.rooms.Tier(p.Name), Login: p.Name})
	}
	writeJSON(w, out)
}
