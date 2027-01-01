package remoteproxy

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/stevegeek/lever/v2/internal/termframe"
)

// The web terminal, the proxy's side (plan 4.4, spike S5). Two steps:
//
//  1. POST /lever/api/agents/{agent}/terminal (an operator, sameOriginWrite):
//     the broker checks the login and the agent and gives the client's size;
//     the answer is {ticket, cols, rows}. The ticket is 32 random bytes,
//     good once, for 30 seconds, for this login and this agent.
//  2. GET /lever/api/agents/{agent}/terminal/ws, a WebSocket. This route
//     checks the Origin itself (neither the gate nor the WebSocket library
//     refuses a request without one), then the ticket, carried in
//     Sec-WebSocket-Protocol beside lever-term.v1 and never in the URL.
//     Then the broker's session is opened over the operator socket, and
//     only then is the socket upgraded. Any failure answers with no upgrade.
//
// From there the proxy only relays: a binary message is an Input frame, a
// text message a Control frame, and back. One audit line is written for the
// socket, never one for a frame, and no header of it (the ticket rides in
// Sec-WebSocket-Protocol) is ever logged.

// TerminalBackend reaches the broker's terminal route. A refusal is a
// *TerminalError.
type TerminalBackend interface {
	// Ticket asks the broker whether login may open agent's terminal now,
	// and the size the page draws at.
	Ticket(ctx context.Context, login, agent string) (cols, rows int, err error)
	// Open opens the session: a stream of termframe frames.
	Open(ctx context.Context, login, agent string) (io.ReadWriteCloser, error)
	// History is what scrolled off the agent's pane, then its screen, with
	// colour sequences.
	History(ctx context.Context, login, agent string) ([]byte, error)
}

// TerminalError is the broker's refusal: its status and its reason word.
type TerminalError struct {
	Status int
	Reason string
}

func (e *TerminalError) Error() string {
	return "terminal refused: " + http.StatusText(e.Status) + " " + e.Reason
}

// termProtocol is the one subprotocol answered; the ticket is never echoed.
const termProtocol = "lever-term.v1"

const (
	termTicketTTL = 30 * time.Second
	// termTicketMax bounds the tickets held at once; the broker's open
	// limits keep far fewer.
	termTicketMax = 256
	// termReadLimit is the largest message the browser may send.
	termReadLimit = 8 << 10
	termPing      = 30 * time.Second
	termPongWait  = 90 * time.Second
	// termBrokerWait bounds the broker's ticket step.
	termBrokerWait = 45 * time.Second
	// termShutdownWait is how long a stopping proxy waits for its sockets
	// to close.
	termShutdownWait = 3 * time.Second
)

// DecisionDenyTerminal audits a refused terminal request.
const DecisionDenyTerminal Decision = "deny-terminal"

type termTicket struct {
	login, agent string
	until        time.Time
	// mark is what the audit log says of a framed page's session (embed.go):
	// reasonWatchOnly, whose socket only watches, or reasonHubTyping; "" for
	// this instance's own pages.
	mark string
}

// termState is the gate's tickets and open sockets.
type termState struct {
	mu      sync.Mutex
	tickets map[string]termTicket
	open    map[*termRelay]struct{}
	closing bool
	relays  sync.WaitGroup
	// now is the tickets' clock (tests); nil is time.Now.
	now func() time.Time
}

type termRelay struct{ cancel context.CancelFunc }

func (t *termState) clock() time.Time {
	if t.now != nil {
		return t.now()
	}
	return time.Now()
}

