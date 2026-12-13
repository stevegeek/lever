package broker

import (
	"errors"
	"sync"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
	"github.com/stevegeek/lever/internal/sentledger"
)

// The in-memory delivery queue: room posts for agents that run. Each
// agent's queue holds at most webQueueCap posts, shared out so no flood
// takes the operators' slots (plan 3.6): operators together webQueueOperators,
// contacts together webQueueContacts and one contact webQueueOneContact,
// agents together webQueueAgents and one agent webQueueOneAgent. A post past
// a share fails for that recipient only.
const (
	webQueueCap        = 64
	webQueueOperators  = 32
	webQueueContacts   = 16
	webQueueOneContact = 8
	webQueueAgents     = 16
	webQueueOneAgent   = 8
)

// webDelivery is one stored, recorded post waiting to go to one agent.
type webDelivery struct {
	p    roomPost
	e    sentledger.Sent
	slug string
	cn   string
	gen  string // the recipient's generation when queued (queueGeneration)
	// senderGen is an agent sender's generation when it posted.
	senderGen string
}

// webQueues delivers posts after the post has answered: one queue and at
// most one draining goroutine per agent, so an agent gets its posts in the
// order they were stored and a slow send to one agent holds up no other.
// Delivery runs under the broker's background context, never a request's.
//
// The queues are in memory. A broker that stops with posts queued leaves
// them pending on the chat server, and the next broker marks them failed
// (sweepOldPending); the sent ledger already holds their records.
type webQueues struct {
	mu       sync.Mutex
	pending  map[string][]webDelivery // agent slug -> posts in store order
	inflight map[string]webDelivery   // agent slug -> the post being delivered now
	draining map[string]bool
	jobs     sync.WaitGroup // the drainers running, for tests
	b        *Broker
}

// shareClass is the share a sender's posts count against.
func shareClass(p roomPost) (class string, all, one int) {
	switch {
	case p.sender.Kind == rooms.KindAgent:
		return "agent", webQueueAgents, webQueueOneAgent
	case p.tier == rooms.TierOperator:
		return "operator", webQueueOperators, webQueueOperators
	}
	return "contact", webQueueContacts, webQueueOneContact
}

// fullLocked says why slug's queue takes no post from d's sender, or "".
// Caller holds q.mu.
func (q *webQueues) fullLocked(d webDelivery) string {
	list := q.pending[d.slug]
	if f, ok := q.inflight[d.slug]; ok {
		list = append(list[:len(list):len(list)], f) // it still holds its place
	}
	if len(list) >= webQueueCap {
		return "the agent's delivery queue is full"
	}
	class, all, one := shareClass(d.p)
	inClass, own := 0, 0
	for _, x := range list {
		if c, _, _ := shareClass(x.p); c == class {
			inClass++
		}
		if x.p.sender == d.p.sender {
			own++
		}
	}
	switch {
	case inClass >= all:
		return "the " + class + "s' share of the agent's delivery queue is full"
	case own >= one:
		return "the sender's share of the agent's delivery queue is full"
	}
	return ""
}

// add queues d and starts its agent's drainer; it says why not when a share
// is full.
func (q *webQueues) add(d webDelivery) string {
	q.mu.Lock()
	if q.pending == nil {
		q.pending, q.inflight, q.draining = map[string][]webDelivery{}, map[string]webDelivery{}, map[string]bool{}
	}
	if why := q.fullLocked(d); why != "" {
		q.mu.Unlock()
		return why
	}
	q.pending[d.slug] = append(q.pending[d.slug], d)
	start := !q.draining[d.slug]
	q.draining[d.slug] = true
	if start {
		q.jobs.Add(1)
	}
	q.mu.Unlock()
	if start {
		go q.b.drainWeb(d.slug)
	}
	return ""
}

// drainWeb delivers slug's queue in order until it is empty. It is the
// room delivery queue on the reviewed list of senders
// (TestSendersAreOnlyTheListedOnes): every post it sends passed postRoom
// (the rooms table) when it was stored, and passes stillDeliverable again
// just before the paste.
func (b *Broker) drainWeb(slug string) {
	q := &b.webQueue
	defer q.jobs.Done()
	for {
		q.mu.Lock()
		delete(q.inflight, slug)
		list := q.pending[slug]
		if len(list) == 0 {
			delete(q.pending, slug)
			delete(q.draining, slug)
			q.mu.Unlock()
			return
		}
		d := list[0]
		q.pending[slug] = list[1:]
		q.inflight[slug] = d
		q.mu.Unlock()
		to := rooms.Agent(slug)
		if why := b.stillDeliverable(d); why != "" {
			b.endState(d.p, to, msgstore.StateFailed, why)
			b.noticeFailed(d, why)
			continue
		}
		err := b.finishSend(b.background(), d.e, agentrt.MsgOpts{To: "agent:" + slug, Interrupt: d.p.interrupt, Project: b.instanceProject})
		if err != nil && !errors.Is(err, agentrt.ErrMessageHeld) {
			// The runtime's text can echo argv; audit redacts it.
			b.audit("chat", d.cn, "error", "deliver "+d.p.msg.ID+": "+err.Error(), "delivery", msgstore.StateFailed)
			b.setState(d.p.msg.Room, d.p.msg.ID, to, msgstore.StateFailed)
			b.noticeFailed(d, "the send failed")
			continue
		}
		b.audit("chat", d.cn, "allow", "deliver "+d.p.msg.ID)
		b.setState(d.p.msg.Room, d.p.msg.ID, to, msgstore.StateDelivered)
	}
}

// stillDeliverable is "" when d may still be pasted, else why not: the
// recipient is the same identity as when it was queued, an agent sender is
// not revoked and is the same identity, and the sender and the recipient
// are both still members of the post's room (a member can be removed while
// a post waits).
func (b *Broker) stillDeliverable(d webDelivery) string {
	cn, slug, _, ok := b.identity(d.slug)
	if !ok || cn != d.cn || slug != d.slug || b.queueGeneration(cn, slug) != d.gen {
		return "the recipient is no longer the agent it was queued for"
	}
	if d.p.sender.Kind == rooms.KindAgent {
		scn := b.senderCN(d.p.sender)
		if b.isRevoked(scn) || b.senderGeneration(scn) != d.senderGen {
			return "its sender is revoked, or no longer the agent that sent it"
		}
	}
	if !b.rooms.May(d.p.sender, rooms.Post, d.p.key) || !b.rooms.May(rooms.Agent(slug), rooms.Post, d.p.key) {
		return "the sender or the recipient is no longer a member of the room"
	}
	if d.p.sender.Kind == rooms.KindUser && b.rooms.Tier(d.p.sender.Name) != d.p.tier {
		return "the sender's tier changed"
	}
	if d.p.tier == rooms.TierContact {
		// The session may have changed while the post waited.
		if b.contactSession == nil || b.contactSession(slug) != nil {
			return "the agent's session is not fresh"
		}
	}
	return ""
}

// noticeFailed tells an agent sender that its post did not reach one
// recipient (the queue notice); a person sees the state on the page.
func (b *Broker) noticeFailed(d webDelivery, why string) {
	if d.p.sender.Kind != rooms.KindAgent {
		return
	}
	b.queueNotice(b.senderCN(d.p.sender), d.senderGen, "Your message "+d.p.msg.ID+" was not delivered to "+d.slug+": "+why+".")
}
