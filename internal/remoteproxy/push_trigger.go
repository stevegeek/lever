package remoteproxy

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/webpush"
)

// A push check reads the broker's summary of the login's chats and takes
// the newest message the agent wrote, and whether the login has read it.
// The mark is stored before the push goes out, so a restart never sends one
// message twice. Imported rows are never in the summary, so they never push.

const (
	pushEvery   = 60 * time.Second
	pushCatchUp = time.Hour
	// pushSummaryWait bounds one summary read.
	pushSummaryWait = 15 * time.Second
)

// pushSummary is the broker's answer for login: the agents it has a chat
// with. A login whose access changed gets none.
func (g *gate) pushSummary(ctx context.Context, login string) (map[string]ChatAgentSummary, error) {
	if g.cfg.Chat == nil {
		return nil, errNoChat
	}
	if !g.loginCurrent(login) {
		return map[string]ChatAgentSummary{}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, pushSummaryWait)
	defer cancel()
	return g.cfg.Chat.Summary(ctx, login)
}

var errNoChat = errors.New("no chat backend")

func newerRow(at time.Time, id string, than time.Time, thanID string) bool {
	c := at.Compare(than)
	return c > 0 || c == 0 && id > thanID
}

// errCheck: the check decided nothing (the store failed); it is retried.
var errCheck = errors.New("push check: no decision")

// check decides one (login, agent) from its summary. On catchUp (a new
// subscription, or the broker stream back) a chat never seen only sets the
// mark, and a message older than pushCatchUp only moves it. A message the
// login has read (no unread) moves the mark without a push. schedule asks
// for a later check (the trailing push); nil: none.
func (p *Push) check(ctx context.Context, login, agent string, sum ChatAgentSummary, catchUp bool, schedule func(agent string, after time.Duration)) error {
	mark, had := p.store.Mark(login, agent)
	if sum.LastID == "" || sum.LastOther.IsZero() {
		// An empty chat on a catch-up is seen too (an empty mark): its first
		// message, even one stored while the stream was down, is then new.
		if catchUp && !had {
			_ = p.store.SetMark(login, agent, PushMark{})
		}
		return nil
	}
	if had && !newerRow(sum.LastOther, sum.LastID, mark.At, mark.ID) {
		return nil
	}
	next := PushMark{ID: sum.LastID, At: sum.LastOther}
	if catchUp && (!had || p.now().Sub(sum.LastOther) > pushCatchUp) {
		_ = p.store.SetMark(login, agent, next)
		return nil
	}
	if sum.Unread <= 0 {
		_ = p.store.SetMark(login, agent, next)
		return nil
	}
	wait, release := p.takeSlot(login, agent)
	if wait > 0 {
		// The trailing push: checked again once the slot is free.
		if schedule != nil {
			schedule(agent, wait)
		}
		return nil
	}
	if err := p.store.SetMark(login, agent, next); err != nil {
		// Nothing went out: the retry may push at once. The mark is not
		// stored, so the retry decides the same message again, not a second.
		release()
		p.record(login, agent, "", DecisionPushFailed, 0, "store")
		return errCheck
	}
	// The mark is stored: the sends must outlive the check. notify bounds
	// them itself.
	p.notify(context.WithoutCancel(ctx), login, agent)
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

// notify sends the content-free push to every subscription at once, each
// bounded by SendTimeout, so a slow push service holds the login's checks for
// one send time. After Run stops the sends get shutdownGrace more.
func (p *Push) notify(ctx context.Context, login, agent string) {
	p.notifyKind(ctx, login, agent, "")
}

// notifyKind is notify with a kind: "" for a message, pushKindWaiting for
// an agent waiting at its prompt. The kind is lever's constant, never text
// from an agent.
func (p *Push) notifyKind(ctx context.Context, login, agent, kind string) {
	if p.g != nil && !p.g.loginCurrent(login) {
		return
	}
	payload, _ := json.Marshal(struct {
		V     int    `json:"v"`
		Agent string `json:"agent"`
		Kind  string `json:"kind,omitempty"`
	}{1, agent, kind})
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
				p.record(login, agent, host, DecisionPushSent, status, "sent")
			case webpush.Gone(err):
				_, _ = p.store.Remove(login, sub.Endpoint)
				p.kick()
				p.record(login, agent, host, DecisionPushGone, webpush.StatusOf(err), "gone")
			default:
				p.record(login, agent, host, DecisionPushFailed, webpush.StatusOf(err), sendFault(err))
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
// Path names the agent; the endpoint appears as its host only.
func (p *Push) record(login, agent, host string, d Decision, status int, reason string) {
	p.recordCount(login, agent, host, d, status, reason, nil)
}

func (p *Push) recordCount(login, agent, host string, d Decision, status int, reason string, count *int) {
	if p.audit != nil {
		p.audit(AuditLine{Time: p.now().UTC(), TSLogin: truncateAudit(login), Method: "PUSH", Path: "/lever/push/" + agent,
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
