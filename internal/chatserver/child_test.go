package chatserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/identity"
)

// The test binary is also the child: started again with childEnv set, it
// runs RunChild (or the sandbox self-test) instead of the tests, on the
// descriptors its parent, the test, passed.
const childEnv = "LEVER_CHATSERVER_TEST_CHILD"

func TestMain(m *testing.M) {
	switch os.Getenv(childEnv) {
	case "":
		os.Exit(m.Run())
	case "serve":
		err := RunChild(context.Background(), ChildOptions{
			Instance: os.Getenv(childEnv + "_INSTANCE"),
			TCP:      os.Getenv(childEnv+"_TCP") == "1",
			Sandbox:  SandboxMode(os.Getenv(childEnv + "_SANDBOX")),
			Name:     "child",
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, "child:", err)
			os.Exit(1)
		}
		os.Exit(0)
	case "selftest":
		st, err := SandboxSelfTest(SandboxRequire, os.Getenv(childEnv+"_PROBE"))
		if err != nil {
			fmt.Fprintln(os.Stderr, "selftest:", err)
			os.Exit(1)
		}
		fmt.Println(st.String())
		os.Exit(0)
	}
	os.Exit(2)
}

// child is one started child and what its parent holds.
type child struct {
	cmd     *exec.Cmd
	stdin   *os.File // the parent's end of fd 0
	out     *bytes.Buffer
	key     *identity.Identity
	handoff uint64 // the inode of fd 4's pipe
	exited  chan error
	once    sync.Once
}

// startChild starts the test binary as a chat server child on the
// parent's listeners, with a fresh server key, the supervisor sup and the
// served list, and writes its handoff.
func startChild(t *testing.T, sock *Socket, tcp net.Listener, store string, sup *identity.Identity, mode SandboxMode, served ...Served) *child {
	t.Helper()
	key := memID(t)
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
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer inR.Close()
	files := []*os.File{uf, hr}
	env := []string{childEnv + "=serve", childEnv + "_INSTANCE=" + sup.ID(), childEnv + "_SANDBOX=" + string(mode)}
	if tcp != nil {
		tf, err := tcp.(*net.TCPListener).File()
		if err != nil {
			t.Fatal(err)
		}
		defer tf.Close()
		files = append(files, tf)
		env = append(env, childEnv+"_TCP=1")
	}
	var fi syscall.Stat_t
	if err := syscall.Fstat(int(hr.Fd()), &fi); err != nil {
		t.Fatal(err)
	}
	c := &child{out: &bytes.Buffer{}, stdin: inW, key: key, handoff: uint64(fi.Ino), exited: make(chan error, 1)}
	c.cmd = exec.Command(os.Args[0], "-test.run=^$")
	c.cmd.Env = env
	c.cmd.Dir = store
	c.cmd.Stdin = inR
	c.cmd.Stdout, c.cmd.Stderr = c.out, c.out
	c.cmd.ExtraFiles = files
	if err := c.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { c.exited <- c.cmd.Wait() }()
	if err := WriteHandoff(hw, Handoff{Server: key, Supervisor: sup.Pin(), Served: served}); err != nil {
		t.Fatal(err)
	}
	_ = hw.Close()
	t.Cleanup(func() { c.stop(t) })
	return c
}

// stop closes the child's standard input, which must end it.
func (c *child) stop(t *testing.T) {
	t.Helper()
	c.once.Do(func() {
		_ = c.stdin.Close()
		select {
		case <-c.exited:
		case <-time.After(10 * time.Second):
			_ = c.cmd.Process.Kill()
			t.Errorf("the child did not exit when its standard input closed; output:\n%s", c.out)
		}
	})
}

// fixture is the parent's view of a running child.
func (c *child) fixture(sock *Socket, tcp net.Listener, sup *identity.Identity) *keyedFixture {
	return &keyedFixture{sock: sock, tcp: tcp, server: c.key, sup: sup}
}

