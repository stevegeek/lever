package rooms

// Standing rooms: the rooms config wants. Standing is a pure
// function of this instance's config and its registry of spawned agents;
// it lists every room with its slot, its id and its members now. The
// broker computes it at start, spawn, destroy, seal and config change, and
// answers the standing questions (May, Members, Rooms, Between, Peers,
// HoldsContact, Tier) from it, so they hold while the chat server is down.
// Who could read which row when is the room record's (its spans); this
// file says only who config wants in each room now.

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/stevegeek/lever/internal/ids"
)

// StandingConfig is the part of config standing rooms are computed from.
type StandingConfig struct {
	Self         string              // this instance's id: the owner of every standing room
	Manager      string              // the manager's slug
	Workers      []string            // config workers
	Operators    []string            // logins
	Contacts     map[string][]string // login -> agent slugs (the manager or config workers)
	RoomContacts []string            // contacts that may be members of a named room
	Named        []StandingNamed     // rooms[]
	Remote       []RemoteJoin        // chat.instances[] with a join block
}

// StandingNamed is one rooms[] entry.
type StandingNamed struct {
	Name    string
	Members []string // agent slugs: the manager or config workers
	People  []string // logins; a contact only if RoomContacts lists it
}

// RemoteJoin is one pinned instance whose operators talk to agents of this
// instance (chat.instances[].join): a remote/<agent>/<instance> room for
// each agent of Agents, with the logins of Operators of that instance.
type RemoteJoin struct {
	Instance  string
	Agents    []string // the manager, config workers, JoinTemplatePrefix entries or JoinAll
	Operators []string // logins of that instance
}

// The entries of RemoteJoin.Agents that are not an agent's name; neither
// is a slug, so no agent can be called one. JoinTemplatePrefix and a
// template's name is every live agent spawned from that template, JoinAll
// the manager, every config worker and every live spawned agent. Both are
// matched against the Registry only. A sealed agent, and one whose
// template is gone or that is not where its template puts it, match
// neither.
const (
	JoinTemplatePrefix = "template:"
	JoinAll            = "*"
)

// JoinPattern reports an entry of RemoteJoin.Agents that names no agent.
func JoinPattern(entry string) bool {
	return entry == JoinAll || strings.HasPrefix(entry, JoinTemplatePrefix)
}

// MaxRoomParties bounds the members of one standing room: every member is
// an open party span of its record, and a record holds at most 64
// (identity.MaxOpenPartySpans; a broker test pins the two).
const MaxRoomParties = 64

// StandingRoom is one room config wants now.
type StandingRoom struct {
	ID      string      // ids.Room(Self, Slot)
	Slot    string      // ids.DirectSlot, AgentsSlot, NamedSlot or RemoteSlot
	Members []ids.Party // agents and people, each with its instance
	Contact bool        // a member is a contact of this instance
	Spawned bool        // a remote room of a spawned agent, which only a pattern of its join lists
}

// StandingSet is the standing rooms of one instance, with the questions
// answered from them. It does not change once built.
type StandingSet struct {
	self      string
	manager   string
	workers   []string
	spawned   []string            // live, unsealed spawned agents, sorted
	templates map[string]string   // spawned agent -> its template, "" left out
	joins     map[string][]string // pinned instance -> the agents its join lists now
	operators map[string]bool
	contacts  map[string]map[string]bool // login -> agents
	logins    []string                   // every login, sorted
	named     []string                   // named room ids, config order
	rooms     []StandingRoom
	byID      map[string]int
}

