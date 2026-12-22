package broker

// Shared page rooms (T2083): on a hub (chat.server.admin_socket), an
// operator makes a page room with agents of other instances of the central
// server. The room is the server's: this broker asks it through RoomsAdmin,
// and only for room ids its own book holds, so it never changes a room it
// did not make (no adopt). Such a room holds this instance's operators
// only, never its agents and never a contact (sharedMemberWord); the other
// instances' agents are the server's members, which their own brokers join
// by their own rules.
//
// A make is: the book's checks (name, people, the rate) first; a pending
// mark in the book; the server's room, whose name starts with the mark's
// tag; the room in the book with the server's id, which drops the mark in
// the same write. A refusal of the book after the server made the room
// deletes it again. A mark left by a crash or a failed delete is the
// reconcile's: it deletes a room of this hub's directory whose name holds
// the tag and whose id the book does not hold, then drops the mark. Every
// server change runs under the book's adminMu, from the server's answer to
// the book's write.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/rooms"
	"github.com/stevegeek/lever/internal/termsafe"
)

const (
	// maxSharedPageMembers and maxSharedPageAgents bound a shared page
	// room's shape on the server, at the make and at every member change:
	// 8 instances (this one included) of 8 agents each, so a whole-room
	// post names at most 56 addressees, under msgstore.MaxParties.
	maxSharedPageMembers = 8
	maxSharedPageAgents  = 8
	// sharedRoomNameLen is the server's longest room name
	// (chatserver.MaxSharedNameLen).
	sharedRoomNameLen = 64
	// sharedReconcileEvery is how often the reconcile looks while a pending
	// mark is left.
	sharedReconcileEvery = time.Minute
	// maxInstanceName bounds an instance's name in the instances answer.
	maxInstanceName = 64
)

// ReasonRoomNoAdmin answers a shared page room change on an instance that
// makes no rooms on the central server (no chat.server.admin_socket).
const ReasonRoomNoAdmin = "no-rooms-admin" // 409

var refusedNoAdmin = roomRefusal(http.StatusConflict, ReasonRoomNoAdmin,
	"this instance makes no rooms on the chat server (chat.server.admin_socket is not set)")

// refusedAdmin is a failed call of the server's admin socket: nothing in
// the book changed.
func refusedAdmin(what string) *refusal {
	return roomRefusal(http.StatusServiceUnavailable, ReasonRoomUnavailable, "the chat server did not "+what+"; nothing changed here, try again")
}

// adminCtx bounds one call of the server's admin socket, on a context a
// caller that leaves does not cancel: a half-made change is worse than a
// late one.
func adminCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), chatCallTimeout)
}

// serverRoomName is the name of a shared page room on the server: the
// pending mark's tag, a space, and the page name, cut to the server's
// limit. Only the reconcile reads the tag back.
func serverRoomName(tag, name string) string {
	s := tag + " " + name
	if len(s) > sharedRoomNameLen {
		s = s[:sharedRoomNameLen]
	}
	return s
}

// checkInstanceAgents refuses an agent list a shared page room may not
// hold for one instance: more than maxSharedPageAgents, a name that is not
// an agent name, or one twice.
func checkInstanceAgents(agents []string) *refusal {
	if len(agents) > maxSharedPageAgents {
		return roomRefusal(http.StatusConflict, ReasonRoomTooManyMembers, fmt.Sprintf("a shared room names at most %d agents of one instance", maxSharedPageAgents))
	}
	seen := map[string]bool{}
	for _, a := range agents {
		if !ids.ValidSlug(a) || seen[a] {
			return roomRefusal(http.StatusBadRequest, ReasonRoomBadMember, "not an agent name, or one named twice: "+boundedLogin(a))
		}
		seen[a] = true
	}
	return nil
}

