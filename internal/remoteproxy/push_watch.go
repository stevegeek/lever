package remoteproxy

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
)

// The push watcher. Run subscribes once to the proxy's chat events
// (chatevents.go), which come from the broker's message store. A message
// from an agent, or a read, for a login with a subscription makes that
// login's scheduler run check (push_trigger.go), which reads the broker's
// summary itself: the event is only a hint. A reload (the broker stream
// came up again, so events may have been missed) runs the catch-up check of
// every subscribed login, as a new subscription does.

func (p *Push) Run(ctx context.Context) {
	if p.g == nil {
		return // no chat page: NewHandler did not attach
	}
	var wg sync.WaitGroup
	if p.g.cfg.Spawned != nil {
		wg.Go(func() { p.watchWaiting(ctx) })
	}
	var events <-chan ChatEvent
	if p.g.events != nil {
		ch, cancel := p.g.events.subscribeAll()
		defer cancel()
		events = ch
	}
	type watcher struct {
		sched  *pushScheduler
		cancel context.CancelFunc
	}
	watchers := map[string]watcher{} // by login, as the store keeps it
	reconcile := func() {
		want := p.store.Logins()
		for l, w := range watchers {
			if !slices.Contains(want, l) {
				w.cancel()
				delete(watchers, l)
			}
		}
		for _, l := range want {
			if _, ok := watchers[l]; ok {
				continue
			}
			wctx, cancel := context.WithCancel(ctx)
			sched := newPushScheduler(wctx, p, l)
			watchers[l] = watcher{sched, cancel}
			sched.add("", 0, true) // catch-up: a new subscription
			wg.Go(sched.run)
		}
	}
	// forLogin is the watcher of an event's login, matched as the broker's
	// rooms match logins (in lower case).
	forLogin := func(login string) *pushScheduler {
		for l, w := range watchers {
			if strings.EqualFold(eventLogin(l), eventLogin(login)) {
				return w.sched
			}
		}
		return nil
	}
	reconcile()
	for {
		select {
		case <-ctx.Done():
			p.stop()
			for _, w := range watchers {
				w.cancel()
			}
			wg.Wait()
			return
		case <-p.kicks:
			reconcile()
		case ev := <-events:
			switch ev.Kind {
			case ChatEventReload:
				for _, w := range watchers {
					w.sched.add("", 0, true)
				}
			case ChatEventMessage:
				// The person's own message never pushes.
				if !ev.FromAgent || !agentNameRE.MatchString(ev.Agent) {
					continue
				}
				if s := forLogin(ev.Login); s != nil {
					s.add(ev.Agent, 0, false)
				}
			case ChatEventRead:
				// A read moves the mark, so a later catch-up does not push what was
				// read.
				if !agentNameRE.MatchString(ev.Agent) {
					continue
				}
				if s := forLogin(ev.Login); s != nil {
					s.add(ev.Agent, 0, false)
				}
			}
		}
	}
}

// pushScheduler runs one login's checks one at a time (key: an agent name,
// "" = every agent of the login's summary). A failed check is retried with
// backoff up to maxCheckRetries and keeps its catch-up flag: a message
// stored in a reconnect gap is found only by that pass.
type pushScheduler struct {
	ctx   context.Context
	p     *Push
	login string
	mu    sync.Mutex
	due   map[string]time.Time
	catch map[string]bool
	tries map[string]int
	wake  chan struct{}
}

const maxCheckRetries = 5

func newPushScheduler(ctx context.Context, p *Push, login string) *pushScheduler {
	return &pushScheduler{ctx: ctx, p: p, login: login, due: map[string]time.Time{}, catch: map[string]bool{},
		tries: map[string]int{}, wake: make(chan struct{}, 1)}
}

func (q *pushScheduler) retry(key string, catchUp bool) {
	q.mu.Lock()
	q.tries[key]++
	n := q.tries[key]
	if n > maxCheckRetries {
		delete(q.tries, key)
	}
	q.mu.Unlock()
	if n > maxCheckRetries {
		q.p.record(q.login, "", "", DecisionPushFailed, 0, "retries")
		return
	}
	q.add(key, min(q.p.backoffMin<<(n-1), q.p.backoffMax), catchUp)
}

func (q *pushScheduler) done(key string) {
	q.mu.Lock()
	delete(q.tries, key)
	q.mu.Unlock()
}

func (q *pushScheduler) add(key string, after time.Duration, catchUp bool) {
	at := time.Now().Add(max(after, q.p.debounce))
	q.mu.Lock()
	if d, ok := q.due[key]; !ok || at.Before(d) {
		q.due[key] = at
	}
	q.catch[key] = q.catch[key] || catchUp
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *pushScheduler) run() {
	for {
		q.mu.Lock()
		var next time.Time
		for _, d := range q.due {
			if next.IsZero() || d.Before(next) {
				next = d
			}
		}
		q.mu.Unlock()
		var timer <-chan time.Time
		if !next.IsZero() {
			timer = time.After(time.Until(next))
		}
		select {
		case <-q.ctx.Done():
			return
		case <-q.wake:
			continue
		case <-timer:
		}
		q.runDue()
	}
}

func (q *pushScheduler) runDue() {
	now := time.Now()
	q.mu.Lock()
	keys, catch := map[string]bool{}, map[string]bool{}
	for k, d := range q.due {
		if !d.After(now) {
			keys[k], catch[k] = true, q.catch[k]
			delete(q.due, k)
			delete(q.catch, k)
		}
	}
	q.mu.Unlock()
	if len(keys) == 0 {
		return
	}
	chats, err := q.p.g.pushSummary(q.ctx, q.login)
	if err != nil {
		if q.ctx.Err() == nil {
			q.p.record(q.login, "", "", DecisionPushFailed, 0, "summary")
			for k := range keys {
				q.retry(k, catch[k])
			}
		}
		return
	}
	q.done("")
	names := make([]string, 0, len(chats))
	for n := range chats {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		if q.ctx.Err() != nil {
			return
		}
		// An agent the summary does not name has no chat with the login: no
		// push, whatever an event said.
		if !keys[""] && !keys[n] {
			continue
		}
		c := catch[""] || catch[n]
		switch err := q.p.check(q.ctx, q.login, n, chats[n], c, func(a string, after time.Duration) { q.add(a, after, false) }); {
		case err == nil:
			q.done(n)
		case errors.Is(err, errCheck) && q.ctx.Err() == nil:
			q.retry(n, c)
		}
	}
}
