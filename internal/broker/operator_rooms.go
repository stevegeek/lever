package broker

// The page's room routes on the 0600 operator socket (plan 4.8): make a
// room on the page, add or remove a member, rename or delete a room, and
// list who may be added. Each route checks that the login is an operator,
// then goes to pagerooms.go, where the rooms made on the page are records.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/chatserver"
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

// mayBeMember is 3.9's table of who may be a member of a page room, checked
// at the add and at every look: the manager or a config worker; a spawned
// agent that is active and not sealed (with its record's creation time);
// an operator login; a contact that remote.room_contacts lists.
func (b *Broker) mayBeMember(p rooms.Party) (time.Time, string) {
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
	if login == "" || b.recRooms == nil || b.roomq().Tier(login) != rooms.TierOperator {
		return roomRefusal(http.StatusForbidden, ReasonRoomNotAllowed, "only an operator changes rooms")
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
	b.pageCreate(w, r, req)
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
	if err := decodeStrict(w, r, smallBodyLimit, &req); err != nil {
		b.writeRoomRefusal(w, req.Login, what, roomRefusal(http.StatusBadRequest, ReasonBadRequest, "bad request"))
		return
	}
	if rf := b.roomOperator(req.Login); rf != nil {
		b.writeRoomRefusal(w, req.Login, what, rf)
		return
	}
	b.pageMember(w, r, req, add)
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
	b.pageDelete(r.Context(), w, req)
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
		if _, word := b.mayBeMember(rooms.Agent(rec.Name)); word == "" && rec.Name != b.managerSlug && !slices.Contains(b.roomsCfg.Workers, rec.Name) {
			out.Agents = append(out.Agents, RoomCandidate{Kind: string(rooms.KindAgent), Name: rec.Name, Label: rec.Label, Role: "spawned"})
		}
	}
	people := slices.Clone(b.roomsCfg.Operators)
	people = append(people, b.roomsCfg.RoomContacts...)
	for _, l := range people {
		p := rooms.User(l)
		if _, word := b.mayBeMember(p); word != "" {
			continue
		}
		out.People = append(out.People, RoomCandidate{Kind: string(rooms.KindUser), Handle: b.roomq().Handle(p), Tier: b.roomq().Tier(p.Name), Login: p.Name})
	}
	writeJSON(w, out)
}
