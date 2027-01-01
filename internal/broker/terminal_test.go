package broker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/jail"
	"github.com/stevegeek/lever/v2/internal/rooms"
	"github.com/stevegeek/lever/v2/internal/termframe"
)

const termCID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// fakeTermStream is one exec: the test reads what the broker typed into it
// and writes what the pane shows.
type fakeTermStream struct {
	inR    *io.PipeReader
	inW    *io.PipeWriter
	outR   *io.PipeReader
	outW   *io.PipeWriter
	killed chan struct{}
	once   sync.Once
	mu     sync.Mutex
	got    bytes.Buffer
	rows   int
	cols   int
}

func (s *fakeTermStream) typed() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.got.String()
}

func (s *fakeTermStream) wasKilled() bool {
	select {
	case <-s.killed:
		return true
	default:
		return false
	}
}

type fakeTermExec struct {
	mu         sync.Mutex
	cols, rows int
	notRunning bool
	noPID      bool
	// exitOnDetach: the exec ends by itself on tmux's detach key.
	exitOnDetach bool
	// silent: the exec never prints its pid line.
	silent bool
	// gate, when set, holds every Container call until it is closed.
	gate    chan struct{}
	streams []*fakeTermStream
	hangups []string
}

func (f *fakeTermExec) exec() *TerminalExec {
	return &TerminalExec{
		History: func(context.Context, string, int) (string, error) { return "old rows\n", nil },
		Container: func(_ context.Context, agent string) (string, error) {
			f.mu.Lock()
			gate := f.gate
			f.mu.Unlock()
			if gate != nil {
				<-gate
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.notRunning {
				return "", jail.ErrNotRunning
			}
			return termCID, nil
		},
		Size: func(_ context.Context, container string) (int, int, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if container != termCID {
				return 0, 0, errors.New("wrong container")
			}
			return f.cols, f.rows, nil
		},
		Attach: func(_ context.Context, container string, rows, cols int) (*jail.Stream, error) {
			s := &fakeTermStream{killed: make(chan struct{}), rows: rows, cols: cols}
			s.inR, s.inW = io.Pipe()
			s.outR, s.outW = io.Pipe()
			f.mu.Lock()
			exitOnDetach := f.exitOnDetach
			f.mu.Unlock()
			kill := func() {
				s.once.Do(func() {
					close(s.killed)
					_ = s.outW.Close()
					_ = s.inR.Close()
				})
			}
			go func() {
				buf := make([]byte, 4096)
				for {
					n, err := s.inR.Read(buf)
					s.mu.Lock()
					s.got.Write(buf[:n])
					detached := strings.Contains(s.got.String(), termDetachKey)
					s.mu.Unlock()
					if detached && exitOnDetach {
						kill()
						return
					}
					if err != nil {
						return
					}
				}
			}()
			f.mu.Lock()
			noPID, silent := f.noPID, f.silent
			f.streams = append(f.streams, s)
			f.mu.Unlock()
			go func() {
				if silent {
					return
				}
				if noPID {
					_, _ = s.outW.Write([]byte("hello\r\n"))
					return
				}
				_, _ = s.outW.Write([]byte("pid=4321\r\n"))
			}()
			return &jail.Stream{In: s.inW, Out: s.outR, Wait: func() error { <-s.killed; return nil }, Kill: kill}, nil
		},
		Hangup: func(_ context.Context, container string, pid int) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.hangups = append(f.hangups, container+" "+strconv.Itoa(pid))
			return nil
		},
	}
}

func (f *fakeTermExec) stream(i int) *fakeTermStream {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.streams[i]
}

func (f *fakeTermExec) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.streams)
}

func (f *fakeTermExec) hungUp() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.hangups...)
}

