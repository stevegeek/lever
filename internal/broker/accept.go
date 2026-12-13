package broker

import (
	"sync"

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
// dropped and counted for its room.
func (b *Broker) acceptMessage(room string, m msgstore.Message) (msgstore.Message, bool) {
	if b.chatID == nil {
		return msgstore.Message{}, false
	}
	out, ok := b.checkMessage(room, m)
	if !ok {
		b.dropped.add(room)
		b.audit("chat", "lever", "deny", "a message read from the chat server failed its checks; dropped", "room", room)
		return msgstore.Message{}, false
	}
	return out, true
}

func (b *Broker) checkMessage(room string, m msgstore.Message) (msgstore.Message, bool) {
	inst := b.chatID.ID()
	if owner, ok := ids.RoomOwner(room); !ok || owner != inst || m.Room != room {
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
	for _, t := range m.To {
		l, ok := b.localParty(t)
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

// dropCounts counts, for each room id, the messages acceptMessage dropped:
// what doctor shows.
type dropCounts struct {
	mu sync.Mutex
	n  map[string]uint64
}

func (d *dropCounts) add(room string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.n == nil {
		d.n = map[string]uint64{}
	}
	d.n[room]++
}

// count is how many messages of room were dropped.
func (d *dropCounts) count(room string) uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.n[room]
}