// mintTerminalTicket issues a ticket for login and agent: once, 30 s.
func (g *gate) mintTerminalTicket(login, agent, mark string) string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	k := base64.RawURLEncoding.EncodeToString(b)
	t := &g.term
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.clock()
	if t.tickets == nil {
		t.tickets = map[string]termTicket{}
	}
	for key, tk := range t.tickets {
		if !now.Before(tk.until) {
			delete(t.tickets, key)
		}
	}
	if len(t.tickets) >= termTicketMax {
		// The oldest go first: a flood cannot keep a fresh ticket out.
		var oldest string
		for key, tk := range t.tickets {
			if oldest == "" || tk.until.Before(t.tickets[oldest].until) {
				oldest = key
			}
		}
		delete(t.tickets, oldest)
	}
	t.tickets[k] = termTicket{login: login, agent: agent, until: now.Add(termTicketTTL), mark: mark}
	return k
}

// spendTerminalTicket spends ticket whatever the outcome, and reports
// whether it was unused, in time, and for this login and agent, and its mark.
func (g *gate) spendTerminalTicket(ticket, login, agent string) (ok bool, mark string) {
	t := &g.term
	t.mu.Lock()
	defer t.mu.Unlock()
	tk, found := t.tickets[ticket]
	delete(t.tickets, ticket)
	return found && ticket != "" && tk.login == login && tk.agent == agent && t.clock().Before(tk.until), tk.mark
}

// ticketFrom reads Sec-WebSocket-Protocol: exactly lever-term.v1 and one
// other value, the ticket.
func ticketFrom(r *http.Request) (string, bool) {
	var vals []string
	for _, v := range r.Header.Values("Sec-WebSocket-Protocol") {
		for _, p := range strings.Split(v, ",") {
			vals = append(vals, strings.TrimSpace(p))
		}
	}
	if len(vals) != 2 {
		return "", false
	}
	switch termProtocol {
	case vals[0]:
		return vals[1], vals[1] != termProtocol && vals[1] != ""
	case vals[1]:
		return vals[0], vals[0] != termProtocol && vals[0] != ""
	}
	return "", false
}

// terminalRefusal maps a broker refusal to the page's status and word.
func terminalRefusal(err error) (int, string) {
	var te *TerminalError
	if !errors.As(err, &te) {
		return http.StatusBadGateway, "unavailable"
	}
	switch te.Status {
	case http.StatusForbidden:
		return http.StatusForbidden, "not-allowed"
	case http.StatusNotFound:
		return http.StatusNotFound, "not-found"
	case http.StatusConflict:
		return http.StatusConflict, "not-running"
	case http.StatusTooManyRequests:
		return http.StatusTooManyRequests, "rate"
	case http.StatusNotImplemented:
		return http.StatusNotImplemented, "not-built"
	}
	return http.StatusBadGateway, "unavailable"
}

// serveTerminalTicket answers step 1. With mark reasonWatchOnly the session
// can never type.
func (g *gate) serveTerminalTicket(w http.ResponseWriter, r *http.Request, line *AuditLine, login, agent, mark string) {
	line.Agent = agent
	refuse := func(status int, word string) {
		line.Reason = word
		g.answerWakeJSON(w, r, line, DecisionDenyTerminal, status, map[string]string{"error": word})
	}
	if g.cfg.Terminal == nil {
		refuse(http.StatusNotImplemented, "not-built")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), termBrokerWait)
	defer cancel()
	cols, rows, err := g.cfg.Terminal.Ticket(ctx, login, agent)
	if err != nil {
		refuse(terminalRefusal(err))
		return
	}
	if cols < 1 || cols > 500 || rows < 1 || rows > 500 {
		refuse(http.StatusBadGateway, "unavailable")
		return
	}
	line.Reason = mark
	g.answerChatJSON(w, r, line, DecisionAllow, http.StatusOK, struct {
		Ticket string `json:"ticket"`
		Cols   int    `json:"cols"`
		Rows   int    `json:"rows"`
		// Typing: the session may ask for the keyboard.
		Typing bool `json:"typing"`
	}{g.mintTerminalTicket(login, agent, mark), cols, rows, mark != reasonWatchOnly})
}

