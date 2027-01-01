package broker

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/stevegeek/lever/v2/internal/jail"
	"github.com/stevegeek/lever/v2/internal/rooms"
	"github.com/stevegeek/lever/v2/internal/termframe"
)

// The web terminal, the broker's side (plan 4.4, spikes S2 and S5). The
// proxy checks the browser (Origin, the ticket) and relays; the broker
// decides again, owns every session, its exec, the one keyboard of each
// agent and the limits, and writes the audit lines.
//
// PathOperatorAgentsTerminal (POST, body TerminalRequest) is two steps:
//
//   - without an Upgrade header, the ticket step: the login is an operator,
//     the agent is this instance's and runs; the answer is the client's
//     size (TerminalSize). Opens are rate-limited here, for each login and
//     each agent.
//   - with "Upgrade: lever-term", the session: the checks again, the session
//     caps, then the exec, a 101, and termframe frames both ways.
//
// PathOperatorAgentsHistory (POST, the same body and checks) answers what
// scrolled off the pane, and its screen, as the terminal draws them.
//
// Each session is its own `podman exec -t … tmux attach` (jail.Attach). It
// opens in Watch: input from a session that does not hold its agent's
// keyboard is dropped and counted. What is typed and what is shown are
// never logged: the audit lines hold counts only.

// TermUpgrade is the Upgrade token of the session step.
const TermUpgrade = "lever-term"

// TerminalRequest is the body of both steps: the login the proxy verified
// and the agent.
type TerminalRequest struct {
	Login string `json:"login"`
	Agent string `json:"agent"`
}

// TerminalSize answers the ticket step: the size the page draws at.
type TerminalSize struct {
	Cols int `json:"cols"`
	Rows int `json:"rows"`
}

// The terminal route's refusals, in ReasonHeader. Also ReasonBadRequest
// (400), ReasonNotRunning (409), ReasonNotBuilt (501: no terminal on this
// backend) and ReasonRuntimeError (502).
const (
	ReasonTermNotAllowed = "not-allowed" // 403: the login is not an operator
	ReasonTermNoAgent    = "no-agent"    // 404: no such agent of this instance
	ReasonTermRate       = "rate"        // 429: too many opens this minute, for the login or the agent
	ReasonTermBusy       = "busy"        // 429: the session caps are reached
	ReasonTermClosed     = "closed"      // 503: the broker is stopping
)

// TerminalExec runs the terminal's execs. nil (DispatchConfig.Terminal): no
// terminal on this backend; the route answers 501.
type TerminalExec struct {
	// Container is the agent's running container id, found by its labels
	// (podmanrt.LiveContainer); jail.ErrNotRunning when it runs none.
	Container func(ctx context.Context, agent string) (string, error)
	// Size is the client's size (jail.AgentProbe.TermSize).
	Size func(ctx context.Context, container string) (cols, rows int, err error)
	// Attach starts the exec (jail.Runner.Attach).
	Attach func(ctx context.Context, container string, rows, cols int) (*jail.Stream, error)
	// History is the pane's history and screen, with colours
	// (jail.AgentProbe.CaptureHistory).
	History func(ctx context.Context, container string, rows int) (string, error)
	// Hangup sends SIGHUP to the tmux client in the container
	// (jail.AgentProbe.HangupClient).
	Hangup func(ctx context.Context, container string, pid int) error
}

// The limits of 4.4.
const (
	termInputFrame    = 4 << 10   // an input frame
	termControlFrame  = 4 << 10   // a control frame (the browser's message is at most 8 KiB)
	termInputRate     = 64 << 10  // input bytes a second, for one session: above it, backpressure
	termOutputRate    = 256 << 10 // output bytes a second, for one session, averaged over termOutputWindow
	termOutputWindow  = 5         // seconds
	termPerLoginAgent = 2
	termPerAgent      = 4
	termPerInstance   = 8
	termOpensLogin    = 20 // ticket steps a minute, for one login: each chat opened on a wide screen is one
	termOpensAgent    = 12 // ticket steps a minute, for one agent
	termHistoryLogin  = 30 // history reads a minute, for one login
	termLife          = 60 * time.Minute
	termKeyIdle       = 10 * time.Minute // the keyboard, with no {"type":"active"}
	termKeyLimit      = 60 * time.Minute // the keyboard, in any case
	termTick          = time.Second
	termSizeEvery     = 10 * time.Second // how often the window's size is read while sessions are open
	termPIDWait       = 15 * time.Second
	termExecWait      = 20 * time.Second // the size and container reads
	termCtlQueue      = 64
	// termControlCost is what a control frame costs from the input bucket
	// beyond its length, so take, release and the rest cannot be sent
	// faster than about 16 a second.
	termControlCost = 4 << 10
	// termHangupWait bounds the SIGHUP to the client in the container, so a
	// stopping broker's wait (closeTerminals) covers a whole teardown.
	termHangupWait = 2 * time.Second
	termOutChunk   = 16 << 10
	termHandleMax  = 64
	termDetachKey  = "\x02d" // tmux's prefix, then d
	termCtrlB      = 0x02
)

