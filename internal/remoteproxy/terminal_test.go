package remoteproxy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/stevegeek/lever/v2/internal/termframe"
)

const termOp2 = "op2@x"

// fakeTermBroker stands in for the broker's terminal route: the ticket
// step answers size or err; each open gives a pipe whose far end the test
// drives.
type fakeTermBroker struct {
	mu        sync.Mutex
	err       error
	openErr   error
	tickets   []string
	opens     []string
	ends      chan net.Conn
	cols, row int
	// onOpen, when set, runs at the start of each Open.
	onOpen func()
}

func (f *fakeTermBroker) Ticket(_ context.Context, login, agent string) (int, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tickets = append(f.tickets, login+" "+agent)
	if f.err != nil {
		return 0, 0, f.err
	}
	return f.cols, f.row, nil
}

func (f *fakeTermBroker) History(_ context.Context, login, agent string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	return []byte("\x1b[31mold\x1b[0m of " + agent + " for " + login + "\n"), nil
}

func (f *fakeTermBroker) Open(_ context.Context, login, agent string) (io.ReadWriteCloser, error) {
	f.mu.Lock()
	onOpen := f.onOpen
	f.mu.Unlock()
	if onOpen != nil {
		onOpen()
	}
	f.mu.Lock()
	f.opens = append(f.opens, login+" "+agent)
	err := f.openErr
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	near, far := net.Pipe()
	f.ends <- far
	return near, nil
}

func (f *fakeTermBroker) opened() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.opens)
}

type termProxy struct {
	g     *gate
	fb    *fakeTermBroker
	srv   *httptest.Server
	mu    sync.Mutex
	lines []AuditLine
}

func (p *termProxy) audit() []AuditLine {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]AuditLine(nil), p.lines...)
}

func newTermProxy(t *testing.T) *termProxy {
	t.Helper()
	p := &termProxy{fb: &fakeTermBroker{cols: 120, row: 41, ends: make(chan net.Conn, 8)}}
	cfg := gateConfig(testServeHost)
	cfg.AllowedUsers = []string{chatOp, termOp2, "c@x"}
	cfg.Contacts = map[string][]string{"c@x": {"w1"}}
	cfg.Workers = []string{"w1", "w2"}
	cfg.Terminal = p.fb
	cfg.Audit = func(l AuditLine) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.lines = append(p.lines, l)
	}
	p.g = newTestHandler(cfg).(*gate)
	p.srv = httptest.NewServer(p.g)
	t.Cleanup(func() {
		p.g.closeHijacked()
		p.srv.Close()
	})
	return p
}

// ticket runs step 1 for login and agent.
func (p *termProxy) ticket(t *testing.T, login, agent string) (int, map[string]any) {
	t.Helper()
	rw := chatDo(p.g, login, "POST", "/lever/api/agents/"+agent+"/terminal",
		"Origin", "https://"+testServeHost, "Sec-Fetch-Site", "same-origin", "Content-Type", "application/json")
	var body map[string]any
	_ = json.Unmarshal(rw.Body.Bytes(), &body)
	return rw.Code, body
}

func (p *termProxy) mustTicket(t *testing.T, login, agent string) string {
	t.Helper()
	code, body := p.ticket(t, login, agent)
	tk, _ := body["ticket"].(string)
	if code != http.StatusOK || tk == "" {
		t.Fatalf("ticket: %d %v", code, body)
	}
	return tk
}

func termHeaders(login string) http.Header {
	h := http.Header{}
	h.Set("Origin", "https://"+testServeHost)
	h.Set("Sec-Fetch-Site", "same-origin")
	h.Set("Tailscale-User-Login", login)
	return h
}

func (p *termProxy) dial(t *testing.T, agent string, h http.Header, protocols ...string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return websocket.Dial(ctx, "ws"+strings.TrimPrefix(p.srv.URL, "http")+"/lever/api/agents/"+agent+"/terminal/ws", &websocket.DialOptions{
		Host: testServeHost, HTTPHeader: h, Subprotocols: protocols, CompressionMode: websocket.CompressionDisabled,
	})
}

func (p *termProxy) far(t *testing.T) net.Conn {
	t.Helper()
	select {
	case c := <-p.fb.ends:
		return c
	case <-time.After(5 * time.Second):
		t.Fatal("no broker stream")
		return nil
	}
}

