package broker

import (
	"strings"
	"sync"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
	"github.com/stevegeek/lever/internal/sentledger"
)

// webQueueCap bounds one agent's queue of web posts waiting for delivery.
// Each holds a body of up to msgstore.MaxText characters. A post past the
// cap is already recorded and stored, so it is marked failed rather than
// held in memory without bound; the page shows it as not delivered.
const webQueueCap = 64

// webDelivery is one recorded, stored post waiting to go to its agent.
type webDelivery struct {
	m    msgstore.Message
	e    sentledger.Sent
	slug string
}

// webQueues delivers web posts after the send route has answered: one queue
// and at most one draining goroutine per agent, so an agent gets its posts
// in the order they were stored, and a slow send to one agent holds up no
// other. Delivery runs under the broker's background context, never the
// request's: a page that gives up cancels nothing (T2030).
//
// The queues are in memory. A broker that stops with posts queued leaves
// them pending in the store, and the page shows them as not delivered; the
// sent ledger already holds their records.
type webQueues struct {
	mu       sync.Mutex
	pending  map[string][]webDelivery // agent slug -> posts in store order
	inflight map[string]webDelivery   // agent slug -> the post being delivered now
	draining map[string]bool
	jobs     sync.WaitGroup // the drainers running, for tests and shutdown
}

// full is fullLocked under the queue's lock: the send route asks it before
// it records a post, so a post past a share is refused, not stored and
// failed.
func (q *webQueues) full(slug, from, tier string) string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.fullLocked(slug, from, tier)
}

// fullLocked says why slug's queue takes no post from the party from of
// tier, or "": the whole queue (webQueueCap), the login's share, or, for a
// contact, the contacts' share. Caller holds q.mu.
func (q *webQueues) fullLocked(slug, from, tier string) string {
	list := q.pending[slug]
	if len(list) >= webQueueCap {
		return "the agent's delivery queue is full"
	}
	own, contacts := 0, 0
	// The post being delivered still holds its place.
	if d, ok := q.inflight[slug]; ok {
		list = append(list[:len(list):len(list)], d)
	}
	for _, d := range list {
		if d.m.From == from {
			own++
		}
		if d.m.Tier != rooms.TierOperator {
			contacts++
		}
	}
	share := webQueueOperatorShare
	if tier != rooms.TierOperator {
		share = webQueueContactShare
		if contacts >= webQueueContactsShare {
			return "the contacts' share of the agent's delivery queue is full"
		}
	}
	if own >= share {
		return "the login's share of the agent's delivery queue is full"
	}
	return ""
}

// deliverWeb queues a stored post for delivery and returns at once.
func (b *Broker) deliverWeb(m msgstore.Message, e sentledger.Sent, slug string) {
	q := &b.webQueue
	q.mu.Lock()
	if q.pending == nil {
		q.pending, q.inflight, q.draining = map[string][]webDelivery{}, map[string]webDelivery{}, map[string]bool{}
	}
	if why := q.fullLocked(slug, m.From, m.Tier); why != "" {
		q.mu.Unlock()
		b.audit("chat", e.Recipient, "error", "deliver "+m.ID+": "+why)
		b.setWebDelivery(m, msgstore.DeliveryFailed)
		return
	}
	q.pending[slug] = append(q.pending[slug], webDelivery{m: m, e: e, slug: slug})
	start := !q.draining[slug]
	q.draining[slug] = true
	if start {
		q.jobs.Add(1)
	}
	q.mu.Unlock()
	if start {
		go b.drainWeb(slug)
	}
}

// drainWeb delivers slug's queue in order until it is empty. It is the web
// delivery queue on the reviewed list of senders (TestSendersAreOnlyTheListedOnes):
// every post it sends passed chatRoom (the rooms table) when it was stored.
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
		// The room was allowed when the post was stored; ask again just
		// before the paste, since a room can close (a sealed or removed
		// agent) and a login's tier can change while the post waits.
		if why := b.webStillAllowed(d); why != "" {
			b.audit("chat", d.e.Recipient, "deny", "deliver "+d.m.ID+": "+why, "delivery", msgstore.DeliveryFailed)
			b.setWebDelivery(d.m, msgstore.DeliveryFailed)
			continue
		}
		err := b.finishSend(b.background(), d.e, agentrt.MsgOpts{To: "agent:" + d.slug, Project: b.instanceProject})
		state := deliveryState(err)
		if err != nil {
			// The scion error text can echo argv; audit redacts it.
			b.audit("chat", d.e.Recipient, "error", "deliver "+d.m.ID+": "+err.Error(), "delivery", state)
		} else {
			b.audit("chat", d.e.Recipient, "allow", "deliver "+d.m.ID)
		}
		b.setWebDelivery(d.m, state)
	}
}

// webStillAllowed is "" when the post's login may still post in its room
// with d.slug at the tier it posted at, else why not.
func (b *Broker) webStillAllowed(d webDelivery) string {
	login, ok := strings.CutPrefix(d.m.From, "user:")
	if !ok {
		return "not a person's post"
	}
	room, _, _, ok := b.chatRoom(login, d.slug, "", rooms.Post)
	if !ok || room != d.m.Room {
		return "the room is gone, or the login may no longer post in it"
	}
	if b.rooms.Tier(login) != d.m.Tier {
		return "the login's tier changed"
	}
	return ""
}

func (b *Broker) setWebDelivery(m msgstore.Message, state string) {
	st, err := b.store.get()
	if err == nil {
		err = st.SetDelivery(m.Room, m.ID, state)
	}
	if err != nil {
		b.audit("chat", "remote", "error", "deliver "+m.ID+": recording "+state+": "+err.Error())
	}
}
