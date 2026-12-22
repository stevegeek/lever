package remoteproxy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/webpush"
)

// A push check reads a room's newest page as the login and pushes for the
// newest message there that is for the login: one that mentions its handle,
// or an agent's post to the whole room (plan 3.4; an agent of another
// instance in a shared room counts too), unread, and newer than
// the mark of the last decision. Only a member has a read mark and an
// unread count, so a room an operator reads but is not in never pushes.
// The mark is stored before the push goes out, so a restart never sends one
// message twice. Imported rows and system lines never push.

const (
	pushEvery   = 60 * time.Second
	pushCatchUp = time.Hour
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

func newerRow(at time.Time, id string, than time.Time, thanID string) bool {
	c := at.Compare(than)
	return c > 0 || c == 0 && id > thanID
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

// opened records that login's read route succeeded in room: a room of
// another owner, or any room while no list has said which those are.
func (p *Push) opened(login, room string) {
	p.mu.Lock()
	foreign, known := p.foreign[login]
	p.mu.Unlock()
	if !known || foreign[room] {
		_ = p.store.SetOpened(login, room)
	}
}

// unopened reports a room of another owner that login has not opened on
// this page: design 1.3, no push for such a room until the login opened
// it, so a pinned owner cannot push to a person's devices by listing the
// login. The opened mark is the proxy's own (PushStore.Opened), never the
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
	// A row whose sender this instance does not pin pushes nothing (design
	// 1.5: no unread count, no push, no mention).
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
// page with nothing for the login, or nothing unread, moves the mark
// without a push. schedule asks for a later check (the trailing push); nil:
// none.
func (p *Push) check(ctx context.Context, login, room string, last *ChatMessage, catchUp bool, schedule func(room string, after time.Duration)) error {
	mark, had := p.store.Mark(login, room)
	if last != nil && had && !newerRow(last.Time, last.ID, mark.At, mark.ID) {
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
	if had && !newerRow(newest.Time, newest.ID, mark.At, mark.ID) {
		return nil
	}
	next := PushMark{ID: newest.ID, At: newest.Time}
	if catchUp && (!had || p.now().Sub(newest.Time) > pushCatchUp) || p.unopened(login, room) {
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
		if had && !newerRow(m.Time, m.ID, mark.At, mark.ID) {
			break
		}
		if pushesFor(m, handle) {
			hit = &m
			break
		}
	}
	if page.Unread <= 0 || hit == nil {
		_ = p.store.SetMark(login, room, next)
		return nil
	}
	wait, release := p.takeSlot(login, room)
	if wait > 0 {
		// The trailing push: checked again once the slot is free.
		if schedule != nil {
			schedule(room, wait)
		}
		return nil
	}
	if err := p.store.SetMark(login, room, next); err != nil {
		// Nothing went out: the retry may push at once. The mark is not
		// stored, so the retry decides the same message again, not a second.
		release()
		p.record(login, room, "", DecisionPushFailed, 0, "store")
		return errCheck
	}
	if hit.FromKind == "agent" && agentNameRE.MatchString(hit.From) {
		// That agent's "waiting" push would say the same again.
		p.takeSlot(login, hit.From)
	}
	// The mark is stored: the sends must outlive the check. notify bounds
	// them itself.
	p.notify(context.WithoutCancel(ctx), login, room)
	return nil
}

// release gives back a spent slot when no push went out.
func (p *Push) takeSlot(login, agent string) (wait time.Duration, release func()) {
	k := login + "\x00" + agent
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	prev, had := p.last[k]
	if had && now.Sub(prev) < pushEvery {
		return pushEvery - now.Sub(prev), func() {}
	}
	p.last[k] = now
	return 0, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if !p.last[k].Equal(now) {
			return // spent again since
		}
		if had {
			p.last[k] = prev
		} else {
			delete(p.last, k)
		}
	}
}

// notify sends the content-free push for a message in room: its id only.
func (p *Push) notify(ctx context.Context, login, room string) {
	payload, _ := json.Marshal(struct {
		V    int    `json:"v"`
		Room string `json:"room"`
	}{1, room})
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
// by SendTimeout, so a slow push service holds the login's checks for one
// send time. After Run stops the sends get shutdownGrace more. key (a room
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
	sem := make(chan struct{}, maxSubsPerLogin)
	for _, sub := range p.store.Subs(login) {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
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
	wg.Wait()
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