// The close reasons the page reads (terminal.js).
const (
	termReasonResized = "resized"
	termReasonTooFast = "too fast"
	termReasonExpired = "expired"
	termReasonEnded   = "ended"
	termReasonClosed  = "closed"
	termReasonFrame   = "frame"
	termReasonSlow    = "slow"
	termReasonStop    = "shutdown"
)

// termSession is one open session.
type termSession struct {
	InFrames, InBytes, OutBytes, Dropped atomic.Uint64

	ID, Login, Agent string
	// Typing mirrors whether it holds its agent's keyboard (terminals.mu).
	Typing bool
	Since  time.Time

	handle    string
	container string
	cols      int
	rows      int
	pid       int
	// tmuxKeys passes Ctrl-B while it types (terminals.mu).
	tmuxKeys bool

	stream *jail.Stream
	cancel context.CancelFunc
	conn   net.Conn
	in     io.Reader // the proxy's frames (the hijack's buffered reader)
	out    io.Reader // the exec's output after the pid line
	// ctl is the control messages not yet written (terminals.mu), in order;
	// ctlState marks its last one as a state, which a newer state replaces.
	// wake tells the writer there are some.
	ctl      [][]byte
	ctlState bool
	wake     chan struct{}
	data     chan []byte
	done     chan struct{}
	exited   chan struct{}
	once     sync.Once
	reason   string
	// rate is the input bucket.
	tokens float64
	last   time.Time
}

// termAgent is one agent's sessions and its keyboard.
type termAgent struct {
	sessions map[string]*termSession
	// holder is the session that types, "" when none.
	holder   string
	takenAt  time.Time
	activeAt time.Time
	// free is closed when the keyboard is released; nil while free.
	free       chan struct{}
	cols, rows int
	container  string
	stop       chan struct{}
}

// terminals is the broker's terminal state.
type terminals struct {
	exec *TerminalExec

	mu     sync.Mutex
	agents map[string]*termAgent
	// The pane lock of each agent (terminals.mu, changes broadcast on
	// cond): pasting counts the deliveries pasting into the agent's pane,
	// typed the typist's writes under way. A delivery waits while the
	// keyboard is held or a typed write is under way; a take waits while a
	// delivery pastes. So no typed byte lands inside a delivery's paste.
	cond    *sync.Cond
	pasting map[string]int
	typed   map[string]int
	total   int
	closed  bool
	// pending counts the session steps under way, by agent and by
	// agent and login, so the caps hold whatever runs at once.
	pending map[string]int

	openLogin, openAgent *rateWindow
	history              *rateWindow // history reads by login
	// reading: the logins with a history read under way, one each: an answer
	// is up to jail.HistoryOutputLimit in memory.
	reading map[string]bool
	// Tests' seams: the clock, the loop's tick, the size poll, the rates.
	now       func() time.Time
	tick      time.Duration
	sizeEvery time.Duration
	inRate    int
	outRate   int
	// jobs counts every session goroutine and exec teardown.
	jobs sync.WaitGroup
}

func newTerminals(x *TerminalExec) *terminals {
	ts := &terminals{exec: x, agents: map[string]*termAgent{}, pending: map[string]int{},
		pasting: map[string]int{}, typed: map[string]int{},
		openLogin: newRateWindow(termOpensLogin), openAgent: newRateWindow(termOpensAgent), history: newRateWindow(termHistoryLogin), reading: map[string]bool{},
		now: time.Now, tick: termTick, sizeEvery: termSizeEvery, inRate: termInputRate, outRate: termOutputRate}
	ts.cond = sync.NewCond(&ts.mu)
	return ts
}

// errPaneWait is a paste that did not wait its turn to the end: its context
// ended, or the broker is stopping. Nothing was sent.
var errPaneWait = errors.New("the paste waited for the web terminal's keyboard and was cancelled")

// paneLock waits until a delivery may paste into agent's pane (nobody holds
// its keyboard and no typed write is under way) and holds the pane against
// a take until release is called. It gives up, sending nothing, when ctx
// ends or the broker stops.
func (b *Broker) paneLock(ctx context.Context, agent string) (release func(), err error) {
	ts := b.term
	if ts == nil {
		return func() {}, nil
	}
	bg := b.background()
	wake := func() {
		ts.mu.Lock()
		ts.cond.Broadcast()
		ts.mu.Unlock()
	}
	stop1, stop2 := context.AfterFunc(ctx, wake), context.AfterFunc(bg, wake)
	defer stop1()
	defer stop2()
	ts.mu.Lock()
	defer ts.mu.Unlock()
	for {
		if ctx.Err() != nil || bg.Err() != nil {
			return nil, errPaneWait
		}
		a := ts.agents[agent]
		if (a == nil || a.holder == "") && ts.typed[agent] == 0 {
			break
		}
		ts.cond.Wait()
	}
	ts.pasting[agent]++
	return func() {
		ts.mu.Lock()
		if ts.pasting[agent]--; ts.pasting[agent] <= 0 {
			delete(ts.pasting, agent)
		}
		ts.cond.Broadcast()
		ts.mu.Unlock()
	}, nil
}

