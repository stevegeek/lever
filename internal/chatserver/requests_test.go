package chatserver

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/state"
)

// startRequests runs a central server that takes connection requests, with
// no pinned instance.
func startRequests(t *testing.T, self *identity.Identity, pins ...identity.Pin) *centralFixture {
	t.Helper()
	dir := t.TempDir()
	srv, err := Listen(Config{StateDir: dir, Listen: "127.0.0.1:0", Server: self, Pins: pins, Requests: true, Name: "relay"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return &centralFixture{srv: srv, addr: srv.Addr().String(), self: self, dir: dir}
}

// httpAs is a client that connects to f as id, over a fresh connection each
// time (a pending connection is closed when its request is answered).
func (f *centralFixture) httpAs(t *testing.T, id *identity.Identity) *http.Client {
	t.Helper()
	conf, err := ClientTLSConfig(id, f.self.Pin())
	if err != nil {
		t.Fatal(err)
	}
	tr := &http.Transport{TLSClientConfig: conf, DisableKeepAlives: true, ForceAttemptHTTP2: false}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, Timeout: 10 * time.Second}
}

func (f *centralFixture) do(t *testing.T, c *http.Client, method, path string, body any, out any) (int, string) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, "https://"+f.addr+path, rd)
	req.Header.Set(ProtocolHeader, "2")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if out != nil && resp.StatusCode == http.StatusOK {
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatalf("%s: %v", b, err)
		}
	}
	return resp.StatusCode, string(b)
}

func TestRequestFlow(t *testing.T) {
	self := newIdentity(t)
	f := startRequests(t, self)
	a := newIdentity(t)
	card := a.Card(identity.KindInstance, "home lab", "the first instance")

	// An unknown instance connects, and may do nothing but ask.
	var h Hello
	if code, body := f.do(t, f.httpAs(t, a), "GET", "/v1/hello", nil, &h); code != 200 || h.State != StatePending || h.Caller != "" {
		t.Fatalf("hello: %d %s", code, body)
	}
	for _, path := range []string{"/v1/rooms/" + strings.Repeat("a", 10) + "/messages", "/v1/summary"} {
		method := "GET"
		if path == "/v1/summary" {
			method = "POST"
		}
		if code, body := f.do(t, f.httpAs(t, a), method, path, map[string]any{}, nil); code != http.StatusForbidden || !strings.Contains(body, WordPending) {
			t.Fatalf("%s: %d %s", path, code, body)
		}
	}
	var ans ConnectAnswer
	if code, body := f.do(t, f.httpAs(t, a), "POST", "/v1/connect", ConnectRequest{Card: card.Marshal()}, &ans); code != 200 || ans.State != StatePending || ans.Fingerprint != card.Fingerprint() {
		t.Fatalf("connect: %d %s", code, body)
	}
	p := f.srv.Pending()
	if len(p) != 1 || p[0].ID != card.ID || p[0].Name != "home lab" {
		t.Fatalf("pending: %+v", p)
	}

	// A card that is not this connection's key is refused and queued nowhere.
	b := newIdentity(t)
	if code, _ := f.do(t, f.httpAs(t, b), "POST", "/v1/connect", ConnectRequest{Card: card.Marshal()}, nil); code != http.StatusBadRequest {
		t.Fatalf("a card of another key: %d", code)
	}
	if len(f.srv.Pending()) != 1 {
		t.Fatal("a refused card was queued")
	}

	// The operator approves it, by the fingerprint compared.
	if err := f.srv.Approve(card.ID, "0000"); err != ErrFingerprint {
		t.Fatalf("a wrong fingerprint: %v", err)
	}
	if err := f.srv.Approve(card.ID, card.Fingerprint()); err != nil {
		t.Fatal(err)
	}
	if m := f.srv.Members(); len(m) != 1 || m[0].ID != card.ID {
		t.Fatalf("members: %+v", m)
	}
	// It is served now, with its own store.
	if code, body := f.do(t, f.httpAs(t, a), "GET", "/v1/hello", nil, &h); code != 200 || h.State != StateApproved || h.Caller != card.ID {
		t.Fatalf("hello after approval: %d %s", code, body)
	}
	if code, _ := f.do(t, f.httpAs(t, a), "POST", "/v1/summary", SummaryRequest{Reader: "operator", Rooms: []string{}}, nil); code == http.StatusForbidden || code == http.StatusUnauthorized {
		t.Fatalf("an approved instance is refused: %d", code)
	}

	// Revoked: its connections close, and it is pending-class again, told so.
	if err := f.srv.Revoke(card.ID); err != nil {
		t.Fatal(err)
	}
	if code, body := f.do(t, f.httpAs(t, a), "GET", "/v1/hello", nil, &h); code != 200 || h.State != StateRevoked {
		t.Fatalf("hello after revoke: %d %s", code, body)
	}
	if code, _ := f.do(t, f.httpAs(t, a), "POST", "/v1/summary", SummaryRequest{Reader: "operator", Rooms: []string{}}, nil); code != http.StatusForbidden {
		t.Fatalf("a revoked instance reads: %d", code)
	}
	if code, _ := f.do(t, f.httpAs(t, a), "POST", "/v1/connect", ConnectRequest{Card: card.Marshal()}, &ans); code != 200 || ans.State != StateRevoked || len(f.srv.Pending()) != 0 {
		t.Fatalf("a revoked instance asks: %d %+v", code, ans)
	}
	// Forgotten, it may ask again; refused, it is not queued.
	if err := f.srv.Forget(card.ID); err != nil {
		t.Fatal(err)
	}
	if code, _ := f.do(t, f.httpAs(t, a), "POST", "/v1/connect", ConnectRequest{Card: card.Marshal()}, &ans); code != 200 || ans.State != StatePending {
		t.Fatalf("after forget: %d %+v", code, ans)
	}
	if err := f.srv.Refuse(card.ID); err != nil {
		t.Fatal(err)
	}
	if code, _ := f.do(t, f.httpAs(t, a), "POST", "/v1/connect", ConnectRequest{Card: card.Marshal()}, &ans); code != 200 || ans.State != StateRefused || len(f.srv.Pending()) != 0 {
		t.Fatalf("after refusal: %d %+v", code, ans)
	}
}

