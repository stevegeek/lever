package broker

// Rows of rooms with other instances that a running agent could not take
// yet: its container was slow to answer, its claude had not reported ready, or a
// web terminal held its keyboard. Nothing was pasted, so each waits here and
// is tried again, in order, until it is delivered or has waited
// heldRowFor. Its state on the chat server stays pending meanwhile.
//
// The rows are in memory only. A broker that starts again reads back the
// rooms (firstLookAt) and finds them still pending; one counted as an
// operator's is then marked failed, since the operator record cannot tell
// it from one that was delivered.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/msgstore"
	"github.com/stevegeek/lever/v2/internal/rooms"
	"github.com/stevegeek/lever/v2/internal/sentledger"
)

const (
	// heldRowFor is how long a row waits before it is given up.
	heldRowFor = 10 * time.Minute
	// heldRowsMax bounds the rows that wait for one agent; one past it is
	// given up at once.
	heldRowsMax = 256
)

// foreignRow is one checked row of another instance for one agent here.
type foreignRow struct {
	fr   feedRoom
	inst string
	from ids.Party
	// operator: the sender counts as this instance's operator. queues: the
	// row may wait in the agent's message queue (deliverRemoteOperator).
	operator, queues bool
	m                msgstore.Message
	to               rooms.Party
	files            []sentledger.PostFile // once they are fetched
	since            time.Time             // when it was first held
	gen              string                // the agent's life it is for (queueGeneration)
}

// notTaken reports whether err is a delivery the agent did not take, with
// nothing pasted: it may be made again.
func notTaken(err error) bool {
	return errors.Is(err, agentrt.ErrNotReady) || errors.Is(err, agentrt.ErrNotDelivered) || errors.Is(err, errPaneWait)
}

// deliverOrHold delivers r, or holds it: behind the rows that already wait
// for its agent, or because the agent cannot take it now.
func (b *Broker) deliverOrHold(ctx context.Context, r *foreignRow) {
	f := &b.shared
	r.since, r.gen = b.now(), b.generationOf(r.to)
	f.mu.Lock()
	behind := len(f.held[r.to.Name]) > 0
	if behind {
		behind = f.holdLocked(r)
		f.mu.Unlock()
		if !behind {
			b.giveUp(r, "too many messages wait for the agent")
		}
		return
	}
	f.mu.Unlock()
	if !b.deliverRow(ctx, r) {
		return
	}
	f.mu.Lock()
	ok := f.holdLocked(r)
	f.mu.Unlock()
	if !ok {
		b.giveUp(r, "too many messages wait for the agent")
	}
}

// holdLocked adds r to the rows that wait for its agent, unless they are at
// their bound. The caller holds f.mu.
func (f *sharedFeed) holdLocked(r *foreignRow) bool {
	if len(f.held[r.to.Name]) >= heldRowsMax {
		return false
	}
	if f.held == nil {
		f.held = map[string][]*foreignRow{}
	}
	f.held[r.to.Name] = append(f.held[r.to.Name], r)
	return true
}

// deliverRow makes one try at r; true is deliverForeign's.
func (b *Broker) deliverRow(ctx context.Context, r *foreignRow) (again bool) {
	if r.queues {
		return b.deliverRemoteOperator(ctx, r)
	}
	return b.deliverForeign(ctx, r, nil)
}

// retryHeld tries the held rows of each agent that could not take one
// sharedNotReadyFor ago or longer, beside the feed.
func (b *Broker) retryHeld() {
	f := &b.shared
	now := b.now()
	f.mu.Lock()
	defer f.mu.Unlock()
	for agent := range f.held {
		if f.retrying[agent] || now.Sub(f.notReady[agent]) < sharedNotReadyFor {
			continue
		}
		if f.retrying == nil {
			f.retrying = map[string]bool{}
		}
		f.retrying[agent] = true
		b.webQueue.jobs.Add(1)
		go func() {
			defer b.webQueue.jobs.Done()
			b.retryAgent(b.background(), agent)
		}()
	}
}

