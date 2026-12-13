package remoteproxy

import (
	"context"
	"encoding/json"
	"maps"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/ids"
)

// The chat events. The proxy holds one stream from the broker
// (ChatBackend.Events). An event names a room by id and carries no text:
// the page and the push only read again. Each event reaches only the
// subscribers of logins that may read its room: an operator reads every
// room (rule 6); any other login, the rooms the broker last listed for it
// (setRooms, from its own GET /lever/api/rooms, or read here). That list is
// read again when it is older than roomsTTL and an event comes, and at once
// on every system line: the broker writes one for every change of a room's
// members, after the change. A system line is never passed to such a login;
// it gets "reload" once its list is read again, and so it gets no further
// event of a room it was removed from. When the list changes the login's
// subscribers get "reload". When the stream ends, or
// comes up again, every subscriber gets "reload", since events may have
// been missed.
//
// A browser reads its own login's events at GET /lever/api/events (SSE):
// "update" with {"room": "<id>"}, "reload", and a comment every 25 s. The
// stream is under gate.track, so a revoked login's stream closes.

const (
	chatEventsKeepAlive = 25 * time.Second
	// chatSubBuffer is one subscriber's queue. A subscriber that falls this
	// far behind loses events and gets a reload in their place.
	chatSubBuffer = 32
	// maxChatSubsPerLogin bounds one login's open streams (tabs, devices).
	maxChatSubsPerLogin = 64
	// roomsTTL is how old a login's room list may be before an event makes
	// the proxy read it again.
	roomsTTL = 15 * time.Second
	// roomsWait bounds one read of a login's room list.
	roomsWait = 15 * time.Second
)

type chatSub struct{ ch chan ChatEvent }

// loginSubs is one login's subscribers and the rooms its events are
// filtered by.
type loginSubs struct {
	login string // as the first subscriber gave it
	set   map[*chatSub]struct{}
	// operator: reads every room. Fixed by the first subscriber: a login's
	// tier changes only with lever.yaml, and apply then restarts the proxy.
	operator bool
	rooms    map[string]bool // nil: not read yet
	at       time.Time       // when rooms was read
	loading  bool
	again    bool // asked for again while loading: read once more after
	missed   bool // an event was held back until rooms is read again
}

type chatEvents struct {
	mu   sync.Mutex
	subs map[string]*loginSubs // by lower-case login
	all  map[*chatSub]struct{} // the push: every room's events

	backoffMin, backoffMax, healthy time.Duration
	// listRooms reads the ids of the rooms login may read; nil: no room
	// event reaches a login that is not an operator.
	listRooms func(ctx context.Context, login string) ([]string, error)
	ttl       time.Duration // roomsTTL when zero (tests)
	now       func() time.Time
	ctx       context.Context // the stream's, for the reads of room lists
}

func newChatEvents() *chatEvents {
	return &chatEvents{subs: map[string]*loginSubs{}, all: map[*chatSub]struct{}{},
		backoffMin: time.Second, backoffMax: 30 * time.Second, healthy: time.Minute, now: time.Now}
}

func eventLogin(login string) string { return strings.ToLower(login) }

// subscribe returns login's events until cancel; operator says it reads
// every room. A login over its subscriber bound gets a nil channel (no
// events; the page's poll still runs).
func (e *chatEvents) subscribe(login string, operator bool) (<-chan ChatEvent, func()) {
	k := eventLogin(login)
	s := &chatSub{ch: make(chan ChatEvent, chatSubBuffer)}
	e.mu.Lock()
	defer e.mu.Unlock()
	ls := e.subs[k]
	if login == "" || ls != nil && len(ls.set) >= maxChatSubsPerLogin {
		return nil, func() {}
	}
	if ls == nil {
		ls = &loginSubs{login: login, set: map[*chatSub]struct{}{}, operator: operator}
		e.subs[k] = ls
	}
	ls.set[s] = struct{}{}
	if !ls.operator && ls.rooms == nil {
		e.refreshLocked(ls)
	}
	return s.ch, func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		if cur := e.subs[k]; cur != nil {
			delete(cur.set, s)
			if len(cur.set) == 0 {
				delete(e.subs, k)
			}
		}
	}
}