type termFixture struct {
	*chatFixture
	x     *fakeTermExec
	srv   *httptest.Server
	audit *lockedBuf
	clock *fakeClock
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

const (
	secondOp = "second@example.com"
	thirdOp  = "third@example.com"
)

func termBroker(t *testing.T) *termFixture {
	t.Helper()
	x := &fakeTermExec{cols: 120, rows: 41}
	audit := &lockedBuf{}
	f := chatBroker(t, func(c *Config) {
		c.Dispatch.Terminal = x.exec()
		c.Dispatch.Rooms.Operators = append(c.Dispatch.Rooms.Operators, secondOp, thirdOp)
		c.Dispatch.Rooms.Handles = map[string]string{opLogin: "op"}
		c.Log = slog.New(slog.NewTextHandler(audit, nil))
	})
	clock := &fakeClock{t: time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)}
	f.b.term.now = clock.now
	// The loop does not run by itself in tests: they call termCheck.
	f.b.term.tick = time.Hour
	srv := httptest.NewServer(f.b.OperatorHandler())
	t.Cleanup(func() {
		srv.Close()
		f.b.closeTerminals(5 * time.Second)
	})
	return &termFixture{chatFixture: f, x: x, srv: srv, audit: audit, clock: clock}
}

func termBody(login, agent string) string {
	b, _ := json.Marshal(TerminalRequest{Login: login, Agent: agent})
	return string(b)
}

// termConn is one session as the proxy sees it.
type termConn struct {
	c  net.Conn
	br *bufio.Reader
}