// typing reports whether a web session holds agent's keyboard: both
// delivery queues hold their sends to agent while it does (plan 3.6).
func (b *Broker) typing(agent string) bool {
	return b.keyboardFree(agent) != nil
}

// keyboardFree is nil when nobody holds agent's keyboard, else a channel
// closed when it is released.
func (b *Broker) keyboardFree(agent string) <-chan struct{} {
	ts := b.term
	if ts == nil {
		return nil
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if a := ts.agents[agent]; a != nil && a.holder != "" {
		return a.free
	}
	return nil
}

func (b *Broker) handleOperatorAgentsTerminal(w http.ResponseWriter, r *http.Request) {
	ts, req, actor, ok := b.terminalAllowed(w, r)
	if !ok {
		return
	}
	if !headerHasToken(r.Header, "Connection", "upgrade") || !strings.EqualFold(r.Header.Get("Upgrade"), TermUpgrade) {
		b.terminalTicket(w, r, ts, req, actor)
		return
	}
	b.terminalSession(w, r, ts, req, actor)
}

func (b *Broker) handleOperatorAgentsHistory(w http.ResponseWriter, r *http.Request) {
	ts, req, actor, ok := b.terminalAllowed(w, r)
	if !ok {
		return
	}
	if !ts.history.allow(strings.ToLower(req.Login), ts.now()) {
		refuse(w, ReasonTermRate, "too many history reads; wait a minute", http.StatusTooManyRequests)
		return
	}
	login := strings.ToLower(req.Login)
	ts.mu.Lock()
	busy := ts.reading[login]
	if !busy {
		ts.reading[login] = true
	}
	ts.mu.Unlock()
	if busy {
		refuse(w, ReasonTermBusy, "a history read is under way", http.StatusTooManyRequests)
		return
	}
	defer func() {
		ts.mu.Lock()
		delete(ts.reading, login)
		ts.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(r.Context(), termExecWait)
	defer cancel()
	container, _, _, ok := b.termTarget(ctx, w, ts, req, actor)
	if !ok {
		return
	}
	text, err := ts.exec.History(ctx, container, jail.MaxPaneRows)
	if err != nil {
		b.audit("terminal", actor, "error", "history "+req.Agent+": "+jail.ProbeErrorClass(err))
		refuse(w, ReasonRuntimeError, "runtime error", http.StatusBadGateway)
		return
	}
	b.audit("terminal", actor, "allow", "history "+req.Agent)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, text)
}

// terminalAllowed reads the request and decides whether its login may see
// its agent's terminal, or answers the refusal.
func (b *Broker) terminalAllowed(w http.ResponseWriter, r *http.Request) (_ *terminals, req TerminalRequest, actor string, ok bool) {
	if err := decodeStrict(w, r, smallBodyLimit, &req); err != nil {
		refuse(w, ReasonBadRequest, "bad request", http.StatusBadRequest)
		return
	}
	actor = chatActor(req.Login)
	if req.Login == "" || b.roomq().Tier(req.Login) != rooms.TierOperator {
		b.audit("terminal", actor, "deny", "open: not an operator")
		refuse(w, ReasonTermNotAllowed, "not allowed", http.StatusForbidden)
		return
	}
	if IsAgentName(req.Agent) && b.refuseCommandRun(w, actor, "terminal", req.Agent) {
		return
	}
	if !IsAgentName(req.Agent) || !b.paneAgent(req.Agent) {
		b.audit("terminal", actor, "deny", "open: not an agent of this instance")
		refuse(w, ReasonTermNoAgent, "no such agent", http.StatusNotFound)
		return
	}
	ts := b.term
	if ts == nil || ts.exec == nil {
		refuse(w, ReasonNotBuilt, "no web terminal on this backend", http.StatusNotImplemented)
		return
	}
	return ts, req, actor, true
}

// terminalTicket is the ticket step.
func (b *Broker) terminalTicket(w http.ResponseWriter, r *http.Request, ts *terminals, req TerminalRequest, actor string) {
	now := ts.now()
	if !ts.openLogin.allow(strings.ToLower(req.Login), now) || !ts.openAgent.allow(req.Agent, now) {
		b.audit("terminal", actor, "deny", "open "+req.Agent+": too many opens this minute")
		refuse(w, ReasonTermRate, "too many terminal opens; wait a minute", http.StatusTooManyRequests)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), termExecWait)
	defer cancel()
	_, cols, rows, ok := b.termTarget(ctx, w, ts, req, actor)
	if !ok {
		return
	}
	writeJSON(w, TerminalSize{Cols: cols, Rows: rows})
}

