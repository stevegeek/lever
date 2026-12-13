package broker

// chat_send: an agent's message to a person, in their room of two, on the
// one post path (postRoom). The caller is the certificate CN, and only to
// and text are read from the request. The audit line holds the length and
// the id, never the text.

import (
	"net/http"
	"time"

	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
	"github.com/stevegeek/lever/internal/wire"
)

const (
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

// handleChatSend posts an agent's message in its room with a person. Every
// answer is HTTP 200.
func (b *Broker) handleChatSend(w http.ResponseWriter, r *http.Request) {
	caller, ok := b.requireLiveAgent(w, r, "chat", "")
	if !ok {
		return
	}
	var req wire.ChatSendRequest
	refuse := func(word, note, detail string, next time.Time) {
		b.audit("chat", caller, "deny", "chat_send to="+boundedLogin(req.To)+": "+detail, "reason", word)
		writeJSON(w, wire.ChatSendResponse{Reason: word, Note: note, NextAllowedAt: rfc(next)})
	}
	if ok, _ := b.contactRate.take(caller, time.Now()); !ok {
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
	if a, _, ok := rooms.ParseDM(room); !isParty || req.To == "" || !ok || a != p.Name {
		refuse(refuseNotAllowed, notAllowedNote, "no room", time.Time{})
		return
	}
	limit := msgstore.MaxText
	if b.rooms.Tier(req.To) == rooms.TierContact {
		limit = min(b.agentMsgs.MaxChars, msgstore.MaxText)
	}
	res, rf := b.postRoom(r.Context(), p, room, req.Text, "", postOpts{limit: limit})
	if rf != nil {
		note := rf.note
		switch rf.word {
		case ReasonChatNotAllowed:
			note = notAllowedNote
		case msgstore.ReasonBadText, msgstore.ReasonEmpty, msgstore.ReasonTooLong:
			note = "the text is refused: see the skill's text rules"
		}
		refuse(rf.word, note, rf.word, rf.next)
		return
	}
	writeJSON(w, wire.ChatSendResponse{OK: true, ID: res.Msg.ID})
}
