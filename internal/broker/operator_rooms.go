package broker

// The page's room routes on the 0600 operator socket (plan 4.8): make a
// page room, add or remove a member, delete a room, and list who may be
// added. Where the rooms are on records (ChatConfig.Records) each route
// goes to pagerooms.go, which adds rename; the book below is for a broker
// with no records (a hub on another's chat server, until W9). The remote proxy passes the login it verified; the broker checks,
// in this order, and refuses with one word: (1) the login is an operator;
// (2) the room, when one is named, is a page room (a configured room
// answers config-room, a room of two the same as an unknown room); (3) a
// new name is well formed and free; (4) each party may be a member (3.9);
// (5) the caps: 64 page rooms, 64 members, 60 changes an hour for the
// login; then a contact's new reach is confirmed; (6) the book is written.
// Only then does the change count and its system line go into the room.
// Steps 3 to 6 run under the book's lock, so parallel changes cannot pass
// the rate or a confirm together. A shared page room, on a hub, is changed
// on the central server too (sharedpage.go).

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/rooms"
)

// roomChangesPerHour is 3.6's limit on an operator's room changes.
const roomChangesPerHour = 60

// RoomCreateRequest is the body of POST PathOperatorRoomsCreate. Agents
// are agent names, People logins; the caller is the first member. Token
// is the one a ReasonRoomConfirm refusal gave (ChatRefusal.Token): it
// confirms that change and no other. Shared, on a hub, makes the room on
// the central server with these other instances and their agents
// (sharedpage.go): such a room holds People only, no local agent.
type RoomCreateRequest struct {
	Login  string         `json:"login"`
	Name   string         `json:"name"`
	Agents []string       `json:"agents,omitempty"`
	People []string       `json:"people,omitempty"`
	Shared []RoomInstance `json:"shared,omitempty"`
	Token  string         `json:"token,omitempty"`
}

// RoomInstance is another instance of the central server in a shared page
// room, and the agents of it the room may name (their own names there).
type RoomInstance struct {
	Instance string   `json:"instance"`
	Agents   []string `json:"agents,omitempty"`
}

// RoomMemberRequest is the body of POST PathOperatorRoomsAdd and
// PathOperatorRoomsRemove: exactly one of Agent, Person and Instance.
// Room is the room's id. Instance is another instance in a shared page
// room: an add sets the agents of it the room names (Agents), a remove
// takes it out. Token as for RoomCreateRequest (an add of an agent or a
// person only).
type RoomMemberRequest struct {
	Login    string   `json:"login"`
	Room     string   `json:"room"`
	Agent    string   `json:"agent,omitempty"`
	Person   string   `json:"person,omitempty"`
	Instance string   `json:"instance,omitempty"`
	Agents   []string `json:"agents,omitempty"`
	Token    string   `json:"token,omitempty"`
}

// RoomsAdmin makes and changes rooms on the central chat server, through its
// admin socket on this host (chat.server.admin_socket). The broker holds
// one only on a hub. An implementation calls the server whose id is the
// pinned chat.server's, and refuses before any call when the socket's
// server is another.
type RoomsAdmin interface {
	// Open makes a room with all its members in one step and answers its id.
	Open(ctx context.Context, name string, members []RoomsAdminMember) (id string, err error)
	// Member sets one member instance of room and the agents it may name.
	Member(ctx context.Context, room string, m RoomsAdminMember) error
	// Leave takes an instance out of room.
	Leave(ctx context.Context, room, instance string) error
	// Delete deletes room and its messages; a room the server does not hold
	// answers ErrRoomsAdminNotFound.
	Delete(ctx context.Context, room string) error
	// Instances is the server's approved instances.
	Instances(ctx context.Context) ([]RoomsAdminInstance, error)
}

// RoomsAdminMember is one member instance of a room on the server.
type RoomsAdminMember struct {
	Instance string
	Agents   []string
}

// RoomsAdminInstance is one instance the server serves: its id, the name
// its card gives (its own word) and its fingerprint.
type RoomsAdminInstance struct {
	ID, Name, Fingerprint string
}

// ErrRoomsAdminNotFound is a RoomsAdmin's answer for a room the server
// does not hold.
var ErrRoomsAdminNotFound = errors.New("rooms admin: no such room")