// termTarget finds the agent's container and the client's size, or answers
// the refusal.
func (b *Broker) termTarget(ctx context.Context, w http.ResponseWriter, ts *terminals, req TerminalRequest, actor string) (string, int, int, bool) {
	container, err := ts.exec.Container(ctx, req.Agent)
	if errors.Is(err, jail.ErrNotRunning) || errors.Is(err, jail.ErrNoContainer) {
		refuse(w, ReasonNotRunning, req.Agent+" is not running", http.StatusConflict)
		return "", 0, 0, false
	}
	if err != nil {
		b.audit("terminal", actor, "error", "open "+req.Agent+": the container cannot be found")
		refuse(w, ReasonRuntimeError, "runtime error", http.StatusBadGateway)
		return "", 0, 0, false
	}
	cols, rows, err := ts.exec.Size(ctx, container)
	if errors.Is(err, jail.ErrNotRunning) || errors.Is(err, jail.ErrNoContainer) {
		refuse(w, ReasonNotRunning, req.Agent+" is not running", http.StatusConflict)
		return "", 0, 0, false
	}
	if err != nil || cols < 1 || cols > jail.MaxTermSize || rows < 1 || rows > jail.MaxTermSize {
		b.audit("terminal", actor, "error", "open "+req.Agent+": the window's size cannot be read: "+jail.ProbeErrorClass(err))
		refuse(w, ReasonRuntimeError, "runtime error", http.StatusBadGateway)
		return "", 0, 0, false
	}
	return container, cols, rows, true
}

// terminalSession is the session step.
func (b *Broker) terminalSession(w http.ResponseWriter, r *http.Request, ts *terminals, req TerminalRequest, actor string) {
	login := strings.ToLower(req.Login)
	// A slot is held from here (pending), so the caps hold whatever runs at
	// once.
	ts.mu.Lock()
	if ts.closed {
		ts.mu.Unlock()
		refuse(w, ReasonTermClosed, "the broker is stopping", http.StatusServiceUnavailable)
		return
	}
	a := ts.agents[req.Agent]
	agentKey, loginKey := req.Agent, req.Agent+"\x00"+login
	onAgent, mine := ts.pending[agentKey], ts.pending[loginKey]
	if a != nil {
		onAgent += len(a.sessions)
		for _, s := range a.sessions {
			if s.Login == login {
				mine++
			}
		}
	}
	if ts.total >= termPerInstance || onAgent >= termPerAgent || mine >= termPerLoginAgent {
		ts.mu.Unlock()
		b.audit("terminal", actor, "deny", "open "+req.Agent+": the session caps are reached")
		refuse(w, ReasonTermBusy, "too many terminal sessions", http.StatusTooManyRequests)
		return
	}
	ts.total++
	ts.pending[agentKey]++
	ts.pending[loginKey]++
	// The step is a job too, so a stopping broker waits for it; added
	// under the lock that closeTerminals sets closed under.
	ts.jobs.Add(1)
	defer ts.jobs.Done()
	ts.mu.Unlock()
	// unpendLocked ends the step's count: when the session is registered
	// (under the same lock, so it is never counted twice), or when it fails.
	unpendLocked := func() {
		for _, k := range []string{agentKey, loginKey} {
			if ts.pending[k]--; ts.pending[k] <= 0 {
				delete(ts.pending, k)
			}
		}
	}
	held := true
	defer func() {
		if held {
			ts.mu.Lock()
			unpendLocked()
			ts.total--
			ts.mu.Unlock()
		}
	}()

	tctx, cancel := context.WithTimeout(r.Context(), termExecWait)
	container, cols, rows, ok := b.termTarget(tctx, w, ts, req, actor)
	cancel()
	if !ok {
		return
	}
	// The session outlives the request: its own context.
	sctx, scancel := context.WithCancel(context.Background())
	stream, err := ts.exec.Attach(sctx, container, rows, cols)
	if err != nil {
		scancel()
		b.audit("terminal", actor, "error", "open "+req.Agent+": the exec did not start")
		refuse(w, ReasonRuntimeError, "runtime error", http.StatusBadGateway)
		return
	}
	s := &termSession{ID: newTermID(), Login: login, Agent: req.Agent, Since: ts.now(),
		handle: b.termHandle(req.Login), container: container, cols: cols, rows: rows,
		stream: stream, cancel: scancel, wake: make(chan struct{}, 1), data: make(chan []byte),
		done: make(chan struct{}), exited: make(chan struct{}), tokens: float64(ts.inRate), last: ts.now()}
	ts.jobs.Add(1)
	go func() {
		defer ts.jobs.Done()
		_ = stream.Wait()
		close(s.exited)
	}()
	pid, err := readPID(r.Context(), stream, termPIDWait)
	if err != nil {
		b.killExec(s)
		// No pid: a tmux client the exec may have started in the
		// container cannot be signalled.
		b.audit("terminal", actor, "error", "open "+req.Agent+": the exec did not start, no client pid to end: "+jail.ProbeErrorClass(err))
		refuse(w, ReasonRuntimeError, "runtime error", http.StatusBadGateway)
		return
	}
	s.pid = pid
	s.out = stream.Out
	conn, brw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		b.endExec(s)
		refuse(w, ReasonRuntimeError, "runtime error", http.StatusInternalServerError)
		return
	}
	_ = conn.SetDeadline(time.Time{})
	if _, err := brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + TermUpgrade + "\r\n\r\n"); err != nil || brw.Flush() != nil {
		_ = conn.Close()
		b.endExec(s)
		return
	}
	s.conn, s.in = conn, brw.Reader

	var resized []*termSession
	ts.mu.Lock()
	if ts.closed {
		ts.mu.Unlock()
		_ = conn.Close()
		b.endExec(s)
		return
	}
	a = ts.agents[req.Agent]
	if a == nil {
		a = &termAgent{sessions: map[string]*termSession{}, stop: make(chan struct{})}
		ts.agents[req.Agent] = a
		ts.jobs.Add(1)
		go b.termLoop(req.Agent, a)
	} else if a.cols != cols || a.rows != rows {
		// The window changed since the others opened.
		for _, o := range a.sessions {
			resized = append(resized, o)
		}
	}
	a.cols, a.rows, a.container = cols, rows, container
	a.sessions[s.ID] = s
	unpendLocked()
	held = false
	ts.jobs.Add(3)
	go b.termWriter(s)
	go b.termOutput(s)
	go b.termReader(s)
	b.broadcastLocked(a)
	ts.mu.Unlock()
	b.termAudit("open", s)
	for _, o := range resized {
		b.endTerm(o, termReasonResized)
	}
}

