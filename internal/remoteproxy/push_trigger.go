package remoteproxy

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/webpush"
)

// A push check reads a room's newest page as the login and pushes for the
// newest message there that is for the login: one that mentions its handle,
// or an agent's post to the whole room (plan 3.4; an agent of another
// instance in a shared room counts too), unread, and newer than
// the mark of the last decision. Only a member has a read mark and an
// unread count, so a room an operator reads but is not in never pushes.
// Newer is the page's order, the chat server's: a message's time is its
// sender's word, and one dated ahead must not silence those after it.
// The mark is stored before the push goes out, so a restart never sends one
// message twice. Imported rows and system lines never push.

const (
	pushEvery   = 60 * time.Second
	pushCatchUp = time.Hour
	// pushesPerMinute bounds a login's message pushes over all its rooms in
	// pushEvery; a room over it is checked again when the minute allows.
	pushesPerMinute = 6
	// maxSends is how many push requests the process has under way at once.
	maxSends = 8
	// openedQueue is how many opened marks wait for Run to store them.
	openedQueue = 64
	// pushSummaryWait bounds one room list or page read.
	pushSummaryWait = 15 * time.Second
	// pushPage is how many of a room's newest messages a check reads.
	pushPage = 50
)

// pushRooms is the rooms login may read, from the broker. A login whose
// access changed gets none.
func (g *gate) pushRooms(ctx context.Context, login string) ([]ChatRoom, error) {
	if g.cfg.Chat == nil {
		return nil, errNoChat
	}
	if !g.loginCurrent(login) {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, pushSummaryWait)
	defer cancel()
	return g.cfg.Chat.Rooms(ctx, login)
}

// pushHistory is room's newest page as login reads it. A login whose
// access changed reads nothing.
func (g *gate) pushHistory(ctx context.Context, login, room string) (ChatPage, error) {
	if g.cfg.Chat == nil {
		return ChatPage{}, errNoChat
	}
	if !g.loginCurrent(login) {
		return ChatPage{}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, pushSummaryWait)
	defer cancel()
	return g.cfg.Chat.History(ctx, login, room, 0, pushPage)
}

var errNoChat = errors.New("no chat backend")

// pastMark is, for each message of a page, whether it came after mark: its
// place is after the marked message's. When the page no longer holds that
// one (the room was cleared, or more than a page came since), its time is
// after the mark's, which nextMark never sets ahead of the clock. The order is
// the chat server's word: one that renumbers old messages can make them push
// again, within the limit of each room.
func pastMark(msgs []ChatMessage, mark PushMark) []bool {
	at := slices.IndexFunc(msgs, func(m ChatMessage) bool { return m.ID == mark.ID })
	past := make([]bool, len(msgs))
	for i, m := range msgs {
		past[i] = at >= 0 && i > at || at < 0 && m.Time.After(mark.At)
	}
	return past
}

// nextMark is the mark on m that follows was, decided now: its time never
// goes back, nor past now.
func nextMark(was PushMark, m ChatMessage, now time.Time) PushMark {
	at := m.Time
	if at.Before(was.At) {
		at = was.At
	}
	if at.After(now) {
		at = now
	}
	return PushMark{ID: m.ID, At: at}
}

// setForeign keeps the rooms of another owner of login's last room list,
// and forgets the opened mark of each that is no longer listed.
func (p *Push) setForeign(login string, rooms map[string]bool) {
	p.mu.Lock()
	if p.foreign == nil {
		p.foreign = map[string]map[string]bool{}
	}
	p.foreign[login] = rooms
	p.mu.Unlock()
	_ = p.store.KeepOpened(login, rooms)
}

type openedRoom struct{ login, room string }

// opened records that login's read route succeeded in room: a room of
// another owner, or any room while no list has said which those are. It
// runs in the request, so it never touches the store, whose writes sync the
// disk: Run stores the mark. A full queue drops it, and the next read of the
// room sets it.
func (p *Push) opened(login, room string) {
	p.mu.Lock()
	foreign, known := p.foreign[login]
	p.mu.Unlock()
	if !known || foreign[room] {
		select {
		case p.opens <- openedRoom{login, room}:
		default:
		}
	}
}

// unopened reports a room of another owner that login has not opened on
// this page. Such a room pushes once (a knock) and is then silent until the
// login opens it, and an owner has maxKnocks of those a day, so a pinned
// owner cannot flood a person's devices by listing the login in rooms. The
// opened mark is the proxy's own (PushStore.Opened), never the
// chat server's read mark, which that server or the owner could set.
func (p *Push) unopened(login, room string) bool {
	p.mu.Lock()
	foreign := p.foreign[login][room]
	p.mu.Unlock()
	return foreign && !p.store.Opened(login, room)
}

