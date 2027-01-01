package broker

import (
	"errors"
	"slices"
	"strings"
	"sync"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/msgstore"
	"github.com/stevegeek/lever/v2/internal/rooms"
	"github.com/stevegeek/lever/v2/internal/sentledger"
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
	// wait is the post's files on their way; nil for a post with none. e is
	// then set once they are here.
	wait *fileWait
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

// add queues d and starts its agent's drainer, or first the fetching of its
// files; it says why not when a share is full.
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
	if d.wait != nil {
		q.jobs.Add(1)
		go q.fetch(d)
	} else {
		q.drainLocked(d.slug)
	}
	q.mu.Unlock()
	return ""
}

// drainLocked starts slug's drainer unless it runs. The caller holds q.mu.
func (q *webQueues) drainLocked(slug string) {
	if !q.draining[slug] {
		q.draining[slug] = true
		q.jobs.Add(1)
		go q.b.drainWeb(slug)
	}
}

// fetch gets d's files; d keeps its place in the queue meanwhile, and holds
// up no other post in it.
func (q *webQueues) fetch(d webDelivery) {
	defer q.jobs.Done()
	files := q.b.receiveFiles(q.b.background(), d.slug, d.p.sender.String(), d.p.msg.Room, d.p.msg.ID, d.p.msg.Files)
	to := rooms.Agent(d.slug)
	if phase := q.b.phases([]rooms.Party{to})[d.slug]; phase != agentrt.PhaseRunning && phase != phaseUnknown {
		// It stopped while its files were on their way: the post goes where
		// one to a stopped agent goes.
		q.mu.Lock()
		q.pending[d.slug] = slices.DeleteFunc(q.pending[d.slug], func(x webDelivery) bool { return x.wait == d.wait })
		q.mu.Unlock()
		why := ""
		if state, _ := q.b.deliverRoom(d.p, to, phase); state == msgstore.StateFailed || state == msgstore.StateSkipped {
			why = "the agent stopped before it arrived"
		}
		q.b.noticeDone(d.notice, d.slug, why)
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	d.wait.files, d.wait.ready = files, true
	q.drainLocked(d.slug)
}

// notRecordedWhy is why a delivery with no record in the sent ledger fails.
const notRecordedWhy = "the delivery cannot be recorded"

// recordWeb writes d's sent-ledger record, with what became of its files.
func (b *Broker) recordWeb(d *webDelivery, files []sentledger.PostFile) error {
	post := d.p.post
	post.Files = files
	e, err := b.beginSend(d.cn, d.slug, b.ledgerKind(d.p.sender, d.p.tier), &post, func(ref string) string {
		return refLine(d.p.marker, ref) + "\n" + d.p.missed[d.slug] + fileLines(files, d.p.msg.Text) + neutraliseMarkers(d.p.msg.Text)
	})
	d.e = e
	return err
}

// drainWeb delivers slug's queue in order, but for the posts whose files are
// still on their way, until nothing is left to deliver. It is the
// room delivery queue on the reviewed list of senders
// (TestSendersAreOnlyTheListedOnes): every post it sends passed postRoom
// (the rooms) when it was stored, and passes stillDeliverable again
// in the pane lock, just before the paste.
func (b *Broker) drainWeb(slug string) {
	q := &b.webQueue
	defer q.jobs.Done()
	for {
		q.mu.Lock()
		delete(q.inflight, slug)
		list := q.pending[slug]
		i := slices.IndexFunc(list, func(d webDelivery) bool { return d.wait == nil || d.wait.ready })
		if i < 0 {
			if len(list) == 0 {
				delete(q.pending, slug)
			}
			delete(q.draining, slug)
			q.mu.Unlock()
			return
		}
		d := list[i]
		q.pending[slug] = slices.Concat(list[:i], list[i+1:])
		q.inflight[slug] = d
		q.mu.Unlock()
		to := rooms.Agent(slug)
		// While a web session holds the agent's keyboard the post waits
		// (plan 3.6); the checks below run after it.
		if !b.waitKeyboard(slug) {
			// The broker is stopping: the post is not sent.
			return
		}
		if d.wait != nil {
			if err := b.recordWeb(&d, d.wait.files); err != nil {
				b.endState(d.p, to, msgstore.StateFailed, notRecordedWhy)
				b.noticeDone(d.notice, slug, notRecordedWhy)
				continue
			}
		}
		// stillDeliverable runs again once the pane lock is held: a member
		// can be removed while the post waits for a typed write.
		var err error
		if b.queue != nil && b.questionHolds(slug, d.p.tier) {
			err = b.heldSend(d.e) // behind the posts before it
		} else {
			err = b.finishSend(b.background(), d.e, func() string { return b.stillDeliverable(d) },
				agentrt.MsgOpts{To: "agent:" + slug, Interrupt: d.p.interrupt, Project: b.instanceProject})
		}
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
		if errors.Is(err, agentrt.ErrQuestion) && b.queue != nil {
			// Nothing was pasted. The queue has it until the question in the
			// agent's terminal is answered.
			why := ""
			if d.p.tier == rooms.TierContact {
				b.endState(d.p, to, msgstore.StateSkipped, "a question waits in its terminal")
			} else if st, _ := b.queueRoom(d.p, to, d.cn, slug, phaseQuestion); st == msgstore.StateFailed {
				why = "a question waits in its terminal, and its message queue could not take it"
			}
			b.noticeDone(d.notice, slug, why)
			continue
		}
		if err != nil {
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
	if !b.roomq().May(d.p.sender, rooms.Post, d.p.key) || !b.roomq().May(rooms.Agent(slug), rooms.Post, d.p.key) {
		return "the sender or the recipient is no longer a member of the room"
	}
	if b.recRooms.clearedSince(d.p.msg.Room, d.p.msg.Time) {
		return clearedWhy
	}
	if d.p.sender.Kind == rooms.KindUser && b.roomq().Tier(d.p.sender.Name) != d.p.tier {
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
