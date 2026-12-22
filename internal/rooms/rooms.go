// Package rooms decides who may message whom. Two parties, agents or people,
// may message each other only if one room holds both; a party may read a
// room's stored messages only if it is a member, and an operator login may
// also read every room of its instance.
//
// Rooms are computed from four inputs: the host's config (Config), the
// broker's registry of spawned agents (Registry), the room book of rooms
// made on the page (Book), which only the broker writes, and the hub rooms
// this instance joined on the central server (Hub), which the broker
// derives from the server's directory by HubJoin. Nothing an agent or a web
// request says can make a room, name one or add a member, so no function
// here takes membership from a caller.
//
// Table.May is the only place membership is decided, and Table.Address the
// only place a message's recipients are chosen. Between, Peers and Rooms are
// loops over the same member lists, and callers hold room keys as opaque
// strings built only by DM, AgentRoom and NamedRoom, or read from the book.
//
// The package is pure: no I/O, no clock, and no import of config or broker,
// so the rule can be read and tested on its own.
package rooms

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/stevegeek/lever/internal/ids"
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

// Login tiers, as Table.Tier reports them.
const (
	TierOperator = "operator"
	TierContact  = "contact"
)

// Named is one configured room: `rooms:` in lever.yaml.
type Named struct {
	Name    string
	Members []string // agent slugs: the manager or config workers
	People  []string `json:",omitempty"` // logins; a contact only if Config.RoomContacts lists it
	// Shared makes the room one that other instances of the central chat
	// server take part in; nil: it never leaves this instance.
	Shared *Shared `json:",omitempty"`
}

// Shared is a room's place on the central chat server. A configured shared
// room holds agents and the people its config lists (never a contact); a
// shared page room holds people only.
type Shared struct {
	ID string // the server's id of the room
	// Operators are people of other instances that this instance counts as
	// its operator in this room (config's rooms[].shared.operators). Only
	// config sets them.
	Operators []SharedOperator `json:",omitempty"`
}

// SharedOperator is one such person: the other instance's id and the
// person's login there.
type SharedOperator struct {
	Instance, Login string
	// Fingerprint is that instance's, as 32 lower-case hex digits: the pair
	// counts only for the key that has it.
	Fingerprint string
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
	// SharedServer is the pinned central server's instance id: a shared page
	// room or a hub room is a room only if the server owns its id.
	SharedServer string `json:",omitempty"`
	// Pins are other instances' keys (config's chat.instances): instance id
	// -> fingerprint as 32 lower-case hex digits.
	Pins map[string]string `json:",omitempty"`
	// Hub is config's chat.hub; nil: this instance joins no hub room.
	Hub *HubPin `json:",omitempty"`
	// NoManager marks the table of a hub (config hub:, hub.go): no manager
	// and no agents, only its operators and their page rooms.
	NoManager bool `json:",omitempty"`
}

// HubPin is the instance whose rooms this instance joins (chat.hub):
// Instance is pinned in Config.Pins, Agents are the manager or config
// workers that may join, Operators the hub's logins this instance counts as
// its operator in a hub room, and MaxRooms bounds the hub rooms (1 to
// MaxHubRooms).
type HubPin struct {
	Instance  string
	Operators []string `json:",omitempty"`
	Agents    []string
	MaxRooms  int
}

// MaxHubRooms bounds HubPin.MaxRooms: with the 16 configured shared rooms it
// is the 64 rooms one directory answer of the chat server may hold.
const MaxHubRooms = 48

// HubRoom is one room of the hub this instance joined: the server's id and
// this instance's agents in it, as HubJoin answered.
type HubRoom struct {
	ID     string
	Agents []string
}

// Hub is the table's view of the hub rooms joined, read once per look like
// Book. A nil Hub means there are none. The broker answers from a snapshot
// it keeps; HubRooms must not wait on anything that may call the table.
type Hub interface{ HubRooms() []HubRoom }

// DirRoom is one room of the chat server's directory, as HubJoin reads it.
type DirRoom struct {
	ID      string
	Members []DirMember
}

// DirMember is one member instance of a directory room: its id, the
// fingerprint of the key the server gives it (32 lower-case hex digits),
// and the agents the server lets it name there.
type DirMember struct {
	Instance, Fingerprint string
	Agents                []string
}

// The fixed words HubJoin answers when it refuses a room.
const (
	HubWhyOwner       = "owner"        // the room id is not owned by the pinned server
	HubWhyKey         = "hub-key"      // the hub is not a member, or not with its pinned key
	HubWhyThirdMember = "third-member" // a member that is neither the hub nor this instance
	HubWhyNoAgent     = "no-agent"     // no agent of this instance that chat.hub lists is in the room
)

// HubJoin is the whole rule of joining a hub room: room is joined when the
// pinned server owns its id, the hub is a member with the key pins gives
// it, its members are exactly the hub and this instance (self, listed once
// each), and this instance's agents there include one of pin.Agents.
// agents is that intersection, sorted; why is "" when the room is joined,
// else one of the HubWhy words, checked in that order.
func HubJoin(pin HubPin, pins map[string]string, server, self string, room DirRoom) (agents []string, why string) {
	if owner, ok := ids.RoomOwner(room.ID); !ok || server == "" || owner != server {
		return nil, HubWhyOwner
	}
	var hub, mine *DirMember
	third := false
	for i := range room.Members {
		m := &room.Members[i]
		switch {
		case m.Instance == pin.Instance && hub == nil:
			hub = m
		case m.Instance == self && self != pin.Instance && mine == nil:
			mine = m
		default:
			third = true
		}
	}
	fp := pins[pin.Instance]
	if hub == nil || fp == "" || hub.Fingerprint != fp {
		return nil, HubWhyKey
	}
	if third {
		return nil, HubWhyThirdMember
	}
	if mine != nil {
		for _, a := range mine.Agents {
			if slices.Contains(pin.Agents, a) && !slices.Contains(agents, a) {
				agents = append(agents, a)
			}
		}
	}
	if len(agents) == 0 {
		return nil, HubWhyNoAgent
	}
	slices.Sort(agents)
	return agents, ""
}