// pushesFor reports whether m asks the reader whose handle is handle for a
// push: a message of another party (no system line, no imported row) that
// mentions the handle, or an agent's post to the whole room: one of this
// instance's agents, or of another instance's in a shared room (a remote
// message with an agent's name; one a person of that instance wrote does
// not push, as a local person's does not).
func pushesFor(m ChatMessage, handle string) bool {
	// A row whose sender this instance does not pin pushes nothing (no
	// unread count, no push, no mention).
	// A past row (a key that was the sender's once) neither.
	if m.Mine || m.Imported || m.Unverified || m.Past || m.Kind != "msg" {
		return false
	}
	if handle != "" && slices.Contains(m.To, handle) {
		return true
	}
	agent := m.FromKind == "agent" || m.FromKind == "remote" && m.From != "" && m.Person == ""
	return agent && len(m.To) == 0
}

// errCheck: the check decided nothing (the store failed); it is retried.
var errCheck = errors.New("push check: no decision")

// check decides one (login, room). last, when known, is the room's newest
// message from its list: a room with nothing past the mark is not read. On
// catchUp (a new subscription, or the broker stream back) a room never seen
// only sets the mark, and a message older than pushCatchUp only moves it; so
// does any message of a room of another owner the login has not opened. A
// page with nothing for the login, or nothing unread, or of an unopened room
// with no knock left, moves the mark without a push. schedule asks for a
// later check (the trailing push); nil: none.
func (p *Push) check(ctx context.Context, login, room string, last *ChatMessage, catchUp bool, schedule func(room string, after time.Duration)) error {
	mark, had := p.store.Mark(login, room)
	if last != nil && had && last.ID == mark.ID {
		return nil
	}
	page, err := p.g.pushHistory(ctx, login, room)
	var ce *ChatError
	if errors.As(err, &ce) && ce.Status == http.StatusForbidden {
		return nil // not a room of the login (any more)
	}
	if err != nil {
		p.record(login, room, "", DecisionPushFailed, 0, "history")
		return errCheck
	}
	if len(page.Messages) == 0 {
		// An empty room on a catch-up is seen too (an empty mark): its first
		// message, even one stored while the stream was down, is then new.
		if catchUp && !had {
			_ = p.store.SetMark(login, room, PushMark{})
		}
		return nil
	}
	newest := page.Messages[len(page.Messages)-1]
	if !had {
		mark = PushMark{} // every message is past it
	}
	past := pastMark(page.Messages, mark)
	if !slices.Contains(past, true) {
		return nil
	}
	next := nextMark(mark, newest, p.now())
	unopened := p.unopened(login, room)
	if catchUp && (!had || unopened || p.now().Sub(newest.Time) > pushCatchUp) {
		_ = p.store.SetMark(login, room, next)
		return nil
	}
	// The newest message for the login after its read mark and the mark.
	read := -1
	for i, m := range page.Messages {
		if page.Read != "" && m.ID == page.Read {
			read = i
		}
	}
	var hit *ChatMessage
	handle := p.g.cfg.Handles[login]
	for i := len(page.Messages) - 1; i > read; i-- {
		m := page.Messages[i]
		if past[i] && pushesFor(m, handle) {
			hit = &m
			break
		}
	}
	owner, _ := ids.RoomOwner(room)
	if page.Unread <= 0 || hit == nil || unopened && !p.store.MayKnock(login, owner, room, p.now()) {
		_ = p.store.SetMark(login, room, next)
		return nil
	}
	wait, release := p.takeRoomSlot(login, room)
	if wait > 0 {
		// The trailing push: checked again once the slot is free.
		if schedule != nil {
			schedule(room, wait)
		}
		return nil
	}
	push := true
	if unopened {
		push, err = p.store.Knock(login, owner, room, next, p.now())
	} else {
		err = p.store.SetMark(login, room, next)
	}
	if err != nil {
		// Nothing went out: the retry may push at once. The mark is not
		// stored, so the retry decides the same message again, not a second.
		release()
		p.record(login, room, "", DecisionPushFailed, 0, "store")
		return errCheck
	}
	if !push {
		release()
		return nil
	}
	if hit.FromKind == "agent" && agentNameRE.MatchString(hit.From) {
		// That agent's "waiting" push would say the same again.
		p.takeSlot(login, hit.From)
	}
	// The mark is stored: the sends must outlive the check. notify bounds
	// them itself.
	p.notify(context.WithoutCancel(ctx), login, room, unopened)
	return nil
}

// takeSlot spends the one push a minute of (login, agent): wait is 0, or
// how long until the next one.
func (p *Push) takeSlot(login, agent string) (wait time.Duration, release func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.takeSlotLocked(login, agent, p.now())
}

// takeSlotLocked is takeSlot with p.mu held; release gives the slot back
// when no push went out.
func (p *Push) takeSlotLocked(login, agent string, now time.Time) (wait time.Duration, release func()) {
	maps.DeleteFunc(p.last, func(_ string, t time.Time) bool { return now.Sub(t) >= pushEvery })
	k := login + "\x00" + agent
	if prev, had := p.last[k]; had {
		return pushEvery - now.Sub(prev), func() {}
	}
	p.last[k] = now
	return 0, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.last[k].Equal(now) { // else spent again since
			delete(p.last, k)
		}
	}
}

