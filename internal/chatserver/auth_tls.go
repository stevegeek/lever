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
	"sync"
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
// to finish, one address holds at most maxPerAddr connections (handshaking
// or proved), and at most maxHandshakes handshakes run at once. Handshakes
// run in parallel, off http.Server's one accept loop, and only proved
// connections reach Accept, from a queue: one slow client holds up nobody.
//
// After the handshake each instance holds at most its quota of connections
// (Quota.Conns), and from one source address at a time: a proved connection
// from a second address while the first holds any is refused and logged
// (plan 2.3, a copied state directory on another host signs as the same
// instance). An instance whose address changes is refused until its old
// connections close (the server's idle timeout, 2 minutes).

// handshakeWait bounds one TLS handshake; a variable for tests.
var handshakeWait = 10 * time.Second

const (
	// maxPerAddr bounds the connections of one source address.
	maxPerAddr = 8
	// maxHandshakes bounds the handshakes running at once. An attacker
	// needs maxHandshakes/maxPerAddr addresses (IPv6 /64 networks) to hold
	// them all, for handshakeWait at a time.
	maxHandshakes = 256
	// acceptBacklog is how many proved connections wait for Accept.
	acceptBacklog = 16
)

// ALPN is the one application protocol both sides offer.
const ALPN = "http/1.1"

type tlsTransport struct {
	raw   net.Listener
	conf  *tls.Config
	pins  []identity.Pin
	conns func(instance string) int // an instance's connection quota

	ready chan net.Conn
	done  chan struct{}
	shake chan struct{} // handshake slots
	wg    sync.WaitGroup

	mu       sync.Mutex
	perAddr  map[string]int        // source IP -> connections, handshaking or proved
	byInst   map[string]int        // instance -> proved connections
	instAddr map[string]string     // instance -> the address its connections come from
	open     map[*tlsConn]struct{} // proved connections not yet closed
	pending  map[net.Conn]struct{} // connections still handshaking
	shown    map[string]time.Time  // instance -> when a second address was last logged
	once     sync.Once
	closeErr error
}