// open dials the operator route with the upgrade; a refusal returns its
// status and no conn.
func (f *termFixture) open(t *testing.T, login, agent string) (*termConn, int) {
	t.Helper()
	c, err := net.Dial("tcp", strings.TrimPrefix(f.srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	return openOn(t, c, login, agent)
}

// openOn opens a session on the connection c.
func openOn(t *testing.T, c net.Conn, login, agent string) (*termConn, int) {
	t.Helper()
	body := termBody(login, agent)
	req := "POST " + PathOperatorAgentsTerminal + " HTTP/1.1\r\nHost: lever\r\nConnection: Upgrade\r\nUpgrade: lever-term\r\n" +
		"Content-Type: application/json\r\nContent-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n" + body
	if _, err := io.WriteString(c, req); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Logf("open %s %s: %d %s", login, agent, resp.StatusCode, resp.Header.Get(ReasonHeader))
		_ = c.Close()
		return nil, resp.StatusCode
	}
	tc := &termConn{c: c, br: br}
	t.Cleanup(func() { _ = c.Close() })
	return tc, resp.StatusCode
}

func (f *termFixture) mustOpen(t *testing.T, login, agent string) *termConn {
	t.Helper()
	c, code := f.open(t, login, agent)
	if c == nil {
		t.Fatalf("open %s %s: %d", login, agent, code)
	}
	return c
}

type termMsg struct {
	typ byte
	p   []byte
}

func (c *termConn) next(t *testing.T) termMsg {
	t.Helper()
	_ = c.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	typ, p, err := termframe.Read(c.br, 0)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return termMsg{typ, p}
}

// control reads frames until a control or close frame.
func (c *termConn) control(t *testing.T) (termState, map[string]any, termMsg) {
	t.Helper()
	for {
		m := c.next(t)
		switch m.typ {
		case termframe.Control:
			var st termState
			var raw map[string]any
			_ = json.Unmarshal(m.p, &st)
			_ = json.Unmarshal(m.p, &raw)
			return st, raw, m
		case termframe.Close:
			return termState{}, nil, m
		}
	}
}

func (c *termConn) state(t *testing.T) termState {
	t.Helper()
	st, raw, m := c.control(t)
	if m.typ != termframe.Control || raw["type"] != "state" {
		t.Fatalf("want a state, got %c %s", m.typ, m.p)
	}
	return st
}

func (c *termConn) send(t *testing.T, typ byte, p string) {
	t.Helper()
	if err := termframe.Write(c.c, typ, []byte(p)); err != nil {
		t.Fatal(err)
	}
}

// closed waits for the close frame and returns its reason.
func (c *termConn) closed(t *testing.T) string {
	t.Helper()
	for {
		m := c.next(t)
		if m.typ == termframe.Close {
			return string(m.p)
		}
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within 5 s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (f *termFixture) agent(name string) *termAgent {
	f.b.term.mu.Lock()
	defer f.b.term.mu.Unlock()
	return f.b.term.agents[name]
}

// The ticket step: an operator, an agent of this instance that runs, within
// the open limits; the answer is the window's width and its height plus
// one.
func TestTerminalTicketStep(t *testing.T) {
	f := termBroker(t)
	rec := callOperator(t, f.b, http.MethodPost, PathOperatorAgentsTerminal, termBody(opLogin, "scratch"))
	var size TerminalSize
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &size) != nil || size != (TerminalSize{Cols: 120, Rows: 41}) {
		t.Fatalf("ticket: %d %s", rec.Code, rec.Body)
	}
	for _, c := range []struct {
		name, body string
		code       int
		reason     string
	}{
		{"a contact", termBody(contactLogin, "scratch"), http.StatusForbidden, ReasonTermNotAllowed},
		{"no login", termBody("", "scratch"), http.StatusForbidden, ReasonTermNotAllowed},
		{"a stranger", termBody("who@example.com", "scratch"), http.StatusForbidden, ReasonTermNotAllowed},
		{"no such agent", termBody(opLogin, "nobody"), http.StatusNotFound, ReasonTermNoAgent},
		{"a bad name", termBody(opLogin, "../x"), http.StatusNotFound, ReasonTermNoAgent},
		{"an unknown field", `{"login":"` + opLogin + `","agent":"scratch","cmd":"sh"}`, http.StatusBadRequest, ReasonBadRequest},
	} {
		rec := callOperator(t, f.b, http.MethodPost, PathOperatorAgentsTerminal, c.body)
		if rec.Code != c.code || rec.Header().Get(ReasonHeader) != c.reason {
			t.Errorf("%s: %d %q", c.name, rec.Code, rec.Header().Get(ReasonHeader))
		}
	}
	// The manager has a terminal too.
	if rec := callOperator(t, f.b, http.MethodPost, PathOperatorAgentsTerminal, termBody(opLogin, "assistant")); rec.Code != http.StatusOK {
		t.Errorf("the manager: %d", rec.Code)
	}
	f.x.mu.Lock()
	f.x.notRunning = true
	f.x.mu.Unlock()
	if rec := callOperator(t, f.b, http.MethodPost, PathOperatorAgentsTerminal, termBody(opLogin, "worker")); rec.Code != http.StatusConflict || rec.Header().Get(ReasonHeader) != ReasonNotRunning {
		t.Errorf("not running: %d", rec.Code)
	}
	f.x.mu.Lock()
	f.x.notRunning = false
	f.x.mu.Unlock()
	// The opens a minute of one login, over its agents. Three went above
	// (scratch, the manager, the one not running).
	for i := 3; i <= termOpensLogin; i++ {
		want := http.StatusOK
		if i == termOpensLogin {
			want = http.StatusTooManyRequests
		}
		if rec := callOperator(t, f.b, http.MethodPost, PathOperatorAgentsTerminal, termBody(opLogin, []string{"worker", "scratch"}[i%2])); rec.Code != want {
			t.Fatalf("open %d: %d, want %d", i+1, rec.Code, want)
		}
	}
	if rec := callOperator(t, f.b, http.MethodPost, PathOperatorAgentsTerminal, termBody(secondOp, "worker")); rec.Code != http.StatusOK {
		t.Fatalf("another login: %d", rec.Code)
	}
	if f.x.count() != 0 {
		t.Fatal("the ticket step started an exec")
	}
}

// The history has the terminal's checks, and a limit of its own.
func TestTerminalHistory(t *testing.T) {
	f := termBroker(t)
	read := func(login, agent string) *httptest.ResponseRecorder {
		return callOperator(t, f.b, http.MethodPost, PathOperatorAgentsHistory, termBody(login, agent))
	}
	if rec := read(opLogin, "worker"); rec.Code != http.StatusOK || rec.Body.String() != "old rows\n" {
		t.Fatalf("history: %d %q", rec.Code, rec.Body)
	}
	if rec := read(contactLogin, "worker"); rec.Code != http.StatusForbidden {
		t.Errorf("a contact: %d", rec.Code)
	}
	if rec := read(opLogin, "nobody"); rec.Code != http.StatusNotFound {
		t.Errorf("no such agent: %d", rec.Code)
	}
	for i := 1; i < termHistoryLogin; i++ {
		if rec := read(opLogin, "worker"); rec.Code != http.StatusOK {
			t.Fatalf("read %d: %d", i+1, rec.Code)
		}
	}
	// One at a time for a login.
	f.b.term.reading[secondOp] = true
	if rec := read(secondOp, "worker"); rec.Code != http.StatusTooManyRequests || rec.Header().Get(ReasonHeader) != ReasonTermBusy {
		t.Errorf("two at once: %d", rec.Code)
	}
	delete(f.b.term.reading, secondOp)
	if rec := read(opLogin, "worker"); rec.Code != http.StatusTooManyRequests {
		t.Errorf("one more: %d", rec.Code)
	}
	if rec := read(secondOp, "worker"); rec.Code != http.StatusOK {
		t.Errorf("another login: %d", rec.Code)
	}
}

// Opens are limited for each agent too, whoever asks.
func TestTerminalOpensPerAgent(t *testing.T) {
	f := termBroker(t)
	n := 0
	for i := range 20 {
		login := opLogin
		if i%2 == 1 {
			login = secondOp
		}
		if callOperator(t, f.b, http.MethodPost, PathOperatorAgentsTerminal, termBody(login, "scratch")).Code == http.StatusOK {
			n++
		}
	}
	if n != termOpensAgent {
		t.Fatalf("%d opens of one agent, want %d", n, termOpensAgent)
	}
}

// With no exec (OrbStack), the route answers 501 after its checks.
func TestTerminalNotOnThisBackend(t *testing.T) {
	f := chatBroker(t)
	if rec := callOperator(t, f.b, http.MethodPost, PathOperatorAgentsTerminal, termBody(opLogin, "scratch")); rec.Code != http.StatusNotImplemented || rec.Header().Get(ReasonHeader) != ReasonNotBuilt {
		t.Fatalf("%d", rec.Code)
	}
	if rec := callOperator(t, f.b, http.MethodPost, PathOperatorAgentsTerminal, termBody(contactLogin, "scratch")); rec.Code != http.StatusForbidden {
		t.Fatalf("contact: %d", rec.Code)
	}
}

// A session opens in Watch: input is dropped and counted; with the
// keyboard it reaches the exec, without Ctrl-B unless tmux keys are on for
// this session.
func TestTerminalWatchAndType(t *testing.T) {
	f := termBroker(t)
	c := f.mustOpen(t, opLogin, "scratch")
	st := c.state(t)
	if st.You || st.Typist != "" || st.Cols != 120 || st.Rows != 41 || len(st.Watchers) != 0 {
		t.Fatalf("first state %+v", st)
	}
	s := f.x.stream(0)
	if s.rows != 41 || s.cols != 120 {
		t.Fatalf("attached at %dx%d", s.cols, s.rows)
	}
	// The pane's output comes through as it is, after the pid line.
	_, _ = s.outW.Write([]byte("\x1b[31mhello"))
	if m := c.next(t); m.typ != termframe.Output || string(m.p) != "\x1b[31mhello" {
		t.Fatalf("output %c %q", m.typ, m.p)
	}
	c.send(t, termframe.Input, "watch-keys")
	c.send(t, termframe.Control, `{"type":"tmux-keys","on":true}`)
	c.send(t, termframe.Control, `{"type":"take"}`)
	st = c.state(t)
	if !st.You || st.Typist != "op" || st.TmuxKeys {
		t.Fatalf("after take %+v", st)
	}
	c.send(t, termframe.Input, "a\x02b")
	eventually(t, "typed", func() bool { return s.typed() == "ab" })
	c.send(t, termframe.Control, `{"type":"tmux-keys","on":true}`)
	if st := c.state(t); !st.TmuxKeys {
		t.Fatalf("tmux keys %+v", st)
	}
	c.send(t, termframe.Input, "\x02d")
	eventually(t, "the prefix passed", func() bool { return s.typed() == "ab\x02d" })
	// Garbage and unknown types are ignored.
	c.send(t, termframe.Control, `not json`)
	c.send(t, termframe.Control, `{"type":"rm -rf","x":1}`)
	c.send(t, termframe.Control, `{"type":"release"}`)
	if st := c.state(t); st.You || st.Typist != "" || st.TmuxKeys {
		t.Fatalf("after release %+v", st)
	}
	c.send(t, termframe.Input, "late")
	c.send(t, termframe.Control, `{"type":"take"}`)
	if st := c.state(t); !st.You || st.TmuxKeys {
		t.Fatalf("tmux keys after a new take %+v", st)
	}
	if got := s.typed(); got != "ab\x02d" {
		t.Fatalf("typed %q", got)
	}
	a := f.agent("scratch")
	f.b.term.mu.Lock()
	ss := a.sessions[a.holder]
	f.b.term.mu.Unlock()
	if ss.Dropped.Load() != 2 || ss.InFrames.Load() != 4 {
		t.Fatalf("dropped %d frames %d", ss.Dropped.Load(), ss.InFrames.Load())
	}
}

// One typist for each agent; the take is answered before any other state;
// a release, and a close, give the keyboard back; a new session is in
// Watch.
func TestTerminalOneTypist(t *testing.T) {
	f := termBroker(t)
	a := f.mustOpen(t, opLogin, "scratch")
	a.state(t)
	b := f.mustOpen(t, secondOp, "scratch")
	if st := b.state(t); len(st.Watchers) != 1 || st.Watchers[0] != "op" {
		t.Fatalf("b's first state %+v", st)
	}
	if st := a.state(t); len(st.Watchers) != 1 || st.Watchers[0] != secondOp {
		t.Fatalf("a sees b %+v", st)
	}
	a.send(t, termframe.Control, `{"type":"take"}`)
	if st := a.state(t); !st.You || len(st.Watchers) != 1 {
		t.Fatalf("a took %+v", st)
	}
	if st := b.state(t); st.You || st.Typist != "op" || len(st.Watchers) != 0 {
		t.Fatalf("b sees a type %+v", st)
	}
	if !f.b.typing("scratch") || f.b.typing("worker") {
		t.Fatal("typing")
	}
	b.send(t, termframe.Control, `{"type":"take"}`)
	_, raw, _ := b.control(t)
	if raw["type"] != "refused" || raw["holder"] != "op" {
		t.Fatalf("b's take: %v", raw)
	}
	// tmux keys from a session without the keyboard are ignored.
	b.send(t, termframe.Control, `{"type":"tmux-keys","on":true}`)
	b.send(t, termframe.Input, "\x02x")
	// a closes: the keyboard is free, and b is told.
	_ = a.c.Close()
	if st := b.state(t); st.Typist != "" || len(st.Watchers) != 0 {
		t.Fatalf("after a left %+v", st)
	}
	if f.b.typing("scratch") {
		t.Fatal("still typing after the holder closed")
	}
	b.send(t, termframe.Control, `{"type":"take"}`)
	if st := b.state(t); !st.You || st.TmuxKeys {
		t.Fatalf("b took %+v", st)
	}
	if got := f.x.stream(1).typed(); got != "" {
		t.Fatalf("b's watch input reached the exec: %q", got)
	}
	// The first session's exec ended: detach key, kill, hangup in the
	// container.
	s0 := f.x.stream(0)
	eventually(t, "the first exec ended", func() bool { return s0.wasKilled() && len(f.x.hungUp()) == 1 })
	if h := f.x.hungUp()[0]; h != termCID+" 4321" {
		t.Fatalf("hangup %q", h)
	}
	if !strings.HasSuffix(s0.typed(), termDetachKey) {
		t.Fatalf("no detach key: %q", s0.typed())
	}
	// A reconnect is in Watch.
	c := f.mustOpen(t, opLogin, "scratch")
	if st := c.state(t); st.You || st.Typist != secondOp {
		t.Fatalf("reconnect %+v", st)
	}
}

// The keyboard is released after 10 minutes with no {"type":"active"} (keys
// do not count), and after 60 minutes in any case; a session lives 60
// minutes.
func TestTerminalKeyboardLimits(t *testing.T) {
	f := termBroker(t)
	c := f.mustOpen(t, opLogin, "scratch")
	c.state(t)
	c.send(t, termframe.Control, `{"type":"take"}`)
	c.state(t)
	a := f.agent("scratch")
	f.clock.add(9 * time.Minute)
	c.send(t, termframe.Input, "keys are not activity")
	eventually(t, "typed", func() bool { return f.x.stream(0).typed() != "" })
	f.clock.add(2 * time.Minute)
	f.b.termCheck("scratch", a)
	_, raw, _ := c.control(t)
	if raw["type"] != "released" || raw["reason"] != "idle" {
		t.Fatalf("idle: %v", raw)
	}
	if st := c.state(t); st.You {
		t.Fatalf("after idle %+v", st)
	}
	// Activity keeps it, up to the 60-minute cap.
	c.send(t, termframe.Control, `{"type":"take"}`)
	c.state(t)
	for range 6 {
		f.clock.add(8 * time.Minute)
		c.send(t, termframe.Control, `{"type":"active"}`)
		eventually(t, "active", func() bool {
			f.b.term.mu.Lock()
			defer f.b.term.mu.Unlock()
			return a.activeAt.Equal(f.clock.now())
		})
		f.b.termCheck("scratch", a)
		if !f.b.typing("scratch") {
			t.Fatal("released while active")
		}
	}
	f.clock.add(13 * time.Minute) // 61 minutes since the take
	c.send(t, termframe.Control, `{"type":"active"}`)
	eventually(t, "active", func() bool {
		f.b.term.mu.Lock()
		defer f.b.term.mu.Unlock()
		return a.activeAt.Equal(f.clock.now())
	})
	f.b.termCheck("scratch", a)
	if f.b.typing("scratch") {
		t.Fatal("held past 60 minutes")
	}
	if _, raw, _ := c.control(t); raw["type"] != "released" || raw["reason"] != "limit" {
		t.Fatalf("limit: %v", raw)
	}
	// The session itself is past 60 minutes too: it is closed.
	if r := c.closed(t); r != termReasonExpired {
		t.Fatalf("close reason %q", r)
	}
}

// The session caps: 2 for each login and agent, 4 for each agent, 8 for
// the instance; refused before any exec.
func TestTerminalSessionCaps(t *testing.T) {
	f := termBroker(t)
	f.mustOpen(t, opLogin, "scratch")
	f.mustOpen(t, opLogin, "scratch")
	if c, code := f.open(t, opLogin, "scratch"); c != nil || code != http.StatusTooManyRequests {
		t.Fatalf("third for one login: %d", code)
	}
	f.mustOpen(t, secondOp, "scratch")
	f.mustOpen(t, secondOp, "scratch")
	if c, code := f.open(t, thirdOp, "scratch"); c != nil || code != http.StatusTooManyRequests {
		t.Fatalf("fifth for one agent: %d", code)
	}
	// Steps still under way count too: two in flight for a login on an
	// agent leave it none.
	f.b.term.mu.Lock()
	f.b.term.pending["worker"], f.b.term.pending["worker\x00"+thirdOp] = 2, 2
	f.b.term.mu.Unlock()
	if c, code := f.open(t, thirdOp, "worker"); c != nil || code != http.StatusTooManyRequests {
		t.Fatalf("with steps under way: %d", code)
	}
	f.b.term.mu.Lock()
	f.b.term.pending["worker\x00"+thirdOp] = 0
	f.b.term.pending["worker"] = 4
	f.b.term.mu.Unlock()
	if c, code := f.open(t, thirdOp, "worker"); c != nil || code != http.StatusTooManyRequests {
		t.Fatalf("with steps under way for the agent: %d", code)
	}
	f.b.term.mu.Lock()
	delete(f.b.term.pending, "worker")
	delete(f.b.term.pending, "worker\x00"+thirdOp)
	f.b.term.total = termPerInstance
	f.b.term.mu.Unlock()
	if c, code := f.open(t, opLogin, "worker"); c != nil || code != http.StatusTooManyRequests {
		t.Fatalf("instance cap: %d", code)
	}
	f.b.term.mu.Lock()
	f.b.term.total = 4
	f.b.term.mu.Unlock()
	if n := f.x.count(); n != 4 {
		t.Fatalf("%d execs", n)
	}
	// A contact never reaches an exec.
	if c, code := f.open(t, contactLogin, "worker"); c != nil || code != http.StatusForbidden || f.x.count() != 4 {
		t.Fatalf("contact: %d", code)
	}
	f.x.mu.Lock()
	f.x.noPID = true
	f.x.mu.Unlock()
	if c, code := f.open(t, opLogin, "worker"); c != nil || code != http.StatusBadGateway {
		t.Fatalf("no pid line: %d", code)
	}
	eventually(t, "the exec without a pid was killed", func() bool { return f.x.stream(4).wasKilled() })
}

// Output over 256 KiB/s (averaged) closes the session "too fast"; an input
// frame over 4 KiB closes it "frame".
func TestTerminalOutputCapAndFrameCap(t *testing.T) {
	f := termBroker(t)
	f.b.term.outRate = 100
	c := f.mustOpen(t, opLogin, "scratch")
	c.state(t)
	s := f.x.stream(0)
	go func() { _, _ = s.outW.Write(bytes.Repeat([]byte("x"), 600)) }()
	if r := c.closed(t); r != termReasonTooFast {
		t.Fatalf("reason %q", r)
	}
	eventually(t, "killed", s.wasKilled)

	c = f.mustOpen(t, opLogin, "scratch")
	c.state(t)
	c.send(t, termframe.Input, strings.Repeat("y", termInputFrame+1))
	if r := c.closed(t); r != termReasonFrame {
		t.Fatalf("reason %q", r)
	}
}

// Input over the rate is slowed, never dropped.
func TestTerminalInputBackpressure(t *testing.T) {
	f := termBroker(t)
	f.b.term.now = time.Now
	f.b.term.inRate = 8000
	c := f.mustOpen(t, opLogin, "scratch")
	c.state(t)
	c.send(t, termframe.Control, `{"type":"take"}`)
	c.state(t)
	start := time.Now()
	want := ""
	for i := range 5 {
		chunk := strings.Repeat(string(rune('a'+i)), 4000)
		want += chunk
		c.send(t, termframe.Input, chunk)
	}
	s := f.x.stream(0)
	eventually(t, "all input", func() bool { return len(s.typed()) == len(want) })
	if s.typed() != want {
		t.Fatal("input changed")
	}
	if el := time.Since(start); el < 1200*time.Millisecond {
		t.Fatalf("20000 bytes at 8000/s took %v", el)
	}
}

// A window that changes size ends every session "resized"; so does a new
// session that finds it changed.
func TestTerminalResized(t *testing.T) {
	f := termBroker(t)
	a := f.mustOpen(t, opLogin, "scratch")
	a.state(t)
	f.b.termSizeCheck("scratch", f.agent("scratch"))
	f.x.mu.Lock()
	f.x.cols = 100
	f.x.mu.Unlock()
	f.b.termSizeCheck("scratch", f.agent("scratch"))
	if r := a.closed(t); r != termReasonResized {
		t.Fatalf("reason %q", r)
	}
	b := f.mustOpen(t, opLogin, "scratch")
	b.state(t)
	f.x.mu.Lock()
	f.x.rows = 30
	f.x.mu.Unlock()
	c := f.mustOpen(t, secondOp, "scratch")
	if st := c.state(t); st.Rows != 30 {
		t.Fatalf("new size %+v", st)
	}
	if r := b.closed(t); r != termReasonResized {
		t.Fatalf("reason %q", r)
	}
}

// Stopping the broker ends every session and refuses new ones.
func TestTerminalShutdown(t *testing.T) {
	f := termBroker(t)
	c := f.mustOpen(t, opLogin, "scratch")
	c.state(t)
	f.b.closeTerminals(5 * time.Second)
	if r := c.closed(t); r != termReasonStop {
		t.Fatalf("reason %q", r)
	}
	if !f.x.stream(0).wasKilled() {
		t.Fatal("the exec outlived the broker")
	}
	if c, code := f.open(t, opLogin, "scratch"); c != nil || code != http.StatusServiceUnavailable {
		t.Fatalf("after shutdown: %d", code)
	}
}

// The audit lines hold counts and never what was typed or shown.
func TestTerminalAuditHoldsNoPayload(t *testing.T) {
	f := termBroker(t)
	c := f.mustOpen(t, opLogin, "scratch")
	c.state(t)
	c.send(t, termframe.Control, `{"type":"take"}`)
	c.state(t)
	c.send(t, termframe.Input, "typed-secret-xyz")
	s := f.x.stream(0)
	_, _ = s.outW.Write([]byte("shown-secret-abc"))
	c.next(t)
	eventually(t, "typed", func() bool { return s.typed() != "" })
	c.send(t, termframe.Control, `{"type":"release"}`)
	c.state(t)
	_ = c.c.Close()
	eventually(t, "the close line", func() bool { return strings.Contains(f.audit.String(), "close scratch") })
	log := f.audit.String()
	for _, w := range []string{"open scratch", "take scratch", "release scratch", "close scratch", "in_frames=1", "in_bytes=16", "out_bytes=16"} {
		if !strings.Contains(log, w) {
			t.Errorf("audit lacks %q:\n%s", w, log)
		}
	}
	for _, leak := range []string{"typed-secret", "shown-secret", "pid=", "4321"} {
		if strings.Contains(log, leak) {
			t.Errorf("audit holds %q", leak)
		}
	}
}

// No log or audit call in the terminal's code takes a frame's bytes.
func TestTerminalLogsNoFrame(t *testing.T) {
	src, err := os.ReadFile("terminal.go")
	if err != nil {
		t.Fatal(err)
	}
	call := regexp.MustCompile(`(b\.audit|b\.log\.|slog\.|log\.|fmt\.Print)`)
	payload := regexp.MustCompile(`\b(p|buf|msg|data|chunk)\b|string\(p|s\.data|s\.in\b|s\.out\b`)
	for i, line := range strings.Split(string(src), "\n") {
		if call.MatchString(line) && payload.MatchString(line) {
			t.Errorf("terminal.go:%d logs a frame: %s", i+1, strings.TrimSpace(line))
		}
	}
}

// Both delivery queues hold their sends to an agent while a web session
// holds its keyboard.
func TestTerminalQueuesWaitWhileTyping(t *testing.T) {
	f := termBroker(t)
	c := f.mustOpen(t, opLogin, "scratch")
	c.state(t)
	c.send(t, termframe.Control, `{"type":"take"}`)
	c.state(t)
	if rec := f.post(t, opLogin, rooms.DirectKey("scratch", opLogin), "while typing", "k1"); rec.Code != http.StatusCreated {
		t.Fatalf("post: %d %s", rec.Code, rec.Body)
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(f.rt.sends()); n != 0 {
		t.Fatalf("%d sends while typing", n)
	}
	c.send(t, termframe.Control, `{"type":"release"}`)
	c.state(t)
	settle(f.b)
	if n := len(f.rt.sends()); n != 1 {
		t.Fatalf("%d sends after the release", n)
	}
}

func TestTerminalDiskQueueHoldsWhileTyping(t *testing.T) {
	f := queueBroker(t, "suspended")
	resp, _ := f.send(t, "manager", `{"to":"scratch","body":"queued"}`)
	mustOK(t, resp, "queued")
	f.setPhase("scratch", "running")
	free := make(chan struct{})
	f.b.term.agents["scratch"] = &termAgent{sessions: map[string]*termSession{"s": {}}, holder: "s", free: free}
	if n := f.b.deliverQueued(context.Background(), "scratch"); n != 0 {
		t.Fatalf("%d sent while typing", n)
	}
	delete(f.b.term.agents, "scratch")
	if n := f.b.deliverQueued(context.Background(), "scratch"); n != 1 {
		t.Fatalf("%d sent after the release", n)
	}
}
