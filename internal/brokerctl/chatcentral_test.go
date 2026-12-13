package brokerctl

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/state"
)

func newID(t *testing.T) *identity.Identity {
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

// TestCentralClientRefusesSelf: a pinned server card that carries the
// instance's own UUID or key, or is not a server's card, leaves no client.
func TestCentralClientRefusesSelf(t *testing.T) {
	id, srv := newID(t), newID(t)
	if _, _, err := centralClient("https://relay.example.com:7443", srv.Card(identity.KindServer, "relay", ""), id); err != nil {
		t.Fatalf("a good card: %v", err)
	}
	for name, card := range map[string]identity.Card{
		"own card":         id.Card(identity.KindServer, "me", ""),
		"an instance card": srv.Card(identity.KindInstance, "relay", ""),
	} {
		if _, _, err := centralClient("https://relay.example.com:7443", card, id); err == nil {
			t.Errorf("%s: a client was made", name)
		}
	}
}

// TestChatRemoteProves: Ready follows the server: false while nothing
// answers, true once the pinned server names this instance, and false
// again (no fallback) once it stops.
func TestChatRemoteProves(t *testing.T) {
	srvID, a := newID(t), newID(t)
	srv, err := chatserver.Listen(chatserver.Config{StateDir: t.TempDir(), Listen: "127.0.0.1:0", Server: srvID, Pins: []identity.Pin{a.Pin()}})
	if err != nil {
		t.Fatal(err)
	}
	url := "https://" + srv.Addr().String()
	client, pin, err := centralClient(url, srvID.Card(identity.KindServer, "chat server", ""), a)
	if err != nil {
		t.Fatal(err)
	}
	r := &chatRemote{client: client, instance: a.ID(), server: pin, first: 20 * time.Millisecond, most: 50 * time.Millisecond,
		every: 50 * time.Millisecond, done: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	go r.run(ctx)
	defer func() { cancel(); <-r.done }()
	sctx, stop := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() { _ = srv.Serve(sctx); close(served) }()
	waitTrue(t, r.Ready)
	stop()
	<-served
	waitTrue(t, func() bool { return !r.Ready() })

	// A server that names another caller is never ready: B's client
	// against a server that pins B but with A's expected identity.
	b := newID(t)
	srv2, err := chatserver.Listen(chatserver.Config{StateDir: t.TempDir(), Listen: "127.0.0.1:0", Server: srvID, Pins: []identity.Pin{b.Pin()}})
	if err != nil {
		t.Fatal(err)
	}
	s2ctx, stop2 := context.WithCancel(context.Background())
	served2 := make(chan struct{})
	go func() { _ = srv2.Serve(s2ctx); close(served2) }()
	defer func() { stop2(); <-served2 }()
	c2, pin2, _ := centralClient("https://"+srv2.Addr().String(), srvID.Card(identity.KindServer, "chat server", ""), b)
	wrong := &chatRemote{client: c2, instance: a.ID(), server: pin2}
	if err := wrong.prove(context.Background()); err == nil || !strings.Contains(err.Error(), "another") {
		t.Fatalf("prove = %v", err)
	}
	// A hello with another card than the pinned one.
	other := newID(t)
	odd := &chatRemote{client: c2, instance: b.ID(), server: other.Pin()}
	if err := odd.prove(context.Background()); err == nil {
		t.Fatal("a hello without the pinned card proved")
	}
}

func waitTrue(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestChatServerChange: the record names the server last used, and a
// change is one line naming both.
func TestChatServerChange(t *testing.T) {
	st := state.State{Dir: t.TempDir()}
	local := &config.App{}
	central := &config.App{Chat: config.Chat{Server: config.ChatServer{URL: "https://relay.example.com:7443", Card: "c", Fingerprint: "3f2a 91c0 77de 0b14 5a6e c2d1 08f3 e4b9"}}}
	if line := ChatServerChange(local, st); line != "" {
		t.Fatalf("no record: %q", line)
	}
	recordChatServer(local, st, "")
	if line := ChatServerChange(local, st); line != "" {
		t.Fatalf("same server: %q", line)
	}
	line := ChatServerChange(central, st)
	if !strings.Contains(line, "the local chat server") || !strings.Contains(line, "https://relay.example.com:7443") {
		t.Fatalf("change: %q", line)
	}
	log := filepath.Join(st.Dir, "broker.log")
	recordChatServer(central, st, log)
	if b, _ := os.ReadFile(log); !strings.Contains(string(b), "the chat server changed") {
		t.Fatalf("log %q", b)
	}
	if line := ChatServerChange(central, st); line != "" {
		t.Fatalf("after the record: %q", line)
	}
	if fi, err := os.Stat(ChatServerUsedPath(st)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("record %v %v", fi, err)
	}
}