// The ticket step: the broker's size, a fresh ticket; the broker's
// refusals keep their meaning; no terminal here answers 501.
func TestTerminalTicketRoute(t *testing.T) {
	p := newTermProxy(t)
	code, body := p.ticket(t, chatOp, "w1")
	tk, _ := body["ticket"].(string)
	if code != http.StatusOK || len(tk) != 43 || body["cols"] != float64(120) || body["rows"] != float64(41) {
		t.Fatalf("%d %v", code, body)
	}
	if tk2 := p.mustTicket(t, chatOp, "w1"); tk2 == tk {
		t.Fatal("the same ticket twice")
	}
	if len(p.fb.tickets) != 2 || p.fb.tickets[0] != chatOp+" w1" {
		t.Fatalf("broker asked %v", p.fb.tickets)
	}
	for _, c := range []struct {
		err  error
		code int
		word string
	}{
		{&TerminalError{Status: http.StatusConflict, Reason: "not-running"}, http.StatusConflict, "not-running"},
		{&TerminalError{Status: http.StatusNotFound}, http.StatusNotFound, "not-found"},
		{&TerminalError{Status: http.StatusForbidden}, http.StatusForbidden, "not-allowed"},
		{&TerminalError{Status: http.StatusTooManyRequests}, http.StatusTooManyRequests, "rate"},
		{&TerminalError{Status: http.StatusNotImplemented}, http.StatusNotImplemented, "not-built"},
		{&TerminalError{Status: http.StatusTeapot}, http.StatusBadGateway, "unavailable"},
		{errors.New("dial"), http.StatusBadGateway, "unavailable"},
	} {
		p.fb.mu.Lock()
		p.fb.err = c.err
		p.fb.mu.Unlock()
		if code, body := p.ticket(t, chatOp, "w1"); code != c.code || body["error"] != c.word || body["ticket"] != nil {
			t.Errorf("%v: %d %v", c.err, code, body)
		}
	}
	// A contact never reaches the broker.
	p.fb.mu.Lock()
	p.fb.err, p.fb.tickets = nil, nil
	p.fb.mu.Unlock()
	if code, _ := p.ticket(t, "c@x", "w1"); code != http.StatusForbidden || len(p.fb.tickets) != 0 {
		t.Fatalf("contact: %d %v", code, p.fb.tickets)
	}
	// A write from another origin.
	if rw := chatDo(p.g, chatOp, "POST", "/lever/api/agents/w1/terminal", "Origin", "https://evil.example", "Sec-Fetch-Site", "cross-site"); rw.Code != http.StatusForbidden {
		t.Fatalf("cross-site: %d", rw.Code)
	}
	cfg := gateConfig(testServeHost)
	if code, body := (&termProxy{g: newTestHandler(cfg).(*gate)}).ticket(t, chatOp, "w1"); code != http.StatusNotImplemented || body["error"] != "not-built" {
		t.Fatalf("no terminal: %d %v", code, body)
	}
}

