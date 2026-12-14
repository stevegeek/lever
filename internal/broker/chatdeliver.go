package broker

import (
	"errors"
	"slices"
	"strings"
	"sync"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
	"github.com/stevegeek/lever/internal/sentledger"
)

// The in-memory delivery queue: room posts for agents that run. Each
// agent's queue holds at most webQueueCap posts, shared out so no flood
// takes the operators' or the manager's slots (plan 3.6): operators
// together webQueueOperators, the manager webQueueManager, contacts
// together webQueueContacts and one contact webQueueOneContact, the other
// agents together webQueueAgents and one agent webQueueOneAgent. The shares
// sum to the cap. A post past a share fails for that recipient only. The
// manager's share mirrors the disk queue's manager pool: workers cannot
// fill a recipient's queue against the manager.
const (
	webQueueCap        = 80
	webQueueOperators  = 32
	webQueueManager    = 16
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
	// notice gathers the post's failures for one notice to an agent
	// sender; nil for a person's post.
	notice *postNotice
}

// postNotice is one post's failures in the in-memory queue, told to its
// agent sender in one queue notice naming every recipient it failed for
// (plan 3.6), once the last of its deliveries ends. left counts the
// deliveries still under way, and one hold postRoom keeps until it has
// queued them all.
type postNotice struct {
	mu     sync.Mutex
	left   int
	failed []string // "slug (why)"
	sender string   // the sender's CN
	gen    string   // the sender's generation when it posted
	msgID  string
}

// hold counts one more delivery under way.
func (n *postNotice) hold() {
	n.mu.Lock()
	n.left++
	n.mu.Unlock()
}

// done ends one delivery: failed with why, or delivered when why is "".
// The last one sends the notice, when anything failed.
func (b *Broker) noticeDone(n *postNotice, slug, why string) {
	if n == nil {
		return
	}
	n.mu.Lock()
	if why != "" {
		n.failed = append(n.failed, slug+" ("+why+")")
	}
	n.left--
	last := n.left == 0
	failed := slices.Clone(n.failed)
	n.mu.Unlock()
	if last && len(failed) > 0 {
		b.queueNotice(n.sender, n.gen, "Your message "+n.msgID+" was not delivered to "+strings.Join(failed, ", ")+".")
	}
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

// shareClass is the share a sender's posts count against; manager is the
// manager's slug.
func shareClass(p roomPost, manager string) (class string, all, one int) {
	switch {
	case p.sender.Kind == rooms.KindAgent && p.sender.Name == manager:
		return "manager", webQueueManager, webQueueManager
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
	manager := ""
	if q.b != nil {
		manager = q.b.managerSlug
	}
	class, all, one := shareClass(d.p, manager)
	inClass, own := 0, 0
	for _, x := range list {
		if c, _, _ := shareClass(x.p, manager); c == class {
			inClass++
		}
		if x.p.sender == d.p.sender {
			own++
		}
	}
	switch {
	case class == "manager" && inClass >= all:
		return "the manager's share of the agent's delivery queue is full"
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
// in the pane lock, just before the paste.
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
		// While a web session holds the agent's keyboard the post waits
		// (plan 3.6); the checks below run after it.
		if !b.waitKeyboard(slug) {
			// The broker is stopping: the post is not sent.
			return
		}
		// stillDeliverable runs again once the pane lock is held: a member
		// can be removed while the post waits for a typed write.
		err := b.finishSend(b.background(), d.e, func() string { return b.stillDeliverable(d) },
			agentrt.MsgOpts{To: "agent:" + slug, Interrupt: d.p.interrupt, Project: b.instanceProject})
		if errors.Is(err, errPaneWait) {
			// The broker stopped while the post waited for the pane: not sent.
			return
		}
		var refused refusedAtPaste
		if errors.As(err, &refused) {
			b.endState(d.p, to, msgstore.StateFailed, refused.why)
			b.noticeDone(d.notice, slug, refused.why)
			continue
		}
		if errors.Is(err, agentrt.ErrMessageHeld) && d.p.tier == rooms.TierContact {
			// The hub would deliver it later, into a session nobody checked
			// (contactSession): for a contact's post that is a failure.
			b.audit("chat", d.cn, "deny", "deliver "+d.p.msg.ID+": a contact's post held by the hub counts as failed", "delivery", msgstore.StateFailed)
			b.setState(d.p.msg.Room, d.p.msg.ID, d.p.sender, to, msgstore.StateFailed)
			continue
		}
		if err != nil && !errors.Is(err, agentrt.ErrMessageHeld) {
			// The runtime's text can echo argv; audit redacts it.
			b.audit("chat", d.cn, "error", "deliver "+d.p.msg.ID+": "+err.Error(), "delivery", msgstore.StateFailed)
			b.setState(d.p.msg.Room, d.p.msg.ID, d.p.sender, to, msgstore.StateFailed)
			b.noticeDone(d.notice, slug, "the send failed")
			continue
		}
		b.audit("chat", d.cn, "allow", "deliver "+d.p.msg.ID)
		b.setState(d.p.msg.Room, d.p.msg.ID, d.p.sender, to, msgstore.StateDelivered)
		b.noticeDone(d.notice, slug, "")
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

// waitKeyboard waits while a web terminal session holds slug's keyboard;
// false when the broker stopped meanwhile. A hold ends after 10 minutes with
// no key, and after 60 in any case (terminal.go).
func (b *Broker) waitKeyboard(slug string) bool {
	for free := b.keyboardFree(slug); free != nil; free = b.keyboardFree(slug) {
		select {
		case <-free:
		case <-b.background().Done():
			return false
		}
	}
	return b.background().Err() == nil
}
