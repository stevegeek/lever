package chatclient

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stevegeek/lever/v2/internal/chatserver"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/msgstore"
)

// localServer runs a local server (chatserver.New) for the
// supervisor inst, on a socket the test binds as a parent would, with a
// fresh server key; it answers the socket, the key and the supervisor.
func localServer(t *testing.T) (string, *identity.Identity, *identity.Identity) {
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
	srv, err := chatserver.New(chatserver.Config{Server: key, Local: inst, SupervisorKey: sup.PublicKey(), Store: filepath.Join(d, "store"),
		SupervisorPID: os.Getpid()},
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
		Tier: m.Tier, Time: m.Time, Text: m.Text, Files: m.Files})
	return m
}

// TestLocalClientPins: a client pinned to another server key, or holding
// another instance's key, gets nowhere; a plain local client gets no
// answer either.
func TestLocalClientPins(t *testing.T) {
	sock, key, sup := localServer(t)
	other, err := identity.NewServerKey()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	wrongPin, err := NewUnix(sock, other.Pin(), sup)
	if err != nil {
		t.Fatal(err)
	}
	defer wrongPin.Close()
	if _, err := wrongPin.Hello(ctx); err == nil {
		t.Fatal("a client pinned to another key reached the server")
	}
	wrongSelf, err := NewUnix(sock, key.Pin(), other)
	if err != nil {
		t.Fatal(err)
	}
	defer wrongSelf.Close()
	if _, err := wrongSelf.Hello(ctx); err == nil {
		t.Fatal("another key was served")
	}
	plain := newPlain(sock)
	defer plain.Close()
	if _, err := plain.Hello(ctx); err == nil {
		t.Fatal("a keyless client was served")
	}
	if _, err := NewUnix(sock, sup.Pin(), sup); err == nil {
		t.Fatal("a client pinned to its own key")
	}
	if _, err := NewUnix("", key.Pin(), sup); err == nil {
		t.Fatal("a client with no socket")
	}
}
