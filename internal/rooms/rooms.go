// Package rooms decides who may message whom. Two parties, agents or people,
// may message each other only if one room holds both; a party may read a
// room's stored messages only if it is a member, and an operator login may
// also read every room of its instance.
//
// Rooms are computed, never stored: from the host's config (Config) and the
// broker's registry of spawned agents (Registry). Nothing an agent or a web
// request says can make a room, name one or add a member, so no function
// here takes membership from a caller.
//
// Table.May is the only place membership is decided. Between and Peers are
// loops over it, and callers hold room ids as opaque strings built only by
// DM, AgentRoom and NamedRoom.
//
// The package is pure: no I/O, and no import of config or broker, so the
// rule can be read and tested on its own.
package rooms

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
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

// User is the party for a login. Logins are compared without case (the hub
// lowercases emails), so the name is lowercased here once.
func User(login string) Party { return Party{Kind: KindUser, Name: strings.ToLower(login)} }

// String is "agent:<name>" or "user:<login>".
func (p Party) String() string { return string(p.Kind) + ":" + p.Name }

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
}

// Config is the part of the host's config rooms are computed from. It is
// plain data so the broker's config hash can cover it.
type Config struct {
	Manager   string              // the manager's slug
	Workers   []string            // config workers
	Operators []string            // logins
	Contacts  map[string][]string // login -> agent slugs (the manager or config workers)
	Named     []Named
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
// about them. A Table is safe for concurrent use if its Registry is.
type Registry interface {
	Spawned(name string) (Spawned, bool)
	Names() []string // live spawned agents
}

// Room id prefixes.
const (
	dmPrefix    = "dm:"
	agentPrefix = "agent:"
	namedPrefix = "room:"
)

// nameRE is config's agent and room name rule (config/validate.go). It is
// repeated here because rooms does not import config. It allows no colon,
// which is what lets a dm: id split at its first two colons.
var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// Table is the rooms of one instance. Build it with New; it does not change
// after that, except through what its Registry reports.
type Table struct {
	manager   string
	workers   []string // config order
	isWorker  map[string]bool
	operators map[string]bool
	contacts  map[string]map[string]bool // login -> agents
	logins    []string                   // every login, sorted
	named     []Named                    // config order
	namedIdx  map[string]int
	reg       Registry
}

// New builds the table. It refuses malformed or duplicate names, a login
// that is both operator and contact, and a contact or room member that is
// not the manager or a config worker: config validation already refuses
// these, and a table built from bad input would decide on guesses. A nil
// Registry means no spawned agents.
func New(c Config, r Registry) (*Table, error) {
	if !nameRE.MatchString(c.Manager) {
		return nil, fmt.Errorf("rooms: manager %q must match %s", c.Manager, nameRE)
	}
	t := &Table{
		manager:   c.Manager,
		isWorker:  map[string]bool{},
		operators: map[string]bool{},
		contacts:  map[string]map[string]bool{},
		namedIdx:  map[string]int{},
		reg:       r,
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
		if !validLogin(login) {
			return "", fmt.Errorf("rooms: login %q must be one login: not empty, no whitespace or control characters", login)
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
		t.namedIdx[n.Name] = i
		t.named = append(t.named, Named{Name: n.Name, Members: slices.Clone(n.Members)})
	}
	return t, nil
}

// validLogin refuses what can never be one verified login. Config applies
// the full rule (config.validRemoteLogin); this keeps a separator or a
// control character out of a room id.
func validLogin(l string) bool {
	if l == "" {
		return false
	}
	for _, r := range l {
		if r <= ' ' || r == 0x7f || r == ',' {
			return false
		}
	}
	return true
}

// DM is the id of the web chat room of an agent and a login:
// "dm:<agent>:<lowercased login>". An agent name holds no colon, so the id
// splits at its first two colons whatever the login holds.
func DM(agent, login string) string { return dmPrefix + agent + ":" + strings.ToLower(login) }

// ParseDM splits a dm: id. It accepts only ids DM makes: a well-formed agent
// name and a non-empty, lowercased login.
func ParseDM(room string) (agent, login string, ok bool) {
	rest, ok := strings.CutPrefix(room, dmPrefix)
	if !ok {
		return "", "", false
	}
	agent, login, ok = strings.Cut(rest, ":")
	if !ok || !nameRE.MatchString(agent) || !validLogin(login) || login != strings.ToLower(login) {
		return "", "", false
	}
	return agent, login, true
}

// AgentRoom is the id of an agent's room with the manager: "agent:<name>".
func AgentRoom(name string) string { return agentPrefix + name }

// NamedRoom is the id of a configured room: "room:<name>".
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

// May is the only place membership is decided. Any step that does not say
// true ends in false:
//
//  1. a nil table, an empty name, an unknown kind or action, or a room id
//     that does not parse: false;
//  2. the party must exist: the manager, a config worker or a spawned agent
//     in the registry; or a login in config;
//  3. a sealed agent: false, for every room and both actions;
//  4. the room must exist;
//  5. a member: true, for Post and Read;
//  6. an operator login reading: true (an operator reads every room of its
//     instance, but posts only in its own dm: rooms, by rule 5).
func (t *Table) May(p Party, act Action, room string) bool {
	if t == nil || p.Name == "" || (act != Post && act != Read) {
		return false
	}
	switch p.Kind {
	case KindAgent:
		if st := t.agent(p.Name); !st.known || st.sealed {
			return false
		}
	case KindUser:
		p.Name = strings.ToLower(p.Name)
		if !t.user(p.Name) {
			return false
		}
	default:
		return false
	}
	members, ok := t.members(room)
	if !ok {
		return false
	}
	if slices.Contains(members, p) {
		return true
	}
	return p.Kind == KindUser && act == Read && t.operators[p.Name]
}

// members returns the members of an existing room, by the rooms table of
// the plan: false for a malformed id or a room that does not exist now.
func (t *Table) members(room string) ([]Party, bool) {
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
		out := make([]Party, 0, len(n.Members))
		for _, m := range n.Members {
			out = append(out, Agent(m))
		}
		for _, s := range t.spawnedNames() {
			if st := t.agent(s); st.spawned && !st.sealed && slices.Contains(st.sp.Rooms, n.Name) {
				out = append(out, Agent(s))
			}
		}
		return out, true
	}
	return nil, false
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

// Between returns the room that permits a message from a to b: the first
// room, in the order dm, agent, then rooms: in config order, where
// May(a, Post, room) and May(b, Post, room) both hold.
//
// Only rooms that could hold both are tried. A dm: room holds one agent and
// one login, and an agent: room one agent and the manager, so for two
// different parties there is at most one candidate of each of those kinds,
// and the answer is the same whichever side asks. A party writing to itself
// may use any room it is in.
func (t *Table) Between(a, b Party) (room string, ok bool) {
	if t == nil {
		return "", false
	}
	for _, r := range t.candidates(a, b) {
		if t.May(a, Post, r) && t.May(b, Post, r) {
			return r, true
		}
	}
	return "", false
}

// candidates lists, in Between's order, the room ids that could hold both
// a and b. May decides; this only keeps the search short.
func (t *Table) candidates(a, b Party) []string {
	if a.Kind == KindUser {
		a.Name = strings.ToLower(a.Name)
	}
	if b.Kind == KindUser {
		b.Name = strings.ToLower(b.Name)
	}
	var out []string
	switch {
	case a.Kind == KindAgent && b.Kind == KindUser:
		return []string{DM(a.Name, b.Name)}
	case a.Kind == KindUser && b.Kind == KindAgent:
		return []string{DM(b.Name, a.Name)}
	case a.Kind == KindAgent && b.Kind == KindAgent && a == b:
		for _, l := range t.logins {
			out = append(out, DM(a.Name, l))
		}
		out = append(out, AgentRoom(a.Name))
		if a.Name == t.manager {
			for _, n := range t.agentNames()[1:] {
				out = append(out, AgentRoom(n))
			}
		}
	case a.Kind == KindAgent && b.Kind == KindAgent:
		out = append(out, AgentRoom(a.Name), AgentRoom(b.Name))
	default:
		// Two people never share a room: people are only in dm: rooms.
		return nil
	}
	for _, n := range t.named {
		out = append(out, NamedRoom(n.Name))
	}
	return out
}

// Peers lists every party p shares a room with, sorted, without p.
func (t *Table) Peers(p Party) []Party {
	if t == nil {
		return nil
	}
	if p.Kind == KindUser {
		p.Name = strings.ToLower(p.Name)
	}
	var all []Party
	for _, n := range t.agentNames() {
		all = append(all, Agent(n))
	}
	for _, l := range t.logins {
		all = append(all, User(l))
	}
	var out []Party
	for _, q := range all {
		if q == p {
			continue
		}
		if _, ok := t.Between(p, q); ok {
			out = append(out, q)
		}
	}
	slices.SortFunc(out, func(x, y Party) int { return cmp.Compare(x.String(), y.String()) })
	return slices.Compact(out)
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
