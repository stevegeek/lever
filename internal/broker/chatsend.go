package broker

// chat_send: an agent's message in one of its rooms, on the one post path
// (postRoom). The caller is the certificate CN, and only the room, the text
// and the paths of files are read from the request. The audit line holds the length and the id, never
// the text.

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/stevegeek/lever/v2/internal/msgstore"
	"github.com/stevegeek/lever/v2/internal/wire"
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

// handleChatSend posts an agent's message in one of its rooms. Every
// answer is HTTP 200; a stored post lists each recipient agent by its state.
func (b *Broker) handleChatSend(w http.ResponseWriter, r *http.Request) {
	caller, ok := b.requireLiveAgent(w, r, "chat", "")
	if !ok {
		return
	}
	var req wire.ChatSendRequest
	refuse := func(word, note, detail string, next time.Time, handles []string) {
		b.audit("chat", caller, "deny", "chat_send: "+detail, "reason", word)
		writeJSON(w, wire.ChatSendResponse{Reason: word, Note: note, NextAllowedAt: rfc(next), Handles: handles})
	}
	if ok, _ := b.contactRate.take(caller, time.Now()); !ok {
		refuse(refuseRate, "too many calls this minute", "call rate", time.Time{}, nil)
		return
	}
	if err := decodeBody(w, r, chatSendBodyLimit, &req); err != nil {
		refuse(refuseBadText, "the request was not valid JSON", "bad body", time.Time{}, nil)
		return
	}
	if b.chatOn() != nil {
		refuse(refuseUnavailable, "chat is unavailable", "chat is off", time.Time{}, nil)
		return
	}
	// The room is resolved among the caller's own rooms, and only the table
	// decides.
	p, isParty := b.party(caller)
	room, ok := b.agentRoom(p, req.Room)
	if !isParty || !ok {
		refuse(refuseNotAllowed, roomNotYoursNote, "no room", time.Time{}, nil)
		return
	}
	limit := msgstore.MaxText
	if b.roomq().HoldsContact(room) {
		limit = min(b.agentMsgs.MaxChars, msgstore.MaxText)
	}
	opts, text := postOpts{limit: limit}, req.Text
	if req.ReplyTo != "" {
		to, name, note, word := b.replyTo(caller, room, req.ReplyTo)
		if word != "" {
			refuse(word, note, "reply_to: "+note, time.Time{}, nil)
			return
		}
		opts.reply = to
		if name {
			text = b.replyText(room, p, *to, text, limit)
		}
	}
	outside := false
	if len(req.Files) > 0 {
		var rf *refusal
		over := refuseChat(http.StatusTooManyRequests, refuseFileQuota, fileQuotaNote)
		if !b.sendLeft(p) {
			rf = over // nothing is copied for one with nothing left
		} else if opts.files, outside, rf = b.agentFiles(p.Name, req.Files); rf == nil {
			defer closeFiles(opts.files)
			if !b.fileSends.take(p.String(), b.now(), newBytes(opts.files), 0, fileSendBytesPerDay) {
				rf = over
			}
		}
		if rf != nil {
			refuse(rf.word, rf.note, "files: "+rf.word, time.Time{}, nil)
			return
		}
	}
	res, rf := b.postRoom(r.Context(), p, room, text, "", opts)
	if rf != nil {
		note := rf.note
		switch rf.word {
		case ReasonChatNotAllowed:
			note = roomNotYoursNote
		case msgstore.ReasonBadText, msgstore.ReasonEmpty, msgstore.ReasonTooLong:
			note = "the text is refused: see the skill's text rules"
		}
		refuse(rf.word, note, rf.word+" in "+keyKind(room)+" room", rf.next, rf.handles)
		return
	}
	out := sendAnswer(res)
	// A party of another instance has no state here, and a plain name may
	// have named one: the note says so.
	if away := b.foreignTo(res.Msg); len(away) > 0 {
		out.Note = "addressed to " + strings.Join(away, ", ") + ", of another instance"
	}
	if n := len(req.Files) - len(res.Msg.Files); n > 0 {
		out.Note = strings.TrimPrefix(fmt.Sprintf("%s; %d of the files left out: the same content as another", out.Note, n), "; ")
	}
	if outside {
		out.Note = strings.TrimPrefix(out.Note+"; "+outsideNote, "; ")
	}
	writeJSON(w, out)
}

// sendAnswer is a stored post as chat_send answers it: each recipient agent
// in the list of its state at the answer.
func sendAnswer(res postResult) wire.ChatSendResponse {
	out := wire.ChatSendResponse{OK: true, ID: res.Msg.ID, Unresolved: res.Unresolved}
	for slug, st := range res.States {
		switch st {
		case msgstore.StatePending, msgstore.StateDelivered:
			out.DeliveredTo = append(out.DeliveredTo, slug)
		case msgstore.StateQueued:
			out.QueuedFor = append(out.QueuedFor, slug)
		case msgstore.StateSkipped:
			out.SkippedFor = append(out.SkippedFor, slug)
		default:
			out.FailedFor = append(out.FailedFor, slug)
		}
	}
	for _, l := range [][]string{out.DeliveredTo, out.QueuedFor, out.SkippedFor, out.FailedFor} {
		slices.Sort(l)
	}
	return out
}
