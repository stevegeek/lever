package chatserver

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/identity"
)

// memID is an in-memory identity: a key and a UUID, no state directory.
func memID(t *testing.T) *identity.Identity {
	t.Helper()
	id, err := identity.NewServerKey()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// keyedFixture is a keyed server on listeners the test bound, as a parent
// would.
type keyedFixture struct {
	srv       *Server
	sock      *Socket
	tcp       net.Listener // nil for a local server
	server    *identity.Identity
	sup       *identity.Identity
	storeRoot string
}

// bindParent binds what a parent binds: the socket in a private directory,
// and with tcp a loopback TCP listener.
func bindParent(t *testing.T, tcp bool) (*Socket, net.Listener, string) {
	t.Helper()
	d := shortDir(t)
	sock, err := BindSocket(filepath.Join(d, "c.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sock.Close() })
	store := filepath.Join(d, "store")
	if err := os.Mkdir(store, 0o700); err != nil {
		t.Fatal(err)
	}
	var ln net.Listener
	if tcp {
		if ln, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })
	}
	return sock, ln, store
}

// startKeyed runs New on fresh listeners: local, or central with pins.
func startKeyed(t *testing.T, central bool, pins ...identity.Pin) *keyedFixture {
	t.Helper()
	sock, tcp, store := bindParent(t, central)
	// The supervisor is inst, so the fixtures of server_test.go are its.
	sup, err := identity.FromSeed(inst, memID(t).Seed())
	if err != nil {
		t.Fatal(err)
	}
	f := &keyedFixture{sock: sock, tcp: tcp, server: memID(t), sup: sup, storeRoot: store}
	// The test process is the supervisor, as the broker is a child's.
	cfg := Config{Server: f.server, Local: f.sup.ID(), SupervisorKey: f.sup.PublicKey(), Store: store, Pins: pins, Name: "keyed",
		SupervisorPID: os.Getpid()}
	srv, err := New(cfg, Listeners{Unix: sock.Listener(), TCP: tcp})
	if err != nil {
		t.Fatal(err)
	}
	f.srv = srv
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return f
}

// dialUnix opens a TLS connection over the socket as id (nil: no
// certificate), pinning the server's key.
func (f *keyedFixture) dialUnix(t *testing.T, id *identity.Identity) (*tls.Conn, error) {
	t.Helper()
	return dialKeyed(t, "unix", f.sock.Path(), id, f.server.Pin())
}

func (f *keyedFixture) dialTCP(t *testing.T, id *identity.Identity) (*tls.Conn, error) {
	t.Helper()
	return dialKeyed(t, "tcp", f.tcp.Addr().String(), id, f.server.Pin())
}

func dialKeyed(t *testing.T, network, addr string, id *identity.Identity, server identity.Pin) (*tls.Conn, error) {
	t.Helper()
	self := id
	if self == nil {
		self = memID(t)
	}
	conf, err := ClientTLSConfig(self, server)
	if err != nil {
		t.Fatal(err)
	}
	if id == nil {
		conf.Certificates = nil
	}
	d := &net.Dialer{Timeout: 5 * time.Second}
	return tls.DialWithDialer(d, network, addr, conf)
}

// askOn sends GET path on c and answers the status and body; an error is a
// connection the server refused or closed (a TLS 1.3 client learns of a
// refused certificate at its first read).
func askOn(c net.Conn, path string) (int, []byte, error) {
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(c, "GET "+path+" HTTP/1.1\r\nHost: chat\r\nX-Lever-Protocol: 2\r\n\r\n"); err != nil {
		return 0, nil, err
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, b, err
}

// refusedOn reports that id gets no answer on network.
func refusedOn(t *testing.T, f *keyedFixture, network string, id *identity.Identity) bool {
	t.Helper()
	var c *tls.Conn
	var err error
	if network == "unix" {
		c, err = f.dialUnix(t, id)
	} else {
		c, err = f.dialTCP(t, id)
	}
	if err != nil {
		return true
	}
	defer c.Close()
	_, _, err = askOn(c, "/v1/hello")
	return err != nil
}

func statusOf(t *testing.T, f *keyedFixture) Status {
	t.Helper()
	c, err := f.dialUnix(t, f.sup)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	code, b, err := askOn(c, "/v1/status")
	if err != nil || code != 200 {
		t.Fatalf("status: %d %s %v", code, b, err)
	}
	var st Status
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	return st
}

// TestKeyedLocal: the supervising key completes mutual TLS over the socket
// and is the caller; its status route answers; a keyless connection, a
// client with no certificate and any other key are refused, and the other
// key is counted.
func TestKeyedLocal(t *testing.T) {
	f := startKeyed(t, false)
	c, err := f.dialUnix(t, f.sup)
	if err != nil {
		t.Fatal(err)
	}
	code, b, err := askOn(c, "/v1/hello")
	c.Close()
	var h Hello
	if err != nil || code != 200 || json.Unmarshal(b, &h) != nil || h.Caller != f.sup.ID() {
		t.Fatalf("hello: %d %s %v", code, b, err)
	}
	card, err := identity.ParseCard(h.Card)
	if err != nil || !card.Pin().Equal(f.server.Pin()) || card.Kind != identity.KindServer {
		t.Fatalf("card %+v %v", card, err)
	}
	stranger := memID(t)
	if !refusedOn(t, f, "unix", stranger) {
		t.Fatal("another key was served on the socket")
	}
	if !refusedOn(t, f, "unix", nil) {
		t.Fatal("a client with no certificate was served on the socket")
	}
	// A process that reaches the socket and speaks plain HTTP: no answer.
	raw, err := net.Dial("unix", f.sock.Path())
	if err != nil {
		t.Fatal(err)
	}
	if code, _, err := askOn(raw, "/v1/hello"); err == nil {
		t.Fatalf("a keyless connection was answered: %d", code)
	}
	raw.Close()
	// The client pins the server: a server with another key is refused by
	// the client, before a byte of HTTP.
	if _, err := dialKeyed(t, "unix", f.sock.Path(), f.sup, memID(t).Pin()); err == nil {
		t.Fatal("the client accepted a server key it did not pin")
	}
	st := statusOf(t, f)
	if len(st.Refused) != 1 || st.Refused[0].Count < 1 {
		t.Fatalf("refused = %+v", st.Refused)
	}
	if f.srv.Addr() != nil {
		t.Fatal("a local server has a TCP address")
	}
}

// TestKeyedPeerUserChecked: a connection from another user is closed before
// the handshake.
func TestKeyedPeerUserChecked(t *testing.T) {
	// Set before the server starts and restored after it stops: its
	// accept loop reads it.
	oldPeer := peerCred
	peerCred = func(*net.UnixConn) (int, int, error) { return ownUID() + 1, 1, nil }
	t.Cleanup(func() { peerCred = oldPeer })
	f := startKeyed(t, false)
	if !refusedOn(t, f, "unix", f.sup) {
		t.Fatal("another user was served")
	}
}

// TestKeyedKeylessHolder: other processes of the user that open many
// connections to the socket and never complete a handshake hold at most
// maxOtherPerPeer of them each, and all of them together
// maxOtherHandshakes, each for localHandshakeWait: the supervisor's slots
// are kept, and its own connections are still served meanwhile (gate A
// S4: two such processes held every slot).
func TestKeyedKeylessHolder(t *testing.T) {
	f := startKeyed(t, false)
	for range 3 {
		cmd := exec.Command(os.Args[0], "-test.run=^$")
		cmd.Env = []string{childEnv + "=hold", childEnv + "_SOCK=" + f.sock.Path()}
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { in.Close(); _ = cmd.Wait() })
		line, err := bufio.NewReader(out).ReadString('\n')
		if err != nil || !strings.HasPrefix(line, "held ") {
			t.Fatalf("holder: %q %v", line, err)
		}
	}
	// Four at once, as many as the supervisor's kept slots.
	for i := range maxLocalConns / maxPerPeer {
		var cs []*tls.Conn
		for j := range maxPerPeer {
			c, err := f.dialUnix(t, f.sup)
			if err != nil {
				t.Fatalf("connection %d.%d of the supervisor: %v", i, j, err)
			}
			cs = append(cs, c)
		}
		for j, c := range cs {
			if code, _, err := askOn(c, "/v1/hello"); err != nil || code != 200 {
				t.Fatalf("hello %d.%d: %d %v", i, j, code, err)
			}
			c.Close()
		}
	}
}

// TestKeyedCentralKeySeparation: on a hub's server the supervising key is
// served on the Unix listener only and a pinned instance's key on TCP only
// (design 3.1, "Supervising key"); both refusals are counted. The status
// route is the supervisor's on the socket and answers 404 to a pinned
// instance on TCP.
func TestKeyedCentralKeySeparation(t *testing.T) {
	a := memID(t)
	f := startKeyed(t, true, a.Pin())
	if f.srv.Addr() == nil || f.srv.Addr().String() != f.tcp.Addr().String() {
		t.Fatalf("addr = %v", f.srv.Addr())
	}
	// The pinned instance on TCP: served, as itself.
	c, err := f.dialTCP(t, a)
	if err != nil {
		t.Fatal(err)
	}
	code, b, err := askOn(c, "/v1/hello")
	var h Hello
	if err != nil || code != 200 || json.Unmarshal(b, &h) != nil || h.Caller != a.ID() {
		t.Fatalf("hello over TCP: %d %s %v", code, b, err)
	}
	if code, _, err := askOn(c, "/v1/status"); err != nil || code != http.StatusNotFound {
		t.Fatalf("status over TCP = %d %v", code, err)
	}
	c.Close()
	// The supervisor on the socket: served, as itself.
	c, err = f.dialUnix(t, f.sup)
	if err != nil {
		t.Fatal(err)
	}
	code, b, err = askOn(c, "/v1/hello")
	if err != nil || code != 200 || json.Unmarshal(b, &h) != nil || h.Caller != f.sup.ID() {
		t.Fatalf("hello over the socket: %d %s %v", code, b, err)
	}
	c.Close()
	if !refusedOn(t, f, "tcp", f.sup) {
		t.Fatal("the supervising key was served on TCP")
	}
	if !refusedOn(t, f, "unix", a) {
		t.Fatal("a pinned instance's key was served on the Unix listener")
	}
	if !refusedOn(t, f, "tcp", f.server) {
		t.Fatal("the server's own key was served on TCP")
	}
	st := statusOf(t, f)
	if len(st.Refused) != 3 {
		t.Fatalf("refused = %+v", st.Refused)
	}
}

// TestKeyedOldRoutes: a keyed local server with records off runs the old
// room model for its caller: post, history, marks and summary.
func TestKeyedOldRoutes(t *testing.T) {
	f := startKeyed(t, false)
	hc := &http.Client{Transport: &http.Transport{
		DialTLSContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return f.dialUnix(t, f.sup)
		},
	}}
	defer hc.CloseIdleConnections()
	do := func(method, path, body string) (int, string) {
		req, _ := http.NewRequest(method, "https://chat"+path, strings.NewReader(body))
		req.Header.Set(ProtocolHeader, fmt.Sprint(Protocol))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	// The caller's key is known: the post must carry its signature.
	m := message(1)
	m.Sig = f.sup.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind,
		Tier: m.Tier, Time: m.Time, Text: m.Text})
	b, _ := json.Marshal(m)
	if code, body := do("POST", postPath(rm), string(b)); code != 200 {
		t.Fatalf("post: %d %s", code, body)
	}
	if code, body := do("GET", postPath(rm), ""); code != 200 || !strings.Contains(body, "message 1") {
		t.Fatalf("history: %d %s", code, body)
	}
	// The book and the requests have no caller on a keyed server.
	if code, body := do("GET", "/v1/shared", ""); code != 404 {
		t.Fatalf("shared: %d %s", code, body)
	}
	if code, body := do("POST", "/v1/connect", "{}"); code != 404 {
		t.Fatalf("connect: %d %s", code, body)
	}
	// The store is the directory the caller gave, and nothing else.
	if ents, err := os.ReadDir(f.storeRoot); err != nil || len(ents) == 0 {
		t.Fatalf("store: %v %v", ents, err)
	}
}