// waitHello waits until sup's hello over the socket answers, or the child
// exits.
func waitHello(t *testing.T, c *child, f *keyedFixture) Hello {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		select {
		case err := <-c.exited:
			c.exited <- err
			t.Fatalf("the child exited: %v; output:\n%s", err, c.out)
		default:
		}
		if conn, err := f.dialUnix(t, f.sup); err == nil {
			code, b, err := askOn(conn, "/v1/hello")
			conn.Close()
			var h Hello
			if err == nil && code == 200 && json.Unmarshal(b, &h) == nil {
				return h
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the child never answered; output:\n%s", c.out)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestChildServes: a real child (this test binary) takes fds 3, 4 and 5
// from its parent and serves both listeners with the key from fd 4: the
// supervisor on the socket, a pinned instance on TCP, each refused on the
// other. fd 4 is closed after its one read. The sandbox is what this host
// has, and the status route says which. Closing its standard input ends
// it, and a second child on the same listeners serves with a new key
// that the first child's client cannot use.
func TestChildServes(t *testing.T) {
	sock, tcp, store := bindParent(t, true)
	sup, a := memID(t), memID(t)
	c := startChild(t, sock, tcp, store, sup, SandboxBest, Served{Pin: a.Pin()})
	f := c.fixture(sock, tcp, sup)
	if h := waitHello(t, c, f); h.Caller != sup.ID() {
		t.Fatalf("hello names %s", h.Caller)
	}
	conn, err := f.dialTCP(t, a)
	if err != nil {
		t.Fatal(err)
	}
	code, b, err := askOn(conn, "/v1/hello")
	conn.Close()
	var h Hello
	if err != nil || code != 200 || json.Unmarshal(b, &h) != nil || h.Caller != a.ID() {
		t.Fatalf("hello over TCP: %d %s %v", code, b, err)
	}
	if !refusedOn(t, f, "tcp", sup) {
		t.Fatal("the supervising key was served on TCP")
	}
	if !refusedOn(t, f, "unix", a) {
		t.Fatal("a pinned key was served on the socket")
	}
	st := statusOf(t, f)
	if want := SandboxSupport().String(); st.Sandbox != want {
		t.Fatalf("sandbox = %q, want %q", st.Sandbox, want)
	}
	if len(st.Refused) != 2 {
		t.Fatalf("refused = %+v", st.Refused)
	}
	if runtime.GOOS == "linux" {
		// fd 4 is no longer the handoff pipe (the number may be reused).
		link, err := os.Readlink(fmt.Sprintf("/proc/%d/fd/%d", c.cmd.Process.Pid, ChildHandoffFD))
		if err == nil && link == fmt.Sprintf("pipe:[%d]", c.handoff) {
			t.Fatal("the child still holds the handoff pipe")
		}
		env, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", c.cmd.Process.Pid))
		if err == nil && bytes.Contains(env, []byte("SEED")) {
			t.Fatal("a key in the environment")
		}
	}
	// The hub's own store and the pinned instance's are in the store
	// directory the parent set as the working directory.
	for _, id := range []string{sup.ID(), a.ID()} {
		if _, err := os.Stat(filepath.Join(store, id)); err != nil {
			t.Fatalf("store of %s: %v", id, err)
		}
	}
	c.stop(t)

	// A restart: the listeners are the parent's and outlive the child.
	c2 := startChild(t, sock, tcp, store, sup, SandboxBest, Served{Pin: a.Pin()})
	f2 := c2.fixture(sock, tcp, sup)
	waitHello(t, c2, f2)
	if c2.key.PublicKey().Equal(c.key.PublicKey()) {
		t.Fatal("two starts with one key")
	}
	// A client pinned to the first start's key refuses the second child.
	if _, err := f.dialUnix(t, sup); err == nil {
		t.Fatal("a client of the first start reached the second child")
	}
}

// TestChildLocal: a local child (no fd 5) serves its supervisor on the
// socket only.
func TestChildLocal(t *testing.T) {
	sock, _, store := bindParent(t, false)
	sup := memID(t)
	c := startChild(t, sock, nil, store, sup, SandboxBest)
	f := c.fixture(sock, nil, sup)
	waitHello(t, c, f)
	if !refusedOn(t, f, "unix", memID(t)) {
		t.Fatal("another key was served")
	}
}

// TestChildRequiresSandbox: told to require a sandbox, a child serves only
// where the sandbox is enforced, and refuses to start where it is not.
func TestChildRequiresSandbox(t *testing.T) {
	sock, _, store := bindParent(t, false)
	sup := memID(t)
	c := startChild(t, sock, nil, store, sup, SandboxRequire)
	if !SandboxSupport().Enforced() {
		select {
		case err := <-c.exited:
			c.exited <- err
			if err == nil || !strings.Contains(c.out.String(), "unavailable") {
				t.Fatalf("exit %v; output:\n%s", err, c.out)
			}
		case <-time.After(15 * time.Second):
			t.Fatal("the child served without a sandbox")
		}
		return
	}
	f := c.fixture(sock, nil, sup)
	waitHello(t, c, f)
	if st := statusOf(t, f); !strings.HasPrefix(st.Sandbox, "landlock") {
		t.Fatalf("sandbox = %q", st.Sandbox)
	}
}

// TestSandboxSelfTest: in a sandboxed process the identity file (any file
// outside the store), the root and the store's parent cannot be opened,
// and with the network rule no TCP port can be bound; the self-test proves
// it on several threads.
func TestSandboxSelfTest(t *testing.T) {
	if !SandboxSupport().Enforced() {
		t.Skip("no Landlock here: " + SandboxSupport().String())
	}
	d := t.TempDir()
	store := filepath.Join(d, "store")
	if err := os.Mkdir(store, 0o700); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(d, "identity.json")
	if err := os.WriteFile(secret, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = []string{childEnv + "=selftest", childEnv + "_PROBE=" + secret}
	cmd.Dir = store
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.HasPrefix(string(out), "landlock") {
		t.Fatalf("self-test: %v\n%s", err, out)
	}
	// A probe the sandbox lets through fails the self-test: the store
	// itself.
	inside := filepath.Join(store, "f")
	if err := os.WriteFile(inside, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = []string{childEnv + "=selftest", childEnv + "_PROBE=" + inside}
	cmd.Dir = store
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "could be opened") {
		t.Fatalf("a probe inside the store passed the self-test: %v\n%s", err, out)
	}
}

// TestHandoffRoundTrip: the handoff carries the key, the supervisor and the
// served list with quotas, and a malformed one is refused.
func TestHandoffRoundTrip(t *testing.T) {
	key, sup, a := memID(t), memID(t), memID(t)
	q := Quota{Posts: 1, Bytes: 2, Rooms: 3, Store: 4, Conns: 5}
	var buf bytes.Buffer
	if err := WriteHandoff(&buf, Handoff{Server: key, Supervisor: sup.Pin(), Served: []Served{{Pin: a.Pin(), Quota: &q}}}); err != nil {
		t.Fatal(err)
	}
	h, err := ReadHandoff(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if h.Server.ID() != key.ID() || !h.Server.PublicKey().Equal(key.PublicKey()) || !h.Supervisor.Equal(sup.Pin()) ||
		len(h.Served) != 1 || !h.Served[0].Pin.Equal(a.Pin()) || *h.Served[0].Quota != q {
		t.Fatalf("handoff = %+v", h)
	}
	cfg := h.Config()
	if cfg.Local != sup.ID() || cfg.Quotas[a.ID()] != q || len(cfg.Pins) != 1 {
		t.Fatalf("config = %+v", cfg)
	}
	for name, raw := range map[string]string{
		"empty":      "",
		"other v":    strings.Replace(buf.String(), `"v":1`, `"v":2`, 1),
		"extra":      buf.String() + "{}",
		"unknown":    strings.Replace(buf.String(), `{"v":1`, `{"x":1,"v":1`, 1),
		"short seed": strings.Replace(buf.String(), `"server_seed":"`, `"server_seed":"AA`, 1),
	} {
		if _, err := ReadHandoff(strings.NewReader(raw)); err == nil {
			t.Errorf("%s: read", name)
		}
	}
	if _, err := ReadHandoff(bytes.NewReader(make([]byte, maxHandoff+1))); err == nil {
		t.Error("an over-long handoff was read")
	}
}

// TestChildRefusesWrongInstance: a handoff naming another supervisor than
// the argument list is refused, and nothing is served.
func TestChildRefusesWrongInstance(t *testing.T) {
	sock, _, store := bindParent(t, false)
	sup, other := memID(t), memID(t)
	uf, _ := sock.File()
	defer uf.Close()
	hr, hw, _ := os.Pipe()
	defer hr.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = []string{childEnv + "=serve", childEnv + "_INSTANCE=" + other.ID(), childEnv + "_SANDBOX=best"}
	cmd.Dir = store
	cmd.ExtraFiles = []*os.File{uf, hr}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = WriteHandoff(hw, Handoff{Server: memID(t), Supervisor: sup.Pin()})
	_ = hw.Close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		var ee *exec.ExitError
		if !errors.As(err, &ee) || !strings.Contains(out.String(), "another supervising instance") {
			t.Fatalf("exit %v; output:\n%s", err, out.String())
		}
	case <-time.After(15 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("the child served for another instance")
	}
}
