package chatserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/proc"
)

// The test binary is also the child: started again with childEnv set, it
// runs RunChild (or the sandbox self-test) instead of the tests, on the
// descriptors its parent, the test, passed. It takes its settings from
// childEnv's variables and removes them, as a real child has none.
const childEnv = "LEVER_CHATSERVER_TEST_CHILD"

func TestMain(m *testing.M) {
	mode := os.Getenv(childEnv)
	get := func(name string) string { return os.Getenv(childEnv + "_" + name) }
	o := ChildOptions{Instance: get("INSTANCE"), TCP: get("TCP") == "1", Sandbox: SandboxMode(get("SANDBOX")), Name: "child"}
	if p := get("PROBE"); p != "" {
		o.Probes = []string{p}
	}
	sock := get("SOCK")
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, childEnv) {
			_ = os.Unsetenv(name)
		}
	}
	switch mode {
	case "":
		// A descriptor this test process inherited (a runner or a shell leaves
		// some open) must not reach the children it starts: they refuse it.
		proc.CloseOnExecInherited()
		os.Exit(m.Run())
	case "serve":
		// Watch fd 4 from outside RunChild: once it is no longer the
		// handoff's pipe, RunChild closed it.
		var was syscall.Stat_t
		if syscall.Fstat(ChildHandoffFD, &was) == nil {
			go func() {
				for range 500 {
					var now syscall.Stat_t
					if syscall.Fstat(ChildHandoffFD, &now) != nil || now.Ino != was.Ino || now.Dev != was.Dev {
						fmt.Println("fd 4 closed")
						return
					}
					time.Sleep(20 * time.Millisecond)
				}
				fmt.Println("fd 4 still open")
			}()
		}
		if err := RunChild(context.Background(), o); err != nil {
			fmt.Fprintln(os.Stderr, "child:", err)
			os.Exit(1)
		}
		os.Exit(0)
	case "selftest":
		st, err := SandboxSelfTest(SandboxRequire, o.Probes...)
		if err != nil {
			fmt.Fprintln(os.Stderr, "selftest:", err)
			os.Exit(1)
		}
		fmt.Println(st.String())
		os.Exit(0)
	case "hold":
		// A keyless process of the same user: it opens connections to
		// the socket and sends nothing until its standard input closes.
		var held []net.Conn
		for range 2 * maxLocalConns {
			if c, err := net.Dial("unix", sock); err == nil {
				held = append(held, c)
			}
		}
		fmt.Println("held", len(held))
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
	os.Exit(2)
}

// child is one started child and what its parent holds.
type child struct {
	cmd    *exec.Cmd
	stdin  *os.File // the parent's end of fd 0
	out    *syncBuffer
	key    *identity.Identity
	exited chan error
	once   sync.Once
}

// syncBuffer is the child's output, written by exec's copier and read by
// the test.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// childSpec is how a test starts a child.
type childSpec struct {
	mode   SandboxMode
	served []Served
	probe  string     // a file outside the store, for o.Probes
	env    []string   // more environment, which a child must refuse
	extra  []*os.File // more descriptors after the listeners
}