// Without requests: true an unknown key still cannot connect at all, and the
// request route does not exist for a pinned instance's server.
func TestRequestsOffRefuseUnknownKeys(t *testing.T) {
	self := newIdentity(t)
	pinned := newIdentity(t)
	f := startCentral(t, self, nil, pinned.Pin())
	stranger := newIdentity(t)
	conf, _ := ClientTLSConfig(stranger, self.Pin())
	if c, err := (&tlsDialer{}).dial(f.addr, conf); err == nil {
		c.Close()
		t.Fatal("an unpinned key connected with requests off")
	}
	var h Hello
	if code, _ := f.do(t, f.httpAs(t, pinned), "GET", "/v1/hello", nil, &h); code != 200 || h.State != StateApproved {
		t.Fatalf("pinned hello %d %+v", code, h)
	}
	if code, _ := f.do(t, f.httpAs(t, pinned), "POST", "/v1/connect", ConnectRequest{Card: pinned.Card(identity.KindInstance, "x", "").Marshal()}, nil); code != 200 {
		t.Fatalf("a pinned instance's request: %d", code)
	}
}

// A server that takes requests may start with no pin at all; one that does
// not may not.
func TestRequestsMayStartEmpty(t *testing.T) {
	self := newIdentity(t)
	if _, err := Listen(Config{StateDir: t.TempDir(), Listen: "127.0.0.1:0", Server: self}); err == nil {
		t.Fatal("a central server with no pin and no requests started")
	}
	srv, err := Listen(Config{StateDir: t.TempDir(), Listen: "127.0.0.1:0", Server: self, Requests: true})
	if err != nil {
		t.Fatal(err)
	}
	_ = srv.Close()
}