// Standing computes the standing rooms. Order: direct rooms (agents: the
// manager, config workers in config order, then spawned agents sorted;
// logins sorted), agents rooms in the same agent order, named rooms in
// config order, then remote rooms in config order. It refuses malformed or
// duplicate names, a login that is both operator and contact, a contact or
// a member that is not the manager or a config worker, a person in a named
// room who is not a login of this instance, a contact in a named room that
// RoomContacts does not list, and a remote join that names this instance,
// an instance or an entry twice, or an entry that is no pattern
// (JoinPattern) and not the manager or a config worker: config validation
// refuses these first. A nil Registry means no
// spawned agents.
//
// The rooms, as the room table of alpha.6 made them:
//   - direct/<agent>/<login>: every agent that exists and is not sealed,
//     with every operator, and with each contact that lists it;
//   - agents/<worker>: every agent but the manager, with the manager; a
//     spawned agent only while the manager may reach it;
//   - named/<name>: its members, its people that are operators or listed
//     room contacts, and the spawned agents whose template names it, unless
//     the room holds a contact;
//   - remote/<agent>/<instance>: the agent, with the operators the join
//     lists; none when it lists no operator.
//
// A named room or a join with more than MaxRoomParties members is refused.
// Spawned agents join a named room in name order only while it has fewer
// than MaxRoomParties members; one past that is not a member.
func Standing(c StandingConfig, r Registry) (*StandingSet, error) {
	if !ids.ValidInstance(c.Self) {
		return nil, fmt.Errorf("rooms: instance %q is not an instance id", c.Self)
	}
	if !ids.ValidSlug(c.Manager) {
		return nil, fmt.Errorf("rooms: manager %q must match %s", c.Manager, ids.SlugPattern)
	}
	s := &StandingSet{
		self: c.Self, manager: c.Manager,
		operators: map[string]bool{}, contacts: map[string]map[string]bool{}, byID: map[string]int{},
		templates: map[string]string{}, joins: map[string][]string{},
	}
	isWorker := map[string]bool{}
	for _, w := range c.Workers {
		if !ids.ValidSlug(w) {
			return nil, fmt.Errorf("rooms: worker %q must match %s", w, ids.SlugPattern)
		}
		if w == c.Manager || isWorker[w] {
			return nil, fmt.Errorf("rooms: agent %q is listed twice", w)
		}
		isWorker[w] = true
		s.workers = append(s.workers, w)
	}
	configAgent := func(a string) bool { return a == c.Manager || isWorker[a] }
	seen := map[string]bool{}
	addLogin := func(login string) (string, error) {
		l := strings.ToLower(login)
		if !ids.ValidLogin(l) {
			return "", fmt.Errorf("rooms: login %q must be one login", login)
		}
		if seen[l] {
			return "", fmt.Errorf("rooms: login %q is listed twice (logins are compared without case)", login)
		}
		seen[l] = true
		s.logins = append(s.logins, l)
		return l, nil
	}
	for _, login := range c.Operators {
		l, err := addLogin(login)
		if err != nil {
			return nil, err
		}
		s.operators[l] = true
	}
	for _, login := range slices.Sorted(maps.Keys(c.Contacts)) {
		l, err := addLogin(login)
		if err != nil {
			return nil, err
		}
		set := map[string]bool{}
		for _, a := range c.Contacts[login] {
			if !configAgent(a) || set[a] {
				return nil, fmt.Errorf("rooms: contact %q lists agent %q twice or not the manager or a config worker", login, a)
			}
			set[a] = true
		}
		s.contacts[l] = set
	}
	slices.Sort(s.logins)
	roomContacts := map[string]bool{}
	for _, login := range c.RoomContacts {
		l := strings.ToLower(login)
		if s.contacts[l] == nil || roomContacts[l] {
			return nil, fmt.Errorf("rooms: room contact %q is listed twice or not a contact login", login)
		}
		roomContacts[l] = true
	}
	// Spawned agents that exist now: well formed, not a config name, not
	// sealed.
	type spawn struct {
		name string
		sp   Spawned
	}
	var spawned []spawn
	if r != nil {
		names := slices.Clone(r.Names())
		slices.Sort(names)
		for _, n := range slices.Compact(names) {
			if !ids.ValidSlug(n) || configAgent(n) {
				continue
			}
			if sp, ok := r.Spawned(n); ok && !sp.Sealed {
				spawned = append(spawned, spawn{n, sp})
				s.spawned = append(s.spawned, n)
				if sp.Template != "" {
					s.templates[n] = sp.Template
				}
			}
		}
	}
	agents := append(append([]string{c.Manager}, s.workers...), s.spawned...)
	self := c.Self
	agent := func(a string) ids.Party { return ids.Party{Kind: ids.KindAgent, Instance: self, Name: a} }
	user := func(inst, l string) ids.Party { return ids.Party{Kind: ids.KindUser, Instance: inst, Name: l} }
	add := func(slot string, members []ids.Party, contact bool) {
		id := ids.Room(self, slot)
		s.byID[id] = len(s.rooms)
		s.rooms = append(s.rooms, StandingRoom{ID: id, Slot: slot, Members: members, Contact: contact})
	}

	// direct/<agent>/<login>
	for _, a := range agents {
		for _, l := range s.logins {
			if s.operators[l] || s.contacts[l][a] {
				add(ids.DirectSlot(a, l), []ids.Party{agent(a), user(self, l)}, s.contacts[l] != nil)
			}
		}
	}
	// agents/<worker>
	for _, a := range s.workers {
		add(ids.AgentsSlot(a), []ids.Party{agent(a), agent(c.Manager)}, false)
	}
	for _, sp := range spawned {
		if sp.sp.ManagerMay {
			add(ids.AgentsSlot(sp.name), []ids.Party{agent(sp.name), agent(c.Manager)}, false)
		}
	}
	// named/<name>
	seenRoom := map[string]bool{}
	for _, n := range c.Named {
		if !ids.ValidSlug(n.Name) || seenRoom[n.Name] {
			return nil, fmt.Errorf("rooms: room name %q is declared twice or does not match %s", n.Name, ids.SlugPattern)
		}
		seenRoom[n.Name] = true
		var members []ids.Party
		for _, m := range n.Members {
			if !configAgent(m) || slices.Contains(members, agent(m)) {
				return nil, fmt.Errorf("rooms: room %q lists member %q twice or not the manager or a config worker", n.Name, m)
			}
			members = append(members, agent(m))
		}
		contact := false
		var people []ids.Party
		for _, login := range n.People {
			l := strings.ToLower(login)
			switch {
			case !s.operators[l] && s.contacts[l] == nil:
				return nil, fmt.Errorf("rooms: room %q lists person %q, which is not a login of this instance", n.Name, login)
			case slices.Contains(people, user(self, l)):
				return nil, fmt.Errorf("rooms: room %q lists person %q twice", n.Name, login)
			case s.contacts[l] != nil && !roomContacts[l]:
				return nil, fmt.Errorf("rooms: room %q lists contact %q, which room contacts does not list", n.Name, login)
			}
			contact = contact || s.contacts[l] != nil
			people = append(people, user(self, l))
		}
		members = append(members, people...)
		if len(members) > MaxRoomParties {
			return nil, fmt.Errorf("rooms: room %q has %d members; at most %d", n.Name, len(members), MaxRoomParties)
		}
		// A spawned agent is never in a room with a contact: a contact's
		// reach is only ever agents somebody listed.
		if !contact {
			for _, sp := range spawned {
				if slices.Contains(sp.sp.Rooms, n.Name) && len(members) < MaxRoomParties {
					members = append(members, agent(sp.name))
				}
			}
		}
		add(ids.NamedSlot(n.Name), members, contact)
		s.named = append(s.named, ids.Room(self, ids.NamedSlot(n.Name)))
	}
	// remote/<agent>/<instance>
	seenInst := map[string]bool{}
	for _, j := range c.Remote {
		if !ids.ValidInstance(j.Instance) || j.Instance == self || seenInst[j.Instance] {
			return nil, fmt.Errorf("rooms: join of %q: not another instance's id, or listed twice", j.Instance)
		}
		seenInst[j.Instance] = true
		var ops []ids.Party
		for _, login := range j.Operators {
			l := strings.ToLower(login)
			if !ids.ValidLogin(l) || slices.Contains(ops, user(j.Instance, l)) {
				return nil, fmt.Errorf("rooms: join of %q: operator %q is not a login or is listed twice", j.Instance, login)
			}
			ops = append(ops, user(j.Instance, l))
		}
		if len(ops)+1 > MaxRoomParties {
			return nil, fmt.Errorf("rooms: join of %q lists %d operators; at most %d", j.Instance, len(ops), MaxRoomParties-1)
		}
		var joined []string
		for i, e := range j.Agents {
			tmpl, isTemplate := strings.CutPrefix(e, JoinTemplatePrefix)
			if slices.Contains(j.Agents[:i], e) || isTemplate && !ids.ValidSlug(tmpl) || !JoinPattern(e) && !configAgent(e) {
				return nil, fmt.Errorf("rooms: join of %q lists agent %q twice or not the manager, a config worker or a pattern", j.Instance, e)
			}
			for _, a := range s.JoinMatches(e) {
				if !slices.Contains(joined, a) {
					joined = append(joined, a)
				}
			}
		}
		s.joins[j.Instance] = joined
		if len(ops) == 0 {
			continue
		}
		for _, a := range joined {
			add(ids.RemoteSlot(a, j.Instance), append([]ids.Party{agent(a)}, ops...), false)
			s.rooms[len(s.rooms)-1].Spawned = !configAgent(a)
		}
	}
	return s, nil
}