// readPID reads the exec's "pid=N" line within wait, or until ctx ends
// (the open was abandoned).
func readPID(ctx context.Context, s *jail.Stream, wait time.Duration) (int, error) {
	type res struct {
		pid int
		err error
	}
	ch := make(chan res, 1)
	go func() {
		pid, err := jail.ReadClientPID(s.Out)
		ch <- res{pid, err}
	}()
	select {
	case r := <-ch:
		return r.pid, r.err
	case <-time.After(wait):
	case <-ctx.Done():
	}
	s.Kill()
	_ = s.Out.Close()
	return 0, jail.ErrNoPID
}

func newTermID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// termHandle is how other sessions see login: its handle, or the login.
func (b *Broker) termHandle(login string) string {
	h := b.roomq().Handle(rooms.User(login))
	if h == "" {
		h = boundedLogin(login)
	}
	if len(h) > termHandleMax {
		h = strings.ToValidUTF8(h[:termHandleMax], "")
	}
	return h
}

// termState is the server's state message (terminal.js).
type termState struct {
	Type     string   `json:"type"`
	Cols     int      `json:"cols"`
	Rows     int      `json:"rows"`
	You      bool     `json:"you"`
	Typist   string   `json:"typist"`
	Watchers []string `json:"watchers"`
	TmuxKeys bool     `json:"tmuxKeys"`
}

// stateLocked is the state as s sees it: "watchers" leaves out s and the
// typist.
func stateLocked(a *termAgent, s *termSession) termState {
	st := termState{Type: "state", Cols: s.cols, Rows: s.rows, You: a.holder == s.ID, Watchers: []string{}}
	if h := a.sessions[a.holder]; h != nil {
		st.Typist = h.handle
	}
	if st.You {
		st.TmuxKeys = s.tmuxKeys
	}
	for id, o := range a.sessions {
		if id != s.ID && id != a.holder {
			st.Watchers = append(st.Watchers, o.handle)
		}
	}
	return st
}

