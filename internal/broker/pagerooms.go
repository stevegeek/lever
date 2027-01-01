package broker

// The operator routes of rooms made on the page (operator_rooms.go), on
// records (roomspage.go): make, add or remove a member (an
// agent, a login, or another instance with its agents), rename and
// delete. The checks, in this order: the
// login is an operator (checked by the caller); the room, when one is
// named, is a room made on the page; a new name is well formed and free;
// each party may be a member; the caps and the rate; a contact's new
// reach is confirmed. Then the record is signed and written here, and put
// on the chat server. The change counts (the rate, the audit line, the
// system line; a room with another instance takes none) when
// it stands here: put, or pending a put that failed in a way that passes
// with time (answered 202 with pending). A create the server refused is
// undone and counts nothing; any other change it refused stands here and
// is answered with the server's refusal.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/stevegeek/lever/v2/internal/chatserver"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/rooms"
)

// RoomRenameRequest is the body of POST PathOperatorRoomsRename.
type RoomRenameRequest struct {
	Login string `json:"login"`
	Room  string `json:"room"`
	Name  string `json:"name"`
}

// newPageID draws the id of a new room made on the page.
func (r *recordRooms) newPageID() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return ids.Room(r.cfg.Self, ids.PageSlot(hex.EncodeToString(buf[:]))), nil
}

// pageNameFree refuses a name that breaks the room name rule, or that a
// configured room or another live room made on the page (but self) has.
func (b *Broker) pageNameFree(name, self string) *refusal {
	if !pageNameRE.MatchString(name) || slices.Contains(reservedRoomNames, name) {
		return roomRefusal(http.StatusBadRequest, ReasonRoomBadName, "a room name is 1 to 63 of a-z, 0-9 and -, starting with a letter or digit")
	}
	taken := slices.ContainsFunc(b.roomsCfg.Named, func(n rooms.Named) bool { return n.Name == name })
	_, names := b.recRooms.pageIDs()
	for id, n := range names {
		if n == name && id != self {
			taken = true
		}
	}
	if taken {
		return roomRefusal(http.StatusConflict, ReasonRoomNameTaken, "a room is already called "+name)
	}
	return nil
}

// pageMembersOK checks each own party of w (memberOK) and the member cap.
func (b *Broker) pageMembersOK(w pageWant) *refusal {
	n := len(w.agents) + len(w.people)
	for _, p := range w.parties() {
		if _, word := b.mayBeMember(p); word != "" {
			return memberRefusal(p, word)
		}
	}
	for _, agents := range w.others {
		n += len(agents)
	}
	if n > maxPageMembers {
		return roomRefusal(http.StatusConflict, ReasonRoomTooManyMembers, fmt.Sprintf("a room holds at most %d members", maxPageMembers))
	}
	if len(w.others) > 0 {
		if len(w.others) > maxSharedPageMembers-1 {
			return roomRefusal(http.StatusConflict, ReasonRoomTooManyMembers, fmt.Sprintf("a room holds at most %d instances, this one included", maxSharedPageMembers))
		}
		for _, p := range w.parties() {
			if p.Kind == rooms.KindUser && b.roomq().Tier(p.Name) == rooms.TierContact {
				return roomRefusal(http.StatusForbidden, ReasonRoomContactBarred, "a room with other instances holds no contact")
			}
		}
	}
	return nil
}

// pageInstanceOK refuses an instance a room made on the page may not hold
// (not an instance this one pins, or this one) and an agent list it may
// not name for it.
func (b *Broker) pageInstanceOK(inst string, agents []string) *refusal {
	if inst == b.chatID.ID() || !slices.Contains(b.recRooms.pinned(), inst) {
		return roomRefusal(http.StatusBadRequest, ReasonRoomBadMember, "an instance this one does not pin: "+boundedLogin(inst))
	}
	if rf := checkInstanceAgents(agents); rf != nil {
		return rf
	}
	return nil
}

// rateSlot is one of a login's room changes (roomChangesPerHour). It is
// taken at the check, under pageMu, so parallel changes cannot pass the
// rate together, and given back (release) unless the change stood (keep).
type rateSlot struct {
	b          *Broker
	key        string
	at         time.Time
	held, kept bool
}