// takeRoomSlot is takeSlot for a message in room, which also spends one of
// login's pushesPerMinute.
func (p *Push) takeRoomSlot(login, room string) (wait time.Duration, release func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	sent := slices.DeleteFunc(p.sent[login], func(t time.Time) bool { return now.Sub(t) >= pushEvery })
	p.sent[login] = sent
	if len(sent) >= pushesPerMinute {
		return pushEvery - now.Sub(sent[0]), func() {}
	}
	wait, freeRoom := p.takeSlotLocked(login, room, now)
	if wait > 0 {
		return wait, freeRoom
	}
	p.sent[login] = append(sent, now)
	return 0, func() {
		freeRoom()
		p.mu.Lock()
		defer p.mu.Unlock()
		if i := slices.Index(p.sent[login], now); i >= 0 {
			p.sent[login] = slices.Delete(p.sent[login], i, i+1)
		}
	}
}

// notify sends the content-free push for a message in room: its id only.
// unopened says the login never opened it: the device then shows no name,
// which another instance chose.
func (p *Push) notify(ctx context.Context, login, room string, unopened bool) {
	payload, _ := json.Marshal(struct {
		V    int    `json:"v"`
		Room string `json:"room"`
		New  bool   `json:"new,omitempty"`
	}{1, room, unopened})
	p.sendAll(ctx, login, room, payload)
}

// notifyKind is the push for an agent: pushKindWaiting for one waiting at
// its prompt. The kind is lever's constant, never text from an agent.
func (p *Push) notifyKind(ctx context.Context, login, agent, kind string) {
	payload, _ := json.Marshal(struct {
		V     int    `json:"v"`
		Agent string `json:"agent"`
		Kind  string `json:"kind,omitempty"`
	}{1, agent, kind})
	p.sendAll(ctx, login, agent, payload)
}

// sendAll sends payload to every subscription of login at once, each bounded
// by SendTimeout, with at most maxSends under way in the process: a slow
// push service holds the pushes, never the page or the events. After Run stops the sends get shutdownGrace more. key (a room
// id or an agent's name) names the push in the audit.
func (p *Push) sendAll(ctx context.Context, login, key string, payload []byte) {
	if p.g != nil && !p.g.loginCurrent(login) {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-p.stopping:
		}
		select {
		case <-ctx.Done():
		case <-time.After(p.shutdownGrace):
			cancel()
		}
	}()
	var wg sync.WaitGroup
	defer wg.Wait()
	for _, sub := range p.store.Subs(login) {
		select {
		case p.sends <- struct{}{}:
		case <-ctx.Done():
			return
		}
		wg.Go(func() {
			defer func() { <-p.sends }()
			sctx, cancel := context.WithTimeout(ctx, webpush.SendTimeout)
			status, err := p.send.Send(sctx, sub.Subscription, payload)
			cancel()
			host := endpointHost(sub.Endpoint)
			switch {
			case err == nil:
				p.record(login, key, host, DecisionPushSent, status, "sent")
			case webpush.Gone(err):
				_, _ = p.store.Remove(login, sub.Endpoint)
				p.kick()
				p.record(login, key, host, DecisionPushGone, webpush.StatusOf(err), "gone")
			default:
				p.record(login, key, host, DecisionPushFailed, webpush.StatusOf(err), sendFault(err))
			}
		})
	}
}

func sendFault(err error) string {
	switch {
	case webpush.StatusOf(err) != 0:
		return "http"
	case errors.Is(err, webpush.ErrEndpoint):
		return "endpoint"
	case errors.Is(err, webpush.ErrAddress):
		return "address"
	}
	return "unreachable"
}

// record audits one push decision and keeps the last outcome for doctor.
// Path names the room or the agent; the endpoint appears as its host only.
func (p *Push) record(login, key, host string, d Decision, status int, reason string) {
	p.recordCount(login, key, host, d, status, reason, nil)
}

func (p *Push) recordCount(login, key, host string, d Decision, status int, reason string, count *int) {
	if p.audit != nil {
		p.audit(AuditLine{Time: p.now().UTC(), TSLogin: truncateAudit(login), Method: "PUSH", Path: "/lever/push/" + key,
			Decision: d, Status: status, Reason: reason, Error: host, Count: count})
	}
	if host != "" {
		result := map[Decision]string{DecisionPushSent: "sent", DecisionPushGone: "gone"}[d]
		if result == "" {
			result = "failed"
		}
		_ = WritePushStatus(p.dir, PushStatus{At: p.now().UTC(), Result: result, Status: status, Host: host, TestHosts: len(p.test) > 0})
	}
}