// Spawned is what the broker's registry and templates say about a spawned
// agent.
type Spawned struct {
	Sealed     bool     // the record's Sealed, or the template's now
	ManagerMay bool     // broker.managerMayReach
	Rooms      []string // the template's rooms as configured now; nil if the template is gone
}

// Registry is the broker's view of spawned agents. It is read at every
// check, so a spawn, a destroy or a sealed template takes effect at once.
// Spawned reports spawned agents only; the manager and config workers are
// never looked up in it, so the registry cannot change what config says
// about them. A Table is safe for concurrent use if its Registry and its
// Book are.
type Registry interface {
	Spawned(name string) (Spawned, bool)
	Names() []string // live spawned agents
}

// PageRoom is one room of the room book, as the broker reads it now.
type PageRoom struct {
	Key, Name string  // Key is "page:<32 hex>"
	Members   []Party // already checked by the broker against the registry
	// Shared is the room's place on the central server; nil for a room that
	// never leaves this instance. A shared page room holds people only.
	Shared *Shared
}

// Book is the table's view of the rooms made on the page, read at every
// check, like Registry. A nil Book means there are none.
type Book interface{ PageRooms() []PageRoom }

// Room key prefixes.
const (
	dmPrefix    = "dm:"
	agentPrefix = "agent:"
	namedPrefix = "room:"
	pagePrefix  = "page:"
	// HubPrefix is a hub room's key: "hub:" and the 32 hex digits of the
	// server's room id after its ".r".
	HubPrefix = "hub:"
)

// Shared room sources, as SharedSource answers.
const (
	SourceConfig = "config"
	SourcePage   = "page"
	SourceHub    = "hub"
)

// nameRE is config's agent and room name rule (config/validate.go). It is
// repeated here because rooms does not import config. It allows no colon,
// which is what lets a dm: key split at its first two colons.
var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// pageKeyRE is a page room's key: "page:" and 32 lower-case hex digits.
var pageKeyRE = regexp.MustCompile(`^page:[0-9a-f]{32}$`)

// hex32RE is a fingerprint as the table holds it.
var hex32RE = regexp.MustCompile(`^[0-9a-f]{32}$`)

// ValidPageKey reports whether key has the form of a page room's key.
func ValidPageKey(key string) bool { return pageKeyRE.MatchString(key) }

// HubKey is the local key of the hub room with the server's id: "hub:" and
// the id's 32 hex digits; "" for a string that is not a room id. Derived
// from the id alone: nothing the server or the hub names reaches it.
func HubKey(id string) string {
	if _, ok := ids.RoomOwner(id); !ok {
		return ""
	}
	_, tail, _ := strings.Cut(id, ".r")
	return HubPrefix + tail
}

// HubName is how agents and the envelope name a hub room: "hub-" and all
// 32 hex digits of its key, so the server, which chooses room ids, cannot
// give two rooms one name; "" for a key that is not a hub key.
func HubName(key string) string {
	tail, ok := strings.CutPrefix(key, HubPrefix)
	if !ok || !hex32RE.MatchString(tail) {
		return ""
	}
	return "hub-" + tail
}

// namedRoom is a configured room as the table holds it.
type namedRoom struct {
	name    string
	members []string // agents, config order
	people  []string // lowercased logins, config order
	contact bool     // people holds a contact
	shared  *Shared  // a shared room's place on the server; nil for a local room
}

// Table is the rooms of one instance. Build it with New; it does not change
// after that, except through what its Registry and Book report.
type Table struct {
	manager      string
	workers      []string // config order
	isWorker     map[string]bool
	operators    map[string]bool
	contacts     map[string]map[string]bool // login -> agents
	roomContacts map[string]bool
	handles      map[string]string // lowercased login -> handle
	logins       []string          // every login, sorted
	named        []namedRoom       // config order
	namedIdx     map[string]int
	reg          Registry
	book         Book
	server       string            // Config.SharedServer
	pins         map[string]string // Config.Pins
	hubPin       *HubPin           // Config.Hub
	hub          Hub
}

