package broker

// The broker's seam for room questions (design 4.1, package W5). Every
// question the broker asks of its rooms goes through roomQuestions, so the
// room set (roomset.go, over rooms.Standing) can take the place of the
// rooms table behind it without touching a caller. Two implementations
// answer every method: *rooms.Table, and recordRooms (roomsnew.go), which
// keeps the standing rooms and the rooms made on the page on room records
// where ChatConfig.Records is set (roomspage.go: the same rules, with the
// record as the book) and asks the table for policy. This file names the
// methods and the exact semantics both keep. Tier and Handle are not room
// questions: they are config policy (who is an operator or a contact, a
// login's handle), kept on the field beside the seam (brokerRooms) and
// answered from config by any implementation.
//
// The contract, as *rooms.Table keeps it today. Parties are this
// instance's: rooms.Party has no instance, and a user's login is compared
// in lower case (every method lowercases a user party itself). Room keys
// are the table's: "dm:<agent>:<login>", "agent:<worker>", "room:<name>"
// (configured), "page:<id>" (made on the page) and "hub:<id>" (a hub's
// room). Each method that reads the page-room book and the hub list reads
// them once (one look) and answers on that look; two calls may see
// different looks. Pin reads neither, and Peers reads the registry before
// its look.
// With no rooms (b.rooms nil: chat is off, or the rooms on records were
// refused) every room question gets noRooms' answer: false, nil, "" or
// rooms.ErrNoRoom; the policy (Tier, Handle, Pin) is still config's
// (rooms.Policy), so an operator stays one on the page. No rooms table is
// built in production (gate B, S2). Callers ask through b.roomq(), never
// b.rooms directly.
//
// May(p, act, room): the only membership decision. False unless act is
// rooms.Post or rooms.Read, p exists (the manager, a config worker, a
// spawned agent in the registry, or a login in config), p is not a sealed
// agent, and the room exists now. Then true for a member, for both
// actions; and true for an operator login reading any room that exists
// (an operator reads every room but posts only where it is a member). A
// contact is a member of its dm: rooms with the agents config lists for
// it, and of a configured or page room only while RoomContacts lists it,
// so May(contact, Read, room) is false for any other room. A contact
// never gets the operator's read of every room.
//
// Members(room): the members of a room that exists now, as a fresh slice
// the caller may keep; ok false for a malformed key or a room that does
// not exist. dm: is {agent, login}; agent: is {worker, manager} (a spawned
// worker only while the manager may reach it); a configured room is its
// agents, its people that are operators or listed room contacts, then
// spawned agents of templates naming it (not in a room that holds a
// contact); a page room is the book's members that exist (no agent in a
// shared page room); a hub room is its agents that exist. An operator who
// only reads is not a member.
//
// AllRooms(): every room that exists now, in this order: dm: rooms (for
// each agent: the manager, config workers in config order, spawned agents
// sorted; within it logins sorted), agent: rooms in the same agent order,
// configured rooms in config order, page rooms in book order, hub rooms in
// id order.
//
// Rooms(p): the rooms p is a member of, in AllRooms' order; nil for a
// party that does not exist. The operator's read of every room does not
// add to it.
//
// HoldsContact(room): whether a room that exists now has a contact among
// its members now; false for a room that does not exist.
//
// Between(a, b): the room that permits a message from a to b. For an agent
// and a person: their dm: room if both may post there, else ErrNoRoom.
// For two agents: the first room in the order agent:<a>, agent:<b>,
// configured rooms in config order, page rooms in book order, where both
// may post and that holds no person; failing that the first such room
// that holds a person but no contact; failing that ErrContactOnly if a
// room both may post in holds a contact, else ErrNoRoom. A hub room is
// never an answer (its members are the server's word alone). Page rooms
// are answers today: two agents whose only shared room is a page room are
// peers. W3's rooms.Standing does not see page rooms (W3 review, S9), so a
// replacement must merge the page rooms in after the configured rooms, in
// book order, with the same contact rules, or record the change. Two
// people, and a party and itself, have no room (ErrNoRoom). The answer is
// the same whichever side asks.
//
// Peers(p): every agent (manager, config workers, spawned agents) and
// every config login (operator or contact) q other than p for which
// Between(p, q) has a room, sorted by Party.String, without duplicates.
//
// Address(sender, room, names, first): who a message is for (see
// rooms.Addressing). ok false when May(sender, Post, room) is false. A
// name is a mention only as the lower-case handle (Handle) of a current
// member other than the sender; a handle two members share resolves to
// neither. Deliver is the mentioned agents, or every agent member but the
// sender when nothing resolved or UnknownFirst is set.
//
// Pin(instance): the fingerprint chat.instances pins for instance.
//
// The joins (shared rooms of the central server: configured rooms with a
// shared id in config order, shared page rooms in book order, then hub
// rooms in id order; an id is one room, the first source keeps it):
//
//   - SharedRooms(): the local keys of every shared room, in that order.
//   - SharedID(key): the server's id of the shared room key; ok false for
//     any other key, and always for dm: and agent: keys.
//   - SharedKey(id): the local key of the shared room with the server's id;
//     "" if none.
//   - SharedSource(key): rooms.SourceConfig, rooms.SourcePage or
//     rooms.SourceHub; "" for any other key.
//   - SharedOperatorPin(id, instance, login): the fingerprint instance's
//     key must have for login, in the shared room id, to count as this
//     instance's operator: the pair config lists for that room, or in a hub
//     room the hub and one of its operators with the hub's pin; ok false
//     for any other pair.