// retryAgent tries agent's held rows in order, until one has to wait on. A
// row leaves the list only once it is dealt with, so a new one stays behind
// it.
func (b *Broker) retryAgent(ctx context.Context, agent string) {
	f := &b.shared
	for {
		f.mu.Lock()
		if len(f.held[agent]) == 0 || ctx.Err() != nil {
			if len(f.held[agent]) == 0 {
				delete(f.held, agent)
			}
			delete(f.retrying, agent)
			f.mu.Unlock()
			return
		}
		r := f.held[agent][0]
		f.mu.Unlock()

		again := false
		if why := b.heldRefused(r); why != "" {
			b.feedAudit(r.fr.id, why, "shared room "+b.roomName(r.fr.key)+": a row that waited for "+agent+" not delivered: "+why, "delivery", msgstore.StateFailed)
			b.setState(r.fr.id, r.m.ID, rooms.Party{}, r.to, msgstore.StateFailed)
		} else if b.now().Sub(r.since) >= heldRowFor {
			b.giveUp(r, "the agent could not take it for "+heldRowFor.String())
		} else {
			again = b.deliverRow(ctx, r)
		}

		f.mu.Lock()
		if again {
			delete(f.retrying, agent)
			f.mu.Unlock()
			return
		}
		f.held[agent] = f.held[agent][1:]
		f.mu.Unlock()
	}
}

// generationOf is the queueGeneration of the local agent p.
func (b *Broker) generationOf(p rooms.Party) string {
	cn, slug, _, _ := b.identity(p.Name)
	return b.queueGeneration(cn, slug)
}

// heldRefused is why r may no longer be delivered, "" when it may: the
// checks of handleRecordRow that can change while it waits. The ones on the
// recipient's membership and a cleared room run at the paste. A sender that
// no longer counts as the operator is information.
func (b *Broker) heldRefused(r *foreignRow) string {
	rr := b.recRooms
	rec, err := rr.record(r.fr.id)
	if err != nil || rec == nil || rec.Deleted {
		return "the room is gone"
	}
	if v := verifyMessage(rec, rr.trustNow(), r.m, b.now()); !v.shown() || v.Class != identity.ClassCurrent || !v.SpanOpen {
		return "its sender is no longer in the room"
	}
	if !rec.PartyOpen(rr.idParty(r.to)) {
		return "the recipient is no longer a member of the room"
	}
	if b.generationOf(r.to) != r.gen || !r.m.Time.After(b.feedBound(r.fr, rec, r.to)) {
		return "the recipient began anew, or joined the room again, since it was sent"
	}
	if r.operator && !rr.countsAsOperator(rec, r.inst, r.from.Name) {
		r.operator, r.queues = false, false
	}
	return ""
}

// giveUp ends r as failed: its sender sees it, and the agent is told with
// its next message in the room.
func (b *Broker) giveUp(r *foreignRow, why string) {
	f := &b.shared
	f.mu.Lock()
	if f.undelivered == nil {
		f.undelivered = map[[2]string]int{}
	}
	f.undelivered[[2]string{r.to.Name, r.fr.id}]++
	f.mu.Unlock()
	f.drop(r.fr.id, "given up")
	b.audit("chat", "lever", "error", "shared room "+b.roomName(r.fr.key)+": deliver "+r.m.ID+" to "+r.to.Name+": given up: "+why, "delivery", msgstore.StateFailed)
	b.setState(r.fr.id, r.m.ID, rooms.Party{}, r.to, msgstore.StateFailed)
}

// lost is how many rows of room id to agent were given up since it was told.
func (f *sharedFeed) lost(agent, id string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.undelivered[[2]string{agent, id}]
}

// told takes the n rows an agent was just told of off the count. The caller
// holds f.mu.
func (f *sharedFeed) told(agent, id string, n int) {
	if n == 0 {
		return
	}
	k := [2]string{agent, id}
	if f.undelivered[k] -= n; f.undelivered[k] <= 0 {
		delete(f.undelivered, k)
	}
}

// holds is whether the row id waits for agent.
func (f *sharedFeed) holds(agent, id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.ContainsFunc(f.held[agent], func(r *foreignRow) bool { return r.m.ID == id })
}

// undeliveredLine tells an agent of n rows given up, "" for none.
// chat_history does not show them, unless join.read_all is on: then the
// line of missed messages tells of them instead, when there is one.
func undeliveredLine(n int) string {
	switch n {
	case 0:
		return ""
	case 1:
		return "[lever: 1 earlier message to you in this room could not be delivered; ask for it again]\n"
	}
	return fmt.Sprintf("[lever: %d earlier messages to you in this room could not be delivered; ask for them again]\n", n)
}