// take takes one of login's room changes now, or refuses.
func (s *rateSlot) take(b *Broker, login string) *refusal {
	s.b, s.key, s.at = b, strings.ToLower(login), b.now()
	if !b.roomChanges.take(s.key, s.at, 0, roomChangesPerHour, 0) {
		return roomRefusal(http.StatusTooManyRequests, ReasonRoomRate, fmt.Sprintf("at most %d room changes an hour", roomChangesPerHour))
	}
	s.held = true
	return nil
}

// keep counts the change: it stood.
func (s *rateSlot) keep() { s.kept = true }

// release gives the change back unless it was kept.
func (s *rateSlot) release() {
	if s.held && !s.kept {
		s.b.roomChanges.give(s.key, s.at)
		s.held = false
	}
}

// pageRoomKey is the key of the live room made on the page id; a
// configured room answers config-room, anything else no-room.
func (b *Broker) pageRoomKey(id string) (string, *refusal) {
	key, ok := b.roomKey(id, b.roomq().AllRooms())
	switch {
	case ok && isPageKey(key):
		return key, nil
	case ok && strings.HasPrefix(key, "room:"):
		return "", roomRefusal(http.StatusConflict, ReasonRoomConfig, "This room is set in lever.yaml.")
	}
	return "", refusedNoRoomOnPage
}

// maxTombstonesForNew is the own tombstones kept (30 days each) at which
// no room is made on the page: the chat server keeps at most 1024 for an
// instance, and the rest is the standing rooms' headroom (their retire
// tombstones), so deleting page rooms never fills it.
const maxTombstonesForNew = 768

// tombstoneRoom refuses a new room made on the page while
// maxTombstonesForNew own tombstones are kept, naming when one goes.
func (r *recordRooms) tombstoneRoom() *refusal {
	n, next := r.nextFreed()
	if n < maxTombstonesForNew {
		return nil
	}
	return roomRefusal(http.StatusConflict, ReasonRoomDeletedFull, fmt.Sprintf(
		"%d deleted rooms are kept, each for %v after its delete; no room is made while %d are: the next is freed after %s",
		n, ownTombstoneKeep, maxTombstonesForNew, next.Format(time.RFC3339)))
}

// nextFreed is the count of own tombstones and when the oldest goes (zero
// when there is none).
func (r *recordRooms) nextFreed() (int, time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var oldest time.Time
	for _, t := range r.tombs {
		if oldest.IsZero() || t.Before(oldest) {
			oldest = t
		}
	}
	if oldest.IsZero() {
		return 0, oldest
	}
	return len(r.tombs), oldest.Add(ownTombstoneKeep).UTC()
}

// pageView is a room made on the page as its maker's answer shows it.
func (b *Broker) pageView(key string) ChatRoom {
	cr := ChatRoom{ID: b.roomID(key), Name: b.roomName(key), Kind: "page", Shape: ShapeGroup, Source: "page", CanPost: true, CanChange: true,
		Contacts: b.roomq().HoldsContact(key), Members: []ChatMember{}}
	if cr.Pending, cr.Failed = b.recRooms.roomMark(cr.ID); cr.Failed != "" {
		cr.CanPost = false
	}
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
	if others := b.recRooms.otherMembers(key); len(others) > 0 {
		cr.Shared = true
		cr.Members = append(cr.Members, others...)
	}
	return cr
}

