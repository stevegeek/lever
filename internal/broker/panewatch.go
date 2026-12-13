package broker

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/jail"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/rooms"
)

// The live output stream (plan 4.3). An operator's page follows an agent's
// pane: the broker captures it with the one fixed capture
// (jail.AgentProbe.CapturePane, no colour sequences) and hands each changed
// text to the agent's subscribers. One loop serves every watched agent and
// runs one capture at a time, spread evenly over the period (spike S3:
// captures at once queue); it runs while anyone watches and stops when the
// last subscriber leaves. Nothing of a request reaches the capture but the
// agent's name, checked first. The text is the agent's own: the proxy
// cleans it (remoteproxy.cleanActivity) before a browser reads it.

// PathOperatorAgentsLive (GET ?login&agent) streams ndjson PaneFrames.

// PaneFrame is one line of the live stream.
type PaneFrame struct {
	Kind string `json:"kind"` // pane | gone | ping
	// Text is the raw capture (kind pane), uncleaned.
	Text string `json:"text,omitempty"`
	// TooLarge: the capture was over jail.PaneOutputLimit and was refused,
	// not cut; Text is empty.
	TooLarge bool      `json:"too_large,omitempty"`
	At       time.Time `json:"at,omitzero"`
}

// The kinds of PaneFrame.
const (
	PaneKindPane = "pane"
	PaneKindGone = "gone"
	PaneKindPing = "ping"
)

// ReasonLiveRate (429): a login's or the instance's watch cap, or the
// streams of one login on one agent, are used up.
const ReasonLiveRate = "rate"

const (
	// liveLoginAgents: one login watches at most this many agents at once.
	liveLoginAgents = 4
	// liveInstanceAgents: the instance watches at most this many.
	liveInstanceAgents = 8
	// liveLoginAgentStreams: streams of one login on one agent.
	liveLoginAgentStreams = 2
	// liveBusy is the period while the text changes; liveIdle the period
	// after liveIdleAfter without a change.
	liveBusy      = 2 * time.Second
	liveIdle      = 5 * time.Second
	liveIdleAfter = 10 * time.Second
	// liveRows is how far back into the pane's history a capture starts.
	liveRows = 60
	// liveCaptureBudget bounds one capture: the loop is serial, so a hung
	// exec must not hold every other agent for long.
	liveCaptureBudget = 5 * time.Second
	// liveStreamMax ends a stream; the page reconnects.
	liveStreamMax = 30 * time.Minute
	// livePing keeps the socket stream visibly alive.
	livePing = 20 * time.Second
)

var (
	errLiveRate       = errors.New("the live output caps are used up")
	errLiveNotAllowed = errors.New("not an operator, or not an agent of this instance")
	errLiveNoCapture  = errors.New("pane capture unavailable")
)

// paneWatch is every watched agent and the one capture loop.
type paneWatch struct {
	mu      sync.Mutex
	agents  map[string]*paneAgent
	running bool
	wake    chan struct{}
	// lastStart is when the last capture started. It outlives the loop, so
	// opening and closing streams in a loop gets no faster captures.
	lastStart time.Time
	// Tests shorten the periods; zero is the plan's value.
	busy, idle, idleAfter time.Duration
	// captures counts every capture started (tests).
	captures int
}

type paneAgent struct {
	name string
	subs map[*paneSub]struct{}
	due  time.Time
	// last is the newest frame, handed to a new subscriber at once.
	last       *PaneFrame
	lastHash   [32]byte
	lastChange time.Time
	failing    bool // the last capture failed, and was audited
}

type paneSub struct {
	login string // lower case
	ch    chan PaneFrame
}

// offer never blocks: the whole text is sent each time, so a frame not yet
// read is replaced by the newer one. Under paneWatch.mu, the only sender.
func (s *paneSub) offer(f PaneFrame) {
	for len(s.ch) > 0 {
		select {
		case <-s.ch:
		default:
		}
	}
	s.ch <- f
}

// end sends gone after any frame not yet read (the channel holds at most
// one, and has room for two), and closes. Under paneWatch.mu.
func (s *paneSub) end(at time.Time) {
	select {
	case s.ch <- PaneFrame{Kind: PaneKindGone, At: at}:
	default:
	}
	close(s.ch)
}