// ServerTLSConfig is the server side of the central transport: TLS 1.3
// only, a client certificate required, the client's key pinned in
// VerifyConnection, tickets off, HTTP/1.1. pins must have passed
// identity.CheckPins.
func ServerTLSConfig(self *identity.Identity, pins []identity.Pin) (*tls.Config, error) {
	cert, err := self.TLSCertificate()
	if err != nil {
		return nil, err
	}
	pins = append([]identity.Pin(nil), pins...)
	return &tls.Config{
		MinVersion:             tls.VersionTLS13,
		MaxVersion:             tls.VersionTLS13,
		Certificates:           []tls.Certificate{cert},
		ClientAuth:             tls.RequireAnyClientCert,
		SessionTicketsDisabled: true,
		NextProtos:             []string{ALPN},
		VerifyConnection: func(cs tls.ConnectionState) error {
			if _, ok := pinOf(cs, pins); !ok {
				return errors.New("chatserver: the client's key is not pinned")
			}
			return nil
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

// listenTLS binds addr for the pinned instances. conns is each instance's
// connection quota.
func listenTLS(addr string, self *identity.Identity, pins []identity.Pin, conns func(string) int) (*tlsTransport, error) {
	conf, err := ServerTLSConfig(self, pins)
	if err != nil {
		return nil, err
	}
	raw, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("chatserver: listen: %w", err)
	}
	t := &tlsTransport{
		raw: raw, conf: conf, pins: append([]identity.Pin(nil), pins...), conns: conns,
		ready: make(chan net.Conn, acceptBacklog), done: make(chan struct{}),
		shake:   make(chan struct{}, maxHandshakes),
		perAddr: map[string]int{}, byInst: map[string]int{}, instAddr: map[string]string{},
		open: map[*tlsConn]struct{}{}, pending: map[net.Conn]struct{}{}, shown: map[string]time.Time{},
	}
	t.wg.Add(1)
	go t.acceptLoop()
	return t, nil
}

// Addr is the bound address (for a test that listens on port 0).
func (t *tlsTransport) Addr() net.Addr { return t.raw.Addr() }

func (t *tlsTransport) Listener() net.Listener { return (*tlsListener)(t) }

func (t *tlsTransport) Caller(c net.Conn) (Caller, bool) {
	tc, ok := c.(*tlsConn)
	if !ok {
		return Caller{}, false
	}
	return Caller{Instance: tc.pin.ID, Key: tc.pin.Key}, true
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
			time.Sleep(50 * time.Millisecond)
			continue
		}
		ip := hostOf(c.RemoteAddr())
		group := addrGroup(ip)
		if !t.admit(group) {
			_ = c.Close()
			continue
		}
		select {
		case t.shake <- struct{}{}:
		default:
			slog.Warn("chat server: refused a connection: too many handshakes at once", "limit", maxHandshakes)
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
// maxPerAddr.
func (t *tlsTransport) admit(ip string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.perAddr[ip] >= maxPerAddr {
		return false
	}
	t.perAddr[ip]++
	return true
}

func (t *tlsTransport) release(ip string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.releaseLocked(ip)
}

func (t *tlsTransport) releaseLocked(ip string) {
	if t.perAddr[ip]--; t.perAddr[ip] <= 0 {
		delete(t.perAddr, ip)
	}
}

// handshake proves one connection and queues it for Accept, or closes it.
func (t *tlsTransport) handshake(c net.Conn, ip, group string) {
	defer t.wg.Done()
	tc := tls.Server(c, t.conf)
	ctx, cancel := context.WithTimeout(context.Background(), handshakeWait)
	_ = c.SetDeadline(time.Now().Add(handshakeWait))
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
		pin, ok = pinOf(tc.ConnectionState(), t.pins)
	}
	if !ok {
		// A refused handshake is the ordinary lot of a listener on the
		// network: logged at debug, never with what the peer sent.
		slog.Debug("chat server: a handshake failed", "addr", ip)
		_ = c.Close()
		t.release(group)
		return
	}
	pc, why := t.prove(tc, pin, ip, group)
	if pc == nil {
		_ = c.Close()
		t.release(group)
		if why != "" {
			slog.Warn("chat server: refused a connection of "+pin.ID+": "+why, "addr", ip)
		}
		return
	}
	select {
	case t.ready <- pc:
	case <-t.done:
		_ = pc.Close()
	}
}

// prove applies the per-instance limits to a connection whose key is pin's:
// its connection quota, and one source address at a time. why is the
// refusal; "" when it was not worth a log line.
func (t *tlsTransport) prove(tc *tls.Conn, pin identity.Pin, ip, group string) (*tlsConn, string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if a, there := t.instAddr[pin.ID]; there && a != ip {
		now := time.Now()
		if last, seen := t.shown[pin.ID]; seen && now.Sub(last) < time.Minute {
			return nil, ""
		}
		t.shown[pin.ID] = now
		return nil, "it already has connections from " + a + "; one instance is served from one address at a time " +
			"(two hosts with one identity: a copied state directory?)"
	}
	if limit := t.conns(pin.ID); t.byInst[pin.ID] >= limit {
		return nil, fmt.Sprintf("it holds its %d connections", limit)
	}
	t.byInst[pin.ID]++
	t.instAddr[pin.ID] = ip
	pc := &tlsConn{Conn: tc, pin: pin, group: group, t: t}
	t.open[pc] = struct{}{}
	return pc, ""
}

// closed releases a proved connection's counts.
func (t *tlsTransport) closed(c *tlsConn) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.open, c)
	if t.byInst[c.pin.ID]--; t.byInst[c.pin.ID] <= 0 {
		delete(t.byInst, c.pin.ID)
		delete(t.instAddr, c.pin.ID)
	}
	t.releaseLocked(c.group)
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
	pin   identity.Pin
	group string // the address group the per-address limit counted it in
	t     *tlsTransport
	once  sync.Once
}

func (c *tlsConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() { c.t.closed(c) })
	return err
}