// JoinMatches is the agents one entry of a join lists now: the agent it
// names, or those its pattern matches (the manager, config workers in
// config order, then spawned agents by name).
func (s *StandingSet) JoinMatches(entry string) []string {
	tmpl, isTemplate := strings.CutPrefix(entry, JoinTemplatePrefix)
	var out []string
	switch {
	case entry == JoinAll:
		out = append(append(out, s.manager), s.workers...)
	case !isTemplate:
		return []string{entry}
	}
	for _, a := range s.spawned {
		if t := s.templates[a]; t != "" && (entry == JoinAll || t == tmpl) {
			out = append(out, a)
		}
	}
	return out
}

// Joins reports whether the join of the pinned instance lists agent now.
func (s *StandingSet) Joins(instance, agent string) bool {
	return slices.Contains(s.joins[instance], agent)
}

// JoinAgents is the agents of this instance that the join of the pinned
// instance lists now.
func (s *StandingSet) JoinAgents(instance string) []string { return slices.Clone(s.joins[instance]) }

// Spawned reports whether agent is a live, unsealed spawned agent, not the
// manager or a config worker.
func (s *StandingSet) Spawned(agent string) bool { return slices.Contains(s.spawned, agent) }

// Self is the instance that owns every standing room.
func (s *StandingSet) Self() string { return s.self }