// pageCreate is handleOperatorRoomsCreate on records.
func (b *Broker) pageCreate(w http.ResponseWriter, r *http.Request, req RoomCreateRequest) {
	want := pageWant{name: req.Name, people: []string{strings.ToLower(req.Login)}, others: map[string][]string{}}
	for _, a := range req.Agents {
		if !slices.Contains(want.agents, a) {
			want.agents = append(want.agents, a)
		}
	}
	for _, l := range req.People {
		if l = strings.ToLower(l); !slices.Contains(want.people, l) {
			want.people = append(want.people, l)
		}
	}
	for _, in := range req.Shared {
		if _, twice := want.others[in.Instance]; twice {
			b.writeRoomRefusal(w, req.Login, "create", roomRefusal(http.StatusBadRequest, ReasonBadRequest, "bad request: an instance twice"))
			return
		}
		rf := b.pageInstanceOK(in.Instance, in.Agents)
		if rf == nil {
			rf = b.offeredOK(in.Instance, in.Agents)
		}
		if rf != nil {
			b.writeRoomRefusal(w, req.Login, "create", rf)
			return
		}
		want.others[in.Instance] = slices.Clone(in.Agents)
	}
	id, err := b.recRooms.newPageID()
	if err != nil {
		b.writeRoomRefusal(w, req.Login, "create", roomRefusal(http.StatusServiceUnavailable, ReasonRoomUnavailable, "no room id could be drawn"))
		return
	}
	var slot rateSlot
	defer slot.release()
	rec, pending, rf := b.recRooms.writePage(r.Context(), id, pageWrite{fresh: true}, func(*identity.Record) (pageWant, *refusal) {
		if rf := b.pageNameFree(want.name, id); rf != nil {
			return pageWant{}, rf
		}
		if rf := b.pageMembersOK(want); rf != nil {
			return pageWant{}, rf
		}
		if live, _ := b.recRooms.pageIDs(); len(live) >= maxRoomsOnPage {
			return pageWant{}, roomRefusal(http.StatusConflict, ReasonRoomTooMany, fmt.Sprintf("there are %d page rooms, the most allowed; delete one first", maxRoomsOnPage))
		}
		if rf := b.recRooms.tombstoneRoom(); rf != nil {
			return pageWant{}, rf
		}
		if rf := slot.take(b, req.Login); rf != nil {
			return pageWant{}, rf
		}
		parties := want.parties()
		if rf := b.needConfirm(req.Login, "new:"+req.Name, parties, parties, req.Token); rf != nil {
			return pageWant{}, rf
		}
		return want, nil
	}, slot.keep)
	if rf != nil {
		b.writeRoomRefusal(w, req.Login, "create", rf)
		return
	}
	key := keyPage + b.recRooms.hexOf(rec.ID)
	b.audit("rooms", chatActor(req.Login), "allow", "made page room "+rec.Name, "room", rec.ID, "members", len(want.parties()), "instances", len(want.others),
		"pending", pending)
	b.roomSystem(r.Context(), key, b.partyWords(rooms.User(req.Login), false)+" made this room")
	writeJSONStatus(w, pageStatus(http.StatusCreated, pending), b.pageView(key))
}

// pageStatus is the status of a change that stands here: ok, or 202 while
// the chat server has yet to take it (the view says pending).
func pageStatus(ok int, pending bool) int {
	if pending {
		return http.StatusAccepted
	}
	return ok
}

