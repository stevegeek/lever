package broker

// The broker's seam for room questions (design 4.1). Every question the
// broker asks of its rooms goes through roomQuestions: recordRooms
// (roomsnew.go) answers them, the standing rooms and the rooms made on the
// page on room records (roomspage.go) and the rooms of other owners this
// instance joined (roomsjoin.go); noRooms answers them when the broker has
// none. Tier and Handle are not room questions: they are config policy
// (who is an operator or a contact, a login's handle), kept beside the
// seam (brokerRooms) and answered from config (rooms.Policy).
//
// Parties are this instance's: rooms.Party has no instance, and a user's
// login is compared in lower case (every method lowercases a user party
// itself). Room keys are local: "dm:<agent>:<login>", "agent:<worker>",
// "room:<name>" (configured), "page:<hex>" (made on the page), "rec:<hex>"
// (a retired standing room), "hub:<id>" (a room of another owner) and
// "remote:<agent>/<instance>". Two calls may see different looks.
// With no rooms (b.rooms nil: chat is off, or the rooms on records were
// refused) every room question gets noRooms' answer: false, nil, "" or
// rooms.ErrNoRoom; the policy (Tier, Handle, Pin) is still config's
// (rooms.Policy), so an operator stays one on the page. Callers ask
// through b.roomq(), never b.rooms directly.
//
// May(p, act, room): the only membership decision. False unless act is
// rooms.Post or rooms.Read, p exists, p is not a sealed agent, and the
// room exists now. Then true for a member, for both actions; and true for
// an operator login reading a room it may read (an operator reads every
// room of this instance but posts only where it is a member). A contact
// never gets the operator's read of every room.
//
// Members(room): the members of a room that exists now, as a fresh slice
// the caller may keep; ok false for a malformed key or a room that does
// not exist. An operator who only reads is not a member.
//
// AllRooms(): every room that exists now (recordRooms.AllRooms gives the
// order).
//
// Rooms(p): the rooms p is a member of, in AllRooms' order; nil for a
// party that does not exist. The operator's read of every room does not
// add to it.
//
// HoldsContact(room): whether a room that exists now has a contact among
// its members now; false for a room that does not exist.
//
// Between(a, b): the room that permits a message from a to b, or
// rooms.ErrNoRoom or rooms.ErrContactOnly. Two people, and a party and
// itself, have no room. The answer is the same whichever side asks.
//
// Peers(p): every agent and every config login q other than p for which
// Between(p, q) has a room, sorted by Party.String, without duplicates.
//
// Address(sender, room, names, first): who a message is for (see
// rooms.Addressing). ok false when May(sender, Post, room) is false.
//
// Pin(instance): the fingerprint chat.instances pins for instance.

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
	_ brokerRooms = (*recordRooms)(nil)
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
func (n noRooms) Pin(instance string) (string, bool) { return n.p.Pin(instance) }
func (n noRooms) Tier(login string) string           { return n.p.Tier(login) }
func (n noRooms) Handle(p rooms.Party) string        { return n.p.Handle(p) }
