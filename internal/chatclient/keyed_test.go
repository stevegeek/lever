package chatclient

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/msgstore"
)

// keyedServer runs a keyed local server (chatserver.New) for the
// supervisor inst, on a socket the test binds as a parent would, with a
// fresh server key; it answers the socket, the key and the supervisor.
func keyedServer(t *testing.T) (string, *identity.Identity, *identity.Identity) {
	t.Helper()
	d := shortDir(t)
	sock, err := chatserver.BindSocket(filepath.Join(d, "chat.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sock.Close() })
	key, err := identity.NewServerKey()
	if err != nil {
		t.Fatal(err)
	}
	seedFrom, err := identity.NewServerKey()
	if err != nil {
		t.Fatal(err)
	}
	sup, err := identity.FromSeed(inst, seedFrom.Seed())
	if err != nil {
		t.Fatal(err)
	}
	srv, err := chatserver.New(chatserver.Config{Server: key, Local: inst, SupervisorKey: sup.PublicKey(), Store: filepath.Join(d, "store")},
		chatserver.Listeners{Unix: sock.Listener()})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return sock.Path(), key, sup
}

func signedBy(sup *identity.Identity, m msgstore.Message) msgstore.Message {
	m.Sig = sup.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind,
		Tier: m.Tier, Time: m.Time, Text: m.Text})
	return m
}

// TestKeyedRoundTrip: the old routes over the keyed socket, with records
// off: hello names the supervisor and carries the server's card; posts
// (signed: the server knows the caller's key now), history, both marks and
// the summary work; the status route answers.
func TestKeyedRoundTrip(t *testing.T) {
	sock, key, sup := keyedServer(t)
	c, err := NewLocalKeyed(sock, key.Pin(), sup)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx := context.Background()
	h, err := c.Hello(ctx)
	if err != nil || h.Caller != inst || h.Card == nil || !h.Card.Pin().Equal(key.Pin()) {
		t.Fatalf("hello = %+v, %v", h, err)
	}
	m := signedBy(sup, message(1))
	if seq, err := c.Post(ctx, m); err != nil || seq != 1 {
		t.Fatalf("post = %d, %v", seq, err)
	}
	if _, err := c.Post(ctx, message(2)); err == nil {
		t.Fatal("an unsigned post was taken")
	}
	if seq, err := c.Post(ctx, signedBy(sup, message(3))); err != nil || seq != 2 {
		t.Fatalf("second post = %d, %v", seq, err)
	}
	msgs, _, err := c.History(ctx, rm, 0, 0, 0)
	if err != nil || len(msgs) != 2 {
		t.Fatalf("history = %+v, %v", msgs, err)
	}
	if err := c.Mark(ctx, rm, Mark{Kind: chatserver.MarkDelivery, ID: m.ID, Party: alpha, State: msgstore.StateDelivered}); err != nil {
		t.Fatal(err)
	}
	if err := c.Mark(ctx, rm, Mark{Kind: chatserver.MarkRead, Reader: alpha, Upto: m.ID}); err != nil {
		t.Fatal(err)
	}
	sums, err := c.Summary(ctx, alpha, []string{rm})
	if err != nil || sums[rm].Read != m.ID {
		t.Fatalf("summary = %+v, %v", sums, err)
	}
	if _, err := c.Status(ctx); err != nil {
		t.Fatalf("status: %v", err)
	}
}

// TestKeyedClientPins: a client pinned to another server key, or holding
// another instance's key, gets nowhere; a plain local client gets no
// answer either.
func TestKeyedClientPins(t *testing.T) {
	sock, key, sup := keyedServer(t)
	other, err := identity.NewServerKey()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	wrongPin, err := NewLocalKeyed(sock, other.Pin(), sup)
	if err != nil {
		t.Fatal(err)
	}
	defer wrongPin.Close()
	if _, err := wrongPin.Hello(ctx); err == nil {
		t.Fatal("a client pinned to another key reached the server")
	}
	wrongSelf, err := NewLocalKeyed(sock, key.Pin(), other)
	if err != nil {
		t.Fatal(err)
	}
	defer wrongSelf.Close()
	if _, err := wrongSelf.Hello(ctx); err == nil {
		t.Fatal("another key was served")
	}
	plain := NewLocal(sock)
	defer plain.Close()
	if _, err := plain.Hello(ctx); err == nil {
		t.Fatal("a keyless client was served")
	}
	if _, err := NewLocalKeyed(sock, sup.Pin(), sup); err == nil {
		t.Fatal("a client pinned to its own key")
	}
	if _, err := NewLocalKeyed("", key.Pin(), sup); err == nil {
		t.Fatal("a client with no socket")
	}
}