// subscribeAll returns every room's events until cancel: the push only.
func (e *chatEvents) subscribeAll() (<-chan ChatEvent, func()) {
	s := &chatSub{ch: make(chan ChatEvent, chatSubBuffer*4)}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.all[s] = struct{}{}
	return s.ch, func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		delete(e.all, s)
	}
}

// offer never blocks: a full queue drops its oldest event for a reload.
func (s *chatSub) offer(ev ChatEvent) {
	select {
	case s.ch <- ev:
		return
	default:
	}
	select {
	case <-s.ch:
	default:
	}
	select {
	case s.ch <- ChatEvent{Kind: ChatEventReload}:
	default:
	}
}

func (ls *loginSubs) offer(ev ChatEvent) {
	for s := range ls.set {
		s.offer(ev)
	}
}

// publish hands ev to the subscribers of every login that may read its
// room, and to every all-subscriber. A login whose room list is old has
// it read again; until then the old list decides.
func (e *chatEvents) publish(ev ChatEvent) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, ls := range e.subs {
		if ls.operator {
			ls.offer(ev)
			continue
		}
		system := ev.Kind == ChatEventMessage && ev.FromKind == "system"
		switch {
		case ls.rooms == nil || system:
			ls.missed = true
		case ls.rooms[ev.Room]:
			ls.offer(ev)
		}
		if ls.rooms == nil || system || e.now().Sub(ls.at) >= e.roomsTTL() {
			e.refreshLocked(ls)
		}
	}
	for s := range e.all {
		s.offer(ev)
	}
}

func (e *chatEvents) roomsTTL() time.Duration {
	if e.ttl > 0 {
		return e.ttl
	}
	return roomsTTL
}

// setRooms records the rooms login may read, as the broker listed them.
// A change from the list before, or an event held back before the first
// list, sends the login's subscribers a reload.
func (e *chatEvents) setRooms(login string, roomIDs []string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.setRoomsLocked(e.subs[eventLogin(login)], roomIDs, e.now())
}

// setRoomsLocked takes a list read at at; a list older than the one held
// is dropped.
func (e *chatEvents) setRoomsLocked(ls *loginSubs, roomIDs []string, at time.Time) {
	if ls == nil || ls.operator || ls.rooms != nil && at.Before(ls.at) {
		return
	}
	next := make(map[string]bool, len(roomIDs))
	for _, id := range roomIDs {
		next[id] = true
	}
	changed := ls.rooms != nil && !maps.Equal(ls.rooms, next) || ls.missed
	ls.rooms, ls.at, ls.missed = next, at, false
	if changed {
		ls.offer(ChatEvent{Kind: ChatEventReload})
	}
}

// refreshLocked reads ls's room list again in the background, once at a
// time; asked while a read runs, it reads once more after it, since that
// read may have started before the change. A failed read keeps the old
// list and is tried at the next event.
func (e *chatEvents) refreshLocked(ls *loginSubs) {
	if e.listRooms == nil {
		return
	}
	if ls.loading {
		ls.again = true
		return
	}
	ls.loading = true
	ctx := e.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	start := e.now()
	go func() {
		rctx, cancel := context.WithTimeout(ctx, roomsWait)
		roomIDs, err := e.listRooms(rctx, ls.login)
		cancel()
		e.mu.Lock()
		defer e.mu.Unlock()
		ls.loading = false
		if e.subs[eventLogin(ls.login)] != ls {
			return
		}
		if err == nil {
			e.setRoomsLocked(ls, roomIDs, start)
		}
		if ls.again {
			ls.again = false
			e.refreshLocked(ls)
		}
	}()
}

// reload tells every subscriber to read again.
func (e *chatEvents) reload() {
	e.mu.Lock()
	defer e.mu.Unlock()
	ev := ChatEvent{Kind: ChatEventReload}
	for _, ls := range e.subs {
		ls.offer(ev)
	}
	for s := range e.all {
		s.offer(ev)
	}
}

