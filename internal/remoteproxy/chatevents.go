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

	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/ids"
)

// The chat events. The proxy holds one stream from the broker
// (ChatBackend.Events). An event names a room by id and carries no text:
// the page and the push only read again. Each event reaches only the
// subscribers of logins that may read its room: an operator reads every
// room (rule 6); any other login, the rooms the broker last listed for it
// (setRooms, from its own GET /lever/api/rooms, or read here). A read or
// delivery event reaches such a login only when it names it (the reader,
// or the person who sent the message).
//
// Such a login's list is held fresh, or nothing passes: an event is held
// back (it sends nothing, and its room is noted) while the list is not
// read yet, older than roomsTTL, its last read failed, or a system line
// came after it was read. The broker writes a system line for every change
// of a room's members, after the change; so a list read before a system
// line is not taken as fresh, and the login gets no further event of a
// room it was removed from. Each held event reads the list again (once at
// a time). When a fresh list comes, the login's subscribers get "reload"
// if the list changed or a held event's room is in the old list or the
// new one: an event of a room the login never could read gives it nothing,
// not even a reload. When the stream ends, or comes up again, every
// subscriber gets "reload", since events may have been missed.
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
	at       time.Time       // when the read of rooms started
	loading  bool
	again    bool // asked for again while loading: read once more after
	failed   bool // the last read failed: hold until one succeeds
	// holdSince is when the newest system line came while a list was not
	// yet read after it; zero: none. A list read that started before it
	// is not taken.
	holdSince time.Time
	// held is the rooms of the events held back since the last list
	// taken; heldAll, more than maxHeld of them.
	held    map[string]bool
	heldAll bool
}

// maxHeld bounds one login's held rooms; past it the next list sends a
// reload whatever it holds.
const maxHeld = 256

type chatEvents struct {
	mu   sync.Mutex
	subs map[string]*loginSubs // by lower-case login
	all  map[*chatSub]struct{} // the push: every room's events

	backoffMin, backoffMax time.Duration
	// listRooms reads the ids of the rooms login may read; nil: no room
	// event reaches a login that is not an operator.
	listRooms func(ctx context.Context, login string) ([]string, error)
	ttl       time.Duration // roomsTTL when zero (tests)
	now       func() time.Time
	ctx       context.Context // the stream's, for the reads of room lists
}

func newChatEvents() *chatEvents {
	return &chatEvents{subs: map[string]*loginSubs{}, all: map[*chatSub]struct{}{},
		backoffMin: time.Second, backoffMax: 30 * time.Second, now: time.Now}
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
// room, and to every all-subscriber. A login whose room list is not fresh
// gets nothing: the event is held back and the list read again.
func (e *chatEvents) publish(ev ChatEvent) {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.now()
	for k, ls := range e.subs {
		if ls.operator {
			ls.offer(ev)
			continue
		}
		if (ev.Kind == ChatEventRead || ev.Kind == ChatEventDelivery) && eventLogin(ev.Login) != k {
			continue // another person's mark or post
		}
		if ev.Kind == ChatEventState {
			// A contact may not see what every agent does, so it is not told
			// when that changes: its list is read on the page's own clock.
			continue
		}
		if ev.Kind == ChatEventMessage && ev.FromKind == "system" {
			ls.holdSince = now
		}
		if ls.rooms != nil && ls.holdSince.IsZero() && !ls.failed && now.Sub(ls.at) < e.roomsTTL() {
			if ls.rooms[ev.Room] {
				ls.offer(ev)
			}
			continue
		}
		if len(ls.held) >= maxHeld {
			ls.heldAll = true
		} else {
			if ls.held == nil {
				ls.held = map[string]bool{}
			}
			ls.held[ev.Room] = true
		}
		e.refreshLocked(ls)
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

// setRooms records the rooms login may read, as the broker listed them in
// a read that started at at (taken before the read, so a slow read is not
// stamped fresh).
func (e *chatEvents) setRooms(login string, roomIDs []string, at time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.setRoomsLocked(e.subs[eventLogin(login)], roomIDs, at)
}

// setRoomsLocked takes a list whose read started at at. A list older than
// the one held, or than the newest system line, is dropped. A change from
// the list before, or a held event of a room in either list, sends the
// login's subscribers a reload.
func (e *chatEvents) setRoomsLocked(ls *loginSubs, roomIDs []string, at time.Time) {
	if ls == nil || ls.operator || ls.rooms != nil && at.Before(ls.at) || at.Before(ls.holdSince) {
		return
	}
	next := make(map[string]bool, len(roomIDs))
	for _, id := range roomIDs {
		next[id] = true
	}
	reload := ls.heldAll || ls.rooms != nil && !maps.Equal(ls.rooms, next)
	for r := range ls.held {
		reload = reload || ls.rooms[r] || next[r]
	}
	ls.rooms, ls.at, ls.failed, ls.holdSince = next, at, false, time.Time{}
	ls.held, ls.heldAll = nil, false
	if reload {
		ls.offer(ChatEvent{Kind: ChatEventReload})
	}
}

// refreshLocked reads ls's room list again in the background, once at a
// time; asked while a read runs, it reads once more after it, since that
// read may have started before the change. A failed read keeps the login
// held, and is tried again at the next event.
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
		} else {
			ls.failed = true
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
// backoff, which starts over once a stream opens: a broker restarted a few
// times in a minute is back within seconds of each start, not after a wait
// that grew over all of them. Only the broker's three kinds, naming a room id, pass; "open"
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
		_ = b.Events(ctx, func(ev ChatEvent) {
			switch ev.Kind {
			case ChatEventOpen:
				backoff = e.backoffMin
				e.reload()
			case ChatEventMessage, ChatEventDelivery, ChatEventRead, ChatEventState:
				if ids.ValidRoom(ev.Room) {
					e.publish(ChatEvent{Kind: ev.Kind, Room: ev.Room, ID: ev.ID, FromKind: ev.FromKind, Login: ev.Login})
				}
			}
		})
		if ctx.Err() != nil {
			return
		}
		e.reload()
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
	g.setPolicy(h, r)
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

// sseFor is the page's view of an event: the room's id, nothing else; a
// changed state names no room, as only the lists show it.
func sseFor(ev ChatEvent) string {
	switch ev.Kind {
	case ChatEventReload:
		return "event: reload\ndata: {}\n\n"
	case ChatEventState:
		return "event: state\ndata: {}\n\n"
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
