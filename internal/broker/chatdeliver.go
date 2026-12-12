package broker

import (
	"sync"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/msgstore"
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
	draining map[string]bool
	jobs     sync.WaitGroup // the drainers running, for tests and shutdown
}

// deliverWeb queues a stored post for delivery and returns at once.
func (b *Broker) deliverWeb(m msgstore.Message, e sentledger.Sent, slug string) {
	q := &b.webQueue
	q.mu.Lock()
	if q.pending == nil {
		q.pending, q.draining = map[string][]webDelivery{}, map[string]bool{}
	}
	if len(q.pending[slug]) >= webQueueCap {
		q.mu.Unlock()
		b.audit("chat", e.Recipient, "error", "deliver "+m.ID+": the agent's delivery queue is full")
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
		list := q.pending[slug]
		if len(list) == 0 {
			delete(q.pending, slug)
			delete(q.draining, slug)
			q.mu.Unlock()
			return
		}
		d := list[0]
		q.pending[slug] = list[1:]
		q.mu.Unlock()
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

func (b *Broker) setWebDelivery(m msgstore.Message, state string) {
	st, err := b.store.get()
	if err == nil {
		err = st.SetDelivery(m.Room, m.ID, state)
	}
	if err != nil {
		b.audit("chat", "remote", "error", "deliver "+m.ID+": recording "+state+": "+err.Error())
	}
}
