package brokerctl

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/chatclient"
	"github.com/stevegeek/lever/v2/internal/chatserver"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/msgstore"
	"github.com/stevegeek/lever/v2/internal/state"
)

// The test binary is also the chat server child: started as `<bin> broker
// chat ...` (the argument list a supervisor gives lever), it runs
// RunChatChild, as `lever broker chat` does.
func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == "broker" && os.Args[2] == "chat" {
		if err := RunChatChild(context.Background(), os.Args[3:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "child:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if dir := os.Getenv(superviseEnv); dir != "" {
		superviseForTest(dir)
	}
	os.Exit(m.Run())
}

func waitChat(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// localChat is an instance with local chat whose state directory has a
// short path (socket paths are capped), with the test binary as the
// child and a short backoff.
func localChat(t *testing.T) (*config.App, state.State) {
	t.Helper()
	oldFirst, oldMost := chatBackoffFirst, chatBackoffMost
	chatBackoffFirst, chatBackoffMost = 20*time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { chatBackoffFirst, chatBackoffMost = oldFirst, oldMost })
	root, err := os.MkdirTemp("/tmp", "lcc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	return &config.App{Name: "demo", Tree: t.TempDir()}, state.State{Dir: filepath.Join(root, "s")}
}

func socketIno(t *testing.T, p string) uint64 {
	t.Helper()
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Sys().(*syscall.Stat_t).Ino
}

// The child killed three times: each start has a new
// key and a new client pinned to it, so the broker's calls go on after
// each restart and a client pinned to an old key is refused; with the
// seccomp filter in force the listeners survive the restarts. The stop
// ends the child, closes the socket and releases the lock.
func TestChatChildThreeKills(t *testing.T) {
	app, st := localChat(t)
	s := startChat(context.Background(), app, st, ServeEnv{})
	if s.off != "" || s.child == nil {
		t.Fatalf("chat off: %s", s.off)
	}
	c := s.child
	waitChat(t, "the first start", c.Ready)
	id := s.cfg.Identity
	ino := socketIno(t, st.ChatSock())
	seen := map[string]bool{}
	pid := c.pid.Load()
	for i := range 4 {
		pin := *c.pin.Load()
		if seen[string(pin.Key)] || seen[pin.ID] {
			t.Fatalf("start %d reused a key", i)
		}
		seen[string(pin.Key)], seen[pin.ID] = true, true
		if _, err := s.cfg.Server.Summary(context.Background(), "agent:"+id.ID()+"/demo", nil); err != nil {
			t.Fatalf("start %d: a call through the broker's client: %v", i, err)
		}
		h, err := c.client.Client().Hello(context.Background())
		if err != nil || h.Caller != id.ID() {
			t.Fatalf("start %d: hello %+v %v", i, h, err)
		}
		if st, err := ReadChatChildState(st); err != nil || !st.Up || st.PID != int(pid) || st.Starts != i+1 || st.Mode != string(ChatSandboxMode()) || st.Parent != os.Getpid() {
			t.Fatalf("start %d: status %+v %v", i, st, err)
		}
		if i == 3 {
			break
		}
		if err := syscall.Kill(int(pid), syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		waitChat(t, "the kill", func() bool { return !c.Ready() || c.pid.Load() != pid })
		waitChat(t, "the restart", func() bool { return c.Ready() && c.pid.Load() != pid })
		pid = c.pid.Load()
		// A client pinned to the old key: the new child does not have it.
		old, err := chatclient.NewUnix(st.ChatSock(), pin, id)
		if err != nil {
			t.Fatal(err)
		}
		hctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		if _, err := old.Hello(hctx); err == nil {
			t.Fatalf("restart %d: a client pinned to the old key was answered", i)
		}
		cancel()
		old.Close()
		if c.reuse.Load() && socketIno(t, st.ChatSock()) != ino {
			t.Fatalf("restart %d: the socket was bound again with the filter in force", i)
		}
	}
	s.stop()
	if c.Ready() {
		t.Fatal("ready after the stop")
	}
	if err := syscall.Kill(int(pid), 0); err == nil {
		t.Fatal("the child outlived the stop")
	}
	if _, err := os.Lstat(st.ChatSock()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the socket after the stop: %v", err)
	}
	if st, err := ReadChatChildState(st); err != nil || st.Up {
		t.Fatalf("status after the stop %+v %v", st, err)
	}
}

// Without the filter a child could leave a process that holds the
// listeners: each start then gets a socket bound afresh.
func TestChatChildFreshListenersWithoutFilter(t *testing.T) {
	app, st := localChat(t)
	s := startChat(context.Background(), app, st, ServeEnv{})
	defer s.stop()
	c := s.child
	waitChat(t, "the first start", c.Ready)
	c.reuse.Store(false) // read by the next start only
	// A second link keeps the first socket's inode in use, so a socket
	// bound afresh cannot get its number.
	if err := os.Link(st.ChatSock(), filepath.Join(filepath.Dir(st.Dir), "first.sock")); err != nil {
		t.Fatal(err)
	}
	ino, pid := socketIno(t, st.ChatSock()), c.pid.Load()
	_ = syscall.Kill(int(pid), syscall.SIGKILL)
	waitChat(t, "the restart", func() bool { return c.Ready() && c.pid.Load() != pid })
	pid = c.pid.Load()
	_ = syscall.Kill(int(pid), syscall.SIGKILL)
	waitChat(t, "the second restart", func() bool { return c.Ready() && c.pid.Load() != pid })
	if socketIno(t, st.ChatSock()) == ino {
		t.Fatal("the socket was reused without the filter")
	}
}

// No chat for a state directory inside the tree (where agents mount), or
// for one moved or copied (the identity is another directory's); the
// identity lock is held while chat runs and released at the stop. A child
// that never serves leaves chat down.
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
	chatBinary = func() (string, error) { return "/bin/false", nil }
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
	time.Sleep(300 * time.Millisecond)
	if s.cfg.Ready() {
		t.Fatal("ready with a child that never serves")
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

// The child's flags: no argument beyond them, and a self-test that needs
// the identity file it must refuse to exist.
func TestRunChatChildFlags(t *testing.T) {
	if err := RunChatChild(context.Background(), []string{"--instance", "x", "extra"}, os.Stdout); err == nil {
		t.Fatal("an extra argument was taken")
	}
	if err := RunChatChild(context.Background(), []string{"--nope"}, os.Stdout); err == nil {
		t.Fatal("an unknown flag was taken")
	}
	if p, err := chatChildProbe(); err != nil || filepath.Base(p) != "identity.json" || filepath.Base(filepath.Dir(p)) != identity.DirName {
		t.Fatalf("probe %q %v", p, err)
	}
}

// The child's environment is the Go runtime's settings and the zone only.
func TestChatChildEnv(t *testing.T) {
	t.Setenv("GOMEMLIMIT", "1GiB")
	t.Setenv("HOME", "/home/x")
	t.Setenv("ANTHROPIC_API_KEY", "x")
	t.Setenv("GODEBUG", "x509ignoreCN=0")
	env := chatChildEnv()
	if env == nil || !slices.Contains(env, "GOMEMLIMIT=1GiB") {
		t.Fatalf("env %q", env)
	}
	for _, kv := range env {
		if k, _, _ := strings.Cut(kv, "="); !slices.Contains([]string{"GOGC", "GOMEMLIMIT", "GOMAXPROCS", "TZ"}, k) {
			t.Fatalf("the child gets %q", k)
		}
	}
}

// A hub with chat.serve runs the same child through the same path, with
// its stable server key, the TCP listener and the served list: a served
// instance reaches it over TCP with the key in identity/server/, and the
// hub's state keeps only what a hub may keep.
func TestServeHubChatServe(t *testing.T) {
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := free.Addr().String()
	free.Close()
	app, st, lab := hubServeConfig(t, addr)
	// Twice: the second start reads the key the first made.
	var pins []identity.Pin
	for range 2 {
		done := errors.New("done")
		err = ServeHub(context.Background(), app, st, "test", func(ctx context.Context) error {
			iid, err := st.ReadInstanceID()
			if err != nil {
				return err
			}
			key, err := identity.Load(identity.ServerDir(identity.Dir(st.Dir)), iid)
			if err != nil {
				return err
			}
			pins = append(pins, key.Pin())
			c, err := chatclient.NewCentral("https://"+addr, key.Pin(), lab)
			if err != nil {
				return err
			}
			defer c.Close()
			var h chatclient.Hello
			deadline := time.Now().Add(20 * time.Second)
			for {
				hctx, cancel := context.WithTimeout(ctx, 2*time.Second)
				h, err = c.Hello(hctx)
				cancel()
				if err == nil || time.Now().After(deadline) {
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
			if err != nil || h.Caller != lab.ID() {
				return fmt.Errorf("hello over TCP: %+v %v", h, err)
			}
			// The supervisor's own hello may follow the instance's.
			for {
				s, err := ReadChatChildState(st)
				if err == nil && s.Up && s.Central {
					break
				}
				if time.Now().After(deadline) {
					return fmt.Errorf("status %+v", s)
				}
				time.Sleep(10 * time.Millisecond)
			}
			if err := CheckHubState(st, true, false, os.Geteuid()); err != nil {
				return err
			}
			return done
		})
		if !errors.Is(err, done) {
			t.Fatal(err)
		}
	}
	if !pins[0].Equal(pins[1]) {
		t.Fatal("the hub's chat server key changed between starts")
	}
	if fi, err := os.Stat(identity.Path(identity.ServerDir(identity.Dir(st.Dir)))); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("server key file %v %v", fi, err)
	}
	if err := CheckHubState(st, true, false, os.Geteuid()); err != nil {
		t.Fatalf("after a run: %v", err)
	}
}

// hubServeConfig is a hub with chat.serve on addr, serving lab, with a
// short backoff.
func hubServeConfig(t *testing.T, addr string) (*config.App, state.State, *identity.Identity) {
	t.Helper()
	oldFirst, oldMost := chatBackoffFirst, chatBackoffMost
	chatBackoffFirst, chatBackoffMost = 20*time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { chatBackoffFirst, chatBackoffMost = oldFirst, oldMost })
	lab := newID(t)
	card := lab.Card(identity.KindInstance, "lab", "")
	root, err := os.MkdirTemp("/tmp", "lhs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	if err := os.WriteFile(filepath.Join(root, "lab.card.json"), card.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	body := "name: hub\nhub: {}\nchat:\n  serve:\n    listen: " + addr + "\n    instances:\n      - {instance: " + lab.ID() +
		", fingerprint: \"" + card.Fingerprint() + "\", card: lab.card.json, quota: {posts: 10}}\n" +
		"remote:\n  enabled: true\n  base_url: https://hub.example.com\n  allowed_users: [boss@example.com]\n"
	p := filepath.Join(root, "lever.yaml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	app, err := config.LoadHubAware(p)
	if err != nil {
		t.Fatal(err)
	}
	return app, state.ForConfig(root), lab
}

// A hub whose chat.serve.listen is held by another process exits with the
// reason at its start, naming what may hold it, rather than retrying for
// ever; it leaves no socket behind.
func TestServeHubChatServeHeldPort(t *testing.T) {
	old := chatBindWait
	chatBindWait = 300 * time.Millisecond
	t.Cleanup(func() { chatBindWait = old })
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	app, st, _ := hubServeConfig(t, held.Addr().String())
	ran := false
	err = ServeHub(context.Background(), app, st, "test", func(context.Context) error { ran = true; return nil })
	if err == nil || ran || !strings.Contains(err.Error(), "another process holds this address") ||
		!strings.Contains(err.Error(), "lever identity rotate --server") {
		t.Fatalf("ServeHub on a held port: %v (page ran: %v)", err, ran)
	}
	if _, err := os.Lstat(st.ChatSock()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the chat socket after the refusal: %v", err)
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

// The child requires its sandbox only where this kernel and build can
// enforce it; elsewhere it serves without, and chat stays on.
func TestChatSandboxModeFollowsSupport(t *testing.T) {
	for _, c := range []struct {
		s    chatserver.SandboxStatus
		want chatserver.SandboxMode
	}{
		{chatserver.SandboxStatus{ABI: 6, Net: true, Scoped: true, Sockets: true}, chatserver.SandboxRequire},
		{chatserver.SandboxStatus{ABI: 1}, chatserver.SandboxRequire},
		{chatserver.SandboxStatus{Sockets: true, Missing: "no Landlock"}, chatserver.SandboxBest},
		{chatserver.SandboxStatus{Missing: "no sandbox on this system"}, chatserver.SandboxBest},
	} {
		if got := sandboxModeFor(c.s); got != c.want {
			t.Errorf("%s: mode %s, want %s", c.s, got, c.want)
		}
	}
	if got, want := ChatSandboxMode(), sandboxModeFor(chatserver.SandboxSupport()); got != want {
		t.Fatalf("ChatSandboxMode %s, want %s", got, want)
	}
}

// A descriptor the broker inherited without close-on-exec does not reach
// the child (which refuses any it was not given): chat comes up.
func TestChatChildInheritedDescriptor(t *testing.T) {
	fd, err := syscall.Open(os.DevNull, syscall.O_RDONLY, 0) // no O_CLOEXEC
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	app, st := localChat(t)
	s := startChat(context.Background(), app, st, ServeEnv{})
	if s.off != "" {
		t.Fatalf("chat off: %s", s.off)
	}
	defer s.stop()
	waitChat(t, "the child with an inherited descriptor open in its parent", s.child.Ready)
	h, err := s.child.client.Client().Hello(context.Background())
	if err != nil || h.Caller != s.cfg.Identity.ID() {
		t.Fatalf("hello %+v %v", h, err)
	}
}

// When the child ends, the broker's calls fail at once until the next
// start, rather than waiting on the socket the parent still holds.
func TestChatChildDeadFailsFast(t *testing.T) {
	app, st := localChat(t)
	chatBackoffFirst, chatBackoffMost = time.Minute, time.Minute // no restart within the test
	s := startChat(context.Background(), app, st, ServeEnv{})
	if s.off != "" {
		t.Fatalf("chat off: %s", s.off)
	}
	defer s.stop()
	c := s.child
	waitChat(t, "the first start", c.Ready)
	if err := syscall.Kill(int(c.pid.Load()), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitChat(t, "the client to go", func() bool { return c.client.Client() == nil })
	start := time.Now()
	_, err := s.cfg.Server.Summary(context.Background(), "agent:"+s.cfg.Identity.ID()+"/demo", nil)
	if !errors.Is(err, errChatChildDown) || time.Since(start) > time.Second {
		t.Fatalf("a call with the child gone: %v after %s", err, time.Since(start))
	}
}

// A process that holds the socket without the start's key cannot pass the
// proof: whatever it answers, the TLS handshake against the pin fails and
// the start is not made ready.
func TestChatChildProveRefusesAHolderWithoutTheKey(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "lcp")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	sock := filepath.Join(root, "chat.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\n{}"))
				buf := make([]byte, 4096)
				_, _ = conn.Read(buf)
			}()
		}
	}()
	self := newID(t)
	key, err := identity.NewServerKey()
	if err != nil {
		t.Fatal(err)
	}
	client, err := chatclient.NewUnix(sock, key.Pin(), self)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	c := &chatChild{self: self, helloWait: 500 * time.Millisecond}
	if err := c.prove(context.Background(), client, make(chan error, 1)); err == nil {
		t.Fatal("a holder of the socket without the key passed the proof")
	}
}

// Records are required in every child: through the real
// child a signed post, a read and a mark on a room id that has no record
// are refused, and a post in a room whose record the instance put goes
// in.
func TestChatChildRecordsRequired(t *testing.T) {
	app, st := localChat(t)
	s := startChat(context.Background(), app, st, ServeEnv{})
	if s.off != "" || s.child == nil {
		t.Fatalf("chat off: %s", s.off)
	}
	defer s.stop()
	waitChat(t, "the start", s.child.Ready)
	id := s.cfg.Identity
	ctx := context.Background()
	post := func(room string) error {
		mid, err := ids.NewMessage(id.ID())
		if err != nil {
			t.Fatal(err)
		}
		m := msgstore.Message{ID: mid, Room: room, From: ids.Party{Kind: ids.KindAgent, Instance: id.ID(), Name: "demo"}.String(),
			Kind: msgstore.KindMsg, Text: "hello", Time: time.Now().UTC().Round(0)}
		m.Sig = id.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind, Time: m.Time, Text: m.Text})
		_, err = s.cfg.Server.Post(ctx, m)
		return err
	}
	none := ids.Room(id.ID(), ids.AgentsSlot("nobody"))
	var ce *chatclient.Error
	if err := post(none); !errors.As(err, &ce) || ce.Status != 404 {
		t.Fatalf("a post to an id with no record: %v", err)
	}
	if _, _, err := s.cfg.Server.History(ctx, none, 0, 0, 10); !errors.As(err, &ce) || ce.Status != 404 {
		t.Fatalf("a read of an id with no record: %v", err)
	}
	// With its record put, the same kind of post goes in.
	room := ids.Room(id.ID(), ids.DirectSlot("demo", "op@example.com"))
	now := time.Now().UTC().Round(0)
	span := identity.Span{Since: now}
	raw, err := id.SignRoom(identity.Record{ID: room, Rev: 1, Time: now, Cut: now, Members: []identity.Member{{
		Instance: id.ID(), Span: span, Keys: []identity.KeySpan{{Key: id.PublicKey(), Span: span}},
		Agents: []identity.PartySpan{{Name: "demo", Span: span}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.cfg.Records.Server.PutRecord(ctx, raw); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := post(room); err != nil {
		t.Fatalf("a post in a room with its record: %v", err)
	}
}

// A broker started while the previous one still holds the
// socket (its child shutting down) binds once that ends, within
// chatBindWait, rather than having no chat for its whole life.
func TestChatFirstBindRetries(t *testing.T) {
	app, st := localChat(t)
	if err := os.MkdirAll(st.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteChatFormat(); err != nil {
		t.Fatal(err)
	}
	prev, err := chatserver.BindSocket(st.ChatSock())
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(700 * time.Millisecond)
		_ = prev.Close()
	}()
	s := startChat(context.Background(), app, st, ServeEnv{})
	if s.off != "" || s.child == nil {
		t.Fatalf("chat off: %s", s.off)
	}
	defer s.stop()
	waitChat(t, "the start", s.child.Ready)
}

// The child is in its own process group and dies with its
// parent: a broker killed outright leaves no child serving. The broker
// here is this test binary in supervise mode (TestMain), killed with
// SIGKILL. (A child that ends at its standard input's end passes this
// without Pdeathsig too; Pdeathsig is for one that does not.)
func TestChatChildGroupAndDeathSignal(t *testing.T) {
	_, st := localChat(t)
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), superviseEnv+"="+st.Dir)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	line, err := bufio.NewReader(out).ReadString('\n')
	var pid int
	if _, perr := fmt.Sscanf(line, "child %d", &pid); err != nil || perr != nil || pid <= 0 {
		t.Fatalf("supervisor: %q %v %v", line, err, perr)
	}
	if pg, err := syscall.Getpgid(pid); err != nil || pg != pid {
		t.Fatalf("the child's process group is %d (%v), want its own %d", pg, err, pid)
	}
	if runtime.GOOS != "linux" {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		return
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	waitChat(t, "the child to die with its parent", func() bool {
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			return true
		}
		// A zombie not yet reaped by its new parent is gone too.
		_, rest, _ := strings.Cut(string(b), ") ")
		return strings.HasPrefix(rest, "Z")
	})
}

// superviseEnv runs the test binary as a broker that supervises a chat
// child on the state directory it names, prints the child's pid, and
// waits to be killed.
const superviseEnv = "LEVER_BROKERCTL_TEST_SUPERVISE"

func superviseForTest(dir string) {
	chatBackoffFirst, chatBackoffMost = time.Minute, time.Minute
	app := &config.App{Name: "demo", Tree: filepath.Join(dir, "..", "tree")}
	if err := os.MkdirAll(app.Tree, 0o700); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	s := startChat(context.Background(), app, state.State{Dir: dir}, ServeEnv{})
	if s.off != "" {
		fmt.Fprintln(os.Stderr, "chat off:", s.off)
		os.Exit(1)
	}
	for deadline := time.Now().Add(20 * time.Second); !s.child.Ready(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			fmt.Fprintln(os.Stderr, "the child never came up")
			os.Exit(1)
		}
	}
	fmt.Printf("child %d\n", s.child.pid.Load())
	select {}
}

// A child restart checks the format file again, and makes the
// store only inside chat/: with chat/ moved away under a running broker,
// the next start makes nothing and says why.
func TestChatChildRestartChecksFormat(t *testing.T) {
	app, st := localChat(t)
	s := startChat(context.Background(), app, st, ServeEnv{})
	if s.off != "" || s.child == nil {
		t.Fatalf("chat off: %s", s.off)
	}
	defer s.stop()
	c := s.child
	waitChat(t, "the start", c.Ready)
	if err := os.Rename(st.ChatDir(), st.ChatDir()+".moved"); err != nil {
		t.Fatal(err)
	}
	pid := c.pid.Load()
	if err := syscall.Kill(int(pid), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitChat(t, "the refused restart", func() bool { return strings.Contains(c.Why(), "does not hold chat format") })
	if _, err := os.Lstat(st.ChatStore()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a restart made the store with no format file: %v", err)
	}
	if c.Ready() || c.pid.Load() != pid {
		t.Fatal("a child started without its format file")
	}
}

// TestChatQuota: each key of a served instance's quota sets its bound, and
// one left out is the default.
func TestChatQuota(t *testing.T) {
	if got := chatQuota(config.ChatServerQuota{}); got != chatserver.DefaultQuota || got.Check() != nil {
		t.Fatalf("defaults = %+v", got)
	}
	got := chatQuota(config.ChatServerQuota{Posts: 1, BytesMiB: 2, Rooms: 3, StoreMiB: 4, FilesStoreMiB: 5, FilesBytesMiB: 6})
	want := chatserver.Quota{Posts: 1, Bytes: 2 << 20, Rooms: 3, Store: 4 << 20, Conns: chatserver.DefaultQuota.Conns,
		FilesStore: 5 << 20, FilesBytes: 6 << 20}
	if got != want {
		t.Fatalf("quota = %+v, want %+v", got, want)
	}
}