// New builds the table. It refuses malformed or duplicate names, a login
// that is both operator and contact, a contact or room member that is not
// the manager or a config worker, a person in a room who is not a login of
// the config, a contact in a room that RoomContacts does not list, a
// RoomContacts entry that is not a contact, and a handle that is malformed,
// repeated, an agent's name or for an unknown login: config validation
// already refuses these, and a table built from bad input would decide on
// guesses. It also refuses a malformed server id or pin, and a hub that is
// not pinned, lists an agent that is not the manager or a config worker or
// a malformed login, or bounds its rooms outside 1 to MaxHubRooms. A nil
// Registry means no spawned agents; a nil Book no page rooms; a nil Hub no
// hub rooms.
func New(c Config, r Registry, book Book, hub Hub) (*Table, error) {
	if c.NoManager {
		if err := checkNoManager(c); err != nil {
			return nil, err
		}
		// A hub has no agents, so whatever a registry says, none is spawned.
		r = nil
	} else if !nameRE.MatchString(c.Manager) {
		return nil, fmt.Errorf("rooms: manager %q must match %s", c.Manager, nameRE)
	}
	t := &Table{
		manager:      c.Manager,
		isWorker:     map[string]bool{},
		operators:    map[string]bool{},
		contacts:     map[string]map[string]bool{},
		roomContacts: map[string]bool{},
		handles:      map[string]string{},
		namedIdx:     map[string]int{},
		reg:          r,
		book:         book,
		server:       c.SharedServer,
		pins:         map[string]string{},
	}
	if c.SharedServer != "" && !ids.ValidInstance(c.SharedServer) {
		return nil, fmt.Errorf("rooms: shared server %q is not an instance id", c.SharedServer)
	}
	for inst, fp := range c.Pins {
		if !ids.ValidInstance(inst) || !hex32RE.MatchString(fp) {
			return nil, fmt.Errorf("rooms: pin of %q must be an instance id and 32 lower-case hex digits", inst)
		}
		t.pins[inst] = fp
	}
	for _, w := range c.Workers {
		if !nameRE.MatchString(w) {
			return nil, fmt.Errorf("rooms: worker %q must match %s", w, nameRE)
		}
		if w == c.Manager || t.isWorker[w] {
			return nil, fmt.Errorf("rooms: agent %q is listed twice", w)
		}
		t.isWorker[w] = true
		t.workers = append(t.workers, w)
	}
	configAgent := func(name string) bool { return name != "" && (name == t.manager || t.isWorker[name]) }
	seenLogin := map[string]bool{}
	addLogin := func(login string) (string, error) {
		if !ids.ValidLogin(strings.ToLower(login)) {
			return "", fmt.Errorf("rooms: login %q must be one login: not empty, no whitespace, control or hidden characters, comma, slash or colon", login)
		}
		l := strings.ToLower(login)
		if seenLogin[l] {
			return "", fmt.Errorf("rooms: login %q is listed twice (logins are compared without case)", login)
		}
		seenLogin[l] = true
		t.logins = append(t.logins, l)
		return l, nil
	}
	for _, login := range c.Operators {
		l, err := addLogin(login)
		if err != nil {
			return nil, err
		}
		t.operators[l] = true
	}
	// Sorted so the error for a bad config is the same on every run.
	for _, login := range slices.Sorted(maps.Keys(c.Contacts)) {
		l, err := addLogin(login)
		if err != nil {
			return nil, err
		}
		set := map[string]bool{}
		for _, a := range c.Contacts[login] {
			if !configAgent(a) {
				return nil, fmt.Errorf("rooms: contact %q lists agent %q, which is not the manager or a config worker", login, a)
			}
			if set[a] {
				return nil, fmt.Errorf("rooms: contact %q lists agent %q twice", login, a)
			}
			set[a] = true
		}
		t.contacts[l] = set
	}
	slices.Sort(t.logins)
	for _, login := range c.RoomContacts {
		l := strings.ToLower(login)
		if t.contacts[l] == nil {
			return nil, fmt.Errorf("rooms: room contact %q is not a contact login", login)
		}
		if t.roomContacts[l] {
			return nil, fmt.Errorf("rooms: room contact %q is listed twice", login)
		}
		t.roomContacts[l] = true
	}
	owner := map[string]string{} // handle -> login
	for _, login := range slices.Sorted(maps.Keys(c.Handles)) {
		h, l := c.Handles[login], strings.ToLower(login)
		switch {
		case !t.user(l):
			return nil, fmt.Errorf("rooms: handle %q is for %q, which is not a login of this instance", h, login)
		case !nameRE.MatchString(h):
			return nil, fmt.Errorf("rooms: handle %q of %q must match %s", h, login, nameRE)
		case configAgent(h):
			return nil, fmt.Errorf("rooms: handle %q of %q is an agent's name", h, login)
		case owner[h] != "":
			return nil, fmt.Errorf("rooms: handle %q is given to %q and %q", h, owner[h], login)
		case t.handles[l] != "":
			return nil, fmt.Errorf("rooms: login %q has two handles (logins are compared without case)", login)
		}
		owner[h] = login
		t.handles[l] = h
	}
	for i, n := range c.Named {
		if !nameRE.MatchString(n.Name) {
			return nil, fmt.Errorf("rooms: room name %q must match %s", n.Name, nameRE)
		}
		if _, dup := t.namedIdx[n.Name]; dup {
			return nil, fmt.Errorf("rooms: room %q is declared twice", n.Name)
		}
		for j, m := range n.Members {
			if !configAgent(m) {
				return nil, fmt.Errorf("rooms: room %q lists member %q, which is not the manager or a config worker", n.Name, m)
			}
			if slices.Contains(n.Members[:j], m) {
				return nil, fmt.Errorf("rooms: room %q lists member %q twice", n.Name, m)
			}
		}
		nr := namedRoom{name: n.Name, members: slices.Clone(n.Members)}
		if n.Shared != nil {
			if !ids.ValidRoom(n.Shared.ID) {
				return nil, fmt.Errorf("rooms: room %q: shared id is not a room id", n.Name)
			}
			s := *n.Shared
			nr.shared = &s
		}
		for _, login := range n.People {
			l := strings.ToLower(login)
			switch {
			case !t.user(l):
				return nil, fmt.Errorf("rooms: room %q lists person %q, which is not a login of this instance", n.Name, login)
			case slices.Contains(nr.people, l):
				return nil, fmt.Errorf("rooms: room %q lists person %q twice", n.Name, login)
			case n.Shared != nil && t.contacts[l] != nil:
				return nil, fmt.Errorf("rooms: room %q is shared, so it holds no contact (%q)", n.Name, login)
			case t.contacts[l] != nil && !t.roomContacts[l]:
				return nil, fmt.Errorf("rooms: room %q lists contact %q, which room contacts does not list", n.Name, login)
			}
			nr.contact = nr.contact || t.contacts[l] != nil
			nr.people = append(nr.people, l)
		}
		t.namedIdx[n.Name] = i
		t.named = append(t.named, nr)
	}
	if h := c.Hub; h != nil {
		switch {
		case c.SharedServer == "":
			return nil, errors.New("rooms: a hub needs the shared server")
		case t.pins[h.Instance] == "":
			return nil, fmt.Errorf("rooms: hub %q is not pinned", h.Instance)
		case h.MaxRooms < 1 || h.MaxRooms > MaxHubRooms:
			return nil, fmt.Errorf("rooms: hub rooms bound %d must be 1 to %d", h.MaxRooms, MaxHubRooms)
		}
		for _, a := range h.Agents {
			if !configAgent(a) {
				return nil, fmt.Errorf("rooms: hub lists agent %q, which is not the manager or a config worker", a)
			}
		}
		for _, l := range h.Operators {
			if !ids.ValidLogin(l) {
				return nil, fmt.Errorf("rooms: hub operator %q is not a login", l)
			}
		}
		hp := HubPin{Instance: h.Instance, Operators: slices.Clone(h.Operators), Agents: slices.Clone(h.Agents), MaxRooms: h.MaxRooms}
		t.hubPin = &hp
		t.hub = hub
	}
	return t, nil
}