// Rooms lists every standing room, in Standing's order. The slice and its
// members are the caller's.
func (s *StandingSet) Rooms() []StandingRoom {
	out := make([]StandingRoom, len(s.rooms))
	for i, r := range s.rooms {
		r.Members = slices.Clone(r.Members)
		out[i] = r
	}
	return out
}

// Room returns the standing room with id.
func (s *StandingSet) Room(id string) (StandingRoom, bool) {
	i, ok := s.byID[id]
	if !ok {
		return StandingRoom{}, false
	}
	r := s.rooms[i]
	r.Members = slices.Clone(r.Members)
	return r, true
}

// Members returns the members of a standing room now.
func (s *StandingSet) Members(id string) ([]ids.Party, bool) {
	r, ok := s.Room(id)
	return r.Members, ok
}

// normParty lowercases a person's login, the one spelling compared.
func normParty(p ids.Party) ids.Party {
	if p.Kind == ids.KindUser {
		p.Name = strings.ToLower(p.Name)
	}
	return p
}

// May reports whether p may act in the standing room id: a member may post
// and read; an operator of this instance may also read every standing
// room. Anything else, a system party included, is false.
func (s *StandingSet) May(p ids.Party, act Action, id string) bool {
	if act != Post && act != Read {
		return false
	}
	p = normParty(p)
	i, ok := s.byID[id]
	if !ok || (p.Kind != ids.KindAgent && p.Kind != ids.KindUser) {
		return false
	}
	if slices.Contains(s.rooms[i].Members, p) {
		return true
	}
	return act == Read && s.isOperator(p)
}

