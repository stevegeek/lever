package chatserver

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/stevegeek/lever/internal/identity"
)

// The central transport (plan 1.6): TLS 1.3 only, a certificate on both
// sides, no certificate authority and no trust in host names. Each side
// presents a self-signed certificate made from its identity key
// (identity.TLSCertificate). The server accepts a client only when the
// certificate's key is the key of a pinned instance card, and the caller is
// then that pinned pair of UUID and key for every check that follows.
//
// The pin is checked in VerifyConnection, which Go runs on every handshake,
// a resumed one included; session tickets are off anyway, so no session
// resumes (spike S4). HTTP/1.1 only (ALPN http/1.1).
//
// The listener is reachable before any authentication, so the transport
// bounds what an unauthenticated peer can hold: a handshake has handshakeWait
// to finish, one address holds at most maxPerAddr handshakes still
// unproved, and at most maxHandshakes handshakes run at once. A proved
// connection leaves that count: its instance's quota (Quota.Conns) bounds
// it. The server's address must not be reachable from agents' egress: an
// agent that could reach it could spend these handshake slots. Handshakes
// run in parallel, off http.Server's one accept loop, and only proved
// connections reach Accept, from a queue: one slow client holds up nobody.
//
// A keyed server (New) runs the same transport over its Unix listener
// (newUnixTLS), behind the peer-user check, with the supervising
// instance's key as its one pin. There the group is the peer's process id
// as the kernel reports it, never an address the peer chose: one process
// holds at most maxPerPeer unproved handshakes, all of them together at
// most maxLocalHandshakes (fewer than maxLocalConns, so proved connections
// always have slots left), each for localHandshakeWait.
//
// After the handshake each instance holds at most its quota of connections
// (Quota.Conns), and from one address group (an IPv4 address or an IPv6
// /64) at a time: a proved connection from a second group while the first
// holds any is refused and logged
// (plan 2.3, a copied state directory on another host signs as the same
// instance). An instance whose address changes is refused until its old
// connections close (the server's idle timeout, 2 minutes).

// handshakeWait bounds one TLS handshake, and localHandshakeWait one over
// the Unix socket; variables for tests.
var (
	handshakeWait      = 10 * time.Second
	localHandshakeWait = 2 * time.Second
)

const (
	// maxPerAddr bounds the unproved handshakes of one address group.
	maxPerAddr = 8
	// maxHandshakes bounds the handshakes running at once. An attacker
	// needs maxHandshakes/maxPerAddr addresses (IPv6 /64 networks) to hold
	// them all, for handshakeWait at a time.
	maxHandshakes = 256
	// acceptBacklog is how many proved connections wait for Accept.
	acceptBacklog = 16
	// maxPerPeer bounds the unproved handshakes of the supervising
	// process (the child's parent) over the Unix socket, and
	// maxLocalHandshakes all of them. maxPerPeer of them are kept for the
	// supervising process: every other process of the user shares the
	// rest (maxOtherHandshakes), at most maxOtherPerPeer each, so other
	// processes, however many, never hold the supervisor's slots.
	maxPerPeer         = 4
	maxLocalHandshakes = maxLocalConns / 2
	maxOtherHandshakes = maxLocalHandshakes - maxPerPeer
	maxOtherPerPeer    = 2
)

// ALPN is the one application protocol both sides offer.
const ALPN = "http/1.1"

type tlsTransport struct {
	raw      net.Listener
	conf     *tls.Config
	src      pinSource
	requests bool                      // an unknown key may connect, to send a request
	conns    func(instance string) int // an instance's connection quota
	unix     bool                      // raw is the Unix listener (newUnixTLS)
	parent   string                    // on unix: the supervising process's group ("pid N"), or ""

	ready chan net.Conn
	done  chan struct{}
	shake chan struct{} // handshake slots
	wg    sync.WaitGroup

	mu       sync.Mutex
	perAddr  map[string]int        // address group -> handshakes not yet proved
	others   int                   // on unix: handshakes not yet proved of processes other than parent
	byInst   map[string]int        // instance -> proved connections
	instAddr map[string]string     // instance -> the address group its connections come from
	open     map[*tlsConn]struct{} // proved connections not yet closed
	pending  map[net.Conn]struct{} // connections still handshaking
	shown    map[string]*logMark   // log cause -> when it was last logged, and how often since
	once     sync.Once
	closeErr error
}