// sendLocked queues one control message for s, in order. A state replaces
// a state still queued just before it, so a watcher that reads slowly gets
// the latest state rather than every one. A session with termCtlQueue other
// messages unread is not reading: it is ended.
func (b *Broker) sendLocked(s *termSession, v any) {
	p, err := json.Marshal(v)
	if err != nil {
		return
	}
	_, state := v.(termState)
	switch {
	case state && s.ctlState && len(s.ctl) > 0:
		s.ctl[len(s.ctl)-1] = p
	case len(s.ctl) >= termCtlQueue:
		b.goEndTerm(s, termReasonSlow)
		return
	default:
		s.ctl = append(s.ctl, p)
		s.ctlState = state
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// takeCtlLocked takes s's queued control messages.
func takeCtlLocked(s *termSession) [][]byte {
	q := s.ctl
	s.ctl, s.ctlState = nil, false
	return q
}

// goEndTerm ends s from a goroutine of its own, counted in jobs: for a
// caller that holds terminals.mu or is s's writer.
func (b *Broker) goEndTerm(s *termSession, reason string) {
	ts := b.term
	ts.jobs.Add(1)
	go func() {
		defer ts.jobs.Done()
		b.endTerm(s, reason)
	}()
}

// broadcastLocked sends every session of a its state.
func (b *Broker) broadcastLocked(a *termAgent) {
	for _, s := range a.sessions {
		b.sendLocked(s, stateLocked(a, s))
	}
}

// broadcastOthersLocked sends every session of a but s its state.
func (b *Broker) broadcastOthersLocked(a *termAgent, s *termSession) {
	for id, o := range a.sessions {
		if id != s.ID {
			b.sendLocked(o, stateLocked(a, o))
		}
	}
}

// takeKeyboard gives agent's keyboard to session, or names its holder.
func (b *Broker) takeKeyboard(agent, session string) (holder string, ok bool) {
	ts := b.term
	ts.mu.Lock()
	a := ts.agents[agent]
	if a == nil || a.sessions[session] == nil {
		ts.mu.Unlock()
		return "", false
	}
	s := a.sessions[session]
	if a.holder != "" && a.holder != session {
		h := a.sessions[a.holder].handle
		// The answer to a take comes before any other state.
		b.sendLocked(s, map[string]string{"type": "refused", "holder": h})
		ts.mu.Unlock()
		return h, false
	}
	// A delivery pasting into the pane finishes first.
	for a.holder == "" && ts.pasting[agent] > 0 {
		ts.cond.Wait()
		if ts.closed || ts.agents[agent] != a || a.sessions[session] != s {
			ts.mu.Unlock()
			return "", false
		}
	}
	if a.holder != "" && a.holder != session {
		h := a.sessions[a.holder].handle
		b.sendLocked(s, map[string]string{"type": "refused", "holder": h})
		ts.mu.Unlock()
		return h, false
	}
	fresh := a.holder == ""
	if fresh {
		now := ts.now()
		a.holder, a.takenAt, a.activeAt = session, now, now
		a.free = make(chan struct{})
		s.tmuxKeys = false
		s.Typing = true
	}
	b.sendLocked(s, stateLocked(a, s))
	if fresh {
		b.broadcastOthersLocked(a, s)
	}
	ts.mu.Unlock()
	if fresh {
		b.termAudit("take", s)
	}
	return s.handle, true
}

// releaseKeyboard gives agent's keyboard back if session holds it.
func (b *Broker) releaseKeyboard(agent, session string) {
	b.releaseWhy(agent, session, "")
}

// releaseWhy releases the keyboard; a reason ("idle", "limit") is told to
// the holder first.
func (b *Broker) releaseWhy(agent, session, reason string) {
	ts := b.term
	ts.mu.Lock()
	a := ts.agents[agent]
	if a == nil || a.holder == "" || a.holder != session {
		ts.mu.Unlock()
		return
	}
	s := b.releaseLocked(a)
	if s != nil && reason != "" {
		b.sendLocked(s, map[string]string{"type": "released", "reason": reason})
	}
	b.broadcastLocked(a)
	ts.mu.Unlock()
	if s != nil {
		b.termAudit("release", s)
		b.afterRelease(agent)
	}
}

// afterRelease lets the disk queue send to agent now, rather than at its
// next pass (the in-memory queue waits on the release itself).
func (b *Broker) afterRelease(agent string) {
	if b.queue == nil {
		return
	}
	b.queueJobs.Add(1)
	go func() {
		defer b.queueJobs.Done()
		b.deliverWhenFree(b.background(), agent, false)
	}()
}

// releaseLocked frees a's keyboard and returns the session that held it.
func (b *Broker) releaseLocked(a *termAgent) *termSession {
	s := a.sessions[a.holder]
	a.holder = ""
	if a.free != nil {
		close(a.free)
		a.free = nil
	}
	ts := b.term
	ts.cond.Broadcast()
	if s != nil {
		s.tmuxKeys = false
		s.Typing = false
	}
	return s
}

// termControl handles one control frame from s. An unknown type, an
// unknown field or a frame that is not JSON is ignored.
func (b *Broker) termControl(s *termSession, p []byte) {
	var m struct {
		Type string `json:"type"`
		On   *bool  `json:"on"`
	}
	if json.Unmarshal(p, &m) != nil {
		return
	}
	ts := b.term
	switch m.Type {
	case "take":
		b.takeKeyboard(s.Agent, s.ID)
	case "release":
		b.releaseKeyboard(s.Agent, s.ID)
	case "active":
		ts.mu.Lock()
		if a := ts.agents[s.Agent]; a != nil && a.holder == s.ID {
			a.activeAt = ts.now()
		}
		ts.mu.Unlock()
	case "tmux-keys":
		if m.On == nil {
			return
		}
		ts.mu.Lock()
		// Per session, and only from the one that types.
		if a := ts.agents[s.Agent]; a != nil && a.holder == s.ID {
			s.tmuxKeys = *m.On
			b.sendLocked(s, stateLocked(a, s))
		}
		ts.mu.Unlock()
	}
}

// termReader reads the proxy's frames for s.
func (b *Broker) termReader(s *termSession) {
	ts := b.term
	defer ts.jobs.Done()
	for {
		typ, p, err := termframe.Read(s.in, termInputFrame)
		if errors.Is(err, termframe.ErrTooLong) {
			b.endTerm(s, termReasonFrame)
			return
		}
		if err != nil {
			b.endTerm(s, termReasonClosed)
			return
		}
		switch typ {
		case termframe.Input:
			s.InFrames.Add(1)
			s.InBytes.Add(uint64(len(p)))
			// Backpressure, never a drop: the proxy stops reading the
			// socket while this waits.
			if !b.termThrottle(s, len(p)) {
				return
			}
			if !b.termTyped(s, p) {
				b.endTerm(s, termReasonEnded)
				return
			}
		case termframe.Control:
			if len(p) > termControlFrame {
				b.endTerm(s, termReasonFrame)
				return
			}
			// From the same bucket as input, so a loop of takes and
			// releases cannot flood the audit log and the other sessions.
			if !b.termThrottle(s, len(p)+termControlCost) {
				return
			}
			b.termControl(s, p)
		}
	}
}

// termTyped writes one input frame of s to the pane if s holds the keyboard,
// and drops and counts it if not. The write is under way in the pane lock
// (typed): a delivery waits for it, so after a release no typed byte lands
// inside a paste. False when the write failed.
func (b *Broker) termTyped(s *termSession, p []byte) bool {
	ts := b.term
	ts.mu.Lock()
	a := ts.agents[s.Agent]
	if a == nil || a.holder != s.ID {
		ts.mu.Unlock()
		s.Dropped.Add(1)
		return true
	}
	if !s.tmuxKeys {
		p = bytes.ReplaceAll(p, []byte{termCtrlB}, nil)
	}
	if len(p) == 0 {
		ts.mu.Unlock()
		return true
	}
	ts.typed[s.Agent]++
	ts.mu.Unlock()
	_, err := s.stream.In.Write(p)
	ts.mu.Lock()
	if ts.typed[s.Agent]--; ts.typed[s.Agent] <= 0 {
		delete(ts.typed, s.Agent)
	}
	ts.cond.Broadcast()
	ts.mu.Unlock()
	return err == nil
}

// termThrottle waits until s may take n more input bytes; false when s
// ended meanwhile.
func (b *Broker) termThrottle(s *termSession, n int) bool {
	ts := b.term
	rate := float64(ts.inRate)
	for {
		now := ts.now()
		s.tokens = min(rate, s.tokens+now.Sub(s.last).Seconds()*rate)
		s.last = now
		if s.tokens >= float64(n) || s.tokens >= rate {
			s.tokens -= float64(n)
			return true
		}
		wait := time.Duration((float64(n) - s.tokens) / rate * float64(time.Second))
		select {
		case <-s.done:
			return false
		case <-time.After(wait):
		}
	}
}

// termOutput reads the exec's output for s, within the output rate.
func (b *Broker) termOutput(s *termSession) {
	ts := b.term
	defer ts.jobs.Done()
	var buckets [termOutputWindow]struct {
		sec int64
		n   int
	}
	limit := ts.outRate * termOutputWindow
	for {
		buf := make([]byte, termOutChunk)
		n, err := s.out.Read(buf)
		if n > 0 {
			sec := ts.now().Unix()
			bk := &buckets[sec%termOutputWindow]
			if bk.sec != sec {
				bk.sec, bk.n = sec, 0
			}
			bk.n += n
			sum := 0
			for _, x := range buckets {
				if sec-x.sec < termOutputWindow {
					sum += x.n
				}
			}
			if sum > limit {
				// Closed between frames, never in the middle of one.
				b.endTerm(s, termReasonTooFast)
				return
			}
			select {
			case s.data <- buf[:n]:
			case <-s.done:
				return
			}
		}
		if err != nil {
			b.endTerm(s, termReasonEnded)
			return
		}
	}
}

// termWriter is the only writer of s's connection.
func (b *Broker) termWriter(s *termSession) {
	ts := b.term
	defer ts.jobs.Done()
	defer s.conn.Close()
	ctl := func() bool {
		ts.mu.Lock()
		q := takeCtlLocked(s)
		ts.mu.Unlock()
		for _, p := range q {
			if termframe.Write(s.conn, termframe.Control, p) != nil {
				return false
			}
		}
		return true
	}
	for {
		select {
		case <-s.wake:
			if !ctl() {
				b.goEndTerm(s, termReasonClosed)
				return
			}
		case p := <-s.data:
			if termframe.Write(s.conn, termframe.Output, p) != nil {
				b.goEndTerm(s, termReasonClosed)
				return
			}
			s.OutBytes.Add(uint64(len(p)))
		case <-s.done:
			// The messages already queued, then the reason.
			_ = s.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
			if ctl() {
				_ = termframe.Write(s.conn, termframe.Close, []byte(s.reason))
			}
			return
		}
	}
}

// endTerm ends s once: it leaves its agent (and gives the keyboard back),
// the others are told, the proxy gets the reason, and the exec is ended.
func (b *Broker) endTerm(s *termSession, reason string) {
	s.once.Do(func() {
		ts := b.term
		released := false
		ts.mu.Lock()
		if a := ts.agents[s.Agent]; a != nil && a.sessions[s.ID] == s {
			if a.holder == s.ID {
				b.releaseLocked(a)
				released = true
			}
			delete(a.sessions, s.ID)
			ts.total--
			if len(a.sessions) == 0 {
				delete(ts.agents, s.Agent)
				close(a.stop)
			} else {
				b.broadcastLocked(a)
			}
			if released {
				defer b.termAudit("release", s)
			}
		}
		s.reason = reason
		close(s.done)
		// A take of s waiting for a paste gives up.
		ts.cond.Broadcast()
		ts.mu.Unlock()
		if s.conn != nil {
			// A proxy that stopped reading cannot hold the writer.
			_ = s.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
		}
		if released {
			b.afterRelease(s.Agent)
		}
		b.endExec(s)
	})
}

// endExec ends s's exec in the background: tmux's detach key, then the host
// process group killed, then SIGHUP to the client in the container (spike
// S2: closing the pipes ends nothing there). The close line is written when
// it is done.
func (b *Broker) endExec(s *termSession) {
	ts := b.term
	ts.jobs.Add(1)
	go func() {
		defer ts.jobs.Done()
		wrote := make(chan struct{})
		go func() {
			_, _ = io.WriteString(s.stream.In, termDetachKey)
			_ = s.stream.In.Close()
			close(wrote)
		}()
		// An exec that ended by itself (the detach key worked) took its
		// client with it: no SIGHUP for a pid that may be another's now.
		ended := false
		select {
		case <-s.exited:
			ended = true
		case <-time.After(time.Second):
		}
		b.killExec(s)
		if !ended && s.pid > 0 && ts.exec.Hangup != nil {
			ctx, cancel := context.WithTimeout(context.Background(), termHangupWait)
			// A container that is gone took the client with it.
			if err := ts.exec.Hangup(ctx, s.container, s.pid); err != nil && !errors.Is(err, jail.ErrNoContainer) {
				b.audit("terminal", chatActor(s.Login), "error", "close "+s.Agent+" session="+s.ID+": the client in the container was not signalled: "+jail.ProbeErrorClass(err))
			}
			cancel()
		}
		<-s.exited
		select {
		case <-wrote:
		case <-time.After(time.Second):
		}
		if s.conn != nil {
			b.termAudit("close", s)
		}
	}()
}

// killExec kills s's host process group and ends its context.
func (b *Broker) killExec(s *termSession) {
	s.stream.Kill()
	s.cancel()
	_ = s.stream.Out.Close()
}

// termLoop keeps agent's limits while it has sessions: the keyboard's idle
// time and cap, each session's life, and the window's size.
func (b *Broker) termLoop(agent string, a *termAgent) {
	ts := b.term
	defer ts.jobs.Done()
	tick := time.NewTicker(ts.tick)
	defer tick.Stop()
	lastSize := ts.now()
	for {
		select {
		case <-a.stop:
			return
		case <-tick.C:
		}
		b.termCheck(agent, a)
		if now := ts.now(); now.Sub(lastSize) >= ts.sizeEvery {
			lastSize = now
			b.termSizeCheck(agent, a)
		}
	}
}

// termCheck applies the keyboard's limits and each session's life.
func (b *Broker) termCheck(agent string, a *termAgent) {
	ts := b.term
	ts.mu.Lock()
	if ts.agents[agent] != a {
		ts.mu.Unlock()
		return
	}
	now := ts.now()
	holder, why := a.holder, ""
	switch {
	case holder == "":
	case now.Sub(a.takenAt) >= termKeyLimit:
		why = "limit"
	case now.Sub(a.activeAt) >= termKeyIdle:
		why = "idle"
	}
	var old []*termSession
	for _, s := range a.sessions {
		if now.Sub(s.Since) >= termLife {
			old = append(old, s)
		}
	}
	ts.mu.Unlock()
	if why != "" {
		b.releaseWhy(agent, holder, why)
	}
	for _, s := range old {
		b.endTerm(s, termReasonExpired)
	}
}

// termSizeCheck ends agent's sessions with "resized" when its window's size
// changed (a host attach resized it): the page opens a new one.
func (b *Broker) termSizeCheck(agent string, a *termAgent) {
	ts := b.term
	ts.mu.Lock()
	container, cols, rows := a.container, a.cols, a.rows
	ts.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), termExecWait)
	c, r, err := ts.exec.Size(ctx, container)
	cancel()
	if err != nil || c == cols && r == rows {
		return
	}
	ts.mu.Lock()
	var all []*termSession
	if ts.agents[agent] == a {
		for _, s := range a.sessions {
			all = append(all, s)
		}
	}
	ts.mu.Unlock()
	for _, s := range all {
		b.endTerm(s, termReasonResized)
	}
}

