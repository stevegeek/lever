package broker

import (
	"slices"
	"sync/atomic"
	"time"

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
