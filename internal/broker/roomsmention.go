package broker

import (
	"cmp"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/mention"
	"github.com/stevegeek/lever/v2/internal/msgstore"
	"github.com/stevegeek/lever/v2/internal/rooms"
	"github.com/stevegeek/lever/v2/internal/sentledger"
)

// The mentions of other instances' agents and people in a room they take part
// in.
//
// @agent@instance always names one. A plain @agent names one only when no
// member of this instance in the room (the sender aside) has that name: an
// instance chooses its agents' names, so if a shared name were refused, or
// went to both, it could block or capture the mentions of a manager or a
// person here by naming an agent the same. A plain name two other instances
// share is refused with the forms that work, and a word that means someone
// or everyone here (longFormOnly) never names one.
//
// A person of another instance is named by the handle their login derives
// (foreignPeople), after all of those: a plain name an agent has is the
// agent's. A post that names only people reaches no agent.

// recordNotHere is the refusal's note while a room's record is not known.
const recordNotHere = "the room's members are not known now (its record is not here); send again in a moment"

// maxMentionHandles bounds the names a refusal lists.
const maxMentionHandles = 128

// longFormOnly reports whether a plain name never names an agent of another
// instance: a word for a person here or for everyone in the room, which an
// instance could otherwise take by naming an agent so. The page's
// LONG_FORM_ONLY is the same list.
func longFormOnly(name string) bool {
	switch strings.ToLower(name) {
	case "all", "channel", "everyone", "here", "room":
		return true
	}
	return config.IsReservedHandle(name)
}

// foreignAgent is an agent of another instance in a room.
type foreignAgent struct{ inst, name string }

// foreignAgents is the agents of others, sorted by name, then instance.
func foreignAgents(others map[string][]string) []foreignAgent {
	var out []foreignAgent
	for _, inst := range slices.Sorted(maps.Keys(others)) {
		for _, a := range others[inst] {
			out = append(out, foreignAgent{inst, a})
		}
	}
	slices.SortStableFunc(out, func(x, y foreignAgent) int { return cmp.Compare(x.name, y.name) })
	return out
}

// foreignPerson is a person of another instance in a room, by the handle
// this instance names them with.
type foreignPerson struct{ inst, login, handle string }

func (p foreignPerson) party() string {
	return ids.Party{Kind: ids.KindUser, Instance: p.inst, Name: p.login}.String()
}

// foreignPeople is the people of rec's other instances that a text can name,
// sorted by handle, then instance. A login that derives no handle, or the
// same one as another login or an agent of its instance, has no name here
// (chat_send's reply_to still reaches it).
func (r *recordRooms) foreignPeople(rec *identity.Record) []foreignPerson {
	var out []foreignPerson
	for _, m := range rec.Members {
		if m.Instance == r.cfg.Self || !m.Open() {
			continue
		}
		taken := map[string]int{}
		for _, a := range m.Agents {
			if a.Open() {
				taken[strings.ToLower(a.Name)]++
			}
		}
		for _, l := range m.People {
			if l.Open() {
				taken[foreignHandle(l.Name)]++
			}
		}
		for _, l := range m.People {
			if h := foreignHandle(l.Name); l.Open() && h != "" && taken[h] == 1 {
				out = append(out, foreignPerson{m.Instance, l.Name, h})
			}
		}
	}
	slices.SortFunc(out, func(x, y foreignPerson) int {
		return cmp.Or(cmp.Compare(x.handle, y.handle), cmp.Compare(x.inst, y.inst))
	})
	return out
}

// foreignHandle is the name of a person of another instance here: the
// handle their login derives, with "-" for each ".", "_" and "+" ("" when
// that is none either).
func foreignHandle(login string) string {
	return config.DerivedHandle(strings.NewReplacer(".", "-", "_", "-", "+", "-").Replace(login))
}

// foreignPersonName names a person of another instance: their handle here,
// or their login in the envelope's form when it derives none.
func foreignPersonName(login string) string {
	return cmp.Or(foreignHandle(login), markerLogin(login))
}

