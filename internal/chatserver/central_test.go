package chatserver

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/msgstore"
	"github.com/stevegeek/lever/v2/internal/state"
)

// newIdentity makes an identity in its own temporary state directory.
func newIdentity(t *testing.T) *identity.Identity {
	t.Helper()
	dir := t.TempDir()
	iid, err := state.State{Dir: dir}.EnsureInstanceID()
	if err != nil {
		t.Fatal(err)
	}
	held, err := identity.Lock(identity.Dir(dir))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Unlock()
	id, err := identity.Create(held, iid)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

type centralFixture struct {
	srv  *Server
	addr string
	self *identity.Identity
	dir  string // the store root
}

// startCentral runs a central server on loopback for pins, supervised by
// a key of its own.
func startCentral(t *testing.T, self *identity.Identity, quotas map[string]Quota, pins ...identity.Pin) *centralFixture {
	t.Helper()
	sock, tcp, store := bindParent(t, true)
	sup := memID(t)
	srv, err := New(Config{Server: self, Local: sup.ID(), SupervisorKey: sup.PublicKey(), Store: store, Pins: pins,
		Quotas: quotas, Name: "relay"}, Listeners{Unix: sock.Listener(), TCP: tcp})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return &centralFixture{srv: srv, addr: srv.Addr().String(), self: self, dir: store}
}

// dial opens a TLS connection to f as id (nil: no client certificate),
// from local (nil: any address).
func (f *centralFixture) dial(t *testing.T, id *identity.Identity, conf *tls.Config, local net.Addr) (*tls.Conn, error) {
	t.Helper()
	if conf == nil {
		var err error
		if id == nil {
			conf, err = ClientTLSConfig(newIdentity(t), f.self.Pin())
			conf.Certificates = nil
		} else {
			conf, err = ClientTLSConfig(id, f.self.Pin())
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	d := &net.Dialer{Timeout: 5 * time.Second, LocalAddr: local}
	return tls.DialWithDialer(d, "tcp", f.addr, conf)
}

// hello asks GET /v1/hello on c and decodes the answer. An error is a
// connection the server refused or closed.
func hello(c net.Conn) (Hello, int, error) {
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(c, "GET /v1/hello HTTP/1.1\r\nHost: chat\r\nX-Lever-Protocol: 3\r\n\r\n"); err != nil {
		return Hello{}, 0, err
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		return Hello{}, 0, err
	}
	defer resp.Body.Close()
	var h Hello
	if resp.StatusCode == 200 {
		if err := json.NewDecoder(resp.Body).Decode(&h); err != nil {
			return Hello{}, 0, err
		}
	}
	return h, resp.StatusCode, nil
}

// TestCentralPinnedClient: a pinned instance gets TLS 1.3, HTTP/1.1, and a
// hello that names it and carries the server's card.
func TestCentralPinnedClient(t *testing.T) {
	srvID, a := newIdentity(t), newIdentity(t)
	f := startCentral(t, srvID, nil, a.Pin())
	c, err := f.dial(t, a, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	h, code, err := hello(c)
	if err != nil || code != 200 || h.Caller != a.ID() || h.Protocol != Protocol {
		t.Fatalf("hello = %+v %d %v", h, code, err)
	}
	card, err := identity.ParseCard(h.Card)
	if err != nil || card.Kind != identity.KindServer || !card.Pin().Equal(srvID.Pin()) || card.Name != "relay" {
		t.Fatalf("card %+v %v", card, err)
	}
	cs := c.ConnectionState()
	if cs.Version != tls.VersionTLS13 || cs.NegotiatedProtocol != ALPN {
		t.Fatalf("version %x alpn %q", cs.Version, cs.NegotiatedProtocol)
	}
}

// TestCentralRefusesUnpinned: a client whose key is not pinned, one with
// no certificate and one that offers only TLS 1.2 get no answer; a client
// with a session cache never resumes (tickets are off), and an unpinned one
// is refused on its second connection too.
func TestCentralRefusesUnpinned(t *testing.T) {
	srvID, a, stranger := newIdentity(t), newIdentity(t), newIdentity(t)
	f := startCentral(t, srvID, nil, a.Pin())
	for name, id := range map[string]*identity.Identity{"unpinned": stranger, "no certificate": nil} {
		c, err := f.dial(t, id, nil, nil)
		if err == nil {
			_, _, err = hello(c)
			c.Close()
		}
		if err == nil {
			t.Errorf("%s: answered", name)
		}
	}
	old, _ := ClientTLSConfig(a, srvID.Pin())
	old.MinVersion, old.MaxVersion = tls.VersionTLS12, tls.VersionTLS12
	if c, err := f.dial(t, a, old, nil); err == nil {
		c.Close()
		t.Error("a TLS 1.2 client connected")
	}
	for _, id := range []*identity.Identity{a, stranger} {
		conf, _ := ClientTLSConfig(id, srvID.Pin())
		conf.ClientSessionCache = tls.NewLRUClientSessionCache(4)
		for i := 0; i < 2; i++ {
			c, err := f.dial(t, id, conf, nil)
			var code int
			if err == nil {
				_, code, err = hello(c)
				if c.ConnectionState().DidResume {
					t.Errorf("connection %d resumed", i)
				}
				c.Close()
			}
			if pinned := id == a; pinned != (err == nil && code == 200) {
				t.Errorf("pinned=%v connection %d: %d %v", pinned, i, code, err)
			}
		}
	}
}

// TestCentralClientPinsTheServer: a server whose key is not the pinned one
// fails the client's handshake.
func TestCentralClientPinsTheServer(t *testing.T) {
	srvID, a, other := newIdentity(t), newIdentity(t), newIdentity(t)
	f := startCentral(t, srvID, nil, a.Pin())
	conf, _ := ClientTLSConfig(a, other.Pin())
	if c, err := f.dial(t, a, conf, nil); err == nil {
		c.Close()
		t.Fatal("the client accepted a server with another key")
	}
}

// TestCentralTenants: each instance reaches only its own rooms and store.
func TestCentralTenants(t *testing.T) {
	srvID, a, b := newIdentity(t), newIdentity(t), newIdentity(t)
	f := startCentral(t, srvID, nil, a.Pin(), b.Pin())
	signMsg := func(id *identity.Identity, m msgstore.Message) msgstore.Message {
		m.Sig = id.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text})
		return m
	}
	now := time.Now().UTC()
	msgOf := func(id *identity.Identity, n int) msgstore.Message {
		return signMsg(id, msgstore.Message{ID: msgID(id.ID(), n), Room: ids.Room(id.ID(), "room:plans"), From: "user:" + id.ID() + "/op@example.com",
			Kind: msgstore.KindMsg, Text: "hello", Time: now, Tier: "operator"})
	}
	whoA := &Caller{Instance: a.ID(), Key: a.PublicKey()}
	whoB := &Caller{Instance: b.ID(), Key: b.PublicKey()}
	// Each owns a room of its own, with no entry of the other.
	for _, id := range []*identity.Identity{a, b} {
		since := now.Add(-time.Hour)
		rec := sign(t, id, ids.Room(id.ID(), "room:plans"), 1, since, since, ent(id, since, time.Time{}, "op@example.com"))
		if r := do(t, f.srv, &Caller{Instance: id.ID(), Key: id.PublicKey()}, "PUT", "/v1/rooms/"+ids.Room(id.ID(), "room:plans"), rec); r.code != 200 {
			t.Fatalf("put: %d %s", r.code, r.body)
		}
	}
	if r := do(t, f.srv, whoA, "POST", postPath(ids.Room(a.ID(), "room:plans")), msgOf(a, 1)); r.code != 200 {
		t.Fatalf("own room: %d %s", r.code, r.body)
	}
	bRoom := ids.Room(b.ID(), "room:plans")
	if r := do(t, f.srv, whoA, "POST", postPath(bRoom), msgOf(b, 1)); r.code != 404 {
		t.Fatalf("A posts B's message to B's room: %d", r.code)
	}
	if r := do(t, f.srv, whoA, "GET", postPath(bRoom), nil); r.code != 404 {
		t.Fatalf("A reads B's room: %d", r.code)
	}
	// A's ids signed by B's key, posted as A: forbidden by the signature.
	forged := signMsg(b, msgOf(a, 2))
	if r := do(t, f.srv, whoA, "POST", postPath(forged.Room), forged); r.code != 403 || r.word() != WordForbidden {
		t.Fatalf("A's message signed by B: %d %s", r.code, r.body)
	}
	if r := do(t, f.srv, whoB, "GET", postPath(ids.Room(a.ID(), "room:plans")), nil); r.code != 404 {
		t.Fatalf("B reads A's room: %d", r.code)
	}
	// The same read over real TLS: the caller is the pinned key the
	// handshake proved, and B still cannot read A's room.
	c, err := f.dial(t, b, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(c, "GET "+postPath(ids.Room(a.ID(), "room:plans"))+" HTTP/1.1\r\nHost: chat\r\nX-Lever-Protocol: 3\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 404 || strings.Contains(string(body), "hello") {
		t.Fatalf("B reads A's room over TLS: %d %s", resp.StatusCode, body)
	}
	for _, id := range []*identity.Identity{a, b} {
		if fi, err := os.Stat(filepath.Join(f.dir, id.ID())); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
			t.Fatalf("store of %s: %v %v", id.ID(), fi, err)
		}
	}
	if has, err := f.srv.tenants[b.ID()].store.HasRoom(ids.Room(a.ID(), "room:plans")); err != nil || has {
		t.Fatalf("B's store holds A's room: %v %v", has, err)
	}
	// A caller the transport did not prove has no tenant.
	stranger := &Caller{Instance: other}
	if r := do(t, f.srv, stranger, "GET", "/v1/hello", nil); r.code != 200 {
		t.Fatalf("hello names a stranger: %d", r.code)
	}
	if r := do(t, f.srv, stranger, "GET", postPath(ids.Room(other, "room:x")), nil); r.code != 401 {
		t.Fatalf("a caller with no store: %d", r.code)
	}
}

// TestCentralQuota: posts and bytes per hour and store size, each refused
// past its quota, and the window moves on.
func TestCentralQuota(t *testing.T) {
	q := func(change func(*Quota)) *Server {
		s := handlerServer(t)
		quota := DefaultQuota
		change(&quota)
		s.tenants[inst].quota = &quota
		return s
	}
	post := func(s *Server, n int, room string) answer {
		return do(t, s, local, "POST", postPath(room), message(n))
	}
	s := q(func(q *Quota) { q.Posts = 2 })
	for i := 1; i <= 2; i++ {
		if a := post(s, i, rm); a.code != 200 {
			t.Fatalf("post %d: %d", i, a.code)
		}
	}
	if a := post(s, 3, rm); a.code != 429 || a.word() != WordQuota {
		t.Fatalf("third post: %d %s", a.code, a.body)
	}
	// A read mark is not a post.
	if a := do(t, s, local, "POST", "/v1/rooms/"+rm+"/marks", Mark{Kind: MarkRead, Reader: op, Upto: msgID(inst, 1)}); a.code != 200 {
		t.Fatalf("mark: %d %s", a.code, a.body)
	}
	s.now = func() time.Time { return t0.Add(61 * time.Minute) }
	later := message(3)
	later.Time = t0.Add(61 * time.Minute)
	if a := do(t, s, local, "POST", postPath(rm), signed(later)); a.code != 200 {
		t.Fatalf("an hour later: %d %s", a.code, a.body)
	}

	// The store holds rm's record: one byte more takes one post.
	s = q(func(*Quota) {})
	_, used, err := s.tenants[inst].store.Usage()
	if err != nil {
		t.Fatal(err)
	}
	s.tenants[inst].quota.Store = used + 1
	if a := post(s, 1, rm); a.code != 200 {
		t.Fatal(a.code)
	}
	if a := post(s, 2, rm); a.code != 507 || a.word() != WordFull {
		t.Fatalf("a full store: %d %s", a.code, a.body)
	}
	if a := do(t, s, local, "POST", "/v1/rooms/"+rm+"/marks", Mark{Kind: MarkRead, Reader: op, Upto: msgID(inst, 1)}); a.code != 507 {
		t.Fatalf("a mark in a full store: %d", a.code)
	}

	one, _ := json.Marshal(message(1))
	s = q(func(q *Quota) { q.Bytes = int64(len(one)) + 10 })
	if a := post(s, 1, rm); a.code != 200 {
		t.Fatal(a.code)
	}
	if a := post(s, 2, rm); a.code != 429 || a.word() != WordQuota {
		t.Fatalf("bytes: %d %s", a.code, a.body)
	}
	if ms, _, _ := s.tenants[inst].store.Page(rm, 0, 0, 0); len(ms) != 1 {
		t.Fatalf("refused posts stored: %d", len(ms))
	}
}

// TestCentralConnectionQuota: an instance holds at most its quota of
// connections; one more is closed, and a closed one frees its place.
func TestCentralConnectionQuota(t *testing.T) {
	srvID, a := newIdentity(t), newIdentity(t)
	f := startCentral(t, srvID, map[string]Quota{a.ID(): {Posts: 1, Bytes: 1, Rooms: 1, Store: 1, Conns: 1, FilesStore: 1, FilesBytes: 1}}, a.Pin())
	first, err := f.dial(t, a, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, code, err := hello(first); err != nil || code != 200 {
		t.Fatalf("first: %d %v", code, err)
	}
	second, err := f.dial(t, a, nil, nil)
	if err == nil {
		_, _, err = hello(second)
		second.Close()
	}
	if err == nil {
		t.Fatal("a second connection was answered")
	}
	first.Close()
	waitFor(t, func() bool {
		c, err := f.dial(t, a, nil, nil)
		if err != nil {
			return false
		}
		defer c.Close()
		_, code, err := hello(c)
		return err == nil && code == 200
	})
}

// TestCentralOneAddressAtATime: while an instance has a connection from
// one address, a connection from another is refused.
func TestCentralOneAddressAtATime(t *testing.T) {
	srvID, a := newIdentity(t), newIdentity(t)
	f := startCentral(t, srvID, nil, a.Pin())
	probe, err := net.Listen("tcp", "127.0.0.2:0")
	if err != nil {
		t.Skip("no second loopback address:", err)
	}
	probe.Close()
	first, err := f.dial(t, a, nil, &net.TCPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if _, code, err := hello(first); err != nil || code != 200 {
		t.Fatalf("first: %d %v", code, err)
	}
	c, err := f.dial(t, a, nil, &net.TCPAddr{IP: net.ParseIP("127.0.0.2")})
	if err == nil {
		_, _, err = hello(c)
		c.Close()
	}
	if err == nil {
		t.Fatal("a second address was answered")
	}
}

// TestCentralUnauthenticatedBounds: one address holds at most maxPerAddr
// connections before any handshake, and a peer that never shakes hands is
// dropped after handshakeWait.
func TestCentralUnauthenticatedBounds(t *testing.T) {
	old := handshakeWait
	handshakeWait = 300 * time.Millisecond
	t.Cleanup(func() { handshakeWait = old })
	srvID, a := newIdentity(t), newIdentity(t)
	f := startCentral(t, srvID, nil, a.Pin())
	var idle []net.Conn
	for range maxPerAddr {
		c, err := net.Dial("tcp", f.addr)
		if err != nil {
			t.Fatal(err)
		}
		idle = append(idle, c)
	}
	// The connection past the limit is closed at once, long before the
	// handshake wait.
	extra, err := net.Dial("tcp", f.addr)
	if err != nil {
		t.Fatal(err)
	}
	_ = extra.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	if _, err := extra.Read(make([]byte, 1)); !errors.Is(err, io.EOF) && !isReset(err) {
		t.Fatalf("over the limit: %v", err)
	}
	extra.Close()
	// The idle ones are dropped after the handshake wait.
	for _, c := range idle {
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		if _, err := c.Read(make([]byte, 1)); !errors.Is(err, io.EOF) && !isReset(err) {
			t.Fatalf("an idle peer: %v", err)
		}
		c.Close()
	}
	waitFor(t, func() bool {
		c, err := f.dial(t, a, nil, nil)
		if err != nil {
			return false
		}
		defer c.Close()
		_, code, err := hello(c)
		return err == nil && code == 200
	})
}

func isReset(err error) bool {
	return err != nil && strings.Contains(err.Error(), "reset")
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestCentralConfigRefusals: a central config New refuses.
func TestCentralConfigRefusals(t *testing.T) {
	srvID, sup, a, b := newIdentity(t), memID(t), newIdentity(t), newIdentity(t)
	sock, tcp, store := bindParent(t, true)
	good := Config{Server: srvID, Local: sup.ID(), SupervisorKey: sup.PublicKey(), Store: store, Pins: []identity.Pin{a.Pin(), b.Pin()}}
	ls := Listeners{Unix: sock.Listener(), TCP: tcp}
	for name, change := range map[string]func(*Config){
		"no identity":         func(c *Config) { c.Server = nil },
		"a pin as supervisor": func(c *Config) { c.Local, c.SupervisorKey = a.ID(), a.PublicKey() },
		"the server's own id": func(c *Config) {
			c.Pins = append(c.Pins, identity.Pin{ID: srvID.ID(), Key: newIdentity(t).PublicKey()})
		},
		"the server's own key": func(c *Config) { c.Pins = append(c.Pins, identity.Pin{ID: other, Key: srvID.PublicKey()}) },
		"two cards, one id":    func(c *Config) { c.Pins = []identity.Pin{a.Pin(), {ID: a.ID(), Key: b.PublicKey()}} },
		"two cards, one key":   func(c *Config) { c.Pins = []identity.Pin{a.Pin(), {ID: other, Key: a.PublicKey()}} },
		"a quota not pinned":   func(c *Config) { c.Quotas = map[string]Quota{other: DefaultQuota} },
		"a zero quota":         func(c *Config) { c.Quotas = map[string]Quota{a.ID(): {}} },
		"a bad name":           func(c *Config) { c.Name = "relay\x1b[31m" },
	} {
		c := good
		change(&c)
		if srv, err := New(c, ls); err == nil {
			srv.Close()
			t.Errorf("%s: New succeeded", name)
		}
	}
	srv, err := New(good, ls)
	if err != nil {
		t.Fatal(err)
	}
	srv.Close()
}

// TestAddrGroup: IPv4 counts by address, IPv6 by its /64.
func TestAddrGroup(t *testing.T) {
	if addrGroup("192.0.2.7") != "192.0.2.7" {
		t.Fatal("IPv4")
	}
	a, b := addrGroup("2001:db8:1:2::1"), addrGroup("2001:db8:1:2:ffff::9")
	if a != b || a == addrGroup("2001:db8:1:3::1") {
		t.Fatalf("IPv6: %s %s", a, b)
	}
}

// TestCentralStoreBoundToKey: an instance's store is bound to its pinned
// key. After A is unpinned, a card that claims A's UUID with another key
// cannot open A's history: the server refuses to start, naming the UUID.
func TestCentralStoreBoundToKey(t *testing.T) {
	srvID, sup, a, b := newIdentity(t), memID(t), newIdentity(t), newIdentity(t)
	dir := t.TempDir()
	start := func(pins ...identity.Pin) error {
		sock, tcp, _ := bindParent(t, true)
		srv, err := New(Config{Server: srvID, Local: sup.ID(), SupervisorKey: sup.PublicKey(), Store: dir, Pins: pins},
			Listeners{Unix: sock.Listener(), TCP: tcp})
		if err == nil {
			srv.Close()
		}
		return err
	}
	if err := start(a.Pin()); err != nil {
		t.Fatal(err)
	}
	if err := start(b.Pin()); err != nil { // A unpinned
		t.Fatal(err)
	}
	impostor := newIdentity(t)
	if err := start(identity.Pin{ID: a.ID(), Key: impostor.PublicKey()}); err == nil || !strings.Contains(err.Error(), a.ID()) {
		t.Fatalf("an impostor alone opened A's store: %v", err)
	}
	if err := start(a.Pin()); err != nil {
		t.Fatalf("A itself: %v", err)
	}
}

// TestCentralProvedLeaveAddressCount: proved connections do not count
// against the per-address bound of unproved handshakes, so an instance
// with a quota above maxPerAddr holds all of it from one address, and a
// handshake from that address still gets through.
func TestCentralProvedLeaveAddressCount(t *testing.T) {
	srvID, a := newIdentity(t), newIdentity(t)
	q := DefaultQuota
	q.Conns = maxPerAddr + 2
	f := startCentral(t, srvID, map[string]Quota{a.ID(): q}, a.Pin())
	for i := range q.Conns {
		c, err := f.dial(t, a, nil, nil)
		if err != nil {
			t.Fatalf("connection %d: %v", i, err)
		}
		defer c.Close()
		if _, code, err := hello(c); err != nil || code != 200 {
			t.Fatalf("connection %d: %d %v", i, code, err)
		}
	}
	f.srv.t.(*tlsTransport).mu.Lock()
	n := len(f.srv.t.(*tlsTransport).perAddr)
	f.srv.t.(*tlsTransport).mu.Unlock()
	if n != 0 {
		t.Fatalf("proved connections still counted per address: %d groups", n)
	}
}

// TestRateLogLocked: a cause logs once a minute, with the count of the
// refusals the line stands for.
func TestRateLogLocked(t *testing.T) {
	tr := &tlsTransport{shown: map[string]*logMark{}}
	if n, ok := tr.rateLogLocked("x"); !ok || n != 1 {
		t.Fatalf("first: %d %v", n, ok)
	}
	for range 4 {
		if _, ok := tr.rateLogLocked("x"); ok {
			t.Fatal("logged twice in a minute")
		}
	}
	if n, ok := tr.rateLogLocked("y"); !ok || n != 1 {
		t.Fatalf("another cause: %d %v", n, ok)
	}
	tr.shown["x"].at = time.Now().Add(-time.Minute)
	if n, ok := tr.rateLogLocked("x"); !ok || n != 5 {
		t.Fatalf("after a minute: %d %v", n, ok)
	}
}