// No upgrade without the Origin, with another, cross-site, without a
// ticket, with a used or late one, or one for another login or agent.
func TestTerminalSocketRefusals(t *testing.T) {
	p := newTermProxy(t)
	now := time.Now()
	var clockMu sync.Mutex
	p.g.term.now = func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return now }
	refused := func(name, agent string, h http.Header, protocols ...string) {
		t.Helper()
		c, resp, err := p.dial(t, agent, h, protocols...)
		if err == nil {
			_ = c.CloseNow()
			t.Errorf("%s: upgraded", name)
			return
		}
		if resp == nil || resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: %v", name, resp)
		}
	}
	with := func(f func(h http.Header)) http.Header {
		h := termHeaders(chatOp)
		f(h)
		return h
	}
	refused("no Origin", "w1", with(func(h http.Header) { h.Del("Origin") }), termProtocol, p.mustTicket(t, chatOp, "w1"))
	refused("another Origin", "w1", with(func(h http.Header) { h.Set("Origin", "https://evil.example") }), termProtocol, p.mustTicket(t, chatOp, "w1"))
	refused("http Origin", "w1", with(func(h http.Header) { h.Set("Origin", "http://"+testServeHost) }), termProtocol, p.mustTicket(t, chatOp, "w1"))
	refused("two Origins", "w1", with(func(h http.Header) { h.Add("Origin", "https://"+testServeHost) }), termProtocol, p.mustTicket(t, chatOp, "w1"))
	refused("cross-site", "w1", with(func(h http.Header) { h.Set("Sec-Fetch-Site", "cross-site") }), termProtocol, p.mustTicket(t, chatOp, "w1"))
	refused("same-site", "w1", with(func(h http.Header) { h.Set("Sec-Fetch-Site", "same-site") }), termProtocol, p.mustTicket(t, chatOp, "w1"))
	refused("no ticket", "w1", termHeaders(chatOp), termProtocol)
	refused("no protocol", "w1", termHeaders(chatOp), p.mustTicket(t, chatOp, "w1"))
	refused("a made-up ticket", "w1", termHeaders(chatOp), termProtocol, strings.Repeat("A", 43))
	refused("another login's ticket", "w1", termHeaders(chatOp), termProtocol, p.mustTicket(t, termOp2, "w1"))
	refused("another agent's ticket", "w1", termHeaders(chatOp), termProtocol, p.mustTicket(t, chatOp, "w2"))
	refused("a contact", "w1", termHeaders("c@x"), termProtocol, "x")
	tk := p.mustTicket(t, chatOp, "w1")
	clockMu.Lock()
	now = now.Add(31 * time.Second)
	clockMu.Unlock()
	refused("a late ticket", "w1", termHeaders(chatOp), termProtocol, tk)
	// A plain request with a good ticket starts nothing.
	plain := chatDo(p.g, chatOp, "GET", "/lever/api/agents/w1/terminal/ws", "Origin", "https://"+testServeHost,
		"Sec-Fetch-Site", "same-origin", "Sec-WebSocket-Protocol", termProtocol+", "+p.mustTicket(t, chatOp, "w1"))
	if plain.Code != http.StatusBadRequest {
		t.Errorf("plain GET: %d", plain.Code)
	}
	if n := p.fb.opened(); n != 0 {
		t.Fatalf("%d broker opens for refused sockets", n)
	}
	// A used ticket: the first socket opens, the second does not.
	tk = p.mustTicket(t, chatOp, "w1")
	c, _, err := p.dial(t, "w1", termHeaders(chatOp), termProtocol, tk)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	p.far(t)
	refused("a used ticket", "w1", termHeaders(chatOp), termProtocol, tk)
	// The broker's refusal answers before any upgrade.
	p.fb.mu.Lock()
	p.fb.openErr = &TerminalError{Status: http.StatusTooManyRequests}
	p.fb.mu.Unlock()
	if c, resp, err := p.dial(t, "w1", termHeaders(chatOp), termProtocol, p.mustTicket(t, chatOp, "w1")); err == nil || resp.StatusCode != http.StatusTooManyRequests {
		if c != nil {
			_ = c.CloseNow()
		}
		t.Fatalf("broker refusal: %v %v", err, resp)
	}
	for _, l := range p.audit() {
		b, _ := json.Marshal(l)
		if strings.Contains(string(b), tk) {
			t.Fatalf("an audit line holds the ticket: %s", b)
		}
	}
}