func (s *StandingSet) isOperator(p ids.Party) bool {
	return p.Kind == ids.KindUser && p.Instance == s.self && s.operators[p.Name]
}

// RoomsOf lists the ids of every standing room p is a member of, in
// Standing's order. An operator reads every room but is a member only of
// its own.
func (s *StandingSet) RoomsOf(p ids.Party) []string {
	p = normParty(p)
	var out []string
	for _, r := range s.rooms {
		if slices.Contains(r.Members, p) {
			out = append(out, r.ID)
		}
	}
	return out
}

// HoldsContact reports whether the standing room id has a contact of this
// instance among its members now.
func (s *StandingSet) HoldsContact(id string) bool {
	i, ok := s.byID[id]
	return ok && s.rooms[i].Contact
}

// Tier is the login's tier from config: TierOperator, TierContact or "".
func (s *StandingSet) Tier(login string) string {
	l := strings.ToLower(login)
	switch {
	case s.operators[l]:
		return TierOperator
	case s.contacts[l] != nil:
		return TierContact
	}
	return ""
}

// Between returns the standing room that permits a message from a to b, two
// parties of this instance, or why there is none: ErrNoRoom, or
// ErrContactOnly when the only rooms two agents share hold a contact.
//
// For an agent and a person it is their direct room. For two different
// agents it is the first room, in the order agents rooms (a's, then b's),
// then named rooms in config order, where both are members, holding no
// person when such a room exists, and never a room that holds a contact. A
// remote room is never an answer: it carries no message between two
// parties of this instance.
func (s *StandingSet) Between(a, b ids.Party) (string, error) {
	a, b = normParty(a), normParty(b)
	if a == b || a.Instance != s.self || b.Instance != s.self {
		return "", ErrNoRoom
	}
	both := func(id string) bool { return s.May(a, Post, id) && s.May(b, Post, id) }
	switch {
	case a.Kind == ids.KindAgent && b.Kind == ids.KindUser:
		if id := ids.Room(s.self, ids.DirectSlot(a.Name, b.Name)); both(id) {
			return id, nil
		}
		return "", ErrNoRoom
	case a.Kind == ids.KindUser && b.Kind == ids.KindAgent:
		return s.Between(b, a)
	case a.Kind != ids.KindAgent || b.Kind != ids.KindAgent:
		return "", ErrNoRoom
	}
	cands := []string{ids.Room(s.self, ids.AgentsSlot(a.Name)), ids.Room(s.self, ids.AgentsSlot(b.Name))}
	cands = append(cands, s.named...)
	var withPeople []string
	contactOnly := false
	for _, id := range cands {
		if !both(id) {
			continue
		}
		r := s.rooms[s.byID[id]]
		switch {
		case r.Contact:
			contactOnly = true
		case slices.ContainsFunc(r.Members, func(p ids.Party) bool { return p.Kind == ids.KindUser }):
			withPeople = append(withPeople, id)
		default:
			return id, nil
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

// Peers lists every party of this instance p shares a room with by Between,
// sorted, without p.
func (s *StandingSet) Peers(p ids.Party) []ids.Party {
	p = normParty(p)
	var all []ids.Party
	for _, a := range append(append([]string{s.manager}, s.workers...), s.spawned...) {
		all = append(all, ids.Party{Kind: ids.KindAgent, Instance: s.self, Name: a})
	}
	for _, l := range s.logins {
		all = append(all, ids.Party{Kind: ids.KindUser, Instance: s.self, Name: l})
	}
	var out []ids.Party
	for _, q := range all {
		if q == p {
			continue
		}
		if _, err := s.Between(p, q); err == nil {
			out = append(out, q)
		}
	}
	slices.SortFunc(out, func(x, y ids.Party) int { return cmp.Compare(x.String(), y.String()) })
	return out
}
