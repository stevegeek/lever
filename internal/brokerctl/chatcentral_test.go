package brokerctl

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/chatclient"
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
	// The record keeps the server before and when it changed: doctor shows
	// it for seven days, and using the server again keeps the time.
	now := time.Now()
	if line := ChatServerRecentChange(central, st, now); !strings.Contains(line, "was the local chat server") ||
		!strings.Contains(line, "relay.example.com") {
		t.Fatalf("recent change: %q", line)
	}
	before, _ := os.ReadFile(ChatServerUsedPath(st))
	recordChatServer(central, st, log)
	if after, _ := os.ReadFile(ChatServerUsedPath(st)); string(after) != string(before) {
		t.Fatalf("the same server rewrote the record: %q -> %q", before, after)
	}
	if line := ChatServerRecentChange(central, st, now.Add(8*24*time.Hour)); line != "" {
		t.Fatalf("after seven days: %q", line)
	}
	if line := ChatServerRecentChange(local, st, now); line != "" {
		t.Fatalf("for another server: %q", line)
	}
}

// centralState makes a state directory outside any tree with its identity
// made, and a lever.yaml that pins card (fingerprint and all) at url.
func centralState(t *testing.T, url string, card func(self *identity.Identity) identity.Card) (*config.App, state.State, *identity.Identity) {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "lcc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	st := state.State{Dir: filepath.Join(root, "state")}
	iid, err := st.EnsureInstanceID()
	if err != nil {
		t.Fatal(err)
	}
	held, err := identity.Lock(identity.Dir(st.Dir))
	if err != nil {
		t.Fatal(err)
	}
	self, err := identity.Create(held, iid)
	held.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	inst := filepath.Join(root, "inst")
	if err := os.MkdirAll(filepath.Join(inst, "ws"), 0o755); err != nil {
		t.Fatal(err)
	}
	c := card(self)
	if err := os.WriteFile(filepath.Join(inst, "relay.card.json"), c.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	body := "name: demo\nbackend: orbstack\ntree: ws\nbroker:\n  llm_auth: subscription\nchat:\n  server:\n    url: " + url +
		"\n    card: relay.card.json\n    fingerprint: \"" + c.Fingerprint() + "\"\n"
	p := filepath.Join(inst, "lever.yaml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	app, err := config.LoadNoHostChecks(p)
	if err != nil {
		t.Fatal(err)
	}
	return app, st, self
}

// startChat in central mode: with the server unreachable it starts no
// local child and makes no socket, and chat is not ready; the client it
// hands the broker is the pinned TLS client, ready once the server at the
// URL answers.
func TestStartChatCentralUnreachable(t *testing.T) {
	old := chatBinary
	chatBinary = func() (string, error) {
		t.Error("a local chat server was started in central mode")
		return "/bin/false", nil
	}
	t.Cleanup(func() { chatBinary = old })
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := free.Addr().String()
	free.Close()
	srvID := newID(t)
	app, st, self := centralState(t, "https://"+addr, func(*identity.Identity) identity.Card {
		return srvID.Card(identity.KindServer, "relay", "")
	})
	s := startChat(context.Background(), app, st, ServeEnv{})
	defer s.stop()
	if s.cfg.Server == nil || s.cfg.Ready == nil {
		t.Fatal("no chat client in central mode")
	}
	time.Sleep(300 * time.Millisecond)
	if s.cfg.Ready() {
		t.Fatal("ready with the server unreachable")
	}
	if _, err := os.Lstat(st.ChatSock()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a local socket: %v", err)
	}
	if _, err := os.Lstat(st.ChatDir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a local store: %v", err)
	}
	srv, err := chatserver.Listen(chatserver.Config{StateDir: t.TempDir(), Listen: addr, Server: srvID, Pins: []identity.Pin{self.Pin()}})
	if err != nil {
		t.Skip("the port was taken meanwhile:", err)
	}
	sctx, stop := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() { _ = srv.Serve(sctx); close(served) }()
	defer func() { stop(); <-served }()
	waitTrue(t, s.cfg.Ready)
	client, ok := s.cfg.Server.(*chatclient.Client)
	if !ok {
		t.Fatalf("the chat server is a %T", s.cfg.Server)
	}
	h, err := client.Hello(context.Background())
	if err != nil || h.Caller != self.ID() {
		t.Fatalf("hello through the broker's client: %+v %v", h, err)
	}
}

// A pinned server card that is the instance's own: no chat.
func TestStartChatCentralRefusesOwnCard(t *testing.T) {
	app, st, _ := centralState(t, "https://127.0.0.1:1", func(self *identity.Identity) identity.Card {
		return self.Card(identity.KindServer, "me", "")
	})
	s := startChat(context.Background(), app, st, ServeEnv{})
	defer s.stop()
	if s.cfg.Server != nil || s.cfg.Identity != nil {
		t.Fatal("chat with the instance's own card pinned as the server")
	}
}

// chat.hub.instance that is this instance's own id: no chat, refused at
// start (config cannot know the id).
func TestStartChatRefusesSelfAsHub(t *testing.T) {
	srvID := newID(t)
	app, st, self := centralState(t, "https://127.0.0.1:1", func(*identity.Identity) identity.Card {
		return srvID.Card(identity.KindServer, "relay", "")
	})
	app.Chat.Hub = &config.ChatHub{Instance: self.ID()}
	s := startChat(context.Background(), app, st, ServeEnv{})
	defer s.stop()
	if s.cfg.Server != nil || s.cfg.Identity != nil {
		t.Fatal("chat with chat.hub.instance naming this instance")
	}
}

// An instance the server does not serve yet sends its card and waits; once
// the operator approves it, it is proved and ready, with no restart. A card
// is never sent to a server that is not the pinned one.
func TestChatRemoteAsksToBeServed(t *testing.T) {
	srvID, a := newID(t), newID(t)
	srv, err := chatserver.Listen(chatserver.Config{StateDir: t.TempDir(), Listen: "127.0.0.1:0", Server: srvID, Requests: true})
	if err != nil {
		t.Fatal(err)
	}
	sctx, stop := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() { _ = srv.Serve(sctx); close(served) }()
	defer func() { stop(); <-served }()
	url := "https://" + srv.Addr().String()
	client, pin, err := centralClient(url, srvID.Card(identity.KindServer, "chat server", ""), a)
	if err != nil {
		t.Fatal(err)
	}
	card := a.Card(identity.KindInstance, "home", "")
	r := &chatRemote{client: client, instance: a.ID(), server: pin, card: card.Marshal(), first: 20 * time.Millisecond,
		most: 50 * time.Millisecond, every: 50 * time.Millisecond, done: make(chan struct{})}
	err = r.prove(context.Background())
	if err == nil || !strings.Contains(err.Error(), "waiting for the chat server's operator") || !strings.Contains(err.Error(), card.Fingerprint()) {
		t.Fatalf("prove = %v", err)
	}
	if p := srv.Pending(); len(p) != 1 || p[0].ID != a.ID() {
		t.Fatalf("pending %+v", p)
	}
	// run keeps the reason, for doctor, until the server proves.
	client2, _, err := centralClient(url, srvID.Card(identity.KindServer, "chat server", ""), a)
	if err != nil {
		t.Fatal(err)
	}
	r2 := &chatRemote{client: client2, instance: a.ID(), server: pin, card: card.Marshal(), first: 20 * time.Millisecond,
		most: 50 * time.Millisecond, every: 50 * time.Millisecond, done: make(chan struct{})}
	rctx, rcancel := context.WithCancel(context.Background())
	go r2.run(rctx)
	for i := 0; i < 100 && r2.Why() == ""; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if w := r2.Why(); !strings.Contains(w, "waiting for the chat server's operator") {
		t.Fatalf("why = %q", w)
	}
	rcancel()
	<-r2.done
	if err := srv.Approve(a.ID(), card.Fingerprint()); err != nil {
		t.Fatal(err)
	}
	if err := r.prove(context.Background()); err != nil {
		t.Fatalf("after approval: %v", err)
	}
	// A server whose card is not the pinned one is sent nothing.
	other := newID(t)
	wrongPin := &chatRemote{client: client, instance: a.ID(), server: other.Pin(), card: card.Marshal()}
	if err := srv.Revoke(a.ID()); err != nil {
		t.Fatal(err)
	}
	if err := wrongPin.prove(context.Background()); err == nil || !strings.Contains(err.Error(), "pinned card") {
		t.Fatalf("a wrong server: %v", err)
	}
	// A revoked instance is told so, with no card sent.
	if err := r.prove(context.Background()); err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("revoked: %v", err)
	}
}
