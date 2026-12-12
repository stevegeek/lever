package broker

// chat_send: an agent's message to a person's web chat, in one step. The
// broker stores the text in the room dm:<caller>:<to> and the page shows
// it; nothing goes through the hub, a body file or scion message.
//
// The caller is the certificate CN, and only to and text are read from the
// request. The rooms table decides first (May); chatSendAllowed only
// applies the rate and contact limits to a room May allowed. The audit
// line holds the length and the id, never the text.

import (
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
	"github.com/stevegeek/lever/internal/wire"
)

const (
	// operatorSendsPerHour bounds one agent's messages to operators.
	operatorSendsPerHour = 120
	// contactSendsPerHour bounds one agent's messages to all its contacts
	// together.
	contactSendsPerHour = 30
	// contactReplyWindow is how long after a contact's post the agent may
	// answer it, and contactRepliesPerPost how many messages that answer
	// may take: one post cannot carry an agent's whole hourly rate for a
	// day.
	contactReplyWindow    = 24 * time.Hour
	contactRepliesPerPost = 3
	// chatSendBodyLimit fits a msgstore.MaxText text in JSON escapes.
	chatSendBodyLimit = 256 << 10
)

// notAllowedNote is the one note for every room refusal: an unknown login,
// a login with no room with the caller, and a sealed caller read the same,
// so a refusal tells an agent nothing about which logins exist.
const notAllowedNote = "you share no web chat with that login: to must be a login from contacts()"

// hourCount counts each key's sends over the last hour, in memory. A
// restart forgets the count; the contact limits, counted from the store,
// do not.
type hourCount struct {
	mu   sync.Mutex
	sent map[string][]time.Time
}

// count is key's sends in the hour before now.
func (h *hourCount) count(key string, now time.Time) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.pruneLocked(key, now))
}

// add counts one send by key at now.
func (h *hourCount) add(key string, now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sent == nil {
		h.sent = map[string][]time.Time{}
	}
	h.sent[key] = append(h.pruneLocked(key, now), now)
}

func (h *hourCount) pruneLocked(key string, now time.Time) []time.Time {
	ts := h.sent[key]
	i := 0
	for i < len(ts) && now.Sub(ts[i]) >= time.Hour {
		i++
	}
	if i == len(ts) {
		delete(h.sent, key)
		return nil
	}
	ts = ts[i:]
	h.sent[key] = ts
	return ts
}

func sendKey(tier, slug string) string { return tier + ":" + slug }

// contactStarted is the agent's messages after the contact's last post
// that count as messages it started: those after the reply window, or
// all of them when the contact never wrote. Messages inside the window are
// answers to the post.
func contactStarted(sum msgstore.Summary) []time.Time {
	if sum.LastOwn == nil {
		return sum.OtherSinceOwn
	}
	end := sum.LastOwn.Time.Add(contactReplyWindow)
	var out []time.Time
	for _, t := range sum.OtherSinceOwn {
		if !t.Before(end) {
			out = append(out, t)
		}
	}
	return out
}

// chatSendAllowed applies the rate and contact limits to a message from
// the agent slug to a person of tier. sum is the store's Summary of their
// room for the person: LastOwn is the person's last post, OtherSinceOwn the
// agent's messages since. It is never reached for a room May refused. next
// is when a limit lifts by time alone; zero when it does not.
func (b *Broker) chatSendAllowed(slug, tier string, sum msgstore.Summary, now time.Time) (reason string, next time.Time) {
	switch tier {
	case rooms.TierOperator:
		if b.sendHour.count(sendKey(tier, slug), now) >= operatorSendsPerHour {
			return refuseRate, time.Time{}
		}
		return "", time.Time{}
	case rooms.TierContact:
	default:
		return refuseNotAllowed, time.Time{}
	}
	if b.sendHour.count(sendKey(tier, slug), now) >= contactSendsPerHour {
		return refuseRate, time.Time{}
	}
	var last time.Time
	if sum.LastOwn != nil {
		last = sum.LastOwn.Time
		if now.Sub(last) < contactReplyWindow {
			if len(sum.OtherSinceOwn) < contactRepliesPerPost {
				return "", time.Time{}
			}
			return refuseLimit, time.Time{}
		}
	}
	if !b.agentMsgs.Enabled {
		return refuseLimit, time.Time{}
	}
	if ok, next := initiateDecision(contactStarted(sum), last, b.agentMsgs.FollowUpAfter, b.agentMsgs.maxOpen(slug), now); !ok {
		return refuseLimit, next
	}
	return "", time.Time{}
}