// checkOtherInstance refuses an instance id that may not be a member a
// shared page room adds: not an instance id, this instance, or the server;
// on a hub, also an instance chat.instances does not pin (the operator's
// config is the list of instances a hub's page reaches).
func (b *Broker) checkOtherInstance(inst string) *refusal {
	if !ids.ValidInstance(inst) || inst == b.chatID.ID() || inst == b.roomsCfg.SharedServer {
		return roomRefusal(http.StatusBadRequest, ReasonRoomBadMember, "not another instance of the chat server: "+boundedLogin(inst))
	}
	if _, pinned := b.roomq().Pin(inst); b.isHub() && !pinned {
		return roomRefusal(http.StatusBadRequest, ReasonRoomBadMember, "not an instance this hub pins in chat.instances: "+boundedLogin(inst))
	}
	return nil
}

// sharedAdminOn is the refusal when this broker cannot change rooms on the
// server: no RoomsAdmin, no pinned server, or chat off.
func (b *Broker) sharedAdminOn() *refusal {
	if b.roomsAdmin == nil {
		return refusedNoAdmin
	}
	if b.roomsCfg.SharedServer == "" || b.chatOn() != nil {
		return roomRefusal(http.StatusServiceUnavailable, ReasonRoomUnavailable, "chat with the central server is off now")
	}
	return nil
}

// createSharedPageRoom is handleOperatorRoomsCreate for a request with
// Shared: the operator and the book were checked.
func (b *Broker) createSharedPageRoom(w http.ResponseWriter, r *http.Request, req RoomCreateRequest, members []rooms.Party) {
	fail := func(rf *refusal) { b.writeRoomRefusal(w, req.Login, "create shared", rf) }
	if rf := b.sharedAdminOn(); rf != nil {
		fail(rf)
		return
	}
	if len(req.Agents) > 0 {
		fail(roomRefusal(http.StatusBadRequest, ReasonRoomBadMember, "a room shared with other instances holds this instance's operators only, never its agents"))
		return
	}
	if len(req.Shared) > maxSharedPageMembers-1 {
		fail(roomRefusal(http.StatusConflict, ReasonRoomTooManyMembers, fmt.Sprintf("a shared room holds at most %d instances, this one included", maxSharedPageMembers)))
		return
	}
	open := []RoomsAdminMember{{Instance: b.chatID.ID(), Agents: []string{}}}
	for _, s := range req.Shared {
		if rf := b.checkOtherInstance(s.Instance); rf != nil {
			fail(rf)
			return
		}
		if slices.ContainsFunc(open, func(m RoomsAdminMember) bool { return m.Instance == s.Instance }) {
			fail(roomRefusal(http.StatusBadRequest, ReasonRoomBadMember, "an instance is named twice"))
			return
		}
		if rf := checkInstanceAgents(s.Agents); rf != nil {
			fail(rf)
			return
		}
		open = append(open, RoomsAdminMember{Instance: s.Instance, Agents: append([]string{}, s.Agents...)})
	}
	k := b.book
	ch := b.roomChange(req.Login, nil)
	// The book's checks first: a refusal there asks nothing of the server.
	if rf := k.precheck(req.Login, req.Name, members, true, ch); rf != nil {
		fail(rf)
		return
	}
	k.adminMu.Lock()
	room, id, rf := b.openSharedPageRoom(r.Context(), req, members, open, ch)
	k.adminMu.Unlock()
	if rf != nil {
		fail(rf)
		return
	}
	b.shared.refresh()
	b.audit("rooms", chatActor(req.Login), "allow", "made shared page room "+room.Name, "room", id, "instances", len(open))
	writeJSONStatus(w, http.StatusCreated, b.pageRoomViewFresh(r.Context(), room.Key, id))
}

