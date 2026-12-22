package broker

import (
	"crypto/ed25519"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/rooms"
)

// Hub rooms (chat.hub): rooms the hub instance made on the central server
// that this instance joins with no rooms[] entry. The shared feed decides
// which rooms are joined (rooms.HubJoin, once per pass, against the
// directory) and stores the answer here with its time. The rooms table
// reads only that snapshot, through hubSource: never the feed's lock, which
// is held while the feed asks the table (sharedStatus), so a look cannot
// wait on the feed.

// hubSnapshotMaxAge is how long a snapshot is used: a feed that stopped
// (chat off, the directory unread) leaves no hub room behind.
const hubSnapshotMaxAge = 2 * sharedDirEvery

// hubSnapshot is the hub rooms joined, with when they were decided.
type hubSnapshot struct{ p atomic.Pointer[hubRoomsAt] }

type hubRoomsAt struct {
	at    time.Time
	rooms []rooms.HubRoom
}

// store replaces the snapshot. The caller gives up rs.
func (s *hubSnapshot) store(rs []rooms.HubRoom, at time.Time) {
	s.p.Store(&hubRoomsAt{at: at, rooms: rs})
}

// load is the snapshot's rooms, a copy, or nil when there is none or it is
// older than hubSnapshotMaxAge (or from a time after now).
func (s *hubSnapshot) load(now time.Time) []rooms.HubRoom {
	h := s.p.Load()
	if h == nil || now.Before(h.at) || now.Sub(h.at) >= hubSnapshotMaxAge {
		return nil
	}
	out := make([]rooms.HubRoom, len(h.rooms))
	for i, r := range h.rooms {
		out[i] = rooms.HubRoom{ID: r.ID, Agents: slices.Clone(r.Agents)}
	}
	return out
}

// hubSource is the rooms table's view of the hub rooms joined: the
// snapshot, read without a lock.
type hubSource struct{ b *Broker }

// HubRooms is the snapshot's rooms; nil when it is missing or stale.
func (h hubSource) HubRooms() []rooms.HubRoom { return h.b.hubRooms.load(h.b.now()) }

// setHubRooms stores the hub rooms joined now. The shared feed calls it once
// per pass, after it read the directory and decided each room by
// rooms.HubJoin, and without holding its lock.
func (b *Broker) setHubRooms(rs []rooms.HubRoom) { b.hubRooms.store(rs, b.now()) }

// hubWhyCap is ChatHubStatus.Ignored's word for a room past
// chat.hub.max_rooms; hubWhyName for one whose derived name a configured or
// page room has, which the rooms table leaves out.
const (
	hubWhyCap  = "cap"
	hubWhyName = "name"
)

// hubJoined is one hub room this instance is in: the server's id and when
// it joined, the bound of what its agents read there (hubJoins).
type hubJoined struct {
	id string
	at time.Time
}

// hubDiff decides, once per pass of the shared feed, which rooms of the
// directory dir are hub rooms this instance is in (rooms.HubJoin for each,
// in id order, at most chat.hub.max_rooms of them), stores the answer for
// the rooms table, and compares it with the last pass: a room joined is
// audited and its agents read it from now on; a room left is audited and
// its cursor dropped, so nothing said while it was left is delivered. A
// nil dir (chat off, the directory unknown) leaves every room. Nothing is
// said to an agent. It must be called without the feed's lock.
func (b *Broker) hubDiff(dir map[string]chatclient.SharedRoom) {
	pin := b.roomsCfg.Hub
	if pin == nil || b.chatID == nil || b.rooms == nil {
		return
	}
	self := b.chatID.ID()
	st := &ChatHubStatus{HubKey: HubKeyAbsent}
	why := map[string]string{} // by room id: why it is not joined
	ignore := func(id, w string) {
		why[id] = w
		if st.Ignored == nil {
			st.Ignored = map[string]int{}
		}
		st.Ignored[w]++
	}
	var joined []rooms.HubRoom
	for _, id := range slices.Sorted(maps.Keys(dir)) {
		if b.otherSourceID(id) {
			continue // a configured or page room: not the hub's to decide
		}
		dr := rooms.DirRoom{ID: id}
		for _, m := range dir[id].Members {
			fp := keyFingerprint(m.Instance, m.Key)
			dr.Members = append(dr.Members, rooms.DirMember{Instance: m.Instance, Fingerprint: fp, Agents: m.Agents})
			if m.Instance != pin.Instance {
				continue
			}
			if fp == "" || fp != b.roomsCfg.Pins[pin.Instance] {
				st.HubKey = HubKeyMismatch
			} else if st.HubKey == HubKeyAbsent {
				st.HubKey = HubKeyMatch
			}
		}
		agents, w := rooms.HubJoin(*pin, b.roomsCfg.Pins, b.roomsCfg.SharedServer, self, dr)
		switch {
		case w != "":
			ignore(id, w)
		case len(joined) >= pin.MaxRooms:
			ignore(id, hubWhyCap)
		default:
			joined = append(joined, rooms.HubRoom{ID: id, Agents: agents})
		}
	}
	b.setHubRooms(joined)
	// The table's word is final: a room whose derived name another room
	// has is not one.
	in := map[string]string{} // key -> id
	for _, k := range b.roomq().SharedRooms() {
		if b.roomq().SharedSource(k) == rooms.SourceHub {
			id, _ := b.roomq().SharedID(k)
			in[k] = id
		}
	}
	for _, h := range joined {
		if _, ok := in[rooms.HubKey(h.ID)]; !ok {
			ignore(h.ID, hubWhyName)
		}
	}
	st.Joined = len(in)

	now := b.now()
	f := &b.shared
	f.mu.Lock()
	if f.hubJoined == nil {
		f.hubJoined = map[string]hubJoined{}
	}
	var came, went []string
	for k, id := range in {
		if _, ok := f.hubJoined[k]; !ok {
			f.hubJoined[k] = hubJoined{id: id, at: now}
			came = append(came, k)
		}
	}
	left := map[string]string{} // key -> id
	for k, j := range f.hubJoined {
		if _, ok := in[k]; !ok {
			delete(f.hubJoined, k)
			// Every per-room entry goes: the server chooses hub room ids, so
			// none may outlive the room.
			delete(f.cursor, j.id)
			delete(f.lastPoll, j.id)
			delete(f.dropped, j.id)
			delete(f.delivered, j.id)
			left[k] = j.id
			went = append(went, k)
		}
	}
	f.hubStatus = st
	f.mu.Unlock()

	slices.Sort(came)
	slices.Sort(went)
	for _, k := range came {
		b.audit("chat", "lever", "allow", "joined hub room "+rooms.HubName(k), "room", in[k])
	}
	for _, k := range went {
		w := why[left[k]]
		switch {
		case dir == nil:
			w = "the directory is not known"
		case w == "":
			w = "not listed"
		}
		b.audit("chat", "lever", "allow", "left hub room "+rooms.HubName(k)+": "+w, "room", left[k])
	}
}