// chatSendText is the refusal word for text the store or the tier's limit
// refuses, or "".
func chatSendText(text string, limit int) string {
	if msgstore.CheckText(text, limit) == nil {
		return ""
	}
	switch {
	case !utf8.ValidString(text):
		return refuseBadText
	case strings.TrimSpace(text) == "":
		return refuseEmpty
	case utf8.RuneCountInString(text) > limit:
		return refuseTooLong
	}
	return refuseBadText
}

// handleChatSend stores an agent's message in its room with a person. In
// order: the call rate, the body, the room (May), the text, the store, the
// limits, the room's hourly text budget, the record. Every answer is HTTP 200.
func (b *Broker) handleChatSend(w http.ResponseWriter, r *http.Request) {
	caller, ok := b.requireLiveAgent(w, r, "chat", "")
	if !ok {
		return
	}
	now := time.Now()
	var req wire.ChatSendRequest
	refuse := func(word, note, detail string, next time.Time) {
		b.audit("chat", caller, "deny", "chat_send to="+boundedLogin(req.To)+": "+detail, "reason", word)
		writeJSON(w, wire.ChatSendResponse{Reason: word, Note: note, NextAllowedAt: rfc(next)})
	}
	if ok, _ := b.contactRate.take(caller, now); !ok {
		refuse(refuseRate, "too many calls this minute", "call rate", time.Time{})
		return
	}
	if err := decodeBody(w, r, chatSendBodyLimit, &req); err != nil {
		refuse(refuseBadText, "the request was not valid JSON", "bad body", time.Time{})
		return
	}
	// The room is built from the CN and to, and only the table decides.
	p, isParty := b.party(caller)
	room := rooms.DM(p.Name, req.To)
	if a, _, ok := rooms.ParseDM(room); !isParty || req.To == "" || !ok || a != p.Name ||
		!b.rooms.May(p, rooms.Post, room) {
		refuse(refuseNotAllowed, notAllowedNote, "no room", time.Time{})
		return
	}
	person := rooms.User(req.To)
	tier := b.rooms.Tier(person.Name)
	limit := msgstore.MaxText
	if tier == rooms.TierContact {
		limit = min(b.agentMsgs.MaxChars, msgstore.MaxText)
	}
	if word := chatSendText(req.Text, limit); word != "" {
		refuse(word, "the text is refused: see the skill's text rules", "text", time.Time{})
		return
	}
	st, err := b.store.get()
	if err != nil {
		refuse(refuseUnavailable, "the host record is unavailable", "store: "+err.Error(), time.Time{})
		return
	}
	// One lock over the count, the record and the rate, so two calls at
	// once cannot both take the last allowed message.
	b.chatSendMu.Lock()
	defer b.chatSendMu.Unlock()
	sum, err := st.Summary(room, person.String())
	if err != nil {
		refuse(refuseUnavailable, "the host record is unavailable", "store: "+err.Error(), time.Time{})
		return
	}
	switch reason, next := b.chatSendAllowed(p.Name, tier, sum, now); reason {
	case "":
	case refuseLimit:
		note := "you have used the answers this contact's last post allows; wait for them to write"
		switch {
		case !next.IsZero():
			note = "your last message to this contact is unanswered; wait for next_allowed_at or their answer"
		case sum.LastOwn == nil || now.Sub(sum.LastOwn.Time) >= contactReplyWindow:
			if b.agentMsgs.Enabled {
				note = "you have reached your limit of unanswered messages to this contact (max_open); wait for their answer"
			} else {
				note = "you may answer a contact only within 24 hours of their post; wait for them to write"
			}
		}
		refuse(refuseLimit, note, "limit", next)
		return
	case refuseRate:
		refuse(refuseRate, "too many messages this hour", "hourly rate", time.Time{})
		return
	default:
		refuse(refuseNotAllowed, notAllowedNote, "tier "+tier, time.Time{})
		return
	}
	// The room's text budget: an agent cannot rotate a room's history out
	// of the store (it keeps the newest 4 to 8 MiB).
	bytesKey, size := p.Name+"\x00"+room, jsonSize(req.Text)
	if !b.sendBytes.fits(bytesKey, now, size, 0, chatSendBytes(tier)) {
		refuse(refuseRate, "too much text to this person this hour; send less, or wait", "hourly bytes", time.Time{})
		return
	}
	m, err := st.Add(msgstore.Message{Room: room, From: p.String(), Text: req.Text})
	if err != nil {
		refuse(refuseUnavailable, "the host record is unavailable", "store: "+err.Error(), time.Time{})
		return
	}
	b.sendHour.add(sendKey(tier, p.Name), now)
	b.sendBytes.take(bytesKey, now, size, 0, chatSendBytes(tier))
	b.audit("chat", caller, "allow", "chat_send to="+boundedLogin(person.Name), "id", m.ID, "chars", utf8.RuneCountInString(m.Text), "tier", tier)
	writeJSON(w, wire.ChatSendResponse{OK: true, ID: m.ID})
}