// ServerTLSConfig is the server side of the central transport: TLS 1.3
// only, a client certificate required, the client's key pinned in
// VerifyConnection, tickets off, HTTP/1.1. pins must have passed
// identity.CheckPins.
func ServerTLSConfig(self *identity.Identity, pins []identity.Pin) (*tls.Config, error) {
	return serverTLSConfig(self, staticPins(append([]identity.Pin(nil), pins...)), false, nil)
}

// pinSource is the pins a server serves now: fixed for a static list, and
// changing for a registry.
type pinSource interface{ Pins() []identity.Pin }

type staticPins []identity.Pin

func (s staticPins) Pins() []identity.Pin { return s }

// clientKey is the one Ed25519 key of a handshake's certificate, or nil.
func clientKey(cs tls.ConnectionState) ed25519.PublicKey {
	if len(cs.PeerCertificates) != 1 {
		return nil
	}
	key, ok := cs.PeerCertificates[0].PublicKey.(ed25519.PublicKey)
	if !ok || len(key) != ed25519.PublicKeySize || identity.LowOrderKey(key) {
		return nil
	}
	return key
}

// serverTLSConfig is ServerTLSConfig over a pin source. With requests, a
// client whose key is not pinned still completes the handshake: the server
// then serves it the one route that takes a connection request, and no other.
// refused, when set, counts the key of each handshake refused for a key no
// pin lists (GET /v1/status).
func serverTLSConfig(self *identity.Identity, src pinSource, requests bool, refused func(ed25519.PublicKey)) (*tls.Config, error) {
	cert, err := self.TLSCertificate()
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		MinVersion:             tls.VersionTLS13,
		MaxVersion:             tls.VersionTLS13,
		Certificates:           []tls.Certificate{cert},
		ClientAuth:             tls.RequireAnyClientCert,
		SessionTicketsDisabled: true,
		NextProtos:             []string{ALPN},
		VerifyConnection: func(cs tls.ConnectionState) error {
			if _, ok := pinOf(cs, src.Pins()); ok {
				return nil
			}
			if requests && clientKey(cs) != nil {
				return nil
			}
			if key := clientKey(cs); key != nil && refused != nil {
				refused(key)
			}
			return errors.New("chatserver: the client's key is not pinned")
		},
	}, nil
}

// ClientTLSConfig is the client side: TLS 1.3 only, the instance's own
// certificate, and the server's key pinned in VerifyConnection. There is no
// certificate authority and no host name check: the key is the identity.
func ClientTLSConfig(self *identity.Identity, server identity.Pin) (*tls.Config, error) {
	cert, err := self.TLSCertificate()
	if err != nil {
		return nil, err
	}
	pins := []identity.Pin{server}
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		MaxVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{cert},
		// No CA and no name: VerifyConnection checks the pinned key, on
		// every handshake.
		InsecureSkipVerify: true,
		NextProtos:         []string{ALPN},
		VerifyConnection: func(cs tls.ConnectionState) error {
			if _, ok := pinOf(cs, pins); !ok {
				return errors.New("chatclient: the chat server's key is not the pinned one")
			}
			if cs.NegotiatedProtocol != ALPN {
				return errors.New("chatclient: the chat server did not agree to HTTP/1.1")
			}
			return nil
		},
	}, nil
}

// pinOf is the pin whose key is the peer's: exactly one certificate, an
// Ed25519 key, pinned.
func pinOf(cs tls.ConnectionState, pins []identity.Pin) (identity.Pin, bool) {
	if len(cs.PeerCertificates) != 1 {
		return identity.Pin{}, false
	}
	return pinOfCert(cs.PeerCertificates[0], pins)
}

func pinOfCert(c *x509.Certificate, pins []identity.Pin) (identity.Pin, bool) {
	key, ok := c.PublicKey.(ed25519.PublicKey)
	if !ok || len(key) != ed25519.PublicKeySize {
		return identity.Pin{}, false
	}
	return identity.PinByKey(pins, key)
}

// listenTLS binds addr for the pinned instances (the compat Listen).
// conns is each instance's connection quota.
func listenTLS(addr string, self *identity.Identity, src pinSource, requests bool, conns func(string) int, refused func(ed25519.PublicKey)) (*tlsTransport, error) {
	conf, err := serverTLSConfig(self, src, requests, refused)
	if err != nil {
		return nil, err
	}
	raw, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("chatserver: listen: %w", err)
	}
	return newTLSTransport(raw, conf, src, requests, conns, false), nil
}