// TestNewRefuses: New takes no state directory, socket, address, admin page
// or requests, requires its key, the supervisor's id and key, and keeps
// the keys apart.
func TestNewRefuses(t *testing.T) {
	srv, sup, a := memID(t), memID(t), memID(t)
	base := func() Config {
		return Config{Server: srv, Local: sup.ID(), SupervisorKey: sup.PublicKey()}
	}
	sock, tcp, store := bindParent(t, true)
	cases := map[string]struct {
		cfg     func() Config
		central bool
	}{
		"state dir":             {func() Config { c := base(); c.StateDir = store; return c }, false},
		"socket":                {func() Config { c := base(); c.Socket = sock.Path(); return c }, false},
		"listen":                {func() Config { c := base(); c.Listen = "127.0.0.1:0"; return c }, true},
		"admin":                 {func() Config { c := base(); c.AdminListen = "127.0.0.1:0"; return c }, true},
		"requests":              {func() Config { c := base(); c.Requests = true; return c }, true},
		"no server key":         {func() Config { c := base(); c.Server = nil; return c }, false},
		"no supervisor":         {func() Config { c := base(); c.Local = ""; return c }, false},
		"no supervisor key":     {func() Config { c := base(); c.SupervisorKey = nil; return c }, false},
		"server is supervisor":  {func() Config { c := base(); c.SupervisorKey = srv.PublicKey(); return c }, false},
		"pins on a local":       {func() Config { c := base(); c.Pins = []identity.Pin{a.Pin()}; return c }, false},
		"pin is the supervisor": {func() Config { c := base(); c.Pins = []identity.Pin{{ID: a.ID(), Key: sup.PublicKey()}}; return c }, true},
		"pin has its id":        {func() Config { c := base(); c.Pins = []identity.Pin{{ID: sup.ID(), Key: a.PublicKey()}}; return c }, true},
		"pin is the server":     {func() Config { c := base(); c.Pins = []identity.Pin{srv.Pin()}; return c }, true},
	}
	for name, tc := range cases {
		cfg := tc.cfg()
		cfg.Store = store
		ls := Listeners{Unix: sock.Listener()}
		if tc.central {
			ls.TCP = tcp
		}
		if s, err := New(cfg, ls); err == nil {
			_ = s
			t.Errorf("%s: New accepted it", name)
		}
	}
	if _, err := New(base(), Listeners{}); err == nil {
		t.Error("New accepted no Unix listener")
	}
}

// TestBindSocketHeldByCaller: the socket's lock is the caller's; a second
// bind is refused while it is held, and Close unlinks the socket.
func TestBindSocketHeldByCaller(t *testing.T) {
	d := shortDir(t)
	p := filepath.Join(d, "c.sock")
	s, err := BindSocket(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := BindSocket(p); err == nil {
		t.Fatal("a second bind of a held socket")
	}
	fi, err := os.Lstat(p)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode %v %v", fi, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the socket is left: %v", err)
	}
	s2, err := BindSocket(p)
	if err != nil {
		t.Fatal(err)
	}
	_ = s2.Close()
}
