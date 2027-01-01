package chatclient

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/chatserver"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/msgstore"
	"github.com/stevegeek/lever/v2/internal/state"
)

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

// central starts a real central server on loopback for pins, supervised
// by a key of its own, and answers its URL.
func central(t *testing.T, self *identity.Identity, pins ...identity.Pin) string {
	t.Helper()
	d := shortDir(t)
	sock, err := chatserver.BindSocket(filepath.Join(d, "chat.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sock.Close() })
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	sup, err := identity.NewServerKey()
	if err != nil {
		t.Fatal(err)
	}
	srv, err := chatserver.New(chatserver.Config{Server: self, Local: sup.ID(), SupervisorKey: sup.PublicKey(),
		Store: filepath.Join(d, "store"), Pins: pins}, chatserver.Listeners{Unix: sock.Listener(), TCP: tcp})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return "https://" + srv.Addr().String()
}

func signed(id *identity.Identity) msgstore.Message {
	mid, err := ids.NewMessage(id.ID())
	if err != nil {
		panic(err)
	}
	m := msgstore.Message{ID: mid,
		Room: ids.Room(id.ID(), "room:plans"), From: "user:" + id.ID() + "/op@example.com", Kind: msgstore.KindMsg,
		Text: "hello", Time: t0, Tier: "operator", States: map[string]string{"agent:" + id.ID() + "/alpha": msgstore.StatePending}}
	m.Sig = id.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text})
	return m
}

// TestCentralRoundTrip: every route over pinned TLS.
func TestCentralRoundTrip(t *testing.T) {
	srvID, a := newIdentity(t), newIdentity(t)
	url := central(t, srvID, a.Pin())
	c, err := NewCentral(url, srvID.Pin(), a)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	ctx := context.Background()
	h, err := c.Hello(ctx)
	if err != nil || h.Caller != a.ID() || h.Card == nil || !h.Card.Pin().Equal(srvID.Pin()) {
		t.Fatalf("hello %+v %v", h, err)
	}
	m := signed(a)
	since := t0.Add(-time.Hour)
	rec := signRoom(t, a, m.Room, 1, since, member(a, since, "alpha", "op@example.com"))
	if _, err := c.PutRecord(ctx, rec); err != nil {
		t.Fatal(err)
	}
	if seq, err := c.Post(ctx, m); err != nil || seq != 1 {
		t.Fatalf("post %d %v", seq, err)
	}
	msgs, _, err := c.History(ctx, m.Room, 0, 0, 0)
	if err != nil || len(msgs) != 1 || msgs[0].ID != m.ID {
		t.Fatalf("history %v %v", msgs, err)
	}
	if err := c.Mark(ctx, m.Room, Mark{Kind: chatserver.MarkDelivery, ID: m.ID, Party: "agent:" + a.ID() + "/alpha", State: msgstore.StateDelivered}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Summary(ctx, "user:"+a.ID()+"/op@example.com", []string{m.Room}); err != nil {
		t.Fatal(err)
	}
	if st := c.Stats(); st.LastContact.IsZero() || st.Breaches != 0 {
		t.Fatalf("stats %+v", st)
	}
	// Another instance's room is not found.
	other := newIdentity(t)
	var e *Error
	if _, _, err := c.History(ctx, ids.Room(other.ID(), "room:plans"), 0, 0, 0); !errors.As(err, &e) || e.Status != 404 {
		t.Fatalf("another instance's room: %v", err)
	}
}

// TestCentralWrongKeys: a client pinning another server key, and a client
// the server has not pinned, get no answer.
func TestCentralWrongKeys(t *testing.T) {
	srvID, a, stranger := newIdentity(t), newIdentity(t), newIdentity(t)
	url := central(t, srvID, a.Pin())
	for name, mk := range map[string]func() (*Client, error){
		"another server key": func() (*Client, error) { return NewCentral(url, newIdentity(t).Pin(), a) },
		"an unpinned client": func() (*Client, error) { return NewCentral(url, srvID.Pin(), stranger) },
	} {
		c, err := mk()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Hello(context.Background()); err == nil {
			t.Errorf("%s: hello answered", name)
		}
		c.Close()
	}
}

// TestNewCentralRefuses: a URL that is not https://host[:port], and a
// server pin that is the instance itself.
func TestNewCentralRefuses(t *testing.T) {
	srvID, a := newIdentity(t), newIdentity(t)
	for name, url := range map[string]string{
		"http":  "http://relay.example.com:7443",
		"path":  "https://relay.example.com:7443/chat",
		"user":  "https://u@relay.example.com",
		"query": "https://relay.example.com?x=1",
		"empty": "https://",
	} {
		if _, err := NewCentral(url, srvID.Pin(), a); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := NewCentral("https://relay.example.com", a.Pin(), a); err == nil {
		t.Error("a pin of the instance itself was accepted")
	}
	if _, err := NewCentral("https://relay.example.com", identity.Pin{ID: srvID.ID(), Key: a.PublicKey()}, a); err == nil {
		t.Error("a pin with the instance's key was accepted")
	}
}

// TestCentralOversizedAnswer: a pinned server that answers over the cap is
// a breach: the client closes and backs off.
func TestCentralOversizedAnswer(t *testing.T) {
	srvID, a := newIdentity(t), newIdentity(t)
	conf, err := chatserver.ServerTLSConfig(srvID, []identity.Pin{a.Pin()})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", conf)
	if err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("x", chatserver.MaxResponse)
	hs := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"protocol":2,"caller":"` + big + `"}`))
	})}
	go func() { _ = hs.Serve(ln) }()
	t.Cleanup(func() { hs.Close() })
	c, err := NewCentral("https://"+ln.Addr().(*net.TCPAddr).String(), srvID.Pin(), a)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Hello(context.Background()); !errors.Is(err, ErrBreach) {
		t.Fatalf("hello: %v", err)
	}
	if _, err := c.Hello(context.Background()); !errors.Is(err, ErrBackoff) {
		t.Fatalf("after the breach: %v", err)
	}
	if c.Stats().Breaches != 1 {
		t.Fatalf("stats %+v", c.Stats())
	}
}