// newTLSTransport serves TLS on raw, a listener its caller bound: a TCP
// listener, or the peer-checked Unix listener (unix). Connections of the
// one are never callers of the other.
func newTLSTransport(raw net.Listener, conf *tls.Config, src pinSource, requests bool, conns func(string) int, unix bool) *tlsTransport {
	shakes := maxHandshakes
	if unix {
		shakes = maxLocalHandshakes
	}
	t := &tlsTransport{
		raw: raw, conf: conf, src: src, requests: requests, conns: conns, unix: unix,
		ready: make(chan net.Conn, acceptBacklog), done: make(chan struct{}),
		shake:   make(chan struct{}, shakes),
		perAddr: map[string]int{}, byInst: map[string]int{}, instAddr: map[string]string{},
		open: map[*tlsConn]struct{}{}, pending: map[net.Conn]struct{}{}, shown: map[string]*logMark{},
	}
	t.wg.Add(1)
	go t.acceptLoop()
	return t
}

// Addr is the bound address (for a test that listens on port 0).
func (t *tlsTransport) Addr() net.Addr { return t.raw.Addr() }

func (t *tlsTransport) Listener() net.Listener { return (*tlsListener)(t) }

func (t *tlsTransport) Caller(c net.Conn) (Caller, bool) {
	tc, ok := c.(*tlsConn)
	if !ok || tc.t != t {
		return Caller{}, false
	}
	if tc.pending {
		return Caller{Key: tc.pin.Key, Pending: true}, true
	}
	return Caller{Instance: tc.pin.ID, Key: tc.pin.Key, Unix: t.unix}, true
}

// dropPending closes the pending connections of key (its request was
// answered): the instance connects again and is served, or refused.
func (t *tlsTransport) dropPending(key ed25519.PublicKey) {
	t.mu.Lock()
	var cs []*tlsConn
	for c := range t.open {
		if c.pending && c.pin.Key.Equal(key) {
			cs = append(cs, c)
		}
	}
	t.mu.Unlock()
	for _, c := range cs {
		_ = c.Close()
	}
}

// dropInstance closes every connection of instance id (a revoked one).
func (t *tlsTransport) dropInstance(id string) {
	t.mu.Lock()
	var cs []*tlsConn
	for c := range t.open {
		if !c.pending && c.pin.ID == id {
			cs = append(cs, c)
		}
	}
	t.mu.Unlock()
	for _, c := range cs {
		_ = c.Close()
	}
}

// stop stops accepting: it closes the socket and every connection still
// handshaking or waiting for Accept, and waits for the handshakes to end.
// Proved connections http.Server holds stay open, so a Shutdown finishes
// the requests under way.
func (t *tlsTransport) stop() error {
	t.once.Do(func() {
		close(t.done)
		if err := t.raw.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.closeErr = err
		}
		t.mu.Lock()
		for c := range t.pending {
			_ = c.Close()
		}
		t.mu.Unlock()
		t.wg.Wait()
	drain:
		for {
			select {
			case c := <-t.ready:
				_ = c.Close()
			default:
				break drain
			}
		}
	})
	return t.closeErr
}

// Close stops accepting and closes every proved connection left open.
func (t *tlsTransport) Close() error {
	err := t.stop()
	t.mu.Lock()
	left := make([]*tlsConn, 0, len(t.open))
	for c := range t.open {
		left = append(left, c)
	}
	t.mu.Unlock()
	for _, c := range left {
		_ = c.Close()
	}
	return err
}