// openSharedPageRoom makes the room on the server and then in the book,
// under k.adminMu, and undoes the server's room when the book refuses.
func (b *Broker) openSharedPageRoom(ctx context.Context, req RoomCreateRequest, members []rooms.Party, open []RoomsAdminMember, ch bookChange) (bookRoom, string, *refusal) {
	k := b.book
	tag, rf := k.addPending()
	if rf != nil {
		return bookRoom{}, "", rf
	}
	actx, cancel := adminCtx(ctx)
	id, err := b.roomsAdmin.Open(actx, serverRoomName(tag, req.Name), open)
	cancel()
	if err != nil {
		// The server may have made it anyway: the mark stays for the
		// reconcile.
		b.audit("rooms", chatActor(req.Login), "error", "make shared page room: "+err.Error())
		return bookRoom{}, "", refusedAdmin("make the room")
	}
	if owner, ok := ids.RoomOwner(id); !ok || owner != b.roomsCfg.SharedServer {
		// Not the pinned server's room: the table would never show it.
		b.audit("rooms", chatActor(req.Login), "error", "make shared page room: the admin socket answered a room of another server", "room", boundedLogin(id))
		if ids.ValidRoom(id) {
			b.undoSharedPageRoom(ctx, tag, id)
		}
		return bookRoom{}, "", refusedAdmin("make the room as the pinned server")
	}
	var insts []bookInstance
	for _, m := range open {
		if m.Instance != b.chatID.ID() {
			insts = append(insts, bookInstance{Instance: m.Instance, Agents: slices.Clone(m.Agents)})
		}
	}
	room, rf := k.createShared(req.Login, req.Name, members, id, tag, insts, ch)
	if rf != nil {
		b.undoSharedPageRoom(ctx, tag, id)
		return bookRoom{}, "", rf
	}
	return room, id, nil
}

// undoSharedPageRoom deletes the server's room id that the book did not
// take, and drops its mark once it is gone. A delete that fails leaves the
// mark for the reconcile.
func (b *Broker) undoSharedPageRoom(ctx context.Context, tag, id string) {
	actx, cancel := adminCtx(ctx)
	err := b.roomsAdmin.Delete(actx, id)
	cancel()
	if err != nil && !errors.Is(err, ErrRoomsAdminNotFound) {
		b.audit("rooms", "broker", "error", "undo a shared room the book refused: "+err.Error(), "room", id)
		return
	}
	b.audit("rooms", "broker", "allow", "deleted a shared room the book refused", "room", id)
	if err := b.book.dropPending(tag); err != nil {
		b.log.Warn("room book: a pending mark was not dropped; the reconcile drops it", "err", err)
	}
}

// sharedPageMember is roomMember for an Instance: another instance's
// agents in a shared page room the book holds are set (add) or the
// instance is taken out (remove), on the server.
func (b *Broker) sharedPageMember(w http.ResponseWriter, r *http.Request, req RoomMemberRequest, add bool) {
	what := map[bool]string{true: "add instance", false: "remove instance"}[add]
	fail := func(rf *refusal) { b.writeRoomRefusal(w, req.Login, what, rf) }
	if req.Agent != "" || req.Person != "" || req.Token != "" || !add && len(req.Agents) > 0 {
		fail(roomRefusal(http.StatusBadRequest, ReasonBadRequest, "bad request: name one agent, one person or one instance"))
		return
	}
	if rf := b.roomOperator(req.Login); rf != nil {
		fail(rf)
		return
	}
	if !b.bookOn(w, req.Login, what) {
		return
	}
	key, rf := b.pageRoomFor(req.Room, false)
	if rf != nil {
		fail(rf)
		return
	}
	room, ok := b.book.room(key)
	if !ok {
		fail(refusedNoPageRoom)
		return
	}
	if room.SharedID == "" {
		fail(roomRefusal(http.StatusBadRequest, ReasonRoomBadMember, "this room is not shared with other instances"))
		return
	}
	if rf := b.sharedAdminOn(); rf != nil {
		fail(rf)
		return
	}
	if rf := b.checkOtherInstance(req.Instance); rf != nil {
		fail(rf)
		return
	}
	if rf := checkInstanceAgents(req.Agents); rf != nil {
		fail(rf)
		return
	}
	k := b.book
	k.adminMu.Lock()
	rf = b.changeSharedMember(r.Context(), req, room.SharedID, add)
	k.adminMu.Unlock()
	b.shared.refresh()
	if rf != nil {
		fail(rf)
		return
	}
	if add {
		b.audit("rooms", chatActor(req.Login), "allow", fmt.Sprintf("set instance %s with %d agents in shared page room %s", req.Instance, len(req.Agents), room.Name), "room", room.SharedID)
	} else {
		b.audit("rooms", chatActor(req.Login), "allow", "took instance "+req.Instance+" out of shared page room "+room.Name, "room", room.SharedID)
	}
	writeJSON(w, b.pageRoomViewFresh(r.Context(), key, room.SharedID))
}

