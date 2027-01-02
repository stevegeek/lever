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
	"slices"
	"strings"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/msgstore"
	"github.com/stevegeek/lever/v2/internal/rooms"
)

const (
	// missedLook is how many messages before the one delivered are looked
	// at.
	missedLook = 50
	// feedReadWithin is how old a row of another instance is when the feed,
	// which reads every room each few seconds, has surely read it.
	feedReadWithin = 30 * time.Second
	// missedWait bounds the look: a slow chat server costs the line, never
	// the delivery.
	missedWait = 2 * time.Second

	// missedLinePrefix starts the line; webText drops it from a web post's
	// verified text.
	missedLinePrefix = "[lever: you were not sent "
)

// missedLines is missedLine, for a post about to be stored in room, of each
// agent of to that phases says runs: one that does not gets the line when
// its queue is delivered. The look comes before the room's lock, so posts at
// the same moment are not seen by each other's: two to one agent may both
// tell of one gap, and a message to others that is stored in between is not
// told of.
func (b *Broker) missedLines(room string, to []rooms.Party, phases map[string]string) map[string]string {
	ctx, cancel := context.WithTimeout(b.background(), missedWait)
	defer cancel()
	out := map[string]string{}
	for _, p := range to {
		if ph := phases[p.Name]; ph == agentrt.PhaseRunning || ph == phaseUnknown {
			out[p.Name] = b.missedLine(ctx, room, p, 0)
		}
	}
	return out
}

// missedLine is lever's line, with its newline, on the message numbered
// before that is about to be delivered to the agent to in room (0: one not
// stored yet); "" when the agent missed nothing there, or that is not known.
func (b *Broker) missedLine(ctx context.Context, room string, to rooms.Party, before uint64) string {
	ctx, cancel := context.WithTimeout(ctx, missedWait)
	defer cancel()
	n, more := b.missed(ctx, room, to, before)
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

// missed counts the messages of room numbered under before (0: all of
// them) that to was not sent and has not read. more is true when the look
// ended before the last one it was sent.
func (b *Broker) missed(ctx context.Context, room string, to rooms.Party, before uint64) (n int, more bool) {
	pg, err := b.readRoomPage(ctx, to, room, before, missedLook)
	if err != nil {
		return 0, false
	}
	bound, fenced := b.readBound(to.Name, room), b.contactFenced(to.Name)
	var at []int // the missed ones' places in the page
	more = pg.more && !pg.cut
	for i := len(pg.msgs) - 1; i >= 0; i-- {
		m := pg.msgs[i]
		if !m.Time.After(bound) {
			if _, _, foreign := b.foreignName(m.From); foreign {
				continue // its time is its sender's word: it ends nothing
			}
			more = false
			break
		}
		if b.sentTo(m, to) {
			more = false
			break
		}
		if m.Kind == msgstore.KindMsg && m.From != to.String() && agentReadable(m, bound, fenced) {
			at = append(at, i)
		}
	}
	if len(at) == 0 {
		return 0, false
	}
	// Only now the read mark, which costs a second call.
	id := b.roomID(room)
	sums, err := b.chat.Summary(ctx, b.fullParty(to), []string{id})
	if err != nil {
		return 0, false
	}
	read := -1
	if mark := sums[id].Read; mark != "" {
		read = slices.IndexFunc(pg.msgs, func(m msgstore.Message) bool { return m.ID == mark })
	}
	for _, i := range at {
		if i > read {
			n++
		}
	}
	return n, more && read < 0
}

// sentTo reports whether m was sent to the agent to, or is on its way to
// it: not a post whose store failed here, which nothing delivers though the
// server may hold it as pending. A row of another instance was sent to it
// unless it is marked tierNotSent.
func (b *Broker) sentTo(m msgstore.Message, to rooms.Party) bool {
	if _, _, foreign := b.foreignName(m.From); foreign && m.Tier != tierNotSent {
		return true
	}
	if b.lostPosts.has(m.ID) {
		return false
	}
	if m.Tier == tierNotSent && m.States[to.String()] == msgstore.StatePending {
		// The feed writes no state for some rows it drops (over a rate):
		// pending is on its way only while it waits, or is too new for the
		// feed to have read it.
		return b.shared.holds(to.Name, m.ID) || b.now().Sub(m.Time) < feedReadWithin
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
