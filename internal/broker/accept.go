package broker

import (
	"maps"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/msgstore"
)

// acceptMessage is the one check on every message read from the chat
// server: the room's record decides (acceptRow). It returns the message
// in its local form: From and To as "agent:<slug>", "user:<login>" or
// "system", and only the states of this instance's agents in a known
// state, keyed by the agent's local party string. A message that fails is
// dropped and counted for its room; doctor shows the counts.
func (b *Broker) acceptMessage(room string, m msgstore.Message) (msgstore.Message, bool) {
	out, _, ok := b.acceptRow(room, m)
	return out, ok
}

// acceptRow is acceptMessage that also says whether an agent may see the
// row. Every row of an own id (standing or made on the page) is checked
// against the id's local record (verifyMessage), whether or not the room
// is in the set now (one that left the set after the reader's May still
// has its record), and refused when the id has no record: a row of class
// past (a retired key) is shown to people only. An id that is neither
// this instance's nor a pinned owner's has no row, and with no rooms (chat
// off) no row is accepted.
func (b *Broker) acceptRow(room string, m msgstore.Message) (msgstore.Message, bool, bool) {
	if b.chatID == nil || b.recRooms == nil {
		return msgstore.Message{}, false, false
	}
	out, forAgents, ok := msgstore.Message{}, false, false
	if b.recRooms.onRecords(room) {
		out, forAgents, ok = b.recRooms.accept(room, m)
	}
	if !ok {
		// Counted always, audited at most once a room each dropAuditEvery:
		// a hostile server must not flood the audit log.
		if n, audit := b.dropped.add(room, b.now()); audit {
			b.audit("chat", "lever", "deny", "messages read from the chat server failed their checks; dropped", "room", room, "dropped", n)
		}
	}
	return out, forAgents, ok
}

// dropCounts counts, for each room id, the messages acceptMessage dropped
// (what doctor shows), and when each room's drops were last audited.
type dropCounts struct {
	mu      sync.Mutex
	n       map[string]uint64
	audited map[string]time.Time
}

// dropAuditEvery is the least time between two audit lines about one
// room's drops.
const dropAuditEvery = 10 * time.Minute

// add counts one drop in room at now. It returns the room's count, and
// true when the drop is to be audited: the first one, or the first since
// dropAuditEvery.
func (d *dropCounts) add(room string, now time.Time) (uint64, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.n == nil {
		d.n, d.audited = map[string]uint64{}, map[string]time.Time{}
	}
	d.n[room]++
	last, ok := d.audited[room]
	if ok && now.Sub(last) < dropAuditEvery && !now.Before(last) {
		return d.n[room], false
	}
	d.audited[room] = now
	return d.n[room], true
}

// feedAudit writes the audit line of a row the feed of rooms with other
// instances did not deliver, at most once a room and reason each
// dropAuditEvery, with the count since the start; every such row is
// counted (sharedFeed.drop) whether or not a line is written (S8 of the
// W9 review).
func (b *Broker) feedAudit(room, reason, line string, kvs ...any) {
	if n, ok := b.feedDrops.add(room+" "+reason, b.now()); ok {
		b.audit("chat", "lever", "deny", line, append(kvs, "room", room, "count", n)...)
	}
}

// count is how many messages of room were dropped.
func (d *dropCounts) count(room string) uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.n[room]
}

// all is every room's count.
func (d *dropCounts) all() map[string]uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return maps.Clone(d.n)
}