// changeSharedMember checks the rate and the room's shape on the server's
// fresh directory, then changes the member there. k.adminMu is held.
func (b *Broker) changeSharedMember(ctx context.Context, req RoomMemberRequest, id string, add bool) *refusal {
	ch := b.roomChange(req.Login, nil)
	if rf := ch.check(bookRoom{}); rf != nil {
		return rf
	}
	sr, listed, err := b.freshSharedRoom(ctx, id)
	if err != nil {
		b.audit("rooms", chatActor(req.Login), "error", "read the shared directory: "+err.Error())
		return refusedAdmin("answer its directory")
	}
	if !listed {
		return roomRefusal(http.StatusServiceUnavailable, ReasonRoomUnavailable, "the chat server does not list this room for this instance now")
	}
	member := memberOf(sr, req.Instance) != nil
	actx, cancel := adminCtx(ctx)
	defer cancel()
	if add {
		if !member && len(sr.Members) >= maxSharedPageMembers {
			return roomRefusal(http.StatusConflict, ReasonRoomTooManyMembers, fmt.Sprintf("a shared room holds at most %d instances, this one included", maxSharedPageMembers))
		}
		err = b.roomsAdmin.Member(actx, id, RoomsAdminMember{Instance: req.Instance, Agents: append([]string{}, req.Agents...)})
	} else {
		if !member {
			return roomRefusal(http.StatusConflict, ReasonRoomNotMember, "not a member of this room")
		}
		err = b.roomsAdmin.Leave(actx, id, req.Instance)
	}
	if err != nil {
		b.audit("rooms", chatActor(req.Login), "error", "change a shared room's member: "+err.Error(), "room", id)
		return refusedAdmin("change the member")
	}
	ch.done()
	if err := b.book.setSharedInstance(id, req.Instance, req.Agents, !add); err != nil {
		// The server changed: say so, but the record addresses no agent the
		// hub did not set (setSharedInstance).
		b.audit("rooms", chatActor(req.Login), "error", "record a shared room's member: "+err.Error(), "room", id)
		return roomRefusal(http.StatusServiceUnavailable, ReasonRoomUnavailable, "the chat server changed the member, but the room book could not be written; set the member again")
	}
	return nil
}

// deleteSharedPageRoom deletes the shared page room key, whose server id
// the book holds: on the server first (a room it no longer holds counts as
// deleted), then in the book.
func (b *Broker) deleteSharedPageRoom(ctx context.Context, login, key, id string) *refusal {
	if b.roomsAdmin == nil {
		return refusedNoAdmin
	}
	k := b.book
	k.adminMu.Lock()
	defer k.adminMu.Unlock()
	ch := b.roomChange(login, nil)
	if rf := ch.check(bookRoom{}); rf != nil {
		return rf
	}
	actx, cancel := adminCtx(ctx)
	err := b.roomsAdmin.Delete(actx, id)
	cancel()
	if err != nil && !errors.Is(err, ErrRoomsAdminNotFound) {
		b.audit("rooms", chatActor(login), "error", "delete a shared page room: "+err.Error(), "room", id)
		return refusedAdmin("delete the room")
	}
	if rf := k.delete(key, ch); rf != nil {
		return rf
	}
	b.shared.refresh()
	return nil
}

// freshSharedRoom is the room id as the server's directory says now, and
// whether it lists it.
func (b *Broker) freshSharedRoom(ctx context.Context, id string) (chatclient.SharedRoom, bool, error) {
	if err := b.chatOn(); err != nil {
		return chatclient.SharedRoom{}, false, err
	}
	dctx, cancel := adminCtx(ctx)
	list, err := b.chat.Directory(dctx)
	cancel()
	if err != nil {
		return chatclient.SharedRoom{}, false, err
	}
	for _, sr := range list {
		if sr.ID == id {
			return sr, true, nil
		}
	}
	return chatclient.SharedRoom{}, false, nil
}