type tlsDialer struct{}

func (tlsDialer) dial(addr string, conf *tls.Config) (*tls.Conn, error) {
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", addr, conf)
	if err != nil {
		return nil, err
	}
	// TLS 1.3 reports a refused client certificate on the first read.
	_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	_, _ = c.Write([]byte("GET /v1/hello HTTP/1.1\r\nHost: x\r\nX-Lever-Protocol: 2\r\n\r\n"))
	buf := make([]byte, 1)
	if _, err := c.Read(buf); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// Unknown keys hold few connections: two from one address, sixteen in all.
func TestPendingConnectionBounds(t *testing.T) {
	self := newIdentity(t)
	f := startRequests(t, self)
	var held []*tls.Conn
	t.Cleanup(func() {
		for _, c := range held {
			c.Close()
		}
	})
	for i := 0; i < maxPendingPerAddr; i++ {
		conf, _ := ClientTLSConfig(newIdentity(t), self.Pin())
		c, err := (&tlsDialer{}).dial(f.addr, conf)
		if err != nil {
			t.Fatalf("connection %d: %v", i, err)
		}
		held = append(held, c)
	}
	conf, _ := ClientTLSConfig(newIdentity(t), self.Pin())
	if c, err := (&tlsDialer{}).dial(f.addr, conf); err == nil {
		c.Close()
		t.Fatal("a third connection from one address was served")
	}
	// Closing one makes room again.
	held[0].Close()
	waitFor(t, func() bool {
		c, err := (&tlsDialer{}).dial(f.addr, conf)
		if err == nil {
			held = append(held, c)
		}
		return err == nil
	})
}

// A card that claims the id of an instance whose store another key owns (the
// same instance after `lever identity rotate`) is refused when it asks, not
// when the operator tries to approve it.
func TestRequestForAnotherKeysStoreIsRefused(t *testing.T) {
	self := newIdentity(t)
	f := startRequests(t, self)
	dir := t.TempDir()
	iid, err := state.State{Dir: dir}.EnsureInstanceID()
	if err != nil {
		t.Fatal(err)
	}
	held, err := identity.Lock(identity.Dir(dir))
	if err != nil {
		t.Fatal(err)
	}
	a, err := identity.Create(held, iid)
	held.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	card := a.Card(identity.KindInstance, "a", "")
	var ans ConnectAnswer
	f.do(t, f.httpAs(t, a), "POST", "/v1/connect", ConnectRequest{Card: card.Marshal()}, &ans)
	if err := f.srv.Approve(card.ID, card.Fingerprint()); err != nil {
		t.Fatal(err)
	}
	if err := f.srv.Revoke(card.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.srv.Forget(card.ID); err != nil {
		t.Fatal(err)
	}
	// The same UUID with a new key.
	b, err := identity.Rotate(identity.Dir(dir), iid)
	if err != nil {
		t.Fatal(err)
	}
	if b.ID() != card.ID || b.Pin().Key.Equal(a.Pin().Key) {
		t.Fatal("the rotation did not keep the id and change the key")
	}
	if code, _ := f.do(t, f.httpAs(t, b), "POST", "/v1/connect", ConnectRequest{Card: b.Card(identity.KindInstance, "b", "").Marshal()}, nil); code != http.StatusBadRequest {
		t.Fatalf("a claim on another key's store: %d", code)
	}
	if len(f.srv.Pending()) != 0 {
		t.Fatal("it was queued")
	}
	// A, asking again, is queued, and approving it again reuses its store.
	if code, _ := f.do(t, f.httpAs(t, a), "POST", "/v1/connect", ConnectRequest{Card: card.Marshal()}, &ans); code != 200 || ans.State != StatePending {
		t.Fatalf("A again: %d %+v", code, ans)
	}
	if err := f.srv.Approve(card.ID, card.Fingerprint()); err != nil {
		t.Fatalf("approving A again: %v", err)
	}
}

// An unknown key's connection does not outlive a request.
func TestPendingConnectionsEnd(t *testing.T) {
	old := pendingLifetime
	pendingLifetime = 150 * time.Millisecond
	t.Cleanup(func() { pendingLifetime = old })
	self := newIdentity(t)
	f := startRequests(t, self)
	conf, _ := ClientTLSConfig(newIdentity(t), self.Pin())
	c, err := (&tlsDialer{}).dial(f.addr, conf)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 4096)
	for {
		if _, err := c.Read(buf); err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				t.Fatal("the connection of an unknown key stayed open")
			}
			return
		}
	}
}