import "github.com/stevegeek/lever/internal/rooms"

// roomQuestions is every question the broker asks of its rooms. Its
// semantics are the file header's.
type roomQuestions interface {
	May(p rooms.Party, act rooms.Action, room string) bool
	Members(room string) ([]rooms.Party, bool)
	Rooms(p rooms.Party) []string
	AllRooms() []string
	HoldsContact(room string) bool
	Between(a, b rooms.Party) (string, error)
	Peers(p rooms.Party) []rooms.Party
	Address(sender rooms.Party, room string, names []string, first string) (rooms.Addressing, bool)
	Pin(instance string) (fingerprint string, ok bool)

	SharedRooms() []string
	SharedID(key string) (id string, ok bool)
	SharedKey(id string) string
	SharedSource(key string) string
	SharedOperatorPin(id, instance, login string) (fingerprint string, ok bool)
}

// roomPolicy is the config policy the broker reads beside the room
// questions; it is not part of the seam.
//
// Tier(login): rooms.TierOperator for a config operator, rooms.TierContact
// for a config contact, else "". Compared in lower case; never taken from
// a request.
//
// Handle(p): an agent's name, or a person's handle from config; "" for a
// person with no handle (who cannot be mentioned) and for any other kind.
type roomPolicy interface {
	Tier(login string) string
	Handle(p rooms.Party) string
}

// brokerRooms is the broker's rooms field: the room questions and the
// policy. A nil brokerRooms refuses every message between agents.
type brokerRooms interface {
	roomQuestions
	roomPolicy
}

var (
	_ brokerRooms = (*rooms.Table)(nil)
	_ brokerRooms = noRooms{}
)

// roomq is the rooms every question goes to: b.rooms, or noRooms when the
// broker has none, so a question never meets a nil interface. b.rooms ==
// nil stays the test for "no rooms".
func (b *Broker) roomq() brokerRooms {
	if b.rooms == nil {
		return noRooms{p: b.policy}
	}
	return b.rooms
}

// noRooms is a broker with no rooms (chat is off, or the rooms on records
// refused the config): every room question is refused; the policy answers
// from config, or nothing when config's policy was refused too.
type noRooms struct{ p *rooms.Policy }

func (noRooms) May(rooms.Party, rooms.Action, string) bool { return false }
func (noRooms) Members(string) ([]rooms.Party, bool)       { return nil, false }
func (noRooms) Rooms(rooms.Party) []string                 { return nil }
func (noRooms) AllRooms() []string                         { return nil }
func (noRooms) HoldsContact(string) bool                   { return false }
func (noRooms) Between(_, _ rooms.Party) (string, error)   { return "", rooms.ErrNoRoom }
func (noRooms) Peers(rooms.Party) []rooms.Party            { return nil }
func (noRooms) Address(rooms.Party, string, []string, string) (rooms.Addressing, bool) {
	return rooms.Addressing{}, false
}
func (n noRooms) Pin(instance string) (string, bool)            { return n.p.Pin(instance) }
func (noRooms) SharedRooms() []string                           { return nil }
func (noRooms) SharedID(string) (string, bool)                  { return "", false }
func (noRooms) SharedKey(string) string                         { return "" }
func (noRooms) SharedSource(string) string                      { return "" }
func (noRooms) SharedOperatorPin(_, _, _ string) (string, bool) { return "", false }
func (n noRooms) Tier(login string) string                      { return n.p.Tier(login) }
func (n noRooms) Handle(p rooms.Party) string                   { return n.p.Handle(p) }
