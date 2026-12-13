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
)

const chatTestInstance = "8c1f0a52-3b7e-4c19-9a55-0d2f6b7e41aa"

func TestChatServeFlags(t *testing.T) {
	wantSubcommands(t, "chat", "serve")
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