// otherSourceID reports whether a configured shared room or a page room of
// the book has the server's room id: such a room is never a hub room.
func (b *Broker) otherSourceID(id string) bool {
	for _, n := range b.roomsCfg.Named {
		if n.Shared != nil && n.Shared.ID == id {
			return true
		}
	}
	return b.book != nil && b.book.holdsSharedID(id)
}

// keyFingerprint is the fingerprint of instance's key as 32 lower-case hex
// digits, the form config pins it in; "" for a key of the wrong size.
func keyFingerprint(instance string, key []byte) string {
	if len(key) != ed25519.PublicKeySize {
		return ""
	}
	return strings.ReplaceAll(identity.Fingerprint(instance, key), " ", "")
}

// hubStatus is chat.hub's part of the status answer; nil with no chat.hub.
func (b *Broker) hubStatus() *ChatHubStatus {
	if b.roomsCfg.Hub == nil {
		return nil
	}
	f := &b.shared
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.hubStatus == nil {
		return &ChatHubStatus{HubKey: HubKeyAbsent}
	}
	st := *f.hubStatus
	st.Ignored = maps.Clone(st.Ignored)
	return &st
}

// hubJoinedAt is when this instance joined the hub room key; ok is false
// when it is not in it.
func (b *Broker) hubJoinedAt(key string) (time.Time, bool) {
	f := &b.shared
	f.mu.Lock()
	defer f.mu.Unlock()
	j, ok := f.hubJoined[key]
	return j.at, ok
}

// hubJoins is the join bound (roomJoins) with hub rooms: an agent reads a
// hub room from when this instance last joined it, so nothing said before,
// or while a third member was there, is read; a room it is not in is
// bounded at now. A person reading a hub room is an operator: no bound.
// Every other room is the book's.
type hubJoins struct {
	book roomJoins
	b    *Broker
}

func (j hubJoins) joined(room string, p rooms.Party) (time.Time, bool) {
	if !strings.HasPrefix(room, rooms.HubPrefix) {
		return j.book.joined(room, p)
	}
	if p.Kind != rooms.KindAgent {
		return time.Time{}, false
	}
	if at, ok := j.b.hubJoinedAt(room); ok {
		return at, true
	}
	return j.b.now(), true
}

// hubRoomLabel is hubLabel of the hub room with the server's id, from the
// directory this broker holds; "" when it is not there.
func (b *Broker) hubRoomLabel(id string) string {
	f := &b.shared
	f.mu.Lock()
	r, ok := f.dir[id]
	f.mu.Unlock()
	if !ok {
		return ""
	}
	return hubLabel(r.Name)
}

// hubLabel is the name the hub gave a hub room on the server, for pages
// only: the hub's tag ("<16 hex> ", serverRoomName) cut off, made safe to
// show. Never an agent's, a marker's, the ledger's or the audit's.
func hubLabel(name string) string {
	if tag, rest, ok := strings.Cut(name, " "); ok && pendingTagRE.MatchString(tag) {
		name = rest
	}
	return safeInstanceName(name)
}
