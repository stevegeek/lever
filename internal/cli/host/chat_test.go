package host

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/state"
)

const chatTestInstance = "8c1f0a52-3b7e-4c19-9a55-0d2f6b7e41aa"

func TestChatServeFlags(t *testing.T) {
	wantSubcommands(t, "chat", "serve", "card")
	good := chatServeOpts{local: true, state: "/s/chat", socket: "/s/chat.sock", instance: chatTestInstance}
	if err := good.check(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*chatServeOpts){
		"not local":       func(o *chatServeOpts) { o.local = false },
		"no state":        func(o *chatServeOpts) { o.state = "" },
		"relative state":  func(o *chatServeOpts) { o.state = "chat" },
		"no socket":       func(o *chatServeOpts) { o.socket = "" },
		"relative socket": func(o *chatServeOpts) { o.socket = "chat.sock" },
		"bad instance":    func(o *chatServeOpts) { o.instance = strings.ToUpper(chatTestInstance) },
	} {
		o := good
		change(&o)
		if err := o.check(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := (chatServeOpts{config: "/s/chat-server.yaml"}).check(); err != nil {
		t.Fatalf("--config: %v", err)
	}
	if err := (chatServeOpts{config: "/s/chat-server.yaml", local: true}).check(); err == nil {
		t.Fatal("--config with --local accepted")
	}
	c := newChatServeCmd()
	c.SetArgs([]string{"--state", "/s/chat", "--socket", "/s/chat.sock", "--instance", chatTestInstance})
	c.SetOut(io.Discard)
	c.SetErr(io.Discard)
	if err := c.Execute(); err == nil || !strings.Contains(err.Error(), "--local") {
		t.Fatalf("serve without --local = %v", err)
	}
}

// TestChatServeStopsOnStdinClose: the local server answers until its
// standard input closes, then stops and removes its socket.
func TestChatServeStopsOnStdinClose(t *testing.T) {
	d, err := os.MkdirTemp("", "chat")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	o := chatServeOpts{local: true, state: filepath.Join(d, "chat"), socket: filepath.Join(d, "chat.sock"), instance: chatTestInstance}
	r, w := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- runChatServe(context.Background(), r, o) }()
	c := chatclient.NewLocal(o.socket)
	defer c.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		h, err := c.Hello(context.Background())
		if err == nil {
			if h.Caller != chatTestInstance {
				t.Fatalf("caller = %q", h.Caller)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the server never answered: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	w.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the server outlived its standard input")
	}
	if _, err := os.Lstat(o.socket); !os.IsNotExist(err) {
		t.Fatalf("socket left behind: %v", err)
	}
}

// TestCentralChatServe: chat-server.yaml makes a central server with the
// server's own identity (made once, kept), the pinned instances and their
// quotas, and the card command prints the same card the server serves.
func TestCentralChatServe(t *testing.T) {
	dir := t.TempDir()
	inst := newHostIdentity(t)
	card := inst.Card(identity.KindInstance, "home-lab", "")
	if err := os.WriteFile(filepath.Join(dir, "home.card.json"), card.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(dir, "state")
	cfgPath := filepath.Join(dir, "chat-server.yaml")
	body := "listen: 127.0.0.1:17443\nstate: " + stateDir + "\nname: relay\ninstances:\n  - card: home.card.json\n    fingerprint: \"" +
		card.Fingerprint() + "\"\n    quota: {posts: 5}\n"
	if err := os.WriteFile(cfgPath, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, release, err := centralChatServer(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := centralChatServer(cfgPath); err == nil {
		t.Fatal("a second server on the same state directory")
	}
	q := cfg.Quotas[inst.ID()]
	if len(cfg.Pins) != 1 || !cfg.Pins[0].Equal(inst.Pin()) || q.Posts != 5 || q.Conns != chatserver.DefaultQuota.Conns {
		t.Fatalf("config %+v", cfg)
	}
	fp := cfg.Server.Fingerprint()
	// The card prints while the server holds the identity lock.
	defer release()
	var out, errOut strings.Builder
	c := newChatCardCmd()
	c.SetArgs([]string{"--config", cfgPath})
	c.SetOut(&out)
	c.SetErr(&errOut)
	if err := c.Execute(); err != nil {
		t.Fatal(err)
	}
	got, err := identity.ParseCard([]byte(strings.TrimSpace(out.String())))
	if err != nil || got.Kind != identity.KindServer || got.Fingerprint() != fp || got.Name != "relay" ||
		!strings.Contains(errOut.String(), fp) {
		t.Fatalf("card %+v %v %q", got, err, errOut.String())
	}
}

func newHostIdentity(t *testing.T) *identity.Identity {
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