// pageMember is roomMember on records: one agent or person, or (Instance)
// another instance with the agents of it the room names.
func (b *Broker) pageMember(w http.ResponseWriter, r *http.Request, req RoomMemberRequest, add bool) {
	what := map[bool]string{true: "add", false: "remove"}[add]
	p, one := memberParty(req)
	switch {
	case req.Instance != "" && (req.Agent != "" || req.Person != "" || req.Token != "" || !add && len(req.Agents) > 0):
		one = false
	case req.Instance != "":
		one = true
	case !add && req.Token != "" || len(req.Agents) > 0:
		one = false
	}
	if !one {
		b.writeRoomRefusal(w, req.Login, what, roomRefusal(http.StatusBadRequest, ReasonBadRequest, "bad request: name one agent, one person or one instance"))
		return
	}
	key, rf := b.pageRoomKey(req.Room)
	if rf != nil {
		b.writeRoomRefusal(w, req.Login, what, rf)
		return
	}
	id, _ := b.recRooms.keyID(key)
	if req.Instance != "" && add {
		rf := b.pageInstanceOK(req.Instance, req.Agents)
		if rf == nil {
			// The agents replace the ones it has here: only a new one is
			// looked for in what the instance offers.
			var fresh []string
			rec, _ := b.recRooms.record(id)
			for _, a := range req.Agents {
				if rec == nil || !slices.Contains(b.recRooms.otherInstances(rec)[req.Instance], a) {
					fresh = append(fresh, a)
				}
			}
			if len(fresh) > 0 {
				rf = b.offeredOK(req.Instance, fresh)
			}
		}
		if rf != nil {
			b.writeRoomRefusal(w, req.Login, what, rf)
			return
		}
	}
	var slot rateSlot
	defer slot.release()
	_, pending, rf := b.recRooms.writePage(r.Context(), id, pageWrite{}, func(prev *identity.Record) (pageWant, *refusal) {
		cur := b.recRooms.wantOf(prev)
		next := cur
		next.agents, next.people = slices.Clone(cur.agents), slices.Clone(cur.people)
		next.others = map[string][]string{}
		for k, v := range cur.others {
			next.others[k] = slices.Clone(v)
		}
		var added []rooms.Party
		switch {
		case req.Instance != "":
			// An instance no longer pinned is not in cur (wantOf), yet a
			// member until a change closes it: removing it is that change.
			_, in := b.recRooms.otherInstances(prev)[req.Instance]
			switch {
			case add:
				next.others[req.Instance] = slices.Clone(req.Agents)
			case !in:
				return pageWant{}, roomRefusal(http.StatusConflict, ReasonRoomNotMember, "not a member of this room")
			default:
				delete(next.others, req.Instance)
			}
		default:
			member := slices.Contains(cur.parties(), normLocal(p))
			switch {
			case add && member:
				return pageWant{}, roomRefusal(http.StatusConflict, ReasonRoomAlreadyMember, "already a member of this room")
			case !add && !member:
				return pageWant{}, roomRefusal(http.StatusConflict, ReasonRoomNotMember, "not a member of this room")
			}
			list := &next.agents
			if p.Kind == rooms.KindUser {
				list = &next.people
			}
			name := normLocal(p).Name
			if add {
				*list = append(*list, name)
				added = []rooms.Party{normLocal(p)}
			} else {
				*list = slices.DeleteFunc(*list, func(n string) bool { return n == name })
			}
		}
		if add {
			if rf := b.pageMembersOK(next); rf != nil {
				return pageWant{}, rf
			}
		}
		if rf := slot.take(b, req.Login); rf != nil {
			return pageWant{}, rf
		}
		if len(added) > 0 {
			if rf := b.needConfirm(req.Login, key, next.parties(), added, req.Token); rf != nil {
				return pageWant{}, rf
			}
		}
		return next, nil
	}, slot.keep)
	if rf != nil {
		b.writeRoomRefusal(w, req.Login, what, rf)
		return
	}
	who := boundedLogin(p.String())
	if req.Instance != "" {
		who = "instance " + boundedLogin(req.Instance)
	}
	b.audit("rooms", chatActor(req.Login), "allow", what+" "+who+" in page room "+b.roomName(key), "room", id, "pending", pending)
	by := b.partyWords(rooms.User(req.Login), false)
	switch {
	case req.Instance != "":
		// A room with another instance takes no system line.
	case add:
		b.markJoined(r.Context(), key, p)
		b.roomSystem(r.Context(), key, by+" added "+b.partyWords(p, false))
	default:
		b.roomSystem(r.Context(), key, by+" removed "+b.partyWords(p, false))
	}
	writeJSONStatus(w, pageStatus(http.StatusOK, pending), b.pageView(key))
}