// Pin is the fingerprint config pins for instance (chat.instances).
func (t *Table) Pin(instance string) (fingerprint string, ok bool) {
	if t == nil {
		return "", false
	}
	fp, ok := t.pins[instance]
	return fp, ok
}

// sharedRef is one shared room on one look: its local key, the server's
// id, the operators config pins for it, and where it comes from.
type sharedRef struct {
	key, id   string
	operators []SharedOperator
	source    string
}

// shared is every shared room on one look: configured rooms in config
// order, then shared page rooms in book order, then hub rooms in id order.
// An id is one room: pageRooms and hubRooms drop an id an earlier source
// has.
func (v view) shared() []sharedRef {
	var out []sharedRef
	for _, n := range v.named {
		if n.shared != nil {
			out = append(out, sharedRef{key: NamedRoom(n.name), id: n.shared.ID, operators: n.shared.Operators, source: SourceConfig})
		}
	}
	for _, pr := range v.pages {
		if pr.Shared != nil {
			out = append(out, sharedRef{key: pr.Key, id: pr.Shared.ID, operators: pr.Shared.Operators, source: SourcePage})
		}
	}
	for _, h := range v.hubs {
		out = append(out, sharedRef{key: h.key, id: h.id, source: SourceHub})
	}
	return out
}

// SharedID is the central server's id of a shared room; ok is false for any
// other key.
func (t *Table) SharedID(key string) (id string, ok bool) {
	if t == nil || !maybeShared(key) {
		return "", false
	}
	for _, s := range t.look().shared() {
		if s.key == key {
			return s.id, true
		}
	}
	return "", false
}

// maybeShared is false for a key no shared room can have (dm: and agent:
// rooms), so asking about one reads neither the book nor the hub.
func maybeShared(key string) bool {
	return strings.HasPrefix(key, namedPrefix) || strings.HasPrefix(key, pagePrefix) || strings.HasPrefix(key, HubPrefix)
}

// SharedSource is where the shared room key comes from: SourceConfig,
// SourcePage or SourceHub; "" for any other key.
func (t *Table) SharedSource(key string) string {
	if t == nil || !maybeShared(key) {
		return ""
	}
	for _, s := range t.look().shared() {
		if s.key == key {
			return s.source
		}
	}
	return ""
}

// SharedOperatorPin is the fingerprint of the key that instance must have
// for this instance to count its person login, in the shared room with the
// server's id, as its operator: the config lists exactly that pair, in that
// room. ok is false for any other pair. The caller compares the fingerprint
// with the key the server's member list gives that instance. In a hub room
// the pair is the hub and a login of HubPin.Operators, and the fingerprint
// the hub's pin.
func (t *Table) SharedOperatorPin(id, instance, login string) (fingerprint string, ok bool) {
	if t == nil {
		return "", false
	}
	for _, s := range t.look().shared() {
		if s.id != id {
			continue
		}
		if s.source == SourceHub {
			if instance == t.hubPin.Instance && slices.Contains(t.hubPin.Operators, login) {
				return t.pins[instance], true
			}
			return "", false
		}
		for _, o := range s.operators {
			if o.Instance == instance && o.Login == login {
				return o.Fingerprint, true
			}
		}
		return "", false
	}
	return "", false
}

// SharedKey is the local key of the shared room with the server's id, "" if
// no room of this instance has it.
func (t *Table) SharedKey(id string) string {
	if t == nil {
		return ""
	}
	for _, s := range t.look().shared() {
		if s.id == id {
			return s.key
		}
	}
	return ""
}