// foreignMentions resolves the other instances' agents and people text names in room
// to their parties. rest and restFirst are names and first (mention.Names)
// without the ones it resolved: what the room's own members are looked up
// by. The record is read only for a name no member of this instance has. When
// it is not known, a room another instance owns then refuses (503); one of
// this instance's own refuses only a name in full or at the start, and any
// other name is text, as in a room with no other instance. A refusal leaves rest
// and restFirst as they came.
func (b *Broker) foreignMentions(room string, sender rooms.Party, text string, names []string, first string) (parties, rest []string, restFirst string, _ *refusal) {
	if b.recRooms == nil {
		return nil, names, first, nil
	}
	local := map[string]bool{}
	for _, h := range b.roomHandles(room, sender) {
		local[strings.ToLower(h)] = true
	}
	isLocal := func(n string) bool { return local[strings.ToLower(n)] || longFormOnly(n) }
	named := mention.Qualified(text)
	if len(named) == 0 && !slices.ContainsFunc(names, func(n string) bool { return !isLocal(n) }) {
		return nil, names, first, nil
	}
	id := b.roomID(room)
	unknown := refuseChat(http.StatusServiceUnavailable, ReasonChatUnavailable, recordNotHere)
	rec, err := b.recRooms.record(id)
	if err != nil && !isJoinedKey(room) && len(named) == 0 && (first == "" || isLocal(first)) {
		return nil, names, first, nil
	}
	if err != nil || rec == nil && isJoinedKey(room) {
		return nil, names, first, unknown
	}
	if rec == nil || rec.Deleted {
		return nil, names, first, nil // not made yet, so nobody else is in it
	}
	others := b.recRooms.otherInstances(rec)
	if len(others) == 0 {
		return nil, names, first, nil
	}
	refuse := func(name, note string) *refusal {
		r := refuseChat(http.StatusBadRequest, ReasonChatUnknownMention, note)
		r.name, r.handles = name, b.mentionHandles(room, sender)
		return r
	}
	add := func(p string) {
		if !slices.Contains(parties, p) {
			parties = append(parties, p)
		}
	}
	restFirst = first
	for _, q := range named {
		ps, why, known := b.recRooms.recordForeign(id, []mention.Foreign{q})
		if !known {
			return nil, names, first, unknown
		}
		if why != "" {
			return nil, names, first, refuse(q.Agent+"@"+q.Instance, why)
		}
		add(ps[0])
		// A text that starts with it is no unknown first mention.
		if rest, ok := cutFoldPrefix(first, q.Agent+"@"+q.Instance); ok && (rest == "" || !strings.ContainsRune("_/@-0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ", rune(rest[0]))) {
			restFirst = ""
		}
	}
	agents, people := foreignAgents(others), b.recRooms.foreignPeople(rec)
	for _, n := range names {
		var match []foreignAgent
		if !isLocal(n) {
			for _, a := range agents {
				if strings.EqualFold(a.name, n) {
					match = append(match, a)
				}
			}
		}
		if len(match) == 0 && !isLocal(n) {
			var who []foreignPerson
			for _, p := range people {
				if strings.EqualFold(p.handle, n) {
					who = append(who, p)
				}
			}
			if len(who) == 1 {
				add(who[0].party())
				if strings.EqualFold(first, n) {
					restFirst = ""
				}
				continue
			}
			if len(who) > 1 {
				var forms []string
				for _, p := range who {
					forms = append(forms, "@"+p.handle+"@"+b.instanceLabel(p.inst))
				}
				return nil, names, first, refuse(n, "more than one person in this room is called "+boundedLogin(n)+"; name one of: "+strings.Join(forms, ", "))
			}
		}
		switch len(match) {
		case 0:
			rest = append(rest, n)
		case 1:
			add(ids.Party{Kind: ids.KindAgent, Instance: match[0].inst, Name: match[0].name}.String())
			if strings.EqualFold(first, n) {
				restFirst = ""
			}
		default:
			var forms []string
			for _, a := range match {
				forms = append(forms, "@"+a.name+"@"+b.instanceLabel(a.inst))
			}
			return nil, names, first, refuse(n, "more than one agent in this room is called "+boundedLogin(n)+"; name one of: "+strings.Join(forms, ", "))
		}
	}
	return parties, rest, restFirst, nil
}

// mentionHandles is the names a text of sender in room may mention, for an
// unknown_mention refusal: the sender is in the room, so it may read them.
// An agent or a person of another instance is named plain when nobody else
// has the name, else name@instance; a person's name never makes an agent's
// long.
func (b *Broker) mentionHandles(room string, sender rooms.Party) []string {
	out := b.roomHandles(room, sender)
	if b.recRooms != nil {
		others, _ := b.recRooms.recordOthers(b.roomID(room))
		agents := foreignAgents(others)
		n := map[string]int{}
		for _, h := range out {
			n[strings.ToLower(h)]++
		}
		for _, a := range agents {
			n[a.name]++
		}
		for _, a := range agents {
			h := a.name
			if n[h] > 1 || longFormOnly(h) {
				h += "@" + b.instanceLabel(a.inst)
			}
			out = append(out, h)
		}
		if rec, err := b.recRooms.record(b.roomID(room)); err == nil && rec != nil && !rec.Deleted {
			people := b.recRooms.foreignPeople(rec)
			for _, p := range people {
				n[p.handle]++
			}
			for _, p := range people {
				h := p.handle
				if n[h] > 1 || longFormOnly(h) {
					h += "@" + b.instanceLabel(p.inst)
				}
				out = append(out, h)
			}
		}
	}
	return out[:min(len(out), maxMentionHandles)]
}

// foreignTo names, as agent@instance, the agents of other instances m (in
// its local form) is addressed to and its text names. A whole-room post is
// addressed to every one of them and names none, so it reads as one. A
// person of another instance is addressed only by name or by reply, so each
// one is named.
func (b *Broker) foreignTo(m msgstore.Message) []string {
	var out []string
	var plain []string
	var full []mention.Foreign
	parsed := false
	for _, t := range m.To {
		if inst, login, _, ok := sentledger.ParseRemotePersonKind(t); ok {
			out = append(out, foreignPersonName(login)+"@"+b.instanceLabel(inst))
			continue
		}
		inst, agent, ok := sentledger.ParseRemoteKind(t)
		if !ok {
			continue
		}
		if !parsed {
			parsed = true
			plain, _ = mention.Names(m.Text)
			full = mention.Qualified(m.Text)
			// A plain name of a member here names that member.
			for _, l := range m.To {
				if p, ok := parseLocal(l); ok {
					plain = slices.DeleteFunc(plain, func(n string) bool { return strings.EqualFold(n, b.partyName(p)) })
				}
			}
		}
		label := b.instanceLabel(inst)
		if slices.ContainsFunc(plain, func(n string) bool { return strings.EqualFold(n, agent) }) ||
			slices.ContainsFunc(full, func(q mention.Foreign) bool {
				return strings.EqualFold(q.Agent, agent) && (strings.EqualFold(q.Instance, label) || strings.EqualFold(q.Instance, instanceDigits(inst)))
			}) {
			out = append(out, agent+"@"+label)
		}
	}
	return out
}