// The relay: binary messages are input frames, text messages control
// frames, and back; the broker's close reason reaches the page; one audit
// line for the socket.
func TestTerminalRelay(t *testing.T) {
	p := newTermProxy(t)
	tk := p.mustTicket(t, chatOp, "w1")
	c, resp, err := p.dial(t, "w1", termHeaders(chatOp), termProtocol, tk)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	if got := resp.Header.Values("Sec-WebSocket-Protocol"); len(got) != 1 || got[0] != termProtocol {
		t.Fatalf("protocol %q", got)
	}
	for k, vs := range resp.Header {
		for _, v := range vs {
			if strings.Contains(v, tk) {
				t.Fatalf("the ticket is in %s", k)
			}
		}
	}
	if resp.Header.Get("Sec-WebSocket-Extensions") != "" {
		t.Fatal("compression negotiated")
	}
	far := p.far(t)
	if p.fb.opens[0] != chatOp+" w1" {
		t.Fatalf("opened %v", p.fb.opens)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Write(ctx, websocket.MessageBinary, []byte("ls\r")); err != nil {
		t.Fatal(err)
	}
	if err := c.Write(ctx, websocket.MessageText, []byte(`{"type":"take"}`)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct {
		typ byte
		p   string
	}{{termframe.Input, "ls\r"}, {termframe.Control, `{"type":"take"}`}} {
		typ, got, err := termframe.Read(far, 0)
		if err != nil || typ != want.typ || string(got) != want.p {
			t.Fatalf("frame %c %q %v, want %c %q", typ, got, err, want.typ, want.p)
		}
	}
	go func() {
		_ = termframe.Write(far, termframe.Output, []byte("\x1b[1mscreen"))
		_ = termframe.Write(far, termframe.Control, []byte(`{"type":"state"}`))
		_ = termframe.Write(far, termframe.Close, []byte("resized"))
	}()
	typ, msg, err := c.Read(ctx)
	if err != nil || typ != websocket.MessageBinary || string(msg) != "\x1b[1mscreen" {
		t.Fatalf("output %v %q %v", typ, msg, err)
	}
	typ, msg, err = c.Read(ctx)
	if err != nil || typ != websocket.MessageText || string(msg) != `{"type":"state"}` {
		t.Fatalf("control %v %q %v", typ, msg, err)
	}
	_, _, err = c.Read(ctx)
	var ce websocket.CloseError
	if !errors.As(err, &ce) || ce.Reason != "resized" {
		t.Fatalf("close %v", err)
	}
	n := 0
	for _, l := range p.audit() {
		if strings.HasSuffix(l.Path, "/terminal/ws") {
			n++
			if l.Status != http.StatusSwitchingProtocols || l.Decision != DecisionAllow || l.Agent != "w1" {
				t.Errorf("socket line %+v", l)
			}
		}
	}
	if n != 1 {
		t.Fatalf("%d socket lines", n)
	}
}

// A message over 8 KiB closes the socket; the browser closing ends the
// broker's stream.
func TestTerminalBrowserEnds(t *testing.T) {
	p := newTermProxy(t)
	c, _, err := p.dial(t, "w1", termHeaders(chatOp), termProtocol, p.mustTicket(t, chatOp, "w1"))
	if err != nil {
		t.Fatal(err)
	}
	far := p.far(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = c.Write(ctx, websocket.MessageBinary, make([]byte, 9000))
	_ = far.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, _, err := termframe.Read(far, 0); err == nil {
		t.Fatal("an oversized message was relayed")
	}

	c, _, err = p.dial(t, "w1", termHeaders(chatOp), termProtocol, p.mustTicket(t, chatOp, "w1"))
	if err != nil {
		t.Fatal(err)
	}
	far = p.far(t)
	_ = c.Close(websocket.StatusNormalClosure, "")
	_ = far.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, _, err := termframe.Read(far, 0); err == nil {
		t.Fatal("the broker's stream outlived the socket")
	}
}

// A stopping proxy closes its sockets ("shutdown") and refuses new ones; a
// revoked login loses its socket.
func TestTerminalShutdownAndRevoke(t *testing.T) {
	p := newTermProxy(t)
	c, _, err := p.dial(t, "w1", termHeaders(chatOp), termProtocol, p.mustTicket(t, chatOp, "w1"))
	if err != nil {
		t.Fatal(err)
	}
	p.far(t)
	tk := p.mustTicket(t, chatOp, "w1")
	p.g.closeHijacked()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _, err = c.Read(ctx)
	var ce websocket.CloseError
	if !errors.As(err, &ce) || ce.Reason != "shutdown" {
		t.Fatalf("close %v", err)
	}
	if c, resp, err := p.dial(t, "w1", termHeaders(chatOp), termProtocol, tk); err == nil || resp.StatusCode != http.StatusServiceUnavailable {
		if c != nil {
			_ = c.CloseNow()
		}
		t.Fatalf("after shutdown: %v", resp)
	}

	q := newTermProxy(t)
	var mu sync.Mutex
	revoked := false
	q.g.cfg.LoginCurrent = func(string) error {
		mu.Lock()
		defer mu.Unlock()
		if revoked {
			return errors.New("removed")
		}
		return nil
	}
	q.g.revokeEvery = 10 * time.Millisecond
	c, _, err = q.dial(t, "w1", termHeaders(chatOp), termProtocol, q.mustTicket(t, chatOp, "w1"))
	if err != nil {
		t.Fatal(err)
	}
	q.far(t)
	mu.Lock()
	revoked = true
	mu.Unlock()
	if _, _, err := c.Read(ctx); err == nil {
		t.Fatal("a revoked login kept its socket")
	}
}

// With a terminal here, the stable link opens the terminal document.
func TestGoTerminalLinkOpensTheTerminal(t *testing.T) {
	p := newTermProxy(t)
	rw := goGet(p.g, chatOp, "/lever/go/w1/terminal")
	if rw.Code != http.StatusSeeOther || rw.Header().Get("Location") != "/lever/terminal/w1" {
		t.Fatalf("%d %q", rw.Code, rw.Header().Get("Location"))
	}
	if rw := goGet(p.g, "c@x", "/lever/go/w1/terminal"); rw.Code != http.StatusNotFound {
		t.Fatalf("contact: %d", rw.Code)
	}
}

func TestTicketFromAndCloseReason(t *testing.T) {
	for _, c := range []struct {
		hdr  []string
		want string
		ok   bool
	}{
		{[]string{"lever-term.v1, abc"}, "abc", true},
		{[]string{"abc, lever-term.v1"}, "abc", true},
		{[]string{"lever-term.v1", "abc"}, "abc", true},
		{[]string{"lever-term.v1"}, "", false},
		{[]string{"lever-term.v1, lever-term.v1"}, "", false},
		{[]string{"abc, def"}, "", false},
		{[]string{"lever-term.v1, abc, def"}, "", false},
		{[]string{"lever-term.v1, "}, "", false},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		for _, v := range c.hdr {
			r.Header.Add("Sec-WebSocket-Protocol", v)
		}
		got, ok := ticketFrom(r)
		if ok != c.ok || ok && got != c.want {
			t.Errorf("%q: %q %v", c.hdr, got, ok)
		}
	}
	for in, want := range map[string]string{"resized": "resized", "too fast": "too fast", "": "closed",
		"<script>": "closed", strings.Repeat("a", 33): "closed", "Resized": "closed"} {
		if got := closeReason([]byte(in)); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

// A stop that lands while a socket is opening (after the closing check,
// before the relay is listed) still ends that socket.
func TestTerminalShutdownDuringOpen(t *testing.T) {
	p := newTermProxy(t)
	p.fb.mu.Lock()
	p.fb.onOpen = func() {
		p.g.term.mu.Lock()
		p.g.term.closing = true
		p.g.term.mu.Unlock()
	}
	p.fb.mu.Unlock()
	c, _, err := p.dial(t, "w1", termHeaders(chatOp), termProtocol, p.mustTicket(t, chatOp, "w1"))
	if err != nil {
		t.Fatal(err)
	}
	p.far(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _, err = c.Read(ctx)
	var ce websocket.CloseError
	if !errors.As(err, &ce) || ce.Reason != "shutdown" {
		t.Fatalf("close %v", err)
	}
}

// The whole stop through Serve: an open socket is told "shutdown", its
// broker stream is closed, and Serve returns promptly.
func TestTerminalServeShutdown(t *testing.T) {
	p := newTermProxy(t)
	port := freePort(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pidPath := filepath.Join(t.TempDir(), "remote.pid")
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, ServeConfig{Port: port, Handler: p.g, PIDPath: pidPath}) }()
	waitFor(t, 2*time.Second, func() bool { return fileExists(pidPath) })
	dctx, dcancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer dcancel()
	c, _, err := websocket.Dial(dctx, "ws://127.0.0.1:"+strconv.Itoa(port)+"/lever/api/agents/w1/terminal/ws", &websocket.DialOptions{
		Host: testServeHost, HTTPHeader: termHeaders(chatOp), Subprotocols: []string{termProtocol, p.mustTicket(t, chatOp, "w1")},
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		t.Fatal(err)
	}
	far := p.far(t)
	start := time.Now()
	cancel()
	_, _, err = c.Read(dctx)
	var ce websocket.CloseError
	if !errors.As(err, &ce) || ce.Reason != "shutdown" {
		t.Fatalf("close %v", err)
	}
	_ = far.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.Copy(io.Discard, far); err != nil {
		t.Fatalf("the broker stream was not closed: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(7 * time.Second):
		t.Fatal("Serve did not return")
	}
	if d := time.Since(start); d > 7*time.Second {
		t.Fatalf("took %v", d)
	}
}