// The operator's socket lists the requests and acts on them.
func TestAdminSocket(t *testing.T) {
	self := newIdentity(t)
	f := startRequests(t, self)
	ctx := context.Background()
	adm := NewAdminClient(AdminSocket(f.dir))
	a := newIdentity(t)
	card := a.Card(identity.KindInstance, "home lab", "the first")
	f.do(t, f.httpAs(t, a), "POST", "/v1/connect", ConnectRequest{Card: card.Marshal()}, nil)
	st, err := adm.State(ctx)
	if err != nil || len(st.Pending) != 1 || st.Pending[0].ID != card.ID || st.Pending[0].Fingerprint != card.Fingerprint() || st.Pending[0].Name != "home lab" {
		t.Fatalf("state: %+v %v", st, err)
	}
	if err := adm.Do(ctx, AdminPathApprove, AdminAction{ID: card.ID, Fingerprint: "0000"}); err == nil || !strings.Contains(err.Error(), "fingerprint") {
		t.Fatalf("a wrong fingerprint: %v", err)
	}
	if err := adm.Do(ctx, AdminPathApprove, AdminAction{ID: "11111111-1111-4111-8111-111111111111", Fingerprint: card.Fingerprint()}); err == nil || !strings.Contains(err.Error(), "not-found") {
		t.Fatalf("no such request: %v", err)
	}
	if err := adm.Do(ctx, AdminPathApprove, AdminAction{ID: card.ID, Fingerprint: card.Fingerprint()}); err != nil {
		t.Fatal(err)
	}
	if st, _ := adm.State(ctx); len(st.Pending) != 0 || len(st.Members) != 1 || st.Members[0].Pinned {
		t.Fatalf("after approval: %+v", st)
	}
	if err := adm.Do(ctx, AdminPathRevoke, AdminAction{ID: card.ID}); err != nil {
		t.Fatal(err)
	}
	if err := adm.Do(ctx, AdminPathForget, AdminAction{ID: card.ID}); err != nil {
		t.Fatal(err)
	}
	// An unknown field or a second document is refused.
	if err := adm.c.call(ctx, http.MethodPost, AdminPathRefuse, map[string]string{"id": card.ID, "x": "y"}, nil); err == nil {
		t.Fatal("an unknown field was accepted")
	}
}

// The socket is private to the server's user, and a pinned instance cannot
// be revoked through it.
func TestAdminSocketIsPrivateAndPinsStay(t *testing.T) {
	self := newIdentity(t)
	pinned := newIdentity(t)
	f := startRequests(t, self, pinned.Pin())
	fi, err := os.Stat(AdminSocket(f.dir))
	if err != nil || fi.Mode().Perm()&0o077 != 0 {
		t.Fatalf("socket: %v %v", fi, err)
	}
	di, _ := os.Stat(filepath.Dir(AdminSocket(f.dir)))
	if di.Mode().Perm() != 0o700 {
		t.Fatalf("directory %v", di.Mode())
	}
	adm := NewAdminClient(AdminSocket(f.dir))
	if err := adm.Do(context.Background(), AdminPathRevoke, AdminAction{ID: pinned.Pin().ID}); err == nil || !strings.Contains(err.Error(), "pinned") {
		t.Fatalf("revoking a pin: %v", err)
	}
	if st, _ := adm.State(context.Background()); len(st.Members) != 1 || !st.Members[0].Pinned {
		t.Fatalf("members %+v", st.Members)
	}
}