// handleOperatorRoomsRename renames a room made on the page: one rev of
// its record, the same id.
func (b *Broker) handleOperatorRoomsRename(w http.ResponseWriter, r *http.Request) {
	var req RoomRenameRequest
	if err := decodeStrict(w, r, smallBodyLimit, &req); err != nil {
		b.writeRoomRefusal(w, req.Login, "rename", roomRefusal(http.StatusBadRequest, ReasonBadRequest, "bad request"))
		return
	}
	if rf := b.roomOperator(req.Login); rf != nil {
		b.writeRoomRefusal(w, req.Login, "rename", rf)
		return
	}
	if b.recRooms == nil || b.chatID == nil {
		b.writeRoomRefusal(w, req.Login, "rename", roomRefusal(http.StatusServiceUnavailable, ReasonRoomUnavailable, "rooms made on the page are not on records here"))
		return
	}
	key, rf := b.pageRoomKey(req.Room)
	if rf != nil {
		b.writeRoomRefusal(w, req.Login, "rename", rf)
		return
	}
	id, _ := b.recRooms.keyID(key)
	var old string
	var slot rateSlot
	defer slot.release()
	_, pending, rf := b.recRooms.writePage(r.Context(), id, pageWrite{}, func(prev *identity.Record) (pageWant, *refusal) {
		old = prev.Name // under pageMu: the name this change replaces
		if rf := b.pageNameFree(req.Name, id); rf != nil {
			return pageWant{}, rf
		}
		if req.Name == prev.Name {
			return pageWant{}, roomRefusal(http.StatusConflict, ReasonRoomNameTaken, "the room is already called "+req.Name)
		}
		if rf := slot.take(b, req.Login); rf != nil {
			return pageWant{}, rf
		}
		next := b.recRooms.wantOf(prev)
		next.name = req.Name
		return next, nil
	}, slot.keep)
	if rf != nil {
		b.writeRoomRefusal(w, req.Login, "rename", rf)
		return
	}
	b.audit("rooms", chatActor(req.Login), "allow", "renamed page room "+old+" to "+req.Name, "room", id, "pending", pending)
	b.roomSystem(r.Context(), key, b.partyWords(rooms.User(req.Login), false)+" renamed this room to "+req.Name)
	writeJSONStatus(w, pageStatus(http.StatusOK, pending), b.pageView(key))
}