// run holds the backend stream until ctx ends, reconnecting with jittered
// backoff. Only the broker's three kinds, naming a room id, pass; "open"
// and the stream's end become a reload.
func (e *chatEvents) run(ctx context.Context, b ChatBackend) {
	if b == nil {
		return
	}
	e.mu.Lock()
	e.ctx = ctx
	e.mu.Unlock()
	backoff := e.backoffMin
	for {
		start := time.Now()
		_ = b.Events(ctx, func(ev ChatEvent) {
			switch ev.Kind {
			case ChatEventOpen:
				e.reload()
			case ChatEventMessage, ChatEventDelivery, ChatEventRead:
				if ids.ValidRoom(ev.Room) {
					e.publish(ChatEvent{Kind: ev.Kind, Room: ev.Room, ID: ev.ID, FromKind: ev.FromKind})
				}
			}
		})
		if ctx.Err() != nil {
			return
		}
		e.reload()
		if time.Since(start) >= e.healthy {
			backoff = e.backoffMin
		}
		wait := time.Duration(float64(backoff) * (0.8 + 0.4*rand.Float64()))
		backoff = min(backoff*2, e.backoffMax)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// RunChatEvents holds the proxy's chat event stream from Config.Chat until
// ctx ends. Without a chat backend or chat page it returns at once.
func RunChatEvents(ctx context.Context, h http.Handler) {
	g, ok := h.(*gate)
	if !ok || g.events == nil {
		return
	}
	g.events.run(ctx, g.cfg.Chat)
}

// serveEvents is the browser's SSE stream of v's own events.
func (g *gate) serveEvents(w http.ResponseWriter, r *http.Request, line *AuditLine, v viewer) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		g.refuseChat(w, r, line, http.StatusMethodNotAllowed, "method")
		return
	}
	if g.cfg.Chat == nil || g.events == nil {
		g.refuseChat(w, r, line, http.StatusServiceUnavailable, "unavailable")
		return
	}
	events, cancel := g.events.subscribe(v.login, v.tier == config.TierOperator)
	defer cancel()
	if events == nil {
		g.refuseChat(w, r, line, http.StatusTooManyRequests, "rate")
		return
	}
	rc := http.NewResponseController(w)
	// The server's write timeout would end a long stream.
	_ = rc.SetWriteDeadline(time.Time{})
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Content-Security-Policy", g.chat.csp)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	line.Decision, line.Status = DecisionChat, http.StatusOK
	g.audit(*line)
	w.WriteHeader(http.StatusOK)
	if rc.Flush() != nil {
		return
	}
	beat := time.NewTicker(g.eventsKeepAlive())
	defer beat.Stop()
	for {
		var msg string
		select {
		case <-r.Context().Done():
			return
		case <-beat.C:
			msg = ": keep-alive\n\n"
		case ev := <-events:
			msg = sseFor(ev)
		}
		if msg == "" {
			continue
		}
		// A browser that stops reading must not hold the stream past a
		// revocation: each write has its own deadline.
		_ = rc.SetWriteDeadline(time.Now().Add(2 * g.eventsKeepAlive()))
		if _, err := w.Write([]byte(msg)); err != nil || rc.Flush() != nil {
			return
		}
	}
}

func (g *gate) eventsKeepAlive() time.Duration {
	if g.eventsEvery > 0 {
		return g.eventsEvery
	}
	return chatEventsKeepAlive
}

// sseFor is the page's view of an event: the room's id, nothing else.
func sseFor(ev ChatEvent) string {
	switch ev.Kind {
	case ChatEventReload:
		return "event: reload\ndata: {}\n\n"
	case ChatEventMessage, ChatEventDelivery, ChatEventRead:
		if !ids.ValidRoom(ev.Room) {
			return ""
		}
		b, _ := json.Marshal(map[string]string{"room": ev.Room})
		return "event: update\ndata: " + string(b) + "\n\n"
	}
	return ""
}

// roomIDs is the ids of the rooms login may read, as the broker lists them.
func (g *gate) roomIDs(ctx context.Context, login string) ([]string, error) {
	list, err := g.cfg.Chat.Rooms(ctx, login)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(list))
	for _, r := range list {
		if ids.ValidRoom(r.ID) {
			out = append(out, r.ID)
		}
	}
	return out, nil
}
