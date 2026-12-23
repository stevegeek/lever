package broker

import (
	"slices"
	"strings"

	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/mention"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
	"github.com/stevegeek/lever/internal/sentledger"
)

// refuseBadRef is chat_send's refusal of a reply_to that names no message
// it can answer in the room.
const refuseBadRef = "bad-ref"

// replyTo is who chat_send's reply_to addresses: the sender of the message
// lever delivered to caller under ref, from the sent ledger's own record,
// never from the message's text. The message must be of room, and its
// sender still in it. nil with no word: the room holds nobody else, so an
// answer there needs no address.
func (b *Broker) replyTo(caller, room, ref string) (to *ids.Party, note, word string) {
	ref = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ref)), "ref=")
	if !sentledger.ValidID(ref) {
		return nil, "reply_to is the 32 hex digits after ref= on the first line of the message you answer", refuseBadRef
	}
	led, err := b.sent.get(b.now())
	if err != nil {
		return nil, "the record of delivered messages cannot be read; send without reply_to and start the text with @<name>", refuseUnavailable
	}
	s, ok, err := led.ByRef(caller, ref)
	if err != nil {
		return nil, "the record of delivered messages cannot be read; send without reply_to and start the text with @<name>", refuseUnavailable
	}
	if !ok || s.Post == nil || s.Post.RoomID != b.roomID(room) {
		return nil, "reply_to names no message lever delivered to you in this room", refuseBadRef
	}
	p, ok := b.ledgerSender(s.Kind)
	if !ok {
		return nil, "nobody in this room sent the message reply_to names", refuseBadRef
	}
	members, _ := b.roomq().Members(room)
	n := len(members)
	in := false
	if lp, local := b.ownParty(p); local {
		in = slices.Contains(members, lp)
	}
	if b.recRooms != nil {
		if rec, err := b.recRooms.record(b.roomID(room)); err == nil && rec != nil && !rec.Deleted {
			for _, m := range rec.Members {
				if m.Instance == b.chatID.ID() || !m.Open() {
					continue
				}
				for _, l := range [][]identity.PartySpan{m.Agents, m.People} {
					for _, s := range l {
						if s.Open() {
							n++
						}
					}
				}
			}
			in = in || p.Instance != b.chatID.ID() && rec.PartyOpen(p)
		}
	}
	if !in {
		return nil, "the sender of that message is no longer in this room; send without reply_to", refuseBadRef
	}
	if n <= 2 {
		return nil, "", ""
	}
	return &p, "", ""
}

// ownParty is a full party of this instance in its local form.
func (b *Broker) ownParty(p ids.Party) (rooms.Party, bool) {
	s, ok := b.localParty(p.String())
	if !ok {
		return rooms.Party{}, false
	}
	return parseLocal(s)
}

// ledgerSender is the party a sent-ledger kind names, for the kinds a room's
// post is recorded under (ledgerKind, RemoteKind, RemotePersonKind).
func (b *Broker) ledgerSender(kind string) (ids.Party, bool) {
	self := b.chatID.ID()
	if _, login, ok := sentledger.ParseWebKind(kind); ok {
		return ids.Party{Kind: ids.KindUser, Instance: self, Name: login}, true
	}
	if inst, login, _, ok := sentledger.ParseRemotePersonKind(kind); ok {
		return ids.Party{Kind: ids.KindUser, Instance: inst, Name: login}, true
	}
	if inst, agent, ok := sentledger.ParseRemoteKind(kind); ok {
		return ids.Party{Kind: ids.KindAgent, Instance: inst, Name: agent}, true
	}
	if kind == sentledger.KindManager && b.managerSlug != "" {
		return ids.Party{Kind: ids.KindAgent, Instance: self, Name: b.managerSlug}, true
	}
	if slug, ok := strings.CutPrefix(kind, sentledger.KindWorkerPrefix); ok && slug != "" {
		return ids.Party{Kind: ids.KindAgent, Instance: self, Name: slug}, true
	}
	return ids.Party{}, false
}

// mentionName is the name a text of sender in room mentions p with: plain
// when that names p and nobody else, else name@instance; "" for a person
// with no name here.
func (b *Broker) mentionName(room string, sender rooms.Party, p ids.Party) string {
	if lp, ok := b.ownParty(p); ok {
		return b.partyName(lp)
	}
	if b.recRooms == nil {
		return ""
	}
	name := p.Name
	if p.Kind == ids.KindUser {
		rec, err := b.recRooms.record(b.roomID(room))
		if err != nil || rec == nil || rec.Deleted {
			return ""
		}
		people := b.recRooms.foreignPeople(rec)
		i := slices.IndexFunc(people, func(w foreignPerson) bool { return w.party() == p.String() })
		if i < 0 {
			return ""
		}
		name = people[i].handle
	}
	full := name + "@" + b.instanceLabel(p.Instance)
	if ps, _, _, r := b.foreignMentions(room, sender, "@"+name, []string{name}, name); r == nil && slices.Equal(ps, []string{p.String()}) {
		return name
	}
	if ps, _, _, r := b.foreignMentions(room, sender, "@"+full, nil, full); r == nil && slices.Equal(ps, []string{p.String()}) {
		return full
	}
	return ""
}

// replyText is text with the mention of to at its start, unless it names to
// already: the page and the history show whom an answer is for. A party
// with no name is addressed without one (postOpts.reply), and a text that
// is refused for itself, or that the mention would push over the limit of a
// message, stays as it is.
func (b *Broker) replyText(room string, sender rooms.Party, to ids.Party, text string) string {
	name := b.mentionName(room, sender, to)
	if name == "" || msgstore.TextReason(text, msgstore.MaxText) != "" {
		return text
	}
	if _, local := b.ownParty(to); local {
		names, _ := mention.Names(text)
		if slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, name) }) {
			return text
		}
	} else {
		names, first := mention.Names(text)
		if ps, _, _, r := b.foreignMentions(room, sender, text, names, first); r != nil || slices.Contains(ps, to.String()) {
			return text // named already, or refused as it is
		}
	}
	sep := " "
	if t := strings.TrimLeft(text, " "); strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
		sep = "\n" // a fence starts its line
	}
	if out := "@" + name + sep + text; msgstore.TextReason(out, msgstore.MaxText) == "" {
		return out
	}
	return text
}
