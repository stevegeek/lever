package broker

import (
	"fmt"
	"slices"

	"github.com/stevegeek/lever/internal/rooms"
)

// spawnedRegistry is the rooms table's view of spawned agents, read from
// the broker's own registry at every check: the record the broker wrote at
// spawn (template, creator, seal) and the templates as configured now.
// Nothing an agent says reaches it.
type spawnedRegistry struct{ b *Broker }

// Spawned reports an active spawned agent. A config worker has no record
// and is never reported, so the registry cannot change what config says
// about it.
//
// Sealed is the record's seal or its template's now: a config change can
// seal a running agent but never unseal one. Rooms are its template's
// rooms as configured now, and nil when the template is gone or the agent
// is not where its template puts it (driven no more, as in usable).
func (r spawnedRegistry) Spawned(name string) (rooms.Spawned, bool) {
	rec, ok := r.b.workers.record(name)
	if !ok || rec.State != AgentActive || rec.IsCommand() {
		return rooms.Spawned{}, false
	}
	sp := rooms.Spawned{Sealed: r.b.sealedAgent(name), ManagerMay: r.b.managerMayReach(name)}
	if t, ok := r.b.workers.template(rec.Template); ok && inPlace(rec, t) {
		sp.Rooms = slices.Clone(t.Rooms)
	}
	return sp, true
}

// Names lists the active spawned agents; a command run is none.
func (r spawnedRegistry) Names() []string {
	var out []string
	for _, rec := range r.b.workers.recordList() {
		if rec.State == AgentActive && !rec.IsCommand() {
			out = append(out, rec.Name)
		}
	}
	return out
}

// newRooms builds the rooms table over the broker's registry. A config
// the table refuses, or one built for another manager, leaves the broker
// with no table, which refuses every message between agents: brokerctl
// checks the same config at start (checkRooms), so this is a last guard.
// A refused table is a nil brokerRooms, never one holding a nil table.
func (b *Broker) newRooms(c rooms.Config) brokerRooms {
	if c.Manager != b.managerSlug {
		b.log.Error("rooms: the table's manager is not this broker's; every message between agents is refused", "rooms_manager", c.Manager, "manager", b.managerSlug)
		return nil
	}
	// A nil *roomBook must be a nil Book, not a Book holding nil.
	var book rooms.Book
	if b.book != nil {
		book = b.book
	}
	t, err := rooms.New(c, spawnedRegistry{b}, book, hubSource{b})
	if err != nil {
		b.log.Error("rooms: every message between agents is refused", "err", err)
		return nil
	}
	return t
}

// oldRoomsForTests is set only by tests: it gives a broker with no rooms
// on records the rooms table and room book of before W9, for the tests of
// the code W11 deletes with them (rooms.Table, the book, the hub rooms, the
// directory feed). Production never sets it, so nothing there builds a
// rooms table (gate B, S2).
var oldRoomsForTests func(b *Broker, c Config, d DispatchConfig)

// newPolicy is config's policy (rooms.Policy); nil, audited, when config
// is refused: brokerctl refuses such a config before the broker starts
// (checkRooms), so this is a last guard.
func (b *Broker) newPolicy(c rooms.Config) *rooms.Policy {
	p, err := rooms.NewPolicy(c)
	if err != nil {
		b.log.Error("rooms: config's policy is refused; no login has a tier", "err", err)
		b.audit("rooms", "broker", "error", "rooms: config's policy is refused; no login has a tier: "+err.Error())
		return nil
	}
	return p
}

// newRoomsOnRecords is newRooms with the standing rooms on records
// (roomsnew.go). Any refusal leaves the broker with no rooms, as newRooms'
// does.
//
// brokerctl refuses such a config before the broker starts (checkRooms and
// CheckStandingRooms), so this is a last guard; its reason is kept in
// b.roomsOff, audited, and shown by doctor (ChatDroppedResponse).
func (b *Broker) newRoomsOnRecords(c rooms.Config, cr *ChatRecords) brokerRooms {
	off := func(err error) brokerRooms {
		b.roomsOff = err.Error()
		b.log.Error("rooms on records: every room is refused", "err", err)
		b.audit("rooms", "broker", "error", "rooms on records: every room is refused: "+err.Error())
		return nil
	}
	if c.Manager != b.managerSlug {
		return off(fmt.Errorf("rooms: the table's manager %q is not this broker's %q", c.Manager, b.managerSlug))
	}
	r, err := b.newRecordRooms(c, cr)
	if err != nil {
		return off(err)
	}
	b.recRooms = r
	return r
}

// party is the rooms party of a certificate CN: the manager's CN maps to
// its slug, and a worker's CN is its slug. A slug alias of the manager is
// not a CN, so it is no party.
func (b *Broker) party(cn string) (rooms.Party, bool) {
	got, slug, _, ok := b.identity(cn)
	if !ok || got != cn {
		return rooms.Party{}, false
	}
	return rooms.Agent(slug), true
}

// sealedAgent reports whether name is a spawned agent whose record was
// sealed at spawn or whose template sets messaging: none now.
func (b *Broker) sealedAgent(name string) bool {
	rec, ok := b.workers.record(name)
	if !ok {
		return false
	}
	if rec.Sealed {
		return true
	}
	t, ok := b.workers.template(rec.Template)
	return ok && t.Sealed
}

// roomBetween is the room that permits a message from agent from to agent
// to, both slugs, by the rooms table alone.
//
// A send to oneself is a note, between no two parties, and is recorded in
// no room (room ""). The manager may always write one, as it always could.
// Any other agent may while it is a member of any room (plan 1.7): so a
// sealed agent cannot, and neither can an agent whose every room is gone.
//
// The error is b.roomq().Between's: rooms.ErrNoRoom, or
// rooms.ErrContactOnly when the only rooms two agents share hold a contact.
func (b *Broker) roomBetween(from, to string) (room string, err error) {
	if from == to {
		if from == b.managerSlug || len(b.roomq().Rooms(rooms.Agent(from))) > 0 {
			return "", nil
		}
		return "", rooms.ErrNoRoom
	}
	return b.roomq().Between(rooms.Agent(from), rooms.Agent(to))
}
