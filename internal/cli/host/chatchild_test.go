package host

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/brokerctl"
	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/cli"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/state"
	"github.com/stevegeek/lever/internal/testutil"
)

// The test binary is also lever for `lever broker chat`: started with
// those arguments it runs the real command tree, as the binary does.
func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == "broker" && os.Args[2] == "chat" {
		os.Exit(cli.Execute(NewRoot(), os.Stderr))
	}
	os.Exit(m.Run())
}

// chatChildState is a state directory with an identity and a store, at a
// short path (socket paths are capped).
func chatChildState(t *testing.T) (state.State, *identity.Identity) {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "lbc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	st := state.State{Dir: filepath.Join(root, "s")}
	iid, err := st.EnsureInstanceID()
	if err != nil {
		t.Fatal(err)
	}
	held, err := identity.Lock(identity.Dir(st.Dir))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Unlock()
	id, err := identity.Create(held, iid)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(st.ChatStore(), 0o700); err != nil {
		t.Fatal(err)
	}
	return st, id
}

func sandboxArgs() []string {
	if brokerctl.ChatSandboxMode() != chatserver.SandboxRequire {
		return []string{"--sandbox", string(brokerctl.ChatSandboxMode())}
	}
	return nil
}

// `lever broker chat` through the real command tree: given its listener
// and handoff on descriptors, in the store and with no environment, it
// serves the supervising instance over the keyed socket, and exits when
// its standard input closes.
func TestBrokerChatCommandServes(t *testing.T) {
	st, id := chatChildState(t)
	sock, err := chatserver.BindSocket(st.ChatSock())
	if err != nil {
		t.Fatal(err)
	}
	defer sock.Close()
	uf, err := sock.File()
	if err != nil {
		t.Fatal(err)
	}
	defer uf.Close()
	hr, hw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer hr.Close()
	key, err := identity.NewServerKey()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], append([]string{"broker", "chat", "--instance", id.ID()}, sandboxArgs()...)...)
	cmd.Dir, cmd.Env, cmd.ExtraFiles = st.ChatStore(), []string{}, []*os.File{uf, hr}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	if err := chatserver.WriteHandoff(hw, chatserver.Handoff{Server: key, Supervisor: id.Pin()}); err != nil {
		t.Fatal(err)
	}
	hw.Close()
	c, err := chatclient.NewLocalKeyed(st.ChatSock(), key.Pin(), id)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	deadline := time.Now().Add(20 * time.Second)
	for {
		h, err := c.Hello(context.Background())
		if err == nil {
			if h.Caller != id.ID() {
				t.Fatalf("caller %q", h.Caller)
			}
			break
		}
		select {
		case e := <-exited:
			t.Fatalf("the child exited: %v\n%s", e, out.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("no hello: %v\n%s", err, out.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if s, err := c.Status(context.Background()); err != nil || s.Sandbox == "" ||
		(runtime.GOOS == "linux" && !strings.HasPrefix(s.Sandbox, "landlock")) {
		t.Fatalf("status %+v %v", s, err)
	}
	stdin.Close()
	select {
	case err := <-exited:
		if err != nil {
			t.Fatalf("exit: %v\n%s", err, out.String())
		}
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("the child did not exit when its standard input closed")
	}
}

// `lever broker chat --self-test`, run in a store: the sandbox refuses the
// identity file and a TCP port. Without the identity file there is
// nothing to prove, and it fails.
func TestBrokerChatSelfTest(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the sandbox is Linux's")
	}
	st, _ := chatChildState(t)
	run := func() (string, error) {
		cmd := exec.Command(os.Args[0], "broker", "chat", "--self-test")
		cmd.Dir, cmd.Env = st.ChatStore(), []string{}
		b, err := cmd.CombinedOutput()
		return string(b), err
	}
	out, err := run()
	if err != nil || !strings.Contains(out, "chat sandbox: landlock") {
		t.Fatalf("self-test: %v\n%s", err, out)
	}
	if err := os.Remove(identity.Path(identity.Dir(st.Dir))); err != nil {
		t.Fatal(err)
	}
	if out, err := run(); err == nil {
		t.Fatalf("a self-test with no identity file passed:\n%s", out)
	}
}

// rotate records the retired key; --forget records it forgotten.
func TestIdentityRotateRetires(t *testing.T) {
	cfg, st, id := identityInstance(t, true)
	out, err := runIdentity(t, "rotate", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "fingerprint: ") {
		t.Fatalf("rotate printed %q", out)
	}
	r, err := identity.ReadRetired(identity.Dir(st.Dir))
	if err != nil {
		t.Fatal(err)
	}
	if k, ok := r.Lookup(id.PublicKey()); !ok || k.Forgotten {
		t.Fatalf("retired %+v", r)
	}
	rot, err := identity.Load(identity.Dir(st.Dir), mustReadInstanceID(t, st))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runIdentity(t, "rotate", "--forget", cfg); err != nil {
		t.Fatal(err)
	}
	r, _ = identity.ReadRetired(identity.Dir(st.Dir))
	if k, ok := r.Lookup(rot.PublicKey()); !ok || !k.Forgotten || len(r.Keys) != 2 {
		t.Fatalf("retired %+v", r)
	}
	// --server is a hub's with chat.serve only.
	_, err = runIdentity(t, "rotate", "--server", cfg)
	testutil.WantErrContaining(t, err, "only a hub with chat.serve")
}

func mustReadInstanceID(t *testing.T, st state.State) string {
	t.Helper()
	iid, err := st.ReadInstanceID()
	if err != nil {
		t.Fatal(err)
	}
	return iid
}

// serveHubDir is a hub with chat.serve, with an instance id and identity
// as a first hub serve leaves them (and no server key yet).
func serveHubDir(t *testing.T) (string, state.State) {
	t.Helper()
	lab := newTestIdentity(t)
	card := lab.Card(identity.KindInstance, "lab", "")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "lab.card.json"), card.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	body := "name: relay\nhub: {}\nchat:\n  serve:\n    listen: 127.0.0.1:7443\n    instances:\n      - {instance: " + lab.ID() +
		", fingerprint: \"" + card.Fingerprint() + "\", card: lab.card.json}\n" +
		"remote:\n  enabled: true\n  base_url: https://hub.example.com\n  allowed_users: [boss@example.com]\n"
	if err := os.WriteFile(filepath.Join(dir, config.CanonicalName), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	st := state.ForConfig(dir)
	iid, err := st.EnsureInstanceID()
	if err != nil {
		t.Fatal(err)
	}
	held, err := identity.Lock(identity.Dir(st.Dir))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Unlock()
	if _, err := identity.Create(held, iid); err != nil {
		t.Fatal(err)
	}
	return dir, st
}

// A hub's chat server key: show --server and card --server print its
// card, rotate --server replaces it, and none of them runs while the hub
// holds the identity lock (rotate) or before the hub made the key (show).
func TestIdentityServerKey(t *testing.T) {
	dir, st := serveHubDir(t)
	cfg := filepath.Join(dir, config.CanonicalName)
	_, err := runIdentity(t, "show", "--server", cfg)
	testutil.WantErrContaining(t, err, "no chat server key yet")
	iid := mustReadInstanceID(t, st)
	sh, err := identity.Lock(identity.ServerDir(identity.Dir(st.Dir)))
	if err != nil {
		t.Fatal(err)
	}
	key, err := identity.Create(sh, iid)
	sh.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	out, err := runIdentity(t, "show", "--server", cfg)
	if err != nil {
		t.Fatal(err)
	}
	c, fp := splitShow(t, out)
	if c.Kind != identity.KindServer || c.ID != key.ID() || fp != key.Fingerprint() {
		t.Fatalf("card %+v fp %q", c, fp)
	}
	out, err = runIdentity(t, "card", "--server", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if pc, err := identity.ParseCard([]byte(out)); err != nil || !pc.Pin().Equal(key.Pin()) {
		t.Fatalf("card --server: %v", err)
	}
	// The hub running: its identity lock is held.
	held, err := identity.Lock(identity.Dir(st.Dir))
	if err != nil {
		t.Fatal(err)
	}
	_, err = runIdentity(t, "rotate", "--server", cfg)
	testutil.WantErrContaining(t, err, "the hub is running")
	held.Unlock()
	out, err = runIdentity(t, "rotate", "--server", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if c, _ := splitShow(t, out); c.Kind != identity.KindServer || c.Key == key.Card(identity.KindServer, "relay", "").Key {
		t.Fatalf("rotate --server kept the key: %+v", c)
	}
	if _, err := runIdentity(t, "rotate", "--server", "--forget", cfg); err == nil {
		t.Fatal("rotate --server --forget ran")
	}
	// The instance key is untouched, and has nothing retired.
	if r, _ := identity.ReadRetired(identity.Dir(st.Dir)); len(r.Keys) != 0 {
		t.Fatalf("retired %+v", r)
	}
}

// The doctor rows of the chat server child.
func TestDoctorChatSandbox(t *testing.T) {
	local := &config.App{Name: "demo"}
	central := &config.App{Name: "demo", Chat: config.Chat{Server: config.ChatServer{URL: "https://relay.example.com"}}}
	ll := chatserver.SandboxStatus{ABI: 6, Net: true, Scoped: true, Sockets: true}
	if r := checkChatSandbox(central, ll, chatserver.SandboxRequire, ""); r.name != "" {
		t.Fatalf("a row on a central instance: %+v", r)
	}
	if r := checkChatSandbox(local, ll, chatserver.SandboxRequire, ll.String()); !r.ok || r.fix != "" ||
		!strings.Contains(r.detail, "landlock 6") || !strings.Contains(r.detail, "mode require") || !strings.Contains(r.detail, "the running child says") {
		t.Fatalf("enforced: %+v", r)
	}
	if r := checkChatSandbox(local, chatserver.SandboxStatus{Missing: "no landlock"}, chatserver.SandboxRequire, ""); r.ok ||
		!strings.Contains(r.detail, "refuses to run") {
		t.Fatalf("required and absent: %+v", r)
	}
	if r := checkChatSandbox(local, chatserver.SandboxStatus{Missing: "no sandbox on this system"}, chatserver.SandboxBest, ""); !r.ok ||
		!strings.Contains(r.detail, "mode best") || !strings.Contains(r.detail, "nothing confines") {
		t.Fatalf("best: %+v", r)
	}
	if r := checkChatSandbox(local, chatserver.SandboxStatus{ABI: 3}, chatserver.SandboxRequire, ""); !r.ok ||
		!strings.Contains(r.detail, "binds the chat listeners again") {
		t.Fatalf("no filter: %+v", r)
	}
	// A kernel or build without Landlock: chat runs, and the row warns
	// for as long as it lasts, with a way out on Linux.
	none := chatserver.SandboxStatus{Missing: "no Landlock", Sockets: true}
	if r := checkChatSandbox(local, none, chatserver.SandboxBest, none.String()); !r.ok ||
		!strings.Contains(r.detail, "WITHOUT its sandbox") || (runtime.GOOS == "linux" && !strings.Contains(r.fix, "CGO_ENABLED=0")) {
		t.Fatalf("no Landlock: %+v", r)
	}
	// The running child reports less than this lever and kernel give (a
	// broker from a cgo build, or a layer that failed): a warning, not
	// doctor's own probe passing.
	if r := checkChatSandbox(local, ll, chatserver.SandboxRequire, "unavailable (no Landlock)"); !r.ok || r.fix == "" ||
		!strings.Contains(r.detail, "does not have what this lever and kernel give") {
		t.Fatalf("a running child with less: %+v", r)
	}
	if r := checkChatSandbox(local, ll, chatserver.SandboxRequire, ll.String()); !r.ok || r.fix != "" {
		t.Fatalf("a running child with the same: %+v", r)
	}
}

func TestDoctorChatChild(t *testing.T) {
	st := state.State{Dir: t.TempDir()}
	app := &config.App{Name: "demo"}
	alive := func(int) bool { return true }
	if r := checkChatChild(app, st, alive); !r.ok || !strings.Contains(r.detail, "not started yet") {
		t.Fatalf("none: %+v", r)
	}
	write := func(s brokerctl.ChatChildState) {
		t.Helper()
		if err := os.MkdirAll(st.ChatDir(), 0o700); err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(s)
		if err := os.WriteFile(st.ChatChildStatus(), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(brokerctl.ChatChildState{Up: true, PID: 42, Starts: 3, At: time.Now()})
	if r := checkChatChild(app, st, alive); !r.ok || !strings.Contains(r.detail, "process 42, 3 start(s)") {
		t.Fatalf("up: %+v", r)
	}
	if r := checkChatChild(app, st, func(int) bool { return false }); r.fix == "" || !strings.Contains(r.detail, "which is gone") {
		t.Fatalf("gone: %+v", r)
	}
	write(brokerctl.ChatChildState{Starts: 2, Why: "it exited: signal: killed"})
	if r := checkChatChild(app, st, alive); r.ok || !strings.Contains(r.detail, "signal: killed") {
		t.Fatalf("down: %+v", r)
	}
	central := &config.App{Name: "demo", Chat: config.Chat{Server: config.ChatServer{URL: "https://relay.example.com"}}}
	if r := checkChatChild(central, st, alive); r.name != "" {
		t.Fatalf("a row on a central instance: %+v", r)
	}
}

// chat keys: each file by size and mode only, never its content.
func TestDoctorChatKeys(t *testing.T) {
	cfg, st, _ := identityInstance(t, true)
	app, err := config.LoadNoHostChecks(cfg)
	if err != nil {
		t.Fatal(err)
	}
	r := checkChatKeys(app, st)
	if !r.ok || !strings.Contains(r.detail, "identity.json") || !strings.Contains(r.detail, "bytes, 0600") || !strings.Contains(r.detail, "retired.json absent") {
		t.Fatalf("keys: %+v", r)
	}
	if err := os.Chmod(identity.Path(identity.Dir(st.Dir)), 0o640); err != nil {
		t.Fatal(err)
	}
	if r := checkChatKeys(app, st); r.ok || !strings.Contains(r.detail, "not 0600") {
		t.Fatalf("0640: %+v", r)
	}
}

// The chat server row of a hub that serves names its address and count.
func TestDoctorChatServerServes(t *testing.T) {
	dir, st := serveHubDir(t)
	app, err := config.LoadHubAware(filepath.Join(dir, config.CanonicalName))
	if err != nil {
		t.Fatal(err)
	}
	r := checkChatServer(app, st)
	if !r.ok || !strings.Contains(r.detail, "127.0.0.1:7443 for 1 instance(s)") {
		t.Fatalf("%+v", r)
	}
}

// identity keep keeps a hub's chat server key with the instance key, and
// identity new replaces it, telling the operator what that means.
func TestIdentityKeepNewServerKey(t *testing.T) {
	dir, st := serveHubDir(t)
	cfg := filepath.Join(dir, config.CanonicalName)
	iid := mustReadInstanceID(t, st)
	sh, err := identity.Lock(identity.ServerDir(identity.Dir(st.Dir)))
	if err != nil {
		t.Fatal(err)
	}
	key, err := identity.Create(sh, iid)
	sh.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	out, err := runIdentity(t, "keep", cfg)
	if err != nil || !strings.Contains(out, "chat server key is kept as well") {
		t.Fatalf("keep: %v\n%s", err, out)
	}
	if k, err := identity.Load(identity.ServerDir(identity.Dir(st.Dir)), iid); err != nil || !k.Pin().Equal(key.Pin()) {
		t.Fatalf("server key after keep: %v", err)
	}
	out, err = runIdentity(t, "new", "--force", cfg)
	if err != nil || !strings.Contains(out, "every instance it serves must pin the new server card") {
		t.Fatalf("new: %v\n%s", err, out)
	}
	k, err := identity.Load(identity.ServerDir(identity.Dir(st.Dir)), mustReadInstanceID(t, st))
	if err != nil || k.Pin().Key.Equal(key.Pin().Key) {
		t.Fatalf("server key after new: %v", err)
	}
}