// pageDelete is handleOperatorRoomsDelete on records: a signed tombstone,
// kept here; the server drops the room's rows. A room whose server is
// ahead of this instance is refused (server-ahead) unless req.Force, the
// operator's choice, which signs the tombstone above the server's rev; so
// is a room the server holds with no local record (an orphan, found by
// the repair).
func (b *Broker) pageDelete(ctx context.Context, w http.ResponseWriter, req RoomDeleteRequest) {
	if rev, orphan := b.recRooms.orphanRev(req.Room); orphan {
		b.orphanDelete(ctx, w, req, rev)
		return
	}
	key, rf := b.pageRoomKey(req.Room)
	if rf != nil {
		b.writeRoomRefusal(w, req.Login, "delete", rf)
		return
	}
	id, _ := b.recRooms.keyID(key)
	var name string
	var slot rateSlot
	defer slot.release()
	_, pending, rf := b.recRooms.writePage(ctx, id, pageWrite{keepLocal: req.Force}, func(prev *identity.Record) (pageWant, *refusal) {
		name = prev.Name
		if rf := slot.take(b, req.Login); rf != nil {
			return pageWant{}, rf
		}
		return pageWant{delete: true}, nil
	}, slot.keep)
	if rf != nil {
		b.writeRoomRefusal(w, req.Login, "delete", rf)
		return
	}
	b.audit("rooms", chatActor(req.Login), "allow", "deleted page room "+name, "room", id, "pending", pending, "force", req.Force)
	if pending {
		writeJSONStatus(w, http.StatusAccepted, ChatRoom{ID: id, Name: name, Kind: "page", Shape: ShapeGroup, Source: "page", Members: []ChatMember{}, Pending: true})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// orphanDelete deletes a room the chat server holds for this instance with
// no local record: a tombstone above the
// server's rev, cut at now, written here and put. Only with req.Force: the
// operator names a room no page lists.
func (b *Broker) orphanDelete(ctx context.Context, w http.ResponseWriter, req RoomDeleteRequest, rev uint64) {
	r := b.recRooms
	if !req.Force {
		b.writeRoomRefusal(w, req.Login, "delete", roomRefusal(http.StatusConflict, ReasonRoomServerAhead,
			"the chat server holds this room and this instance has no record of it: delete it with force, or run lever identity records"))
		return
	}
	if s := r.set(); s != nil {
		if _, wanted := s.Room(req.Room); wanted {
			b.writeRoomRefusal(w, req.Login, "delete", roomRefusal(http.StatusConflict, ReasonRoomConfig, "This room is set in lever.yaml."))
			return
		}
	}
	var slot rateSlot
	defer slot.release()
	if rf := slot.take(b, req.Login); rf != nil {
		b.writeRoomRefusal(w, req.Login, "delete", rf)
		return
	}
	srv := r.serverRecOf(ctx, req.Room)
	if !srv.Known || srv.Rev < rev {
		b.writeRoomRefusal(w, req.Login, "delete", roomRefusal(http.StatusServiceUnavailable, ReasonRoomUnavailable,
			"the chat server's record of the room cannot be read now; nothing changed"))
		return
	}
	r.pageMu.Lock()
	wr := r.write(srv)
	wr.Page = true
	tomb, _, err := r.rs.records.signOwn(wr, identity.NewTombstone(req.Room, 1, signedNow(b.now()), r.trustNow().SelfKey))
	if err == nil {
		r.wrote(tomb)
	} else {
		r.forget(req.Room)
	}
	r.pageMu.Unlock()
	if err != nil {
		b.audit("rooms", "broker", "error", "delete an orphan room "+req.Room+": "+err.Error())
		b.writeRoomRefusal(w, req.Login, "delete", roomRefusal(http.StatusServiceUnavailable, ReasonRoomUnavailable,
			"the room's record cannot be written now; nothing changed"))
		return
	}
	slot.keep()
	r.serverHas(req.Room, srv, true)
	_, err = r.syncOwn(ctx, req.Room, srv)
	b.audit("rooms", chatActor(req.Login), "allow", "deleted a room the chat server held with no record here", "room", req.Room, "pending", err != nil)
	if err != nil {
		writeJSONStatus(w, http.StatusAccepted, ChatRoom{ID: req.Room, Kind: "page", Shape: ShapeGroup, Source: "page", Members: []ChatMember{}, Pending: true})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// RoomInstanceView is one instance an operator may put in a room made on
// the page: its id, the local name config gives it (made safe), its
// fingerprint, whether it is pinned (always: only pinned instances are
// listed), and the agents of it this instance's rooms name.
type RoomInstanceView struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	Fingerprint string `json:"fingerprint"`
	Pinned      bool   `json:"pinned"`
	// Offered is the agents the instance offers (agentoffers.go), and
	// OfferedAt when it said so last: nil when it never did. Fresh says it is
	// connected now.
	Offered   []chatserver.AgentOffer `json:"offered,omitempty"`
	OfferedAt *time.Time              `json:"offered_at,omitempty"`
	Fresh     bool                    `json:"fresh,omitempty"`
}

// RoomInstancesResponse answers GET PathOperatorRoomsInstances.
type RoomInstancesResponse struct {
	Instances []RoomInstanceView `json:"instances"`
}

// handleOperatorRoomsInstances lists, for operators only, the instances
// this one pins (a hub's chat.serve.instances), each with the local name
// config gives it and the agents it offers (agentoffers.go).
func (b *Broker) handleOperatorRoomsInstances(w http.ResponseWriter, r *http.Request) {
	login := r.URL.Query().Get("login")
	if rf := b.roomOperator(login); rf != nil {
		b.writeRoomRefusal(w, login, "instances", rf)
		return
	}
	out := RoomInstancesResponse{Instances: []RoomInstanceView{}}
	for _, inst := range b.recRooms.pinned() {
		fp := normFingerprint(identity.Fingerprint(inst, b.recRooms.trustNow().Pins[inst]))
		v := RoomInstanceView{ID: inst, Name: safeInstanceName(b.recRooms.pins.names[inst]), Fingerprint: fp, Pinned: true}
		if k, ok := b.offerOf(inst); ok {
			v.Offered, v.OfferedAt, v.Fresh = k.Offer.Agents, &k.At, b.offerFresh(k)
		}
		out.Instances = append(out.Instances, v)
	}
	writeJSON(w, out)
}
