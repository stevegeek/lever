package broker

import (
	"maps"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
)

// acceptMessage is the one check on every message read from the chat
// server, in local mode too (plan 1.6). It refuses the message unless its
// ids parse and carry this instance's UUID, its room is the room asked for,
// its text passes msgstore.CheckText, its kind is msg or system (a system
// message from this instance's system party), its tier is empty, operator
// or contact, each of at most 64 addressees is a party of this instance,
// and its signature verifies with this instance's current key: the message
// form, or the import form for an imported row. No unsigned row is ever
// accepted.
//
// It returns the message in its local form: From and To as "agent:<slug>",
// "user:<login>" or "system", and only the states of this instance's agents
// in a known state, keyed by the agent's local party string. The states are
// the server's own records and decide nothing. A message that fails is
// dropped and counted for its room; doctor shows the counts.
func (b *Broker) acceptMessage(room string, m msgstore.Message) (msgstore.Message, bool) {
	out, _, ok := b.acceptRow(room, m)
	return out, ok
}

// acceptRow is acceptMessage that also says whether an agent may see the
// row. With the rooms on records, every row of an own id (standing or made
// on the page) is checked against the id's local record (verifyMessage),
// whether or not the room is in the set now (one that left the set after
// the reader's May still has its record), and refused when the id has no
// record: a row of class past (a retired key) is shown to people only.
// With no records no row is accepted.
func (b *Broker) acceptRow(room string, m msgstore.Message) (msgstore.Message, bool, bool) {
	if b.chatID == nil {
		return msgstore.Message{}, false, false
	}
	if b.recRooms != nil {
		// Every room is on records (W9): an id that is neither this
		// instance's nor a pinned owner's has no row.
		out, forAgents, ok := msgstore.Message{}, false, false
		if b.recRooms.onRecords(room) {
			out, forAgents, ok = b.recRooms.accept(room, m)
		}
		if !ok {
			if n, audit := b.dropped.add(room, b.now()); audit {
				b.audit("chat", "lever", "deny", "messages read from the chat server failed their checks; dropped", "room", room, "dropped", n)
			}
		}
		return out, forAgents, ok
	}
	if b.rooms == nil {
		// No rooms on records: chat is off, and no row is accepted (gate
		// B, S2).
		return msgstore.Message{}, false, false
	}
	// Rooms with no records: only the tests of the old rooms table build
	// them (oldRoomsForTests).
	out, ok := b.acceptOld(room, m)
	return out, ok, ok
}

func (b *Broker) acceptOld(room string, m msgstore.Message) (msgstore.Message, bool) {
	if mi, ok := ids.MessageInstance(m.ID); ok && mi != b.chatID.ID() && b.sharedKey(room) != "" {
		// Another instance's message in a shared room: it is read by the
		// shared feed (sharedfeed.go) and never shown or counted here.
		return msgstore.Message{}, false
	}
	out, ok := b.checkMessage(room, m)
	if !ok {
		// Counted always, audited at most once a room each dropAuditEvery:
		// a hostile server must not flood the audit log.
		if n, audit := b.dropped.add(room, b.now()); audit {
			b.audit("chat", "lever", "deny", "messages read from the chat server failed their checks; dropped", "room", room, "dropped", n)
		}
		return msgstore.Message{}, false
	}
	return out, true
}

func (b *Broker) checkMessage(room string, m msgstore.Message) (msgstore.Message, bool) {
	inst := b.chatID.ID()
	owner, ok := ids.RoomOwner(room)
	if !ok || m.Room != room || owner != inst && b.sharedKey(room) == "" {
		return msgstore.Message{}, false
	}
	if mi, ok := ids.MessageInstance(m.ID); !ok || mi != inst {
		return msgstore.Message{}, false
	}
	if msgstore.CheckText(m.Text, msgstore.MaxText) != nil {
		return msgstore.Message{}, false
	}
	switch m.Tier {
	case "", rooms.TierOperator, rooms.TierContact:
	default:
		return msgstore.Message{}, false
	}
	if len(m.To) > msgstore.MaxParties || m.Sig == "" {
		return msgstore.Message{}, false
	}
	from, ok := b.localParty(m.From)
	if !ok {
		return msgstore.Message{}, false
	}
	out := m
	out.From, out.To, out.States = from, nil, map[string]string{}
	shared := b.sharedKey(room) != ""
	for _, t := range m.To {
		l, ok := b.localParty(t)
		if !ok && shared {
			// A shared room's own post names the other instances' agents too:
			// valid agent parties are skipped here (they are not this
			// instance's to show), anything else is refused.
			if p, isParty := ids.ParseParty(t); isParty && p.Kind == ids.KindAgent && p.Instance != b.chatID.ID() {
				continue
			}
		}
		if !ok || l == partySystem {
			return msgstore.Message{}, false
		}
		out.To = append(out.To, l)
	}
	key := b.chatID.PublicKey()
	if m.Imported {
		// The tier is not in the import form, so an imported row has none.
		if m.Kind != "" || m.Tier != "" || from == partySystem || len(m.To) != 0 ||
			!identity.VerifyImport(key, identity.ImportFields{ID: m.ID, Room: m.Room, From: m.From, Time: m.Time, Text: m.Text}, m.Sig) {
			return msgstore.Message{}, false
		}
	} else {
		switch m.Kind {
		case msgstore.KindMsg:
			if from == partySystem {
				return msgstore.Message{}, false
			}
		case msgstore.KindSystem:
			if from != partySystem {
				return msgstore.Message{}, false
			}
		default:
			return msgstore.Message{}, false
		}
		if !identity.VerifyMessage(key, identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To,
			Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text}, m.Sig) {
			return msgstore.Message{}, false
		}
	}
	for p, st := range m.States {
		l, ok := b.localParty(p)
		if ok && msgstore.ValidState(st) && len(out.States) < msgstore.MaxParties {
			if q, isParty := parseLocal(l); isParty && q.Kind == rooms.KindAgent {
				out.States[l] = st
			}
		}
	}
	return out, true
}

// sharedKey is the local key of the shared room with the server's id, or "".
func (b *Broker) sharedKey(room string) string {
	if b.rooms == nil {
		return ""
	}
	return b.roomq().SharedKey(room)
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
