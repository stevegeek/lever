package broker

import (
	"cmp"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/mention"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
	"github.com/stevegeek/lever/internal/sentledger"
)

// The mentions of other instances' agents in a room they take part in.
//
// @agent@instance always names one. A plain @agent names one only when no
// member of this instance in the room (the sender aside) has that name: an
// instance chooses its agents' names, so if a shared name were refused, or
// went to both, it could block or capture the mentions of a manager or a
// person here by naming an agent the same. A plain name two other instances
// share is refused with the forms that work, and a word that means someone
// or everyone here (longFormOnly) never names one.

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

// foreignMentions resolves the other instances' agents text names in room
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
	agents := foreignAgents(others)
	for _, n := range names {
		var match []foreignAgent
		if !isLocal(n) {
			for _, a := range agents {
				if strings.EqualFold(a.name, n) {
					match = append(match, a)
				}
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
// An agent of another instance is named plain when nobody else has its
// name, else agent@instance.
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
	}
	return out[:min(len(out), maxMentionHandles)]
}

// foreignTo names, as agent@instance, the agents of other instances m (in
// its local form) is addressed to and its text names. A whole-room post is
// addressed to every one of them and names none, so it reads as one.
func (b *Broker) foreignTo(m msgstore.Message) []string {
	var out []string
	var plain []string
	var full []mention.Foreign
	parsed := false
	for _, t := range m.To {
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