// RoomDeleteRequest is the body of POST PathOperatorRoomsDelete.
type RoomDeleteRequest struct {
	Login string `json:"login"`
	Room  string `json:"room"`
	// Force deletes a room made on the page whose chat server holds a
	// newer record than this instance, or a room the server holds with no
	// local record (an orphan): the tombstone is signed above the
	// server's rev. The operator's choice.
	Force bool `json:"force,omitempty"`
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
	if _, err := rand.Read(b.confirmKey[:]); err != nil {
		b.log.Error("room book: page rooms are off", "err", err)
		return
	}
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
	k.tier = func(login string) string { return b.roomq().Tier(login) }
	b.book = k
}

// startRoomBook runs once the rooms table exists: the start-up prune of
// page room members, the join times of configured rooms, and one line for
// each page room a configured room hides.
func (b *Broker) startRoomBook() {
	if b.book == nil || b.rooms == nil {
		return
	}
	lines, rejoined, err := b.book.prune()
	for _, l := range lines {
		b.audit("rooms", "broker", "allow", l)
	}
	if err != nil {
		b.log.Error("room book: the prune was not written; the table drops those members anyway", "err", err)
	}
	// Best effort: chat may not be up yet, and the unread count is clamped
	// to the join anyway (boundedUnread).
	for key, ps := range rejoined {
		for _, p := range ps {
			b.markJoined(context.Background(), key, p)
		}
	}
	members := map[string][]rooms.Party{}
	for _, n := range b.roomsCfg.Named {
		key := rooms.NamedRoom(n.Name)
		ms, _ := b.roomq().Members(key)
		for _, m := range ms {
			if m.Kind == rooms.KindAgent || b.roomq().Tier(m.Name) == rooms.TierContact {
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
	if p.Kind == rooms.KindUser && b.roomq().Tier(p.Name) != rooms.TierContact {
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
		// A hub has no agents of its own (hubserve.go).
		if p.Name == "" || b.managerSlug == "" {
			return time.Time{}, ReasonRoomBadMember
		}
		if p.Name == b.managerSlug || slices.Contains(b.roomsCfg.Workers, p.Name) {
			return time.Time{}, ""
		}
		rec, ok := b.workers.record(p.Name)
		if !ok || rec.State != AgentActive || b.sealedAgent(p.Name) {
			return time.Time{}, ReasonRoomBadMember
		}
		return rec.CreatedAt, ""
	case rooms.KindUser:
		switch b.roomq().Tier(p.Name) {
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
	if login == "" || b.rooms == nil || b.roomq().Tier(login) != rooms.TierOperator {
		return roomRefusal(http.StatusForbidden, ReasonRoomNotAllowed, "only an operator changes rooms")
	}
	return nil
}

// pageRoomFor is step 2: the room id names a page room that exists now. A
// configured room answers config-room; anything else, a room of two
// included, no-room. hidden: a page room a configured room's name hides
// is found too (to delete it).
func (b *Broker) pageRoomFor(id string, hidden bool) (string, *refusal) {
	if hidden && ids.ValidRoom(id) {
		if key := b.book.keyOfID(id, b.roomID); key != "" {
			return key, nil
		}
	}
	key, ok := b.roomKey(id, b.roomq().AllRooms())
	switch {
	case ok && strings.HasPrefix(key, "page:"):
		return key, nil
	case ok && strings.HasPrefix(key, "room:"):
		return "", roomRefusal(http.StatusConflict, ReasonRoomConfig, "This room is set in lever.yaml.")
	}
	return "", refusedNoPageRoom
}

// roomChange is step 5's limit and then confirm (nil: none) as a change of
// the book: checked under the book's lock before the write, and counted
// under it once the write succeeded.
func (b *Broker) roomChange(login string, confirm func(r bookRoom) *refusal) bookChange {
	key := strings.ToLower(login)
	return bookChange{
		last: func(r bookRoom) *refusal {
			if !b.roomChanges.fits(key, b.now(), 0, roomChangesPerHour, 0) {
				return roomRefusal(http.StatusTooManyRequests, ReasonRoomRate, fmt.Sprintf("at most %d room changes an hour", roomChangesPerHour))
			}
			if confirm != nil {
				return confirm(r)
			}
			return nil
		},
		commit: func() { b.roomChanges.take(key, b.now(), 0, 0, 0) },
	}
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
	if t := b.roomq().Tier(p.Name); t == rooms.TierContact {
		return "a contact"
	}
	return "an operator"
}

// confirmNote is the question the page asks before a contact gains reach
// (plan 4.8), or "" when nobody does: a contact is added, or an agent is
// added to a room that holds a contact. members is the room's members as
// they would be.
func (b *Broker) confirmNote(members []rooms.Party, added []rooms.Party) string {
	var contacts, agents []string
	for _, m := range members {
		if m.Kind == rooms.KindAgent {
			agents = append(agents, m.Name)
		} else if b.roomq().Tier(m.Name) == rooms.TierContact {
			contacts = append(contacts, b.partyWords(m, true))
		}
	}
	if len(contacts) == 0 {
		return ""
	}
	var addsContact, addsAgent bool
	for _, p := range added {
		if p.Kind == rooms.KindAgent {
			addsAgent = true
		} else if b.roomq().Tier(p.Name) == rooms.TierContact {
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

// needConfirm asks for the confirm of a change that gives a contact
// reach, unless token is the one this change's confirm gave: bound to the
// login, the room (ref), who is added, the members the room would have,
// the question shown and the time it was given. Any other change, the same
// one after the room moved on, or a token older than confirmLife is asked
// again with a fresh token.
func (b *Broker) needConfirm(login, ref string, members []rooms.Party, added []rooms.Party, token string) *refusal {
	note := b.confirmNote(members, added)
	if note == "" {
		return nil
	}
	now := b.now()
	if at, _, ok := strings.Cut(token, "."); ok {
		if secs, err := strconv.ParseInt(at, 10, 64); err == nil {
			given := time.Unix(secs, 0)
			if age := now.Sub(given); age >= -time.Minute && age <= confirmLife &&
				hmac.Equal([]byte(token), []byte(b.confirmToken(login, ref, members, added, note, given))) {
				return nil
			}
		}
	}
	rf := roomRefusal(http.StatusConflict, ReasonRoomConfirm, note)
	rf.token = b.confirmToken(login, ref, members, added, note, now)
	return rf
}

// confirmLife bounds a confirm token's life: a confirm left open longer
// is asked again.
const confirmLife = 10 * time.Minute

// confirmToken is the time it was given (Unix seconds), a dot, and an
// HMAC, under a key drawn at each start, of that time and what a confirm
// shows.
func (b *Broker) confirmToken(login, ref string, members []rooms.Party, added []rooms.Party, note string, at time.Time) string {
	names := func(ps []rooms.Party) string {
		out := make([]string, 0, len(ps))
		for _, p := range ps {
			out = append(out, p.String())
		}
		slices.Sort(out)
		return strings.Join(out, ",")
	}
	secs := strconv.FormatInt(at.Unix(), 10)
	mac := hmac.New(sha256.New, b.confirmKey[:])
	mac.Write([]byte("lever-room-confirm-v2\n" + secs + "\n" + strings.ToLower(login) + "\n" + ref + "\n" + names(added) + "\n" + names(members) + "\n" + note))
	return secs + "." + hex.EncodeToString(mac.Sum(nil))
}

// partiesOf is the members of a room of the book.
func partiesOf(r bookRoom) []rooms.Party {
	out := make([]rooms.Party, 0, len(r.Members))
	for _, m := range r.Members {
		out = append(out, m.Party)
	}
	return out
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

// pageRoomView is a page room as its maker's answer shows it. A shared
// page room also lists the other instances' agents, read-only, as the
// server's directory last said.
func (b *Broker) pageRoomView(key string) ChatRoom {
	cr := ChatRoom{ID: b.roomID(key), Name: b.roomName(key), Kind: "page", Source: "page", CanPost: true, CanChange: true,
		Contacts: b.roomq().HoldsContact(key), Members: []ChatMember{}}
	id, shared := b.roomq().SharedID(key)
	cr.Shared = shared
	members, _ := b.roomq().Members(key)
	for _, m := range members {
		cm := ChatMember{Kind: string(m.Kind)}
		if m.Kind == rooms.KindAgent {
			cm.Name = m.Name
		} else {
			cm.Handle, cm.Tier, cm.Login = b.roomq().Handle(m), b.roomq().Tier(m.Name), m.Name
		}
		cr.Members = append(cr.Members, cm)
	}
	if shared {
		cr.Members = append(cr.Members, b.foreignMembers(id)...)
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
	if b.recRooms != nil {
		b.pageCreate(w, r, req)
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
	if len(req.Shared) > 0 {
		b.createSharedPageRoom(w, r, req, members)
		return
	}
	room, rf := b.book.create(req.Login, req.Name, members, b.roomChange(req.Login, func(nr bookRoom) *refusal {
		return b.needConfirm(req.Login, "new:"+req.Name, partiesOf(nr), members, req.Token)
	}))
	if rf != nil {
		b.writeRoomRefusal(w, req.Login, "create", rf)
		return
	}
	b.audit("rooms", chatActor(req.Login), "allow", "made page room "+room.Name, "room", b.roomID(room.Key), "members", len(room.Members))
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
	if b.recRooms != nil {
		if err != nil {
			b.writeRoomRefusal(w, req.Login, what, roomRefusal(http.StatusBadRequest, ReasonBadRequest, "bad request"))
			return
		}
		if rf := b.roomOperator(req.Login); rf != nil {
			b.writeRoomRefusal(w, req.Login, what, rf)
			return
		}
		b.pageMember(w, r, req, add)
		return
	}
	if err == nil && req.Instance != "" {
		b.sharedPageMember(w, r, req, add)
		return
	}
	p, one := memberParty(req)
	if err != nil || !one || !add && req.Token != "" || len(req.Agents) > 0 {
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
	key, rf := b.pageRoomFor(req.Room, false)
	if rf != nil {
		b.writeRoomRefusal(w, req.Login, what, rf)
		return
	}
	if add {
		rf = b.book.add(req.Login, key, p, b.roomChange(req.Login, func(nr bookRoom) *refusal {
			return b.needConfirm(req.Login, key, partiesOf(nr), []rooms.Party{p}, req.Token)
		}))
	} else {
		rf = b.book.remove(req.Login, key, p, b.roomChange(req.Login, nil))
	}
	if rf != nil {
		b.writeRoomRefusal(w, req.Login, what, rf)
		return
	}
	b.audit("rooms", chatActor(req.Login), "allow", what+" "+boundedLogin(p.String())+" in page room "+b.roomName(key), "room", b.roomID(key))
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
	if b.recRooms != nil {
		b.pageDelete(r.Context(), w, req)
		return
	}
	if !b.bookOn(w, req.Login, "delete") {
		return
	}
	// A page room a configured room's name hides can be deleted.
	key, rf := b.pageRoomFor(req.Room, true)
	if rf != nil {
		b.writeRoomRefusal(w, req.Login, "delete", rf)
		return
	}
	name := b.roomName(key)
	if room, ok := b.book.room(key); ok && room.SharedID != "" {
		if rf := b.deleteSharedPageRoom(r.Context(), req.Login, key, room.SharedID); rf != nil {
			b.writeRoomRefusal(w, req.Login, "delete", rf)
			return
		}
		b.audit("rooms", chatActor(req.Login), "allow", "deleted shared page room "+name, "room", room.SharedID)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if rf := b.book.delete(key, b.roomChange(req.Login, nil)); rf != nil {
		b.writeRoomRefusal(w, req.Login, "delete", rf)
		return
	}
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
	if b.managerSlug != "" {
		out.Agents = append(out.Agents, RoomCandidate{Kind: string(rooms.KindAgent), Name: b.managerSlug, Role: "manager"})
	}
	for _, wk := range b.roomsCfg.Workers {
		out.Agents = append(out.Agents, RoomCandidate{Kind: string(rooms.KindAgent), Name: wk, Role: "worker"})
	}
	for _, rec := range b.workers.recordList() {
		if rec.IsCommand() {
			continue
		}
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
		out.People = append(out.People, RoomCandidate{Kind: string(rooms.KindUser), Handle: b.roomq().Handle(p), Tier: b.roomq().Tier(p.Name), Login: p.Name})
	}
	writeJSON(w, out)
}