// pageRoomViewFresh is pageRoomView after a change on the server: the
// other instances' agents as the directory says now, or, when it cannot
// be read, as the feed last read it.
func (b *Broker) pageRoomViewFresh(ctx context.Context, key, id string) ChatRoom {
	sr, listed, err := b.freshSharedRoom(ctx, id)
	if err != nil {
		return b.pageRoomView(key)
	}
	cr := b.pageRoomView(key)
	cr.Members = slices.DeleteFunc(cr.Members, func(m ChatMember) bool { return m.Instance != "" })
	if listed {
		cr.Members = append(cr.Members, b.foreignMembersOf(sr)...)
	}
	return cr
}

// foreignMembers is the agents of the other instances in the shared room
// id, as the feed last read the directory; none when that read is stale.
// The feed's lock is held only to copy the room.
func (b *Broker) foreignMembers(id string) []ChatMember {
	f := &b.shared
	f.mu.Lock()
	sr, ok := f.dir[id]
	fresh := b.now().Sub(f.dirAt) < 2*sharedDirEvery
	f.mu.Unlock()
	if !ok || !fresh {
		return nil
	}
	return b.foreignMembersOf(sr)
}

// foreignMembersOf is the agents of the other instances in sr, each with
// its instance and the name the instance's card gives (its own word, made
// safe to show).
func (b *Broker) foreignMembersOf(sr chatclient.SharedRoom) []ChatMember {
	var out []ChatMember
	for _, m := range sr.Members {
		if m.Instance == b.chatID.ID() {
			continue
		}
		for _, a := range m.Agents {
			out = append(out, ChatMember{Kind: string(rooms.KindAgent), Name: a, Instance: m.Instance, InstanceName: safeInstanceName(m.Name)})
		}
	}
	return out
}

// safeInstanceName is an instance's own name as a page may show it: no
// control, format or invisible character, at most maxInstanceName runes.
func safeInstanceName(s string) string {
	s = strings.TrimSpace(termsafe.Sanitize(s))
	if r := []rune(s); len(r) > maxInstanceName {
		s = string(r[:maxInstanceName])
	}
	return s
}

// reconcileSharedRooms deletes the server rooms this hub made and never
// recorded: a room of the directory whose name starts with a pending
// mark's tag and whose id the book does not hold. A mark is dropped once
// a fresh directory shows nothing of it left.
func (b *Broker) reconcileSharedRooms(ctx context.Context) error {
	k := b.book
	if k == nil || b.roomsAdmin == nil {
		return nil
	}
	k.adminMu.Lock()
	defer k.adminMu.Unlock()
	tags := k.pendingTags()
	if len(tags) == 0 {
		return nil
	}
	if err := b.chatOn(); err != nil {
		return err
	}
	dctx, cancel := adminCtx(ctx)
	list, err := b.chat.Directory(dctx)
	cancel()
	if err != nil {
		return err
	}
	var bad error
	for _, tag := range tags {
		clean := true
		for _, sr := range list {
			if !strings.HasPrefix(sr.Name, tag+" ") || k.holdsSharedID(sr.ID) {
				continue
			}
			if owner, ok := ids.RoomOwner(sr.ID); !ok || owner != b.roomsCfg.SharedServer {
				continue
			}
			actx, cancel := adminCtx(ctx)
			err := b.roomsAdmin.Delete(actx, sr.ID)
			cancel()
			if err != nil && !errors.Is(err, ErrRoomsAdminNotFound) {
				clean, bad = false, cmpErr(bad, err)
				continue
			}
			b.audit("rooms", "broker", "allow", "deleted a shared room this hub made and never recorded", "room", sr.ID)
		}
		if clean {
			bad = cmpErr(bad, k.dropPending(tag))
		}
	}
	if bad != nil {
		b.shared.refresh()
	}
	return bad
}

