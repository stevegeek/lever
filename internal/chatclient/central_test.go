package chatclient

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/state"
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

// central starts a real central server on loopback for pins and answers
// its URL.
func central(t *testing.T, self *identity.Identity, pins ...identity.Pin) string {
	t.Helper()
	srv, err := chatserver.Listen(chatserver.Config{StateDir: t.TempDir(), Listen: "127.0.0.1:0", Server: self, Pins: pins})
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
	// Another instance's room is refused.
	other := newIdentity(t)
	var e *Error
	if _, _, err := c.History(ctx, ids.Room(other.ID(), "room:plans"), 0, 0, 0); !errors.As(err, &e) || e.Status != 403 {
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

// A member's client reads the shared rooms it is in with each member's key,
// reads another instance's message in one, and checks its signature against
// the directory's key; a non-member's directory is empty.
func TestSharedDirectoryAndForeignRead(t *testing.T) {
	srvID, a, b, c := newIdentity(t), newIdentity(t), newIdentity(t), newIdentity(t)
	srv, err := chatserver.Listen(chatserver.Config{StateDir: t.TempDir(), Listen: "127.0.0.1:0", Server: srvID, Pins: []identity.Pin{a.Pin(), b.Pin(), c.Pin()}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	url := "https://" + srv.Addr().String()
	room, err := srv.CreateSharedRoom("ops")
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.SetRoomMember(room.ID, a.ID(), []string{"alpha"}); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetRoomMember(room.ID, b.ID(), []string{"beta"}); err != nil {
		t.Fatal(err)
	}
	cl := func(id *identity.Identity) *Client {
		x, err := NewCentral(url, srvID.Pin(), id)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(x.Close)
		return x
	}
	ca, cb, cc := cl(a), cl(b), cl(c)
	mid, _ := ids.NewMessage(a.ID())
	from, to := "agent:"+ids.Agent(a.ID(), "alpha"), "agent:"+ids.Agent(b.ID(), "beta")
	m := msgstore.Message{ID: mid, Room: room.ID, From: from, To: []string{to}, Kind: msgstore.KindMsg, Text: "hello b", Time: t0,
		States: map[string]string{to: msgstore.StatePending}}
	m.Sig = a.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text})
	if _, err := ca.Post(ctx, m); err != nil {
		t.Fatal(err)
	}
	dir, err := cb.Directory(ctx)
	if err != nil || len(dir) != 1 || dir[0].ID != room.ID || len(dir[0].Members) != 2 {
		t.Fatalf("directory %+v %v", dir, err)
	}
	var aKey ed25519.PublicKey
	for _, mem := range dir[0].Members {
		if mem.Instance == a.ID() {
			aKey = mem.Key
		}
	}
	msgs, _, err := cb.History(ctx, room.ID, 0, 0, 0)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("B reads: %v %v", msgs, err)
	}
	got := msgs[0]
	if !identity.VerifyMessage(aKey, identity.MessageFields{ID: got.ID, Room: got.Room, From: got.From, To: got.To, Kind: got.Kind, Tier: got.Tier, Time: got.Time, Text: got.Text}, got.Sig) {
		t.Fatal("A's signature does not verify against the directory's key")
	}
	if empty, err := cc.Directory(ctx); err != nil || len(empty) != 0 {
		t.Fatalf("C's directory %v %v", empty, err)
	}
}
