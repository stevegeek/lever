package remoteproxy

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/rooms"
)

// The push watcher. Run subscribes once to the proxy's chat events
// (chatevents.go), which come from the broker's rooms. A message in a room
// makes the scheduler of every login with a subscription that is a member
// of the room, by its last room list, check that room (push_trigger.go),
// which reads the room as the login itself: the event is only a hint. A
// system line in a room the login is not in reads its room list again (the
// broker writes one for every change of members). A reload (the broker
// stream came up again, so events may have been missed) runs the catch-up
// check of every room of every subscribed login, as a new subscription
// does.

func (p *Push) Run(ctx context.Context) {
	if p.g == nil {
		return // no chat page: NewHandler did not attach
	}
	var wg sync.WaitGroup
	if p.g.cfg.Spawned != nil {
		wg.Go(func() { p.watchWaiting(ctx) })
	}
	wg.Go(func() { p.watchQuestions(ctx) })
	wg.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case o := <-p.opens:
				_ = p.store.SetOpened(o.login, o.room)
			}
		}
	})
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
			case ChatEventState:
				select {
				case p.asks <- struct{}{}:
				default:
				}
			case ChatEventMessage:
				if !ids.ValidRoom(ev.Room) {
					continue
				}
				for _, w := range watchers {
					w.sched.event(ev.Room, ev.FromKind == "system")
				}
			}
		}
	}
}

// pushScheduler runs one login's checks one at a time (key: a room id, ""
// = every room the login is a member of). A failed check is retried with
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
	// members are the rooms the login is a member of, and listed every
	// room it may read, by its last room list; nil: not read yet.
	members, listed map[string]bool
	// held is since when each room waits for a slot (runDue only): the
	// longest wait is checked first, so busy rooms cannot keep another's
	// push back for good.
	held map[string]time.Time
}

// event is a message in room: a check of the room for a member; for a
// login whose rooms are not known yet, a room its list did not hold (a new
// room), or a system line (which never pushes) in a room it is not in, a
// pass over every room, which reads its room list again. A system line in
// a member's room is no check.
func (q *pushScheduler) event(room string, system bool) {
	q.mu.Lock()
	known, member, listed := q.members != nil, q.members[room], q.listed[room]
	q.mu.Unlock()
	switch {
	case !known || !listed || system && !member:
		q.add("", 0, false)
	case member && !system:
		q.add(room, 0, false)
	}
}

const maxCheckRetries = 5

func newPushScheduler(ctx context.Context, p *Push, login string) *pushScheduler {
	return &pushScheduler{ctx: ctx, p: p, login: login, due: map[string]time.Time{}, catch: map[string]bool{},
		tries: map[string]int{}, held: map[string]time.Time{}, wake: make(chan struct{}, 1)}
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
	// The room list is read only for a pass over every room.
	lasts := map[string]*ChatMessage{}
	if keys[""] {
		list, err := q.p.g.pushRooms(q.ctx, q.login)
		if err != nil {
			if q.ctx.Err() == nil {
				q.p.record(q.login, "", "", DecisionPushFailed, 0, "rooms")
				for k := range keys {
					q.retry(k, catch[k])
				}
			}
			return
		}
		q.done("")
		// CanPost is membership: the broker lets a login post in a room
		// only when it is a member (an operator reads every room, but is a
		// member of its own only).
		members, listed, foreign := map[string]bool{}, map[string]bool{}, map[string]bool{}
		for _, r := range list {
			listed[r.ID] = true
			if r.CanPost && ids.ValidRoom(r.ID) {
				members[r.ID] = true
			}
			if r.Source == rooms.SourceHub {
				foreign[r.ID] = true
			}
		}
		q.p.setForeign(q.login, foreign)
		q.mu.Lock()
		q.members, q.listed = members, listed
		q.mu.Unlock()
		for _, r := range list {
			// Only a member is pushed for.
			if r.CanPost && ids.ValidRoom(r.ID) {
				keys[r.ID], lasts[r.ID] = true, r.Last
				if r.Last == nil {
					lasts[r.ID] = &ChatMessage{}
				}
			}
		}
		delete(keys, "")
	}
	order := slices.SortedFunc(maps.Keys(keys), func(a, b string) int {
		ta, tb := q.held[a], q.held[b]
		switch {
		case ta.Equal(tb):
			return strings.Compare(a, b)
		case ta.IsZero():
			return 1
		case tb.IsZero():
			return -1
		}
		return ta.Compare(tb)
	})
	for _, room := range order {
		if q.ctx.Err() != nil {
			return
		}
		c := catch[""] || catch[room]
		since, held := q.held[room], false
		delete(q.held, room)
		switch err := q.p.check(q.ctx, q.login, room, lasts[room], c, func(r string, after time.Duration) { q.add(r, after, false); held = true }); {
		case held:
			if q.held[room] = since; since.IsZero() {
				q.held[room] = now
			}
			q.done(room)
		case err == nil:
			q.done(room)
		case errors.Is(err, errCheck) && q.ctx.Err() == nil:
			q.retry(room, c)
		}
	}
}