// SharedRooms is the keys of the shared rooms: configured rooms in config
// order, then shared page rooms in book order, then hub rooms in id order.
func (t *Table) SharedRooms() []string {
	if t == nil {
		return nil
	}
	var out []string
	for _, s := range t.look().shared() {
		out = append(out, s.key)
	}
	return out
}

// DM is the key of the room of an agent and a login: "dm:<agent>:<lowercased
// login>". Neither an agent name nor a login holds a colon.
func DM(agent, login string) string { return dmPrefix + agent + ":" + strings.ToLower(login) }

// ParseDM splits a dm: key. It accepts only keys DM makes: a well-formed
// agent name and a valid, lowercased login.
func ParseDM(room string) (agent, login string, ok bool) {
	rest, ok := strings.CutPrefix(room, dmPrefix)
	if !ok {
		return "", "", false
	}
	agent, login, ok = strings.Cut(rest, ":")
	if !ok || !nameRE.MatchString(agent) || !ids.ValidLogin(login) {
		return "", "", false
	}
	return agent, login, true
}

// AgentRoom is the key of an agent's room with the manager: "agent:<name>".
func AgentRoom(name string) string { return agentPrefix + name }

// NamedRoom is the key of a configured room: "room:<name>".
func NamedRoom(name string) string { return namedPrefix + name }

// agentState is what the table knows of an agent name.
type agentState struct {
	known   bool
	sealed  bool
	spawned bool
	sp      Spawned
}

// agent looks a name up: config first, then the registry. A name the
// registry reports that is not a well-formed agent name is unknown.
func (t *Table) agent(name string) agentState {
	// An empty name is never an agent, also on a table with no manager.
	if name == "" {
		return agentState{}
	}
	if name == t.manager || t.isWorker[name] {
		return agentState{known: true}
	}
	if t.reg == nil || !nameRE.MatchString(name) {
		return agentState{}
	}
	sp, ok := t.reg.Spawned(name)
	if !ok {
		return agentState{}
	}
	return agentState{known: true, sealed: sp.Sealed, spawned: true, sp: sp}
}

// user reports whether a lowercased login is in config.
func (t *Table) user(login string) bool {
	return t.operators[login] || t.contacts[login] != nil
}

// exists is rules 2 and 3 of May: the party is known and not sealed. p is
// normalised.
func (t *Table) exists(p Party) bool {
	switch p.Kind {
	case KindAgent:
		st := t.agent(p.Name)
		return p.Name != "" && st.known && !st.sealed
	case KindUser:
		return p.Name != "" && t.user(p.Name)
	}
	return false
}

// roomPerson reports whether a lowercased login may be a member of a
// configured or page room: an operator, or a contact RoomContacts lists.
// It is checked at every look, so a contact taken off the list is out of
// every such room at once.
func (t *Table) roomPerson(login string) bool {
	return t.operators[login] || (t.contacts[login] != nil && t.roomContacts[login])
}

// May is the only place membership is decided. Any step that does not say
// true ends in false:
//
//  1. a nil table, an empty name, an unknown kind or action, or a room key
//     that does not parse: false;
//  2. the party must exist: the manager, a config worker or a spawned agent
//     in the registry; or a login in config;
//  3. a sealed agent: false, for every room and both actions;
//  4. the room must exist (a page room whose name a configured room has is
//     not a room, nor a hub room whose name another room has);
//  5. a member: true, for Post and Read. A contact is a member of a
//     configured or page room only while RoomContacts lists it;
//  6. an operator login reading: true (an operator reads every room of its
//     instance, but posts only in rooms it is a member of, by rule 5).
func (t *Table) May(p Party, act Action, room string) bool {
	if t == nil {
		return false
	}
	return t.look().may(p, act, room)
}

// view is one look at the table: the book's page rooms read once. Every
// public method takes one look and decides on it, so a method reads the
// book once and a book that changes during a call cannot give two answers
// within it.
type view struct {
	*Table
	pages []PageRoom // pageRooms, read once
	hubs  []hubRoom  // hubRooms, read once
}

// hubRoom is a hub room as one look holds it.
type hubRoom struct {
	key, name, id string
	agents        []string // sorted
}

// look reads the book and the hub once. t is not nil.
func (t *Table) look() view {
	v := view{Table: t, pages: t.pageRooms()}
	v.hubs = v.hubRooms()
	return v
}

// may is May on one look.
func (v view) may(p Party, act Action, room string) bool {
	if act != Post && act != Read {
		return false
	}
	p = norm(p)
	if !v.exists(p) {
		return false
	}
	members, ok := v.members(room)
	if !ok {
		return false
	}
	if slices.Contains(members, p) {
		return true
	}
	return p.Kind == KindUser && act == Read && v.operators[p.Name]
}

// Members returns the members of an existing room: false for a malformed
// key or a room that does not exist now. The slice is the caller's.
func (t *Table) Members(room string) ([]Party, bool) {
	if t == nil {
		return nil, false
	}
	return t.look().members(room)
}

