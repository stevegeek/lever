// Package rooms holds the room model's plain parts: parties and tiers, the
// rooms config (Config), config's policy beside the rooms (Policy: who is
// an operator or a contact, a login's handle, a pinned key), the standing
// rooms config wants (Standing), the local room keys, and the one choice
// of a message's recipients (AddressIn).
//
// Nothing an agent or a web request says can make a room, name one or add
// a member, so no function here takes membership from a caller.
//
// The package is pure: no I/O, no clock, and no import of config or broker,
// so the rules can be read and tested on their own.
package rooms

import (
	"errors"
	"regexp"
	"strings"

	"github.com/stevegeek/lever/v2/internal/ids"
)

// Kind is what a party is.
type Kind string

const (
	KindAgent Kind = "agent"
	KindUser  Kind = "user"
)

// Party is one side of a message. Name is an agent's slug or a lowercased
// login. It is a struct so a remote member can later add a field without
// any caller unpacking it.
type Party struct {
	Kind Kind
	Name string
}

// Agent is the party for an agent's slug.
func Agent(name string) Party { return Party{Kind: KindAgent, Name: name} }

// User is the party for a login. Logins are compared without case, so the
// name is lowercased here once.
func User(login string) Party { return Party{Kind: KindUser, Name: strings.ToLower(login)} }

// String is "agent:<name>" or "user:<login>".
func (p Party) String() string { return string(p.Kind) + ":" + p.Name }

// norm lowercases a user's login, the one spelling the table compares.
func norm(p Party) Party {
	if p.Kind == KindUser {
		p.Name = strings.ToLower(p.Name)
	}
	return p
}

// Action is what a party wants to do in a room.
type Action int

const (
	Post Action = iota + 1 // send a message in the room, or move one's own read mark
	Read                   // read the room's stored messages
)

// Login tiers, as Policy.Tier reports them.
const (
	TierOperator = "operator"
	TierContact  = "contact"
)

// Named is one configured room: `rooms:` in lever.yaml.
type Named struct {
	Name    string
	Members []string // agent slugs: the manager or config workers
	People  []string `json:",omitempty"` // logins; a contact only if Config.RoomContacts lists it
}

// Config is the part of the host's config rooms are computed from. It is
// plain data so the broker's config hash can cover it; a field added since
// is omitted when empty, so a config that does not set it keeps its hash.
type Config struct {
	Manager      string              // the manager's slug
	Workers      []string            // config workers
	Operators    []string            // logins
	Contacts     map[string][]string // login -> agent slugs (the manager or config workers)
	RoomContacts []string            `json:",omitempty"` // contacts that may be members of a configured or page room
	Handles      map[string]string   `json:",omitempty"` // login -> handle; absent = no handle
	Named        []Named
	// Pins are other instances' keys (config's chat.instances): instance id
	// -> fingerprint as 32 lower-case hex digits.
	Pins map[string]string `json:",omitempty"`
	// NoManager marks the config of a hub (config hub:): no manager and no
	// agents, only its operators and their page rooms.
	NoManager bool `json:",omitempty"`
}

// Spawned is what the broker's registry and templates say about a spawned
// agent.
type Spawned struct {
	Sealed     bool     // the record's Sealed, or the template's now
	ManagerMay bool     // broker.managerMayReach
	Rooms      []string // the template's rooms as configured now; nil if the template is gone
	Template   string   // the template it was spawned from; "" if that is gone or the agent is not where it puts it
}

// Registry is the broker's view of spawned agents. It is read at every
// check, so a spawn, a destroy or a sealed template takes effect at once.
// Spawned reports spawned agents only; the manager and config workers are
// never looked up in it, so the registry cannot change what config says
// about them.
type Registry interface {
	Spawned(name string) (Spawned, bool)
	Names() []string // live spawned agents
}

// Room key prefixes.
const (
	directPrefix = "dm:"
	agentsPrefix = "agent:"
	roomPrefix   = "room:"
)

// SourceHub is the room list's source of a room of another owner this
// instance joined.
const SourceHub = "hub"

// nameRE is config's agent and room name rule (config/validate.go). It is
// repeated here because rooms does not import config. It allows no colon,
// which is what lets a dm: key split at its first two colons.
var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// hex32RE is a fingerprint as config pins it.
var hex32RE = regexp.MustCompile(`^[0-9a-f]{32}$`)

// DirectKey is the key of the room of an agent and a login:
// "dm:<agent>:<lowercased login>". Neither an agent name nor a login holds
// a colon.
func DirectKey(agent, login string) string {
	return directPrefix + agent + ":" + strings.ToLower(login)
}

// ParseDirectKey splits a dm: key. It accepts only keys DirectKey makes: a
// well-formed agent name and a valid, lowercased login.
func ParseDirectKey(room string) (agent, login string, ok bool) {
	rest, ok := strings.CutPrefix(room, directPrefix)
	if !ok {
		return "", "", false
	}
	agent, login, ok = strings.Cut(rest, ":")
	if !ok || !nameRE.MatchString(agent) || !ids.ValidLogin(login) {
		return "", "", false
	}
	return agent, login, true
}

// AgentsKey is the key of an agent's room with the manager: "agent:<name>".
func AgentsKey(name string) string { return agentsPrefix + name }

// NamedKey is the key of a configured room: "room:<name>".
func NamedKey(name string) string { return roomPrefix + name }

// Why there is no room between two parties.
var (
	// ErrNoRoom: no room holds both parties, or they are one party.
	ErrNoRoom = errors.New("rooms: no room holds both parties")
	// ErrContactOnly: two agents share rooms, but each holds a contact.
	ErrContactOnly = errors.New("rooms: the only rooms the two agents share hold a contact")
)

// Addressing is who a message is for, by AddressIn.
type Addressing struct {
	// To is the resolved mentions: members of the room, never the sender,
	// in the order they were named.
	To []Party
	// Deliver is the agents whose panes get the message: To's agents, or
	// every agent of the room but the sender when To is empty.
	Deliver []Party
	// Unresolved is the names, as the sender wrote them, that are no
	// member's handle.
	Unresolved []string
	// UnknownFirst is the name the text starts with (mention.Names' first)
	// when it is not a resolved mention: no member's handle, or a token
	// rules 1 to 3 of mention refuse, unless the same name is also a valid
	// mention later in the text. The sender's own handle is plain
	// text, never UnknownFirst. The caller then refuses the post
	// (unknown_mention), unless a person confirmed the whole room
	// (whole_room). That resend goes to the whole room, so when
	// UnknownFirst is set Deliver is every agent of the room but the
	// sender, whatever To holds.
	UnknownFirst string
}