// closeTerminals ends every session (the broker is stopping: hijacked
// connections outlive http.Server.Shutdown) and refuses new ones, then
// waits up to wait for the execs to end.
func (b *Broker) closeTerminals(wait time.Duration) {
	ts := b.term
	if ts == nil {
		return
	}
	ts.mu.Lock()
	ts.closed = true
	var all []*termSession
	for _, a := range ts.agents {
		for _, s := range a.sessions {
			all = append(all, s)
		}
	}
	ts.mu.Unlock()
	for _, s := range all {
		b.endTerm(s, termReasonStop)
	}
	done := make(chan struct{})
	go func() {
		ts.jobs.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(wait):
	}
}

// termAudit writes one audit line: counts, never what was typed or shown.
func (b *Broker) termAudit(what string, s *termSession) {
	b.audit("terminal", chatActor(s.Login), "allow", fmt.Sprintf("%s %s session=%s in_frames=%d in_bytes=%d out_bytes=%d dropped=%d",
		what, s.Agent, s.ID, s.InFrames.Load(), s.InBytes.Load(), s.OutBytes.Load(), s.Dropped.Load()))
}

// headerHasToken reports whether a comma-separated header holds token.
func headerHasToken(h http.Header, name, token string) bool {
	for _, v := range h.Values(name) {
		for _, t := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(t), token) {
				return true
			}
		}
	}
	return false
}
