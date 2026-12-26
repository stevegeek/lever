package broker

// The line that tells an agent a room has messages it was not sent: a
// message addressed to others reaches only them, so an agent named later
// may answer without what was said before. The line stands above the next
// message lever delivers to it there.
//
// Nothing is kept for this. The count runs back from the message being
// delivered to the last one this agent was sent, or read with chat_history,
// so a gap is told of once: the next delivery's count ends at this one. It
// counts only what chat_history would show the agent. The rows' states and
// the read mark are the chat server's word: a server that lies about them
// changes a number, and nothing else.

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
)

const (
	// missedLook is how many messages before the one delivered are looked
	// at: one page of the server (chatserver.MaxPage).
	missedLook = 50
	// missedWait bounds the look: a slow chat server costs the line, never
	// the delivery.
	missedWait = 2 * time.Second

	// missedLinePrefix starts the line; webText drops it from a web post's
	// verified text.
	missedLinePrefix = "[lever: you were not sent "
)

// missedLines is missedLine, for a post about to be stored in room, of each
// agent of to that phases says runs: one that does not gets the line when
// its queue is delivered. A message another sender stores between this look
// and the post is not counted.
func (b *Broker) missedLines(room string, to []rooms.Party, phases map[string]string) map[string]string {
	ctx, cancel := context.WithTimeout(b.background(), missedWait)
	defer cancel()
	out := map[string]string{}
	for _, p := range to {
		if ph := phases[p.Name]; ph == agentrt.PhaseRunning || ph == phaseUnknown {
			out[p.Name] = b.missedLine(ctx, room, p, "")
		}
	}
	return out
}

// missedLine is lever's line, with its newline, on the message msgID that
// is about to be delivered to the agent to in room ("": one not stored
// yet); "" when the agent missed nothing there, or that is not known.
func (b *Broker) missedLine(ctx context.Context, room string, to rooms.Party, msgID string) string {
	ctx, cancel := context.WithTimeout(ctx, missedWait)
	defer cancel()
	n, more := b.missed(ctx, room, to, msgID)
	if n == 0 {
		return ""
	}
	count := fmt.Sprint(n)
	if more {
		count = "at least " + count
	}
	noun := "messages"
	if n == 1 {
		noun = "message"
	}
	return missedLinePrefix + count + " earlier " + noun + " in this room; chat_history shows what was said]\n"
}

// missed counts the messages of room before msgID that to was not sent and
// has not read. more is true when the look ended before the last one it was
// sent.
func (b *Broker) missed(ctx context.Context, room string, to rooms.Party, msgID string) (n int, more bool) {
	pg, err := b.readRoomPage(ctx, to, room, 0, missedLook+1)
	if err != nil {
		return 0, false
	}
	i := len(pg.msgs) // the message being delivered
	if msgID != "" {
		for i--; i >= 0 && pg.msgs[i].ID != msgID; {
			i-- // a later message, with a delivery of its own
		}
	}
	if i <= 0 {
		return 0, false
	}
	bound, fenced := b.readBound(to.Name, room), b.contactFenced(to.Name)
	var ids []string // newest first
	more = pg.more && !pg.cut
	for i--; i >= 0; i-- {
		m := pg.msgs[i]
		if !m.Time.After(bound) || b.sentTo(m, to) {
			more = false
			break
		}
		if m.Kind == msgstore.KindMsg && m.From != to.String() && agentReadable(m, bound, fenced) {
			ids = append(ids, m.ID)
		}
	}
	if len(ids) == 0 {
		return 0, false
	}
	// Only now the read mark, which costs a second call.
	sums, err := b.chat.Summary(ctx, b.fullParty(to), []string{b.roomID(room)})
	if err != nil {
		return 0, false
	}
	if read := sums[b.roomID(room)].Read; read != "" {
		for j := len(pg.msgs) - 1; j >= 0; j-- {
			if pg.msgs[j].ID != read {
				continue
			}
			// Read up to here: what is older is not missed.
			unread := map[string]bool{}
			for _, m := range pg.msgs[j+1:] {
				unread[m.ID] = true
			}
			n := 0
			for _, id := range ids {
				if unread[id] {
					n++
				}
			}
			return n, false
		}
	}
	return len(ids), more
}

// sentTo reports whether m was sent to the agent to, or is on its way to
// it. A row of another instance is in an agent's read only when it was
// delivered to that agent (deliveredForeign).
func (b *Broker) sentTo(m msgstore.Message, to rooms.Party) bool {
	if _, _, foreign := b.foreignName(m.From); foreign {
		return true
	}
	switch m.States[to.String()] {
	case msgstore.StateDelivered, msgstore.StatePending, msgstore.StateQueued:
		return true
	}
	return false
}

// cutLeverLine is text without its first line when that is a line of
// lever's that starts with prefix.
func cutLeverLine(text, prefix string) string {
	if line, rest, ok := strings.Cut(text, "\n"); ok && strings.HasPrefix(line, prefix) && strings.HasSuffix(line, "]") {
		return rest
	}
	return text
}