// members returns the members of an existing room, by the rooms table of
// the plan: false for a malformed key or a room that does not exist now.
// It returns a fresh slice.
func (v view) members(room string) ([]Party, bool) {
	t := v.Table
	switch {
	case strings.HasPrefix(room, dmPrefix):
		agent, login, ok := ParseDM(room)
		if !ok {
			return nil, false
		}
		if st := t.agent(agent); !st.known || st.sealed {
			return nil, false
		}
		// An operator has a room with every agent; a contact only with the
		// agents it lists.
		if !t.operators[login] && !t.contacts[login][agent] {
			return nil, false
		}
		return []Party{Agent(agent), User(login)}, true
	case strings.HasPrefix(room, agentPrefix):
		name := strings.TrimPrefix(room, agentPrefix)
		if name == t.manager || t.manager == "" {
			return nil, false
		}
		st := t.agent(name)
		// A spawned agent shares a room with the manager only while the
		// manager may reach it: one the operator spawned, or one from a
		// template that dropped the manager from spawners, stays the
		// operator's alone.
		if !st.known || st.sealed || (st.spawned && !st.sp.ManagerMay) {
			return nil, false
		}
		return []Party{Agent(name), Agent(t.manager)}, true
	case strings.HasPrefix(room, namedPrefix):
		i, ok := t.namedIdx[strings.TrimPrefix(room, namedPrefix)]
		if !ok {
			return nil, false
		}
		n := t.named[i]
		out := make([]Party, 0, len(n.members)+len(n.people))
		for _, m := range n.members {
			out = append(out, Agent(m))
		}
		for _, l := range n.people {
			if t.roomPerson(l) {
				out = append(out, User(l))
			}
		}
		// Config refuses a template that names a room with a contact; this
		// keeps a spawned agent out of such a room even so, so a contact's
		// reach is only ever agents somebody listed.
		if !n.contact {
			for _, s := range t.spawnedNames() {
				if st := t.agent(s); st.spawned && !st.sealed && slices.Contains(st.sp.Rooms, n.name) {
					out = append(out, Agent(s))
				}
			}
		}
		return out, true
	case strings.HasPrefix(room, pagePrefix):
		for _, pr := range v.pages {
			if pr.Key == room {
				return t.pageMembers(pr), true
			}
		}
	case strings.HasPrefix(room, HubPrefix):
		for _, h := range v.hubs {
			if h.key == room {
				// The room's agents that exist now; hubRooms already kept
				// only the manager and config workers chat.hub lists.
				var out []Party
				for _, a := range h.agents {
					if p := Agent(a); t.exists(p) {
						out = append(out, p)
					}
				}
				return out, true
			}
		}
	}
	return nil, false
}

// pageMembers is the members of one page room that exist now: an agent
// known and not sealed, an operator, or a contact RoomContacts lists. A
// shared page room holds people only: an agent the book lists there is
// left out. The broker checks more at the add and at start (a spawned
// agent's record); this is the table's own floor.
func (t *Table) pageMembers(pr PageRoom) []Party {
	var out []Party
	for _, p := range pr.Members {
		p = norm(p)
		if !t.exists(p) || slices.Contains(out, p) {
			continue
		}
		if p.Kind == KindAgent && pr.Shared != nil {
			continue
		}
		if p.Kind == KindUser && !t.roomPerson(p.Name) {
			continue
		}
		out = append(out, p)
	}
	return out
}

// pageRooms is the book's rooms that are rooms: a well-formed key and name,
// the name of no configured room, and no key or name another page room also
// has (the book keeps both unique; if it did not, neither room is trusted).
// A shared page room also needs an id the pinned server owns, that no
// configured room and no other page room has. Book order.
func (t *Table) pageRooms() []PageRoom {
	if t.book == nil {
		return nil
	}
	all := t.book.PageRooms()
	keys, names, sharedIDs := map[string]int{}, map[string]int{}, map[string]int{}
	for _, pr := range all {
		keys[pr.Key]++
		names[pr.Name]++
		if pr.Shared != nil {
			sharedIDs[pr.Shared.ID]++
		}
	}
	var out []PageRoom
	for _, pr := range all {
		_, configured := t.namedIdx[pr.Name]
		if !ValidPageKey(pr.Key) || !nameRE.MatchString(pr.Name) || configured || keys[pr.Key] > 1 || names[pr.Name] > 1 {
			continue
		}
		if pr.Shared != nil && (!t.serverOwns(pr.Shared.ID) || sharedIDs[pr.Shared.ID] > 1 || t.configuredID(pr.Shared.ID)) {
			continue
		}
		out = append(out, pr)
	}
	return out
}

// serverOwns reports whether id is a room id of the pinned server.
func (t *Table) serverOwns(id string) bool {
	owner, ok := ids.RoomOwner(id)
	return ok && t.server != "" && owner == t.server
}

// configuredID reports whether a configured shared room has the id.
func (t *Table) configuredID(id string) bool {
	return slices.ContainsFunc(t.named, func(n namedRoom) bool { return n.shared != nil && n.shared.ID == id })
}

