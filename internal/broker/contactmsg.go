package broker

// The limits on messages an agent starts to a contact
// (remote.agent_messages). The send itself is chat_send (chatsend.go); the
// rules count from the room's verified messages, never from an agent ledger
// or the hub.

import (
	"time"

	"github.com/stevegeek/lever/v2/internal/msgstore"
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

// contactCallLimit keeps refusals from flooding the audit log: chat_send
// calls a minute, per agent.
const contactCallLimit = 60

// The refusal words of chat_send, chat_history and the file tools.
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

func rfc(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