// serveTerminalHistory answers the pane's history, for a page to scroll back
// in. It is read apart from the session, so one that only watches has it too
// and nobody else's screen moves.
func (g *gate) serveTerminalHistory(w http.ResponseWriter, r *http.Request, line *AuditLine, login, agent string) {
	line.Agent = agent
	refuse := func(status int, word string) {
		line.Reason = word
		g.answerWakeJSON(w, r, line, DecisionDenyTerminal, status, map[string]string{"error": word})
	}
	if g.cfg.Terminal == nil {
		refuse(http.StatusNotImplemented, "not-built")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), termBrokerWait)
	defer cancel()
	text, err := g.cfg.Terminal.History(ctx, login, agent)
	if err != nil {
		refuse(terminalRefusal(err))
		return
	}
	g.answerChat(w, line, DecisionAllow, http.StatusOK, func() { w.Header().Set("Cache-Control", "no-store") }, text, r)
}

// serveTerminalSocket answers step 2.
func (g *gate) serveTerminalSocket(w http.ResponseWriter, r *http.Request, line *AuditLine, login, agent string) {
	line.Agent = agent
	refuse := func(status int, decision Decision, word string) {
		line.Reason = word
		g.answerPlain(w, r, line, decision, status, word)
	}
	// The route's own Origin check (spike S5): exactly one Origin, the
	// serve origin, and Sec-Fetch-Site same-origin when sent. Without it
	// any page open on an operator's device could open a terminal.
	if !sameOriginWrite(r, g.cfg.ServeHost) {
		refuse(http.StatusForbidden, DecisionDenyOrigin, "origin")
		return
	}
	if g.cfg.Terminal == nil {
		refuse(http.StatusNotImplemented, DecisionDenyTerminal, "not-built")
		return
	}
	// Only a WebSocket handshake reaches the broker: no exec starts for a
	// plain request.
	if !upgradeTo(r.Header, "websocket") {
		refuse(http.StatusBadRequest, DecisionDenyTerminal, "upgrade")
		return
	}
	ticket, ok := ticketFrom(r)
	mark := ""
	if ok {
		ok, mark = g.spendTerminalTicket(ticket, login, agent)
	}
	if !ok {
		refuse(http.StatusForbidden, DecisionDenyTerminal, "ticket")
		return
	}
	g.term.mu.Lock()
	closing := g.term.closing
	if !closing {
		g.term.relays.Add(1)
	}
	g.term.mu.Unlock()
	if closing {
		refuse(http.StatusServiceUnavailable, DecisionDenyTerminal, "unavailable")
		return
	}
	defer g.term.relays.Done()
	// The broker's session opens first: its refusal answers before any
	// upgrade. The request's context ends it if the login is revoked.
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stream, err := g.cfg.Terminal.Open(ctx, login, agent)
	if err != nil {
		status, word := terminalRefusal(err)
		refuse(status, DecisionDenyTerminal, word)
		return
	}
	defer stream.Close()
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		Subprotocols:    []string{termProtocol},
		OriginPatterns:  []string{"https://" + g.cfg.ServeHost},
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		// Accept answered the request itself.
		line.Decision, line.Status, line.Reason = DecisionDenyTerminal, http.StatusBadRequest, "upgrade"
		g.audit(*line)
		return
	}
	if c.Subprotocol() != termProtocol {
		_ = c.Close(websocket.StatusPolicyViolation, "protocol")
		line.Decision, line.Status, line.Reason = DecisionDenyTerminal, http.StatusSwitchingProtocols, "protocol"
		g.audit(*line)
		return
	}
	c.SetReadLimit(termReadLimit)
	line.Decision, line.Status = DecisionAllow, http.StatusSwitchingProtocols
	line.Reason = mark
	g.audit(*line)

	relay := &termRelay{cancel: cancel}
	g.term.mu.Lock()
	if g.term.open == nil {
		g.term.open = map[*termRelay]struct{}{}
	}
	g.term.open[relay] = struct{}{}
	// closeHijacked may have run since the check above: it cancelled the
	// relays it found, and this one is ended the same way.
	if g.term.closing {
		cancel()
	}
	g.term.mu.Unlock()
	defer func() {
		g.term.mu.Lock()
		delete(g.term.open, relay)
		g.term.mu.Unlock()
	}()
	g.relayTerminal(ctx, c, stream, mark == reasonWatchOnly)
}