func (p *paneWatch) periods() (busy, idle, idleAfter time.Duration) {
	return cmpDuration(p.busy, liveBusy), cmpDuration(p.idle, liveIdle), cmpDuration(p.idleAfter, liveIdleAfter)
}

// period is the wait after a capture at now, for an agent whose text last
// changed at lastChange: the busy rate, or the idle rate once it has stood
// still for idleAfter.
func (p *paneWatch) period(now, lastChange time.Time) time.Duration {
	busy, idle, idleAfter := p.periods()
	if now.Sub(lastChange) >= idleAfter {
		return idle
	}
	return busy
}

// watchPane subscribes login to agent's pane. The channel carries pane
// frames, and a gone frame before it closes when the agent stops; cancel
// leaves. It refuses a login that is not an operator and a name that is not
// an agent of this instance (errLiveNotAllowed), and the caps (errLiveRate).
func (b *Broker) watchPane(ctx context.Context, login, agent string) (<-chan PaneFrame, func(), error) {
	if login == "" || b.rooms.Tier(login) != rooms.TierOperator || !IsAgentName(agent) || !b.paneAgent(agent) {
		return nil, nil, errLiveNotAllowed
	}
	if b.capturePane == nil {
		return nil, nil, errLiveNoCapture
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	p := &b.panes
	key := strings.ToLower(login)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.agents == nil {
		p.agents = map[string]*paneAgent{}
		p.wake = make(chan struct{}, 1)
	}
	streams, watching := 0, map[string]bool{}
	for name, a := range p.agents {
		for s := range a.subs {
			if s.login == key {
				watching[name] = true
				if name == agent {
					streams++
				}
			}
		}
	}
	a := p.agents[agent]
	switch {
	case streams >= liveLoginAgentStreams,
		!watching[agent] && len(watching) >= liveLoginAgents,
		a == nil && len(p.agents) >= liveInstanceAgents:
		return nil, nil, errLiveRate
	}
	if a == nil {
		a = &paneAgent{name: agent, subs: map[*paneSub]struct{}{}, due: time.Now(), lastChange: time.Now()}
		p.agents[agent] = a
	}
	s := &paneSub{login: key, ch: make(chan PaneFrame, 2)}
	a.subs[s] = struct{}{}
	if a.last != nil {
		s.offer(*a.last)
	}
	if !p.running {
		p.running = true
		go b.paneLoop()
	}
	p.poke()
	var once sync.Once
	return s.ch, func() {
		once.Do(func() {
			p.mu.Lock()
			defer p.mu.Unlock()
			if cur := p.agents[agent]; cur == a {
				delete(a.subs, s)
				if len(a.subs) == 0 {
					delete(p.agents, agent)
					p.poke()
				}
			}
		})
	}, nil
}

// poke wakes the loop to look at the agents again. Under p.mu.
func (p *paneWatch) poke() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// paneLoop captures the watched agents one at a time until none is left.
// The next capture is the agent most overdue, and never sooner after the
// last one than the busy period over the number of agents: N agents at the
// busy rate are captured busy/N apart.
func (b *Broker) paneLoop() {
	p := &b.panes
	for {
		p.mu.Lock()
		if len(p.agents) == 0 {
			p.running = false
			p.mu.Unlock()
			return
		}
		var next *paneAgent
		for _, a := range p.agents {
			if next == nil || a.due.Before(next.due) || a.due.Equal(next.due) && a.name < next.name {
				next = a
			}
		}
		busy, _, _ := p.periods()
		at := next.due
		if t := p.lastStart.Add(busy / time.Duration(len(p.agents))); t.After(at) {
			at = t
		}
		p.mu.Unlock()
		if d := time.Until(at); d > 0 {
			t := time.NewTimer(d)
			select {
			case <-t.C:
			case <-p.wake:
				t.Stop()
				continue
			}
		}
		p.mu.Lock()
		if p.agents[next.name] != next {
			p.mu.Unlock()
			continue
		}
		p.captures++
		p.lastStart = time.Now()
		p.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), liveCaptureBudget)
		text, err := b.capturePane(ctx, next.name, liveRows)
		cancel()
		b.paneResult(next, text, err)
	}
}

