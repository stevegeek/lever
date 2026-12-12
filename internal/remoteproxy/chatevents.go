package remoteproxy

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"time"
)

// The chat events. The proxy holds one stream from the broker
// (ChatBackend.Events) and hands each event to the subscribers of its
// login, matched exactly (in lower case, as the broker's rooms are). An
// event carries no text: the page and the push only read again. When the
// stream ends, or comes up again, every subscriber gets "reload", since
// events may have been missed.
//
// A browser reads its own login's events at GET /lever/api/events (SSE):
// "update" with {"agent": "<name>"}, "reload", and a comment every 25 s. The
// stream is under gate.track, so a revoked login's stream closes.

const (
	chatEventsKeepAlive = 25 * time.Second
	// chatSubBuffer is one subscriber's queue. A subscriber that falls this
	// far behind loses events and gets a reload in their place.
	chatSubBuffer = 32
	// maxChatSubsPerLogin bounds one login's open streams (tabs, devices).
	maxChatSubsPerLogin = 64
)

type chatSub struct{ ch chan ChatEvent }

type chatEvents struct {
	mu   sync.Mutex
	subs map[string]map[*chatSub]struct{} // by lower-case login
	all  map[*chatSub]struct{}            // the push: every login's events

	backoffMin, backoffMax, healthy time.Duration
	// changed, when set, runs before an event or reload is handed on, with
	// the event's login ("" for every login): the agent list cache.
	changed func(login string)
}

func newChatEvents() *chatEvents {
	return &chatEvents{subs: map[string]map[*chatSub]struct{}{}, all: map[*chatSub]struct{}{},
		backoffMin: time.Second, backoffMax: 30 * time.Second, healthy: time.Minute}
}

func eventLogin(login string) string { return strings.ToLower(login) }

// subscribe returns login's events until cancel. A login over its
// subscriber bound gets a nil channel (no events; the page's poll still
// runs).
func (e *chatEvents) subscribe(login string) (<-chan ChatEvent, func()) {
	k := eventLogin(login)
	s := &chatSub{ch: make(chan ChatEvent, chatSubBuffer)}
	e.mu.Lock()
	defer e.mu.Unlock()
	if login == "" || len(e.subs[k]) >= maxChatSubsPerLogin {
		return nil, func() {}
	}
	if e.subs[k] == nil {
		e.subs[k] = map[*chatSub]struct{}{}
	}
	e.subs[k][s] = struct{}{}
	return s.ch, func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		delete(e.subs[k], s)
		if len(e.subs[k]) == 0 {
			delete(e.subs, k)
		}
	}
}

// subscribeAll returns every login's events until cancel: the push only.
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

// publish hands ev to its login's subscribers and to every all-subscriber.
// An event with no login reaches no browser.
func (e *chatEvents) publish(ev ChatEvent) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if ev.Login != "" {
		for s := range e.subs[eventLogin(ev.Login)] {
			s.offer(ev)
		}
	}
	for s := range e.all {
		s.offer(ev)
	}
}

func (e *chatEvents) forget(login string) {
	if e.changed != nil {
		e.changed(login)
	}
}

// reload tells every subscriber to read again.
func (e *chatEvents) reload() {
	e.mu.Lock()
	defer e.mu.Unlock()
	ev := ChatEvent{Kind: ChatEventReload}
	for _, set := range e.subs {
		for s := range set {
			s.offer(ev)
		}
	}
	for s := range e.all {
		s.offer(ev)
	}
}

// run holds the backend stream until ctx ends, reconnecting with jittered
// backoff. Only the broker's four kinds pass; "open" and the stream's end
// become a reload.
func (e *chatEvents) run(ctx context.Context, b ChatBackend) {
	if b == nil {
		return
	}
	backoff := e.backoffMin
	for {
		start := time.Now()
		_ = b.Events(ctx, func(ev ChatEvent) {
			switch ev.Kind {
			case ChatEventOpen:
				e.forget("")
				e.reload()
			case ChatEventMessage, ChatEventDelivery, ChatEventRead, ChatEventImport:
				if ev.Login != "" && ev.Agent != "" {
					e.forget(ev.Login)
					e.publish(ChatEvent{Kind: ev.Kind, Login: ev.Login, Agent: ev.Agent, ID: ev.ID, FromAgent: ev.FromAgent})
				}
			}
		})
		if ctx.Err() != nil {
			return
		}
		e.forget("")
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
	events, cancel := g.events.subscribe(v.login)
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

// sseFor is the page's view of an event: the agent's name, nothing else.
func sseFor(ev ChatEvent) string {
	switch ev.Kind {
	case ChatEventReload:
		return "event: reload\ndata: {}\n\n"
	case ChatEventMessage, ChatEventDelivery, ChatEventRead, ChatEventImport:
		if !agentNameRE.MatchString(ev.Agent) {
			return ""
		}
		b, _ := json.Marshal(map[string]string{"agent": ev.Agent})
		return "event: update\ndata: " + string(b) + "\n\n"
	}
	return ""
}