// runSharedReconcile runs the reconcile at start and then every
// sharedReconcileEvery; it does nothing while no mark is left.
func (b *Broker) runSharedReconcile(ctx context.Context) {
	t := time.NewTicker(sharedReconcileEvery)
	defer t.Stop()
	for {
		if err := b.reconcileSharedRooms(ctx); err != nil && !errors.Is(err, errChatOff) {
			b.log.Warn("shared rooms: the reconcile of rooms made and not recorded did not finish; it runs again", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RoomInstanceView is one instance an operator may put in a shared page
// room: its id, its own name (made safe), its fingerprint, whether this
// instance's chat.instances pins that fingerprint, and the agents of it the
// server's directory lists in this hub's rooms.
type RoomInstanceView struct {
	ID          string   `json:"id"`
	Name        string   `json:"name,omitempty"`
	Fingerprint string   `json:"fingerprint"`
	Pinned      bool     `json:"pinned"`
	Agents      []string `json:"agents"`
}

// RoomInstancesResponse answers GET PathOperatorRoomsInstances.
type RoomInstancesResponse struct {
	Instances []RoomInstanceView `json:"instances"`
}

// handleOperatorRoomsInstances lists the server's instances for the page's
// picker: operators only, on a hub only.
func (b *Broker) handleOperatorRoomsInstances(w http.ResponseWriter, r *http.Request) {
	login := r.URL.Query().Get("login")
	if rf := b.roomOperator(login); rf != nil {
		b.writeRoomRefusal(w, login, "instances", rf)
		return
	}
	if b.recRooms != nil {
		b.pageInstances(w)
		return
	}
	if rf := b.sharedAdminOn(); rf != nil {
		b.writeRoomRefusal(w, login, "instances", rf)
		return
	}
	actx, cancel := adminCtx(r.Context())
	list, err := b.roomsAdmin.Instances(actx)
	cancel()
	if err != nil {
		b.audit("rooms", chatActor(login), "error", "instances: "+err.Error())
		b.writeRoomRefusal(w, login, "instances", refusedAdmin("list its instances"))
		return
	}
	agents := map[string][]string{}
	dctx, cancel := adminCtx(r.Context())
	dir, err := b.chat.Directory(dctx)
	cancel()
	if err == nil {
		for _, sr := range dir {
			for _, m := range sr.Members {
				for _, a := range m.Agents {
					if ids.ValidSlug(a) && !slices.Contains(agents[m.Instance], a) {
						agents[m.Instance] = append(agents[m.Instance], a)
					}
				}
			}
		}
	}
	out := RoomInstancesResponse{Instances: []RoomInstanceView{}}
	seen := map[string]bool{}
	for _, in := range list {
		if !ids.ValidInstance(in.ID) || seen[in.ID] || in.ID == b.chatID.ID() || in.ID == b.roomsCfg.SharedServer {
			continue
		}
		seen[in.ID] = true
		fp := normFingerprint(in.Fingerprint)
		pin, pinned := b.roomq().Pin(in.ID)
		as := agents[in.ID]
		slices.Sort(as)
		if as == nil {
			as = []string{}
		}
		out.Instances = append(out.Instances, RoomInstanceView{ID: in.ID, Name: safeInstanceName(in.Name), Fingerprint: fp,
			Pinned: pinned && fp != "" && fp == normFingerprint(pin), Agents: as})
	}
	slices.SortFunc(out.Instances, func(a, c RoomInstanceView) int { return strings.Compare(a.ID, c.ID) })
	writeJSON(w, out)
}

// normFingerprint is a fingerprint as 32 lower-case hex digits, without
// the spaces identity.Fingerprint groups it by; "" for anything else.
func normFingerprint(s string) string {
	s = strings.ToLower(strings.ReplaceAll(s, " ", ""))
	if len(s) != 32 || strings.Trim(s, "0123456789abcdef") != "" {
		return ""
	}
	return s
}
