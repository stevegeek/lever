// Package rooms decides who may message whom. Two parties, agents or people,
// may message each other only if one room holds both; a party may read a
// room's stored messages only if it is a member, and an operator login may
// also read every room of its instance.
//
// Rooms are computed from three inputs: the host's config (Config), the
// broker's registry of spawned agents (Registry), and the room book of rooms
// made on the page (Book), which only the broker writes. Nothing an agent or
// a web request says can make a room, name one or add a member, so no
// function here takes membership from a caller.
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

// Shared is a room's place on the central chat server. A shared room has
// agents only.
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
)

// nameRE is config's agent and room name rule (config/validate.go). It is
// repeated here because rooms does not import config. It allows no colon,
// which is what lets a dm: key split at its first two colons.
var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// pageKeyRE is a page room's key: "page:" and 32 lower-case hex digits.
var pageKeyRE = regexp.MustCompile(`^page:[0-9a-f]{32}$`)

// ValidPageKey reports whether key has the form of a page room's key.
func ValidPageKey(key string) bool { return pageKeyRE.MatchString(key) }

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
}

// New builds the table. It refuses malformed or duplicate names, a login
// that is both operator and contact, a contact or room member that is not
// the manager or a config worker, a person in a room who is not a login of
// the config, a contact in a room that RoomContacts does not list, a
// RoomContacts entry that is not a contact, and a handle that is malformed,
// repeated, an agent's name or for an unknown login: config validation
// already refuses these, and a table built from bad input would decide on
// guesses. A nil Registry means no spawned agents; a nil Book no page rooms.
func New(c Config, r Registry, book Book) (*Table, error) {
	if !nameRE.MatchString(c.Manager) {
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
	configAgent := func(name string) bool { return name == t.manager || t.isWorker[name] }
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
	return t, nil
}

// SharedID is the central server's id of a shared room; ok is false for any
// other key.
func (t *Table) SharedID(key string) (id string, ok bool) {
	name, named := strings.CutPrefix(key, namedPrefix)
	if !named {
		return "", false
	}
	i, found := t.namedIdx[name]
	if !found || t.named[i].shared == nil {
		return "", false
	}
	return t.named[i].shared.ID, true
}

// SharedOperatorPin is the fingerprint of the key that instance must have
// for this instance to count its person login, in the shared room with the
// server's id, as its operator: the config lists exactly that pair, in that
// room. ok is false for any other pair. The caller compares the fingerprint
// with the key the server's member list gives that instance.
func (t *Table) SharedOperatorPin(id, instance, login string) (fingerprint string, ok bool) {
	for _, n := range t.named {
		if n.shared != nil && n.shared.ID == id {
			for _, o := range n.shared.Operators {
				if o.Instance == instance && o.Login == login {
					return o.Fingerprint, true
				}
			}
		}
	}
	return "", false
}

// SharedKey is the local key of the shared room with the server's id, "" if
// no room of this instance has it.
func (t *Table) SharedKey(id string) string {
	for _, n := range t.named {
		if n.shared != nil && n.shared.ID == id {
			return NamedRoom(n.name)
		}
	}
	return ""
}

// SharedRooms is the keys of the shared rooms, in config order, with the
// agents of this instance that are members of each.
func (t *Table) SharedRooms() []string {
	var out []string
	for _, n := range t.named {
		if n.shared != nil {
			out = append(out, NamedRoom(n.name))
		}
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
//     not a room);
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
}

// look reads the book once. t is not nil.
func (t *Table) look() view { return view{Table: t, pages: t.pageRooms()} }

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
		if name == t.manager {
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
	}
	return nil, false
}

// pageMembers is the members of one page room that exist now: an agent
// known and not sealed, an operator, or a contact RoomContacts lists. The
// broker checks more at the add and at start (a spawned agent's record);
// this is the table's own floor.
func (t *Table) pageMembers(pr PageRoom) []Party {
	var out []Party
	for _, p := range pr.Members {
		p = norm(p)
		if !t.exists(p) || slices.Contains(out, p) {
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
// Book order.
func (t *Table) pageRooms() []PageRoom {
	if t.book == nil {
		return nil
	}
	all := t.book.PageRooms()
	keys, names := map[string]int{}, map[string]int{}
	for _, pr := range all {
		keys[pr.Key]++
		names[pr.Name]++
	}
	var out []PageRoom
	for _, pr := range all {
		_, configured := t.namedIdx[pr.Name]
		if !ValidPageKey(pr.Key) || !nameRE.MatchString(pr.Name) || configured || keys[pr.Key] > 1 || names[pr.Name] > 1 {
			continue
		}
		out = append(out, pr)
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
	out := append([]string{t.manager}, t.workers...)
	return append(out, t.spawnedNames()...)
}

// allRooms is every room that exists now: dm: rooms, agent: rooms,
// configured rooms in config order, then page rooms in book order.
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
	return out
}

// AllRooms lists every room that exists now, in Between's order: dm:
// rooms, agent: rooms, configured rooms, then page rooms.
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
// config order, then page rooms in book order, where both may post, holding
// no person when such a room exists, and never a room that holds a
// contact: a message that used to be private must not be read by a contact.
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