// paneResult hands one capture's result to the agent's subscribers and
// sets its next capture.
func (b *Broker) paneResult(a *paneAgent, text string, err error) {
	p := &b.panes
	now := time.Now()
	gone := errors.Is(err, jail.ErrNotRunning) || errors.Is(err, jail.ErrNoContainer) || !b.paneAgent(a.name)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.agents[a.name] != a {
		return
	}
	var frame *PaneFrame
	switch {
	case gone:
		delete(p.agents, a.name)
		for s := range a.subs {
			s.end(now)
		}
		b.audit("live", operatorActor, "allow", "live "+a.name+": the agent stopped")
		return
	case errors.Is(err, proc.ErrOutputLimit), err == nil && len(text) > jail.PaneOutputLimit:
		frame = &PaneFrame{Kind: PaneKindPane, TooLarge: true, At: now}
		if !a.failing {
			b.audit("live", operatorActor, "deny", "live "+a.name+": over the output limit")
		}
		a.failing = true
	case err != nil:
		// The class only: no text from the container.
		if !a.failing {
			b.audit("live", operatorActor, "error", "live "+a.name+": "+jail.ProbeErrorClass(err))
		}
		a.failing = true
		_, idle, _ := p.periods()
		a.due = now.Add(idle)
		return
	default:
		a.failing = false
		frame = &PaneFrame{Kind: PaneKindPane, Text: text, At: now}
	}
	h := sha256.Sum256([]byte(frame.Text))
	if frame.TooLarge {
		h = sha256.Sum256([]byte("\x00too-large"))
	}
	if a.last == nil || h != a.lastHash {
		a.last, a.lastHash, a.lastChange = frame, h, now
		for s := range a.subs {
			s.offer(*frame)
		}
	}
	a.due = now.Add(p.period(now, a.lastChange))
}

// handleOperatorLive is the live stream of one agent's pane for an operator
// login, as ndjson: pane frames when the text changes, a ping every
// livePing, and gone when the agent stops. It ends after liveStreamMax.
func (b *Broker) handleOperatorLive(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	login, agent := q.Get("login"), q.Get("agent")
	actor := chatActor(login)
	ctx, cancel := context.WithTimeout(r.Context(), liveStreamMax)
	defer cancel()
	frames, leave, err := b.watchPane(ctx, login, agent)
	switch {
	case errors.Is(err, errLiveNotAllowed):
		b.audit("live", actor, "deny", "live: not an operator, or not an agent of this instance")
		refuse(w, ReasonChatNotAllowed, "not allowed", http.StatusForbidden)
		return
	case errors.Is(err, errLiveRate):
		b.audit("live", actor, "deny", "live "+agent+": over the caps")
		refuse(w, ReasonLiveRate, "too many live streams", http.StatusTooManyRequests)
		return
	case errors.Is(err, errLiveNoCapture):
		b.audit("live", actor, "error", "live "+agent+": no capture is wired")
		refuse(w, ReasonRuntimeUnavailable, "pane capture unavailable", http.StatusBadGateway)
		return
	case err != nil:
		return
	}
	defer leave()
	b.audit("live", actor, "allow", "live "+agent+": open")
	defer b.audit("live", actor, "allow", "live "+agent+": close")
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if rc.Flush() != nil {
		return
	}
	ping := time.NewTicker(livePing)
	defer ping.Stop()
	enc := json.NewEncoder(w)
	for {
		var f PaneFrame
		select {
		case <-ctx.Done():
			return
		case <-ping.C:
			f = PaneFrame{Kind: PaneKindPing}
		case got, open := <-frames:
			if !open {
				return
			}
			f = got
		}
		// A login no longer an operator watches no more.
		if b.rooms.Tier(login) != rooms.TierOperator {
			return
		}
		if enc.Encode(f) != nil || rc.Flush() != nil {
			return
		}
		if f.Kind == PaneKindGone {
			return
		}
	}
}