// relayTerminal carries frames between the browser's socket and the
// broker's stream until either ends, ctx ends (a revoked login, a proxy
// stopping), or the browser stops answering pings. With watch nothing the
// browser sends reaches the broker, whatever the page does: no key, and no
// control that asks for the keyboard.
func (g *gate) relayTerminal(ctx context.Context, c *websocket.Conn, stream io.ReadWriteCloser, watch bool) {
	// The socket's own calls get a context ctx does not end: the library
	// drops the connection when a Read's context ends, and the page must
	// get the close reason first.
	ioCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// reason is the close reason; "" when the browser went first.
	ended := make(chan string, 3)
	go func() { // browser -> broker
		for {
			typ, msg, err := c.Read(ioCtx)
			if err != nil {
				ended <- ""
				return
			}
			if watch {
				continue
			}
			ft := termframe.Input
			if typ == websocket.MessageText {
				ft = termframe.Control
			}
			// A broker applying backpressure blocks this write, and so
			// the socket is not read meanwhile.
			if termframe.Write(stream, ft, msg) != nil {
				ended <- "closed"
				return
			}
		}
	}()
	go func() { // broker -> browser
		for {
			typ, p, err := termframe.Read(stream, 0)
			if err != nil {
				ended <- "closed"
				return
			}
			switch typ {
			case termframe.Output:
				err = c.Write(ioCtx, websocket.MessageBinary, p)
			case termframe.Control:
				err = c.Write(ioCtx, websocket.MessageText, p)
			case termframe.Close:
				ended <- closeReason(p)
				return
			}
			if err != nil {
				ended <- ""
				return
			}
		}
	}()
	go func() { // a ping every 30 s; no answer in 90 s closes
		t := time.NewTicker(termPing)
		defer t.Stop()
		for {
			select {
			case <-ioCtx.Done():
				return
			case <-t.C:
			}
			pctx, pcancel := context.WithTimeout(ioCtx, termPongWait)
			err := c.Ping(pctx)
			pcancel()
			if err != nil {
				ended <- "timeout"
				return
			}
		}
	}()
	var reason string
	select {
	case reason = <-ended:
	case <-ctx.Done():
		reason = "closed"
		g.term.mu.Lock()
		if g.term.closing {
			reason = "shutdown"
		}
		g.term.mu.Unlock()
	}
	_ = stream.Close()
	if reason == "" {
		_ = c.CloseNow()
		return
	}
	_ = c.Close(websocket.StatusNormalClosure, reason)
}

// closeReason is the broker's reason as the page may read it: a short
// printable word, else "closed".
func closeReason(p []byte) string {
	if len(p) == 0 || len(p) > 32 {
		return "closed"
	}
	for _, b := range p {
		if b != ' ' && b != '-' && (b < 'a' || b > 'z') {
			return "closed"
		}
	}
	return string(p)
}

// closeHijacked ends every terminal socket and refuses new ones: a
// hijacked connection outlives http.Server.Shutdown (spike S5).
func (g *gate) closeHijacked() {
	t := &g.term
	t.mu.Lock()
	t.closing = true
	for r := range t.open {
		r.cancel()
	}
	t.mu.Unlock()
	done := make(chan struct{})
	go func() {
		t.relays.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(termShutdownWait):
	}
}

// upgradeTo reports a request asking to switch to proto: Connection holds
// the token upgrade and Upgrade names proto.
func upgradeTo(h http.Header, proto string) bool {
	conn := false
	for _, v := range h.Values("Connection") {
		for _, t := range strings.Split(v, ",") {
			conn = conn || strings.EqualFold(strings.TrimSpace(t), "upgrade")
		}
	}
	return conn && strings.EqualFold(strings.TrimSpace(h.Get("Upgrade")), proto)
}
