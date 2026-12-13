package brokerctl

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/state"
)

const (
	childInstance = "8c1f0a52-3b7e-4c19-9a55-0d2f6b7e41aa"
	otherInstance = "8c1f0a52-3b7e-4c19-9a55-0d2f6b7e41ab"
)

// TestHelperChatServe is the chat server child the tests start: it serves
// as `lever chat serve --local` does, until its stdin closes. Its first
// start exits on its own after a moment, as a crash would. It does nothing
// when run as a test.
func TestHelperChatServe(t *testing.T) {
	args := os.Args
	i := 0
	for i < len(args) && args[i] != "--" {
		i++
	}
	if i+3 >= len(args) {
		return
	}
	dir, sock, inst := args[i+1], args[i+2], args[i+3]
	starts := filepath.Join(filepath.Dir(dir), "starts")
	b, _ := os.ReadFile(starts)
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	_ = os.WriteFile(starts, []byte(strconv.Itoa(n+1)), 0o600)
	srv, err := chatserver.Listen(chatserver.Config{StateDir: dir, Socket: sock, Local: inst})
	if err != nil {
		os.Exit(3)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		cancel()
	}()
	if n == 0 {
		go func() {
			time.Sleep(300 * time.Millisecond)
			cancel()
		}()
	}
	_ = srv.Serve(ctx)
	os.Exit(0)
}

func testChild(t *testing.T, serves, proves string) (*chatChild, string) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "lcc") // short: socket paths are capped
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "c.sock")
	c := &chatChild{
		argv:     []string{os.Args[0], "-test.run=^TestHelperChatServe$", "--", filepath.Join(dir, "chat"), sock, serves},
		instance: proves, client: chatclient.NewLocal(sock),
		first: 20 * time.Millisecond, most: 100 * time.Millisecond, helloWait: 5 * time.Second, done: make(chan struct{}),
	}
	return c, dir
}

func waitChat(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The child is started, proved by hello, restarted after it dies (chat is
// down meanwhile), and stopped with the broker.
func TestChatChildRestarts(t *testing.T) {
	c, dir := testChild(t, childInstance, childInstance)
	ctx, cancel := context.WithCancel(context.Background())
	go c.run(ctx)
	waitChat(t, "the first start", c.Ready)
	waitChat(t, "the crash", func() bool { return !c.Ready() })
	waitChat(t, "the restart", c.Ready)
	b, _ := os.ReadFile(filepath.Join(dir, "starts"))
	if strings.TrimSpace(string(b)) != "2" {
		t.Fatalf("starts %q", b)
	}
	cancel()
	<-c.done
	if c.Ready() {
		t.Fatal("ready after the stop")
	}
	if _, err := c.client.Hello(context.Background()); err == nil {
		t.Fatal("the child outlived the stop")
	}
}

// A server that says this broker is another instance is never used.
func TestChatChildRefusesAnotherCaller(t *testing.T) {
	c, _ := testChild(t, otherInstance, childInstance)
	c.helloWait = 300 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	go c.run(ctx)
	time.Sleep(time.Second)
	if c.Ready() {
		t.Fatal("ready with a server that names another caller")
	}
	cancel()
	<-c.done
}

// No chat for a state directory inside the tree (where agents mount), or
// for one moved or copied (the identity is another directory's); the
// identity lock is held while chat runs and released at the stop.
func TestStartChatRefuses(t *testing.T) {
	tree := t.TempDir()
	inside := state.State{Dir: filepath.Join(tree, ".lever")}
	app := &config.App{Name: "demo", Tree: tree}
	if s := startChat(context.Background(), app, inside, ServeEnv{}); s.cfg.Server != nil || s.cfg.Identity != nil {
		t.Fatal("chat with the state directory inside the tree")
	}
	if _, err := os.Lstat(identity.Dir(inside.Dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("an identity was made inside the tree")
	}
	old := chatBinary
	chatBinary = func() (string, error) { return "/bin/false", nil } // never this test binary
	t.Cleanup(func() { chatBinary = old })
	root, err := os.MkdirTemp("/tmp", "lsc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	st := state.State{Dir: filepath.Join(root, "a")}
	s := startChat(context.Background(), app, st, ServeEnv{})
	if s.cfg.Server == nil || s.cfg.Identity == nil {
		t.Fatal("no chat for a state directory outside the tree")
	}
	if _, err := identity.Lock(identity.Dir(st.Dir)); !errors.Is(err, identity.ErrBusy) {
		t.Fatalf("the identity lock is not held while chat runs: %v", err)
	}
	s.stop()
	held, err := identity.Lock(identity.Dir(st.Dir))
	if err != nil {
		t.Fatalf("the lock was not released at the stop: %v", err)
	}
	held.Unlock()
	// A copy of the state directory is another directory: its identity is
	// not this one's, and chat is off until keep or new.
	copied := state.State{Dir: filepath.Join(root, "b")}
	if err := os.CopyFS(copied.Dir, os.DirFS(st.Dir)); err != nil {
		t.Fatal(err)
	}
	_ = filepath.Walk(copied.Dir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && fi.IsDir() {
			return os.Chmod(p, 0o700)
		}
		if err == nil {
			return os.Chmod(p, 0o600)
		}
		return err
	})
	if _, err := identity.Load(identity.Dir(copied.Dir), mustInstanceID(t, copied)); !errors.Is(err, identity.ErrOtherInstance) {
		t.Fatalf("the copy's identity: %v", err)
	}
	if s := startChat(context.Background(), app, copied, ServeEnv{}); s.cfg.Server != nil {
		t.Fatal("chat with a copied identity")
	}
}

func mustInstanceID(t *testing.T, st state.State) string {
	t.Helper()
	id, err := st.EnsureInstanceID()
	if err != nil {
		t.Fatal(err)
	}
	return id
}
