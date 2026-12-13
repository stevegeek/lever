package broker

// The people an agent may write to (contacts), and the limits on messages
// an agent starts to a contact (remote.agent_messages). The send itself is
// chat_send (chatsend.go). Both decide by the rooms table and count from
// the message store; neither reads an agent ledger or the hub.

import (
	"net/http"
	"time"

	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
	"github.com/stevegeek/lever/internal/wire"
)

// AgentMessagesConfig is remote.agent_messages as the broker needs it: on,
// an agent may start a message to a contact, within these limits. Off, it
// may only answer a contact's post (chatSendAllowed).
type AgentMessagesConfig struct {
	Enabled       bool
	FollowUpAfter time.Duration
	MaxChars      int
	// MaxOpen is how many messages an agent may start to one contact before
	// the contact writes; MaxOpenFor overrides it per agent slug.
	MaxOpen    int
	MaxOpenFor map[string]int
}

const (
	defaultFollowUpAfter = 24 * time.Hour
	defaultMaxOpen       = 2
	defaultMaxChars      = 4000
)

// withDefaults ensures a zero limit never allows a reminder at once,
// refuses every text or refuses every message an agent starts.
func (c AgentMessagesConfig) withDefaults() AgentMessagesConfig {
	if c.FollowUpAfter <= 0 {
		c.FollowUpAfter = defaultFollowUpAfter
	}
	if c.MaxChars <= 0 {
		c.MaxChars = defaultMaxChars
	}
	if c.MaxOpen <= 0 {
		c.MaxOpen = defaultMaxOpen
	}
	return c
}

// maxOpen is agent's limit on unanswered messages it starts to one contact.
func (c AgentMessagesConfig) maxOpen(agent string) int {
	if n := c.MaxOpenFor[agent]; n > 0 {
		return n
	}
	return max(c.MaxOpen, 1)
}

// contactCallLimit keeps refusals from flooding the audit log: contacts and
// chat_send calls a minute, per agent.
const contactCallLimit = 60

// The refusal words of contacts, chat_send and the file tools.
const (
	refuseNotContact  = "not-a-contact"
	refuseNotAllowed  = "not-allowed"
	refuseLimit       = "limit"
	refuseTooLong     = msgstore.ReasonTooLong
	refuseEmpty       = msgstore.ReasonEmpty
	refuseRate        = "rate"
	refuseBadText     = msgstore.ReasonBadText
	refuseOff         = "off"
	refuseUnavailable = "unavailable"
)

// openSince is the initiated times after the contact's last post: the
// messages the agent started that the contact has not answered.
func openSince(initiated []time.Time, lastFromContact time.Time) []time.Time {
	var open []time.Time
	for _, t := range initiated {
		if t.After(lastFromContact) {
			open = append(open, t)
		}
	}
	return open
}

// initiateDecision limits messages an agent starts, per contact: up to
// maxOpen unanswered ones, each after the one before by at least followUp,
// then nothing until the contact writes. next is when the spacing next
// allows one; zero when one is allowed now or the limit is reached.
func initiateDecision(initiated []time.Time, lastFromContact time.Time, followUp time.Duration, maxOpen int, now time.Time) (bool, time.Time) {
	open := openSince(initiated, lastFromContact)
	if len(open) == 0 {
		return true, time.Time{}
	}
	if len(open) >= max(maxOpen, 1) {
		return false, time.Time{}
	}
	latest := open[0]
	for _, t := range open[1:] {
		if t.After(latest) {
			latest = t
		}
	}
	next := latest.Add(followUp)
	if !now.Before(next) {
		return true, time.Time{}
	}
	return false, next
}

// handleContacts lists every person the caller shares a room with (the
// user half of Peers), with whether chat_send would allow a message now,
// from the verified messages of their room. With chat down it lists the
// people with can_send false.
func (b *Broker) handleContacts(w http.ResponseWriter, r *http.Request) {
	caller, ok := b.requireLiveAgent(w, r, "contact", "")
	if !ok {
		return
	}
	now := b.now()
	out := wire.ContactsResponse{Contacts: []wire.ContactInfo{}}
	if ok, _ := b.contactRate.take(caller, time.Now()); !ok {
		out.Note = refuseRate
		writeJSON(w, out)
		return
	}
	p, ok := b.party(caller)
	if !ok {
		b.audit("contact", caller, "deny", "contacts: not a party")
		writeJSON(w, out)
		return
	}
	if b.chatOn() != nil {
		out.Note = refuseUnavailable
	}
	for _, peer := range b.rooms.Peers(p) {
		if peer.Kind != rooms.KindUser {
			continue
		}
		info := wire.ContactInfo{Login: peer.Name, Tier: b.rooms.Tier(peer.Name)}
		if out.Note != refuseUnavailable {
			th, err := b.contactThread(r.Context(), rooms.DM(p.Name, peer.Name), p.Name, &peer)
			if err != nil {
				out.Note = refuseUnavailable
				b.audit("contact", caller, "error", "contacts "+boundedLogin(peer.Name)+": "+err.Error())
			} else {
				info.CanSend = true
				if info.Tier == rooms.TierContact {
					word, next := b.contactAllowed(p.Name, th, now)
					info.CanSend, info.NextAllowedAt = word == "", rfc(next)
					info.MaxOpen = b.agentMsgs.maxOpen(p.Name)
					info.Open = len(contactStarted(th))
				}
				if th.lastOwn != nil {
					info.LastFromContact = rfc(*th.lastOwn)
				}
			}
		}
		out.Contacts = append(out.Contacts, info)
	}
	if out.Note == refuseUnavailable {
		for i := range out.Contacts {
			out.Contacts[i].CanSend = false
		}
	}
	b.audit("contact", caller, "allow", "contacts", "count", len(out.Contacts))
	writeJSON(w, out)
}

func rfc(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