// hubRooms is the hub's rooms that are rooms on this look: an id the pinned
// server owns, that no configured or page room has, listed once; agents
// that chat.hub lists; and a derived name no configured or page room has.
// In id order, at most HubPin.MaxRooms of them: a room over the bound is
// left out, whatever the hub sends.
func (v view) hubRooms() []hubRoom {
	t := v.Table
	if t.hub == nil || t.hubPin == nil {
		return nil
	}
	all := t.hub.HubRooms()
	seen, names := map[string]int{}, map[string]int{}
	for _, h := range all {
		seen[h.ID]++
		if t.serverOwns(h.ID) {
			names[HubName(HubKey(h.ID))]++
		}
	}
	taken := func(id, name string) bool {
		if _, ok := t.namedIdx[name]; ok || t.configuredID(id) {
			return true
		}
		return slices.ContainsFunc(v.pages, func(pr PageRoom) bool {
			return pr.Name == name || (pr.Shared != nil && pr.Shared.ID == id)
		})
	}
	var out []hubRoom
	for _, h := range all {
		key := HubKey(h.ID)
		name := HubName(key)
		// Two rooms of one derived name are neither: an agent could not
		// tell them apart.
		if !t.serverOwns(h.ID) || seen[h.ID] > 1 || names[name] > 1 || taken(h.ID, name) {
			continue
		}
		var agents []string
		for _, a := range h.Agents {
			if slices.Contains(t.hubPin.Agents, a) && !slices.Contains(agents, a) {
				agents = append(agents, a)
			}
		}
		if len(agents) == 0 {
			continue
		}
		slices.Sort(agents)
		out = append(out, hubRoom{key: key, name: name, id: h.ID, agents: agents})
	}
	slices.SortFunc(out, func(a, b hubRoom) int { return cmp.Compare(a.id, b.id) })
	if len(out) > t.hubPin.MaxRooms {
		out = out[:t.hubPin.MaxRooms]
	}
	return out
}