// startChild starts the test binary as a chat server child on the
// parent's listeners, with a fresh server key and the supervisor sup, and
// writes its handoff.
func startChild(t *testing.T, sock *Socket, tcp net.Listener, store string, sup *identity.Identity, spec childSpec) *child {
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
	env := []string{childEnv + "=serve", childEnv + "_INSTANCE=" + sup.ID(), childEnv + "_SANDBOX=" + string(spec.mode),
		childEnv + "_PROBE=" + spec.probe}
	env = append(env, spec.env...)
	if tcp != nil {
		tf, err := tcp.(*net.TCPListener).File()
		if err != nil {
			t.Fatal(err)
		}
		defer tf.Close()
		files = append(files, tf)
		env = append(env, childEnv+"_TCP=1")
	}
	files = append(files, spec.extra...)
	c := &child{out: &syncBuffer{}, stdin: inW, key: key, exited: make(chan error, 1)}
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
	t.Cleanup(func() { c.stop(t) })
	if err := WriteHandoff(hw, Handoff{Server: key, Supervisor: sup.Pin(), Served: spec.served}); err != nil {
		t.Fatal(err)
	}
	_ = hw.Close()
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

// kill ends the child with SIGKILL and waits for it.
func (c *child) kill(t *testing.T) {
	t.Helper()
	_ = c.cmd.Process.Signal(syscall.SIGKILL)
	select {
	case <-c.exited:
		c.exited <- nil
	case <-time.After(10 * time.Second):
		t.Fatal("the child outlived SIGKILL")
	}
	c.stop(t)
}

// waitExit waits for the child to fail with want in its output.
func waitExit(t *testing.T, c *child, want string) {
	t.Helper()
	select {
	case err := <-c.exited:
		c.exited <- err
		if err == nil || !strings.Contains(c.out.String(), want) {
			t.Fatalf("exit %v, want %q; output:\n%s", err, want, c.out)
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("the child did not exit (want %q)", want)
	}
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

// probeFile is a file beside the store, as the identity file is: the
// sandbox must refuse to open it.
func probeFile(t *testing.T, store string) string {
	t.Helper()
	p := filepath.Join(filepath.Dir(store), "identity.json")
	if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestChildServes: a real child (this test binary) takes fds 3, 4 and 5
// from its parent and serves both listeners with the key from fd 4: the
// supervisor on the socket, a pinned instance on TCP, each refused on the
// other. No process holds fd 4's pipe after the read. The sandbox is what
// this host has, and the status route says which. Closing its standard
// input ends it, and a second child on the same listeners serves with a
// new key that the first child's client cannot use.
func TestChildServes(t *testing.T) {
	sock, tcp, store := bindParent(t, true)
	sup, a := memID(t), memID(t)
	spec := childSpec{mode: SandboxBest, served: []Served{{Pin: a.Pin()}}, probe: probeFile(t, store)}
	c := startChild(t, sock, tcp, store, sup, spec)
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
	// The child watches its own fd 4 (TestMain) and says when it is no
	// longer the handoff's pipe.
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(c.out.String(), "fd 4 closed"); {
		if strings.Contains(c.out.String(), "fd 4 still open") || time.Now().After(deadline) {
			t.Fatalf("the child kept the handoff pipe; output:\n%s", c.out)
		}
		time.Sleep(20 * time.Millisecond)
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
	c2 := startChild(t, sock, tcp, store, sup, spec)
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

// TestChildKilled: the child killed three times, with a connection open:
// each start serves with a new key, the open connection ends, and a client
// of an earlier start is refused.
func TestChildKilled(t *testing.T) {
	sock, _, store := bindParent(t, false)
	sup := memID(t)
	var prev []*keyedFixture
	for i := range 3 {
		c := startChild(t, sock, nil, store, sup, childSpec{mode: SandboxBest})
		f := c.fixture(sock, nil, sup)
		waitHello(t, c, f)
		for _, p := range prev {
			if p.server.PublicKey().Equal(c.key.PublicKey()) {
				t.Fatalf("start %d has an earlier start's key", i)
			}
			if conn, err := p.dialUnix(t, sup); err == nil {
				conn.Close()
				t.Fatalf("start %d: a client of an earlier start was served", i)
			}
		}
		open, err := f.dialUnix(t, sup)
		if err != nil {
			t.Fatal(err)
		}
		if code, _, err := askOn(open, "/v1/hello"); err != nil || code != 200 {
			t.Fatalf("hello: %d %v", code, err)
		}
		c.kill(t)
		if _, _, err := askOn(open, "/v1/hello"); err == nil {
			t.Fatal("a connection outlived the child")
		}
		open.Close()
		prev = append(prev, f)
	}
}

// TestChildRefusesWhatItWasNotGiven: a child refuses an environment
// variable of its parent's, a descriptor beyond its own (fd 5 with TCP
// off), and, under an enforced sandbox, a probe that does not exist.
func TestChildRefusesWhatItWasNotGiven(t *testing.T) {
	sock, _, store := bindParent(t, false)
	sup := memID(t)
	c := startChild(t, sock, nil, store, sup, childSpec{mode: SandboxBest, env: []string{"LEVER_TEST_EXTRA=1"}})
	waitExit(t, c, `environment holds "LEVER_TEST_EXTRA"`)
	if runtime.GOOS == "linux" {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		defer w.Close()
		c = startChild(t, sock, nil, store, sup, childSpec{mode: SandboxBest, extra: []*os.File{r}})
		waitExit(t, c, "descriptor 5")
	}
	if SandboxSupport().Enforced() {
		c = startChild(t, sock, nil, store, sup, childSpec{mode: SandboxRequire, probe: filepath.Join(filepath.Dir(store), "missing")})
		waitExit(t, c, "no such file")
	}
}

// TestChildHandoffBounded: a write end of fd 4 left open does not hold a
// child: the end of its standard input ends it at once, and without that
// the read gives up after handoffWait.
func TestChildHandoffBounded(t *testing.T) {
	sock, _, store := bindParent(t, false)
	sup := memID(t)
	for _, closeStdin := range []bool{true, false} {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		uf, err := sock.File()
		if err != nil {
			t.Fatal(err)
		}
		inR, inW, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(os.Args[0], "-test.run=^$")
		cmd.Env = []string{childEnv + "=serve", childEnv + "_INSTANCE=" + sup.ID(), childEnv + "_SANDBOX=best"}
		cmd.Dir = store
		cmd.Stdin = inR
		cmd.ExtraFiles = []*os.File{uf, r}
		var out syncBuffer
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		uf.Close()
		r.Close()
		inR.Close()
		start := time.Now()
		if closeStdin {
			inW.Close()
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case err := <-done:
			took := time.Since(start)
			if err == nil || !strings.Contains(out.String(), "handoff") || (closeStdin && took > handoffWait) {
				t.Fatalf("closed stdin %v: exit %v after %v; output:\n%s", closeStdin, err, took, out.String())
			}
		case <-time.After(3 * handoffWait):
			_ = cmd.Process.Kill()
			t.Fatalf("closed stdin %v: the child waited for its handoff", closeStdin)
		}
		w.Close()
		inW.Close()
	}
}

// TestChildRequiresSandbox: told to require a sandbox, a child serves only
// where the sandbox is enforced, and refuses to start where it is not.
func TestChildRequiresSandbox(t *testing.T) {
	sock, _, store := bindParent(t, false)
	sup := memID(t)
	c := startChild(t, sock, nil, store, sup, childSpec{mode: SandboxRequire, probe: probeFile(t, store)})
	if !SandboxSupport().Enforced() {
		waitExit(t, c, "unavailable")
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
// and the filter refuses sockets, io_uring and new processes; the
// self-test proves it on several threads. A probe the sandbox lets
// through, or one that does not exist, fails it.
func TestSandboxSelfTest(t *testing.T) {
	if !SandboxSupport().Enforced() {
		t.Skip("no Landlock domain here: " + SandboxSupport().String())
	}
	d := t.TempDir()
	store := filepath.Join(d, "store")
	if err := os.Mkdir(store, 0o700); err != nil {
		t.Fatal(err)
	}
	selftest := func(probe string) (string, error) {
		cmd := exec.Command(os.Args[0], "-test.run=^$")
		cmd.Env = []string{childEnv + "=selftest", childEnv + "_PROBE=" + probe}
		cmd.Dir = store
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	out, err := selftest(probeFile(t, store))
	if err != nil || !strings.HasPrefix(out, "landlock") {
		t.Fatalf("self-test: %v\n%s", err, out)
	}
	if SandboxSupport().Sockets && !strings.Contains(out, "no new sockets or processes") {
		t.Fatalf("self-test without the filter: %s", out)
	}
	inside := filepath.Join(store, "f")
	if err := os.WriteFile(inside, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := selftest(inside); err == nil || !strings.Contains(out, "could be opened") {
		t.Fatalf("a probe inside the store passed the self-test: %v\n%s", err, out)
	}
	if out, err := selftest(filepath.Join(d, "missing")); err == nil || !strings.Contains(out, "no such file") {
		t.Fatalf("a probe that does not exist passed the self-test: %v\n%s", err, out)
	}
}

// TestHandoffRoundTrip: the handoff carries the key, the supervisor and the
// served list with quotas, and a malformed one is refused.
func TestHandoffRoundTrip(t *testing.T) {
	key, sup, a := memID(t), memID(t), memID(t)
	q := Quota{Posts: 1, Bytes: 2, Rooms: 3, Store: 4, Conns: 5, FilesStore: 6, FilesBytes: 7}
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
	// Its standard input stays open: its end would end the child first.
	inR, inW, _ := os.Pipe()
	defer inW.Close()
	cmd.Stdin = inR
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