func (t *tlsTransport) acceptLoop() {
	defer t.wg.Done()
	for {
		c, err := t.raw.Accept()
		if err != nil {
			select {
			case <-t.done:
				return
			default:
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			if errors.Is(err, net.ErrClosed) {
				return
			}
			// A transient failure (too many open files): wait a little.
			t.mu.Lock()
			n, show := t.rateLogLocked("accept")
			t.mu.Unlock()
			if show {
				slog.Warn("chat server: accept failed", "err", err, "count", n)
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		ip := hostOf(c.RemoteAddr())
		group := addrGroup(ip)
		if t.unix {
			// The peer binds its own address: the kernel's word only.
			ip = "unix"
			if pc, ok := c.(*provedConn); ok {
				ip = "pid " + strconv.Itoa(pc.pid)
			}
			group = ip
		}
		if !t.admit(group) {
			_ = c.Close()
			continue
		}
		select {
		case t.shake <- struct{}{}:
		default:
			t.mu.Lock()
			n, show := t.rateLogLocked("handshakes")
			t.mu.Unlock()
			if show {
				slog.Warn("chat server: refused connections: too many handshakes at once", "limit", cap(t.shake), "count", n)
			}
			t.release(group)
			_ = c.Close()
			continue
		}
		t.mu.Lock()
		select {
		case <-t.done:
			// stop has swept pending already: this one would outlive it.
			t.mu.Unlock()
			<-t.shake
			t.release(group)
			_ = c.Close()
			return
		default:
		}
		t.pending[c] = struct{}{}
		t.wg.Add(1)
		t.mu.Unlock()
		go t.handshake(c, ip, group)
	}
}

// admit counts a new connection from an address group, or refuses it over
// maxPerAddr (maxPerPeer on the Unix socket).
func (t *tlsTransport) admit(ip string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	limit := maxPerAddr
	other := t.unix && ip != t.parent
	switch {
	case other:
		limit = maxOtherPerPeer
		if t.others >= maxOtherHandshakes {
			limit = 0
		}
	case t.unix:
		limit = maxPerPeer
	}
	if t.perAddr[ip] >= limit {
		if n, show := t.rateLogLocked("admit"); show && t.unix {
			slog.Warn("chat server: refused connections: too many handshakes of one process, or of processes other than the supervisor", "group", ip, "count", n)
		}
		return false
	}
	t.perAddr[ip]++
	if other {
		t.others++
	}
	return true
}

func (t *tlsTransport) release(ip string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.releaseLocked(ip)
}

func (t *tlsTransport) releaseLocked(ip string) {
	if t.unix && ip != t.parent && t.others > 0 {
		t.others--
	}
	if t.perAddr[ip]--; t.perAddr[ip] <= 0 {
		delete(t.perAddr, ip)
	}
}

// handshake proves one connection and queues it for Accept, or closes it.
func (t *tlsTransport) handshake(c net.Conn, ip, group string) {
	defer t.wg.Done()
	tc := tls.Server(c, t.conf)
	wait := handshakeWait
	if t.unix {
		wait = localHandshakeWait
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	_ = c.SetDeadline(time.Now().Add(wait))
	err := tc.HandshakeContext(ctx)
	cancel()
	t.mu.Lock()
	delete(t.pending, c)
	t.mu.Unlock()
	// The handshake is over: its slot is free before any close, which may
	// wait to send an alert.
	<-t.shake
	var pin identity.Pin
	ok := false
	if err == nil {
		_ = c.SetDeadline(time.Time{})
		pin, ok = pinOf(tc.ConnectionState(), t.src.Pins())
		if !ok && t.requests {
			if key := clientKey(tc.ConnectionState()); key != nil {
				t.handshakePending(tc, key, ip, group)
				return
			}
		}
	}
	if !ok {
		// A refused handshake is the ordinary lot of a listener on the
		// network: logged at debug, never with what the peer sent.
		slog.Debug("chat server: a handshake failed", "addr", ip)
		_ = c.Close()
		t.release(group)
		return
	}
	pc, why, n := t.prove(tc, pin, group)
	if pc == nil {
		_ = c.Close()
		t.release(group)
		if why != "" {
			slog.Warn("chat server: refused connections of "+pin.ID+": "+why, "addr", ip, "count", n)
		}
		return
	}
	select {
	case t.ready <- pc:
	case <-t.done:
		_ = pc.Close()
	}
}

// Bounds on the connections of keys the server does not know yet.
const (
	// maxPendingConns bounds them across all addresses.
	maxPendingConns = 16
	// maxPendingPerAddr bounds them for one address group.
	maxPendingPerAddr = 2
)

// pendingLifetime is how long a connection of an unknown key lives; a
// variable for tests.
var pendingLifetime = 30 * time.Second

// handshakePending queues a connection whose key is not pinned, which may
// send a request and nothing else.
func (t *tlsTransport) handshakePending(tc *tls.Conn, key ed25519.PublicKey, ip, group string) {
	t.mu.Lock()
	acct := "pending:" + group
	total := 0
	for k, n := range t.byInst {
		if len(k) > 8 && k[:8] == "pending:" {
			total += n
		}
	}
	if t.byInst[acct] >= maxPendingPerAddr || total >= maxPendingConns {
		n, show := t.rateLogLocked("pending\x00" + group)
		t.mu.Unlock()
		if show {
			slog.Warn("chat server: refused requests: too many connections from unknown instances", "addr", ip, "count", n)
		}
		_ = tc.Close()
		t.release(group)
		return
	}
	t.byInst[acct]++
	t.releaseLocked(group)
	pc := &tlsConn{Conn: tc, pin: identity.Pin{Key: key}, t: t, pending: true, acct: acct}
	t.open[pc] = struct{}{}
	// A request is one round trip: an unknown key does not hold a connection
	// for longer, so it cannot hold the few there are.
	pc.timer.Store(time.AfterFunc(pendingLifetime, func() { _ = pc.Close() }))
	t.mu.Unlock()
	select {
	case t.ready <- pc:
	case <-t.done:
		_ = pc.Close()
	}
}

// prove applies the per-instance limits to a connection whose key is pin's:
// its connection quota, and one address group at a time. A proved
// connection leaves the per-address count of unproved handshakes: the
// instance's quota (Quota.Conns) bounds it from then on. why is the
// refusal, and n how many such refusals it stands for; why is "" when it
// was logged less than a minute ago.
func (t *tlsTransport) prove(tc *tls.Conn, pin identity.Pin, group string) (*tlsConn, string, int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if a, there := t.instAddr[pin.ID]; there && a != group {
		n, show := t.rateLogLocked("addr\x00" + pin.ID)
		if !show {
			return nil, "", 0
		}
		return nil, "it already has connections from " + a + "; one instance is served from one address at a time " +
			"(two hosts with one identity: a copied state directory?)", n
	}
	if limit := t.conns(pin.ID); t.byInst[pin.ID] >= limit {
		n, show := t.rateLogLocked("conns\x00" + pin.ID)
		if !show {
			return nil, "", 0
		}
		return nil, fmt.Sprintf("it holds its %d connections", limit), n
	}
	t.byInst[pin.ID]++
	t.instAddr[pin.ID] = group
	t.releaseLocked(group)
	pc := &tlsConn{Conn: tc, pin: pin, t: t, acct: pin.ID}
	t.open[pc] = struct{}{}
	return pc, "", 0
}

// logMark is one log cause's last line and the refusals since.
type logMark struct {
	at time.Time
	n  int
}

// rateLogLocked counts one refusal of cause and reports whether to log it:
// once a minute per cause, with the count of refusals that line stands
// for. Caller holds t.mu.
func (t *tlsTransport) rateLogLocked(cause string) (int, bool) {
	return rateLog(t.shown, cause)
}

// rateLog is rateLogLocked over shown; its caller holds the lock that
// guards shown.
func rateLog(shown map[string]*logMark, cause string) (int, bool) {
	now := time.Now()
	m := shown[cause]
	if m == nil {
		m = &logMark{}
		shown[cause] = m
	}
	m.n++
	if !m.at.IsZero() && now.Sub(m.at) < time.Minute {
		return 0, false
	}
	n := m.n
	m.at, m.n = now, 0
	return n, true
}

// closed releases a proved connection's counts.
func (t *tlsTransport) closed(c *tlsConn) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.open, c)
	if t.byInst[c.acct]--; t.byInst[c.acct] <= 0 {
		delete(t.byInst, c.acct)
		delete(t.instAddr, c.acct)
	}
}

// addrGroup is the key the per-address limit counts by: the IP itself for
// IPv4, its /64 network for IPv6, which one holder usually has whole.
func addrGroup(ip string) string {
	p := net.ParseIP(ip)
	if p == nil || p.To4() != nil {
		return ip
	}
	return p.Mask(net.CIDRMask(64, 128)).String() + "/64"
}

// hostOf is the IP of a TCP address, without the port.
func hostOf(a net.Addr) string {
	if a == nil {
		return "" // an accepted Unix connection has no peer address
	}
	if ta, ok := a.(*net.TCPAddr); ok {
		return ta.IP.String()
	}
	h, _, err := net.SplitHostPort(a.String())
	if err != nil {
		return a.String()
	}
	return h
}

// tlsListener is the transport as http.Server sees it: Accept answers only
// proved connections.
type tlsListener tlsTransport

func (l *tlsListener) Accept() (net.Conn, error) {
	t := (*tlsTransport)(l)
	select {
	case c := <-t.ready:
		return c, nil
	case <-t.done:
		return nil, net.ErrClosed
	}
}

func (l *tlsListener) Close() error { return (*tlsTransport)(l).stop() }

func (l *tlsListener) Addr() net.Addr { return l.raw.Addr() }

// tlsConn is a connection the transport proved: its type is the proof, and
// pin is who it is.
type tlsConn struct {
	*tls.Conn
	pin  identity.Pin
	t    *tlsTransport
	once sync.Once
	// pending: the key is not pinned; it may only send a request. acct is
	// the key its connections are counted under.
	pending bool
	acct    string
	timer   atomic.Pointer[time.Timer] // ends a pending connection
}

func (c *tlsConn) Close() error {
	if tm := c.timer.Load(); tm != nil {
		tm.Stop()
	}
	err := c.Conn.Close()
	c.once.Do(func() { c.t.closed(c) })
	return err
}