// spawnedNames is the registry's live agents, well-formed, not a config
// name, sorted and without duplicates.
func (t *Table) spawnedNames() []string {
	if t.reg == nil {
		return nil
	}
	var out []string
	for _, n := range t.reg.Names() {
		if nameRE.MatchString(n) && n != t.manager && !t.isWorker[n] {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// agentNames is every agent the table knows: the manager, config workers in
// config order, then spawned agents sorted.
func (t *Table) agentNames() []string {
	var out []string
	if t.manager != "" {
		out = append(out, t.manager)
	}
	out = append(out, t.workers...)
	return append(out, t.spawnedNames()...)
}

// allRooms is every room that exists now: dm: rooms, agent: rooms,
// configured rooms in config order, page rooms in book order, then hub
// rooms in id order.
func (v view) allRooms() []string {
	var out []string
	agents := v.agentNames()
	for _, a := range agents {
		for _, l := range v.logins {
			if _, ok := v.members(DM(a, l)); ok {
				out = append(out, DM(a, l))
			}
		}
	}
	for _, a := range agents {
		if _, ok := v.members(AgentRoom(a)); ok {
			out = append(out, AgentRoom(a))
		}
	}
	for _, n := range v.named {
		out = append(out, NamedRoom(n.name))
	}
	for _, pr := range v.pages {
		out = append(out, pr.Key)
	}
	for _, h := range v.hubs {
		out = append(out, h.key)
	}
	return out
}

// AllRooms lists every room that exists now, in Between's order: dm:
// rooms, agent: rooms, configured rooms, page rooms, then hub rooms.
func (t *Table) AllRooms() []string {
	if t == nil {
		return nil
	}
	return t.look().allRooms()
}

// Rooms lists every room p is a member of, in allRooms' order. Rule 6 does
// not add to it: an operator reads every room but is a member only of its
// own.
func (t *Table) Rooms(p Party) []string {
	if t == nil {
		return nil
	}
	p = norm(p)
	if !t.exists(p) {
		return nil
	}
	v := t.look()
	var out []string
	for _, r := range v.allRooms() {
		if m, ok := v.members(r); ok && slices.Contains(m, p) {
			out = append(out, r)
		}
	}
	return out
}

// HoldsContact reports whether an existing room has a contact among its
// members now.
func (t *Table) HoldsContact(room string) bool {
	if t == nil {
		return false
	}
	m, _ := t.look().members(room)
	return slices.ContainsFunc(m, t.isContact)
}

func (t *Table) isContact(p Party) bool {
	return p.Kind == KindUser && t.contacts[p.Name] != nil
}

func holdsPerson(m []Party) bool {
	return slices.ContainsFunc(m, func(p Party) bool { return p.Kind == KindUser })
}

// Between's reasons for no room.
var (
	// ErrNoRoom: no room holds both parties, or they are one party.
	ErrNoRoom = errors.New("rooms: no room holds both parties")
	// ErrContactOnly: two agents share rooms, but each holds a contact.
	ErrContactOnly = errors.New("rooms: the only rooms the two agents share hold a contact")
)

// Between returns the room that permits a message from a to b, or why there
// is none: ErrNoRoom, or ErrContactOnly when the only rooms two agents
// share hold a contact.
//
// For an agent and a person it is their dm: room. For two different agents
// it is the first room, in the order agent: rooms, configured rooms in
// config order, page rooms in book order, then hub rooms in id order, where
// both may post, holding no person when such a room exists, and never a
// room that holds a contact: a message that used to be private must not be
// read by a contact.
//
// There is at most one dm: or agent: candidate that holds both, so the
// answer is the same whichever side asks. A party and itself have no room
// between them (ErrNoRoom): a note to oneself is the caller's to allow.
func (t *Table) Between(a, b Party) (string, error) {
	if t == nil {
		return "", ErrNoRoom
	}
	return t.look().between(a, b)
}

// between is Between on one look.
func (v view) between(a, b Party) (string, error) {
	a, b = norm(a), norm(b)
	if a == b {
		return "", ErrNoRoom
	}
	both := func(r string) bool { return v.may(a, Post, r) && v.may(b, Post, r) }
	cands := v.candidates(a, b)
	if a.Kind == KindAgent && b.Kind == KindAgent {
		var withPeople []string
		contactOnly := false
		for _, r := range cands {
			if !both(r) {
				continue
			}
			m, _ := v.members(r)
			switch {
			case slices.ContainsFunc(m, v.isContact):
				contactOnly = true
			case holdsPerson(m):
				withPeople = append(withPeople, r)
			default:
				return r, nil
			}
		}
		switch {
		case len(withPeople) > 0:
			return withPeople[0], nil
		case contactOnly:
			return "", ErrContactOnly
		}
		return "", ErrNoRoom
	}
	for _, r := range cands {
		if both(r) {
			return r, nil
		}
	}
	return "", ErrNoRoom
}

// candidates lists, in Between's order, the room keys that could hold two
// different parties a and b. May decides; this only keeps the search short.
// a and b are normalised.
func (v view) candidates(a, b Party) []string {
	var out []string
	switch {
	case a.Kind == KindAgent && b.Kind == KindUser:
		return []string{DM(a.Name, b.Name)}
	case a.Kind == KindUser && b.Kind == KindAgent:
		return []string{DM(b.Name, a.Name)}
	case a.Kind == KindAgent && b.Kind == KindAgent:
		out = append(out, AgentRoom(a.Name), AgentRoom(b.Name))
	default:
		// Between answers for a message between agents, or an agent and a
		// person; two people have no room of two.
		return nil
	}
	for _, n := range v.named {
		out = append(out, NamedRoom(n.name))
	}
	for _, pr := range v.pages {
		out = append(out, pr.Key)
	}
	// Never a hub room: its members are the server's word alone, so it must
	// not make two agents peers (Between, Peers), nor carry msg send off
	// this instance. chat_send in the room is the one way to write there.
	return out
}

// Peers lists every party p shares a room with by Between, sorted, without
// p.
func (t *Table) Peers(p Party) []Party {
	if t == nil {
		return nil
	}
	p = norm(p)
	var all []Party
	for _, n := range t.agentNames() {
		all = append(all, Agent(n))
	}
	for _, l := range t.logins {
		all = append(all, User(l))
	}
	v := t.look()
	var out []Party
	for _, q := range all {
		if q == p {
			continue
		}
		if _, err := v.between(p, q); err == nil {
			out = append(out, q)
		}
	}
	slices.SortFunc(out, func(x, y Party) int { return cmp.Compare(x.String(), y.String()) })
	return slices.Compact(out)
}

// Handle is how a party is named in a room and mentioned: an agent's name,
// or a person's handle from config; "" for a person with no handle, who
// cannot be mentioned.
func (t *Table) Handle(p Party) string {
	if t == nil {
		return ""
	}
	p = norm(p)
	switch p.Kind {
	case KindAgent:
		return p.Name
	case KindUser:
		return t.handles[p.Name]
	}
	return ""
}

// Addressing is who a message is for, by Address.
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

// Address is the only place a message's recipients are chosen. names and
// first are mention.Names of the text, on one look at the book. A name is a mention only if it is,
// compared in lower case, the handle of a current member of the room other
// than the sender; a handle two members share resolves to neither. false
// when the sender may not post in the room.
func (t *Table) Address(sender Party, room string, names []string, first string) (Addressing, bool) {
	if t == nil {
		return Addressing{}, false
	}
	v := t.look()
	if !v.may(sender, Post, room) {
		return Addressing{}, false
	}
	sender = norm(sender)
	members, _ := v.members(room)
	byHandle := map[string]Party{}
	ambiguous := map[string]bool{}
	for _, m := range members {
		h := t.Handle(m)
		if m == sender || h == "" {
			continue
		}
		if _, dup := byHandle[h]; dup {
			ambiguous[h] = true
		}
		byHandle[h] = m
	}
	resolve := func(name string) (Party, bool) {
		h := strings.ToLower(name)
		p, ok := byHandle[h]
		return p, ok && !ambiguous[h]
	}
	var a Addressing
	for _, n := range names {
		p, ok := resolve(n)
		switch {
		case !ok:
			if !slices.ContainsFunc(a.Unresolved, func(u string) bool { return strings.EqualFold(u, n) }) {
				a.Unresolved = append(a.Unresolved, n)
			}
		case !slices.Contains(a.To, p):
			a.To = append(a.To, p)
		}
	}
	// first resolves only if it is also one of names. A raw token from a
	// refused candidate is one of names only when the same name appears
	// later in the text as a valid mention ("\u200d@a hi @a" names a);
	// otherwise it is unknown even when it spells a member's handle.
	if first != "" && !strings.EqualFold(first, t.Handle(sender)) {
		_, ok := resolve(first)
		if !ok || !slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, first) }) {
			a.UnknownFirst = first
		}
	}
	from := a.To
	if len(a.To) == 0 || a.UnknownFirst != "" {
		from = members
	}
	for _, p := range from {
		if p.Kind == KindAgent && p != sender {
			a.Deliver = append(a.Deliver, p)
		}
	}
	return a, true
}

// Tier is the login's tier from config: TierOperator, TierContact or "".
// The broker derives it here, never from a request.
func (t *Table) Tier(login string) string {
	if t == nil {
		return ""
	}
	l := strings.ToLower(login)
	switch {
	case t.operators[l]:
		return TierOperator
	case t.contacts[l] != nil:
		return TierContact
	}
	return ""
}
