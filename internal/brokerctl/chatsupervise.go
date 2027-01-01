package brokerctl

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/stevegeek/lever/v2/internal/chatclient"
	"github.com/stevegeek/lever/v2/internal/chatserver"
	"github.com/stevegeek/lever/v2/internal/fsutil"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/logging"
	"github.com/stevegeek/lever/v2/internal/msgstore"
	"github.com/stevegeek/lever/v2/internal/proc"
	"github.com/stevegeek/lever/v2/internal/state"
)

// The chat server child and its supervisor. The parent (the
// broker, or lever hub serve with chat.serve) binds the Unix socket and, on
// a hub, the TCP listener, and holds them for its own life. Each start of
// the child, `lever broker chat --instance <id>`, gets:
//
//	fd 0     a pipe from the parent (end of file ends the child)
//	fd 1, 2  a pipe to its own log, chat/chat.log (state.ChatLog), which
//	         the parent writes and bounds (boundedLog)
//	fd 3     the Unix listener
//	fd 4     the handoff (chatserver.WriteHandoff), written and closed
//	fd 5     the TCP listener (a hub with chat.serve only)
//
// and no other descriptor: before each start the parent marks every
// descriptor above 2 close-on-exec (proc.CloseOnExecInherited), including any it
// inherited without the flag.
//
// with the store as its working directory and none of the parent's
// environment. A local server gets a new key at each start; a hub's key is
// the stable one in identity/server/. The supervisor makes a new client
// pinned to that start's key, swaps it in, and runs hello on it before chat
// is ready: a process that holds the socket without the key cannot
// complete the handshake. A child that ends is started again with backoff
// (1 s doubling to 30 s); chat answers 503 meanwhile.
//
// Without the seccomp filter (no seccomp, another arch, another system) a
// compromised child could leave a process behind holding the listeners, so
// the supervisor then binds fresh listeners for each start instead of
// reusing them (chatserver.SandboxStatus.Sockets).

// ChatSandboxMode is what the child does without an enforced sandbox. It
// requires the sandbox where this kernel and this build can enforce it
// (chatserver.SandboxSupport: a Landlock domain), so a layer the kernel has
// and refuses, or a failed probe, stops the child. Where they cannot (a
// kernel without Landlock, a cgo build below Landlock ABI 8, macOS) the
// child serves without it: no attacker can take Landlock out of a running
// kernel, and chat and agent messages stay on. The supervisor logs that at
// each start and doctor's row chat sandbox warns of it for as long as it
// lasts.
func ChatSandboxMode() chatserver.SandboxMode {
	return sandboxModeFor(chatserver.SandboxSupport())
}

func sandboxModeFor(support chatserver.SandboxStatus) chatserver.SandboxMode {
	if support.Enforced() {
		return chatserver.SandboxRequire
	}
	return chatserver.SandboxBest
}

// chatChild runs one chat server child and keeps it up.
type chatChild struct {
	bin      string             // the lever binary
	self     *identity.Identity // the supervising instance
	stable   *identity.Identity // a hub's server key; nil: a new key per start
	served   []chatserver.Served
	socket   string       // the Unix socket's path
	listen   string       // the TCP address (a hub with chat.serve); "" for none
	store    string       // the child's working directory
	format   func() error // before each start: the format file is this version's; nil: no check
	logPath  string       // the broker's log, for the supervisor's lines
	childLog *boundedLog  // the child's standard output and error; nil: none
	status   string       // the status file (ChatChildStatus); "" for none
	sandbox  chatserver.SandboxMode
	reuse    atomic.Bool // the listeners outlive a child (the filter is in force)
	client   *swapClient
	onUp     func() // run once, when a child first proves itself (nil: none)
	starts   int
	sock     *chatserver.Socket
	tcp      net.Listener
	pin      atomic.Pointer[identity.Pin] // the running start's server key
	pid      atomic.Int64
	up       atomic.Bool
	why      atomic.Pointer[string]
	done     chan struct{}
	stopOnce sync.Once

	first, most time.Duration // backoff
	helloWait   time.Duration // how long a new child has to answer hello
}

const (
	chatHelloWait = 10 * time.Second
	chatStopGrace = 1500 * time.Millisecond
	// chatHandoffWait bounds the write of the handoff: the child reads it
	// within its own 5 s.
	chatHandoffWait = 5 * time.Second
)

// The backoff of a child that ends (a test shortens it).
var (
	chatBackoffFirst = time.Second
	chatBackoffMost  = 30 * time.Second
)

// chatBindWait bounds the retries of the first bind: a broker started while
// the previous one's child still shuts down finds the socket's lock or the
// address held for a moment (a test shortens it).
var chatBindWait = 10 * time.Second

// bindFirst binds the listeners, again every 200 ms until chatBindWait has
// passed or ctx ends; the error is the last bind's.
func (c *chatChild) bindFirst(ctx context.Context) error {
	deadline := time.Now().Add(chatBindWait)
	for {
		err := c.listeners()
		if err == nil {
			return nil
		}
		c.closeListeners()
		if time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// Ready reports the child up and proved.
func (c *chatChild) Ready() bool { return c.up.Load() }

// Why is the last reason the child is not up, "" while it is.
func (c *chatChild) Why() string {
	if c.up.Load() {
		return ""
	}
	if w := c.why.Load(); w != nil {
		return *w
	}
	return ""
}

// run starts the child, and starts it again each time it ends, until ctx
// ends; then it stops the child, closes the listeners and returns.
func (c *chatChild) run(ctx context.Context) {
	defer close(c.done)
	defer c.closeListeners()
	if c.childLog != nil {
		defer c.childLog.Close()
	}
	defer c.client.swap(nil)
	wait := c.first
	for ctx.Err() == nil {
		started := time.Now()
		err := c.once(ctx)
		if ctx.Err() != nil {
			break
		}
		if time.Since(started) >= c.most {
			wait = c.first // it ran well; start the backoff again
		}
		why := boundedReason(err)
		c.why.Store(&why)
		c.writeStatus(false, why)
		c.log("the chat server stopped; restarting it in " + wait.String() + ": " + why)
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
		wait = min(wait*2, c.most)
	}
	c.writeStatus(false, "stopped with the broker")
}

// listeners binds what is not bound: the socket and, on a hub, the TCP
// address.
func (c *chatChild) listeners() error {
	if c.sock == nil {
		s, err := chatserver.BindSocket(c.socket)
		if err != nil {
			return err
		}
		c.sock = s
	}
	if c.listen != "" && c.tcp == nil {
		ln, err := net.Listen("tcp", c.listen)
		if errors.Is(err, syscall.EADDRINUSE) {
			// Without the seccomp filter a chat server child of an earlier
			// start may live on and keep the address (and serve with the
			// stable key); or another program uses it.
			return fmt.Errorf("chat.serve.listen %s: another process holds this address. If it is a chat server left from an earlier start "+
				"(a process `lever broker chat`), stop it and run `lever identity rotate --server`, since it holds the server key; "+
				"otherwise free the address or pick another", c.listen)
		}
		if err != nil {
			return fmt.Errorf("chat.serve.listen %s: %w", c.listen, err)
		}
		c.tcp = ln
	}
	return nil
}

func (c *chatChild) closeListeners() {
	if c.sock != nil {
		_ = c.sock.Close()
		c.sock = nil
	}
	if c.tcp != nil {
		_ = c.tcp.Close()
		c.tcp = nil
	}
}

// once runs one child until it exits or ctx ends.
func (c *chatChild) once(ctx context.Context) error {
	if !c.reuse.Load() {
		// A child that ended may have left a process holding these.
		defer c.closeListeners()
	}
	if err := c.listeners(); err != nil {
		return err
	}
	// The kernel ties Pdeathsig (chatChildAttr) to the thread that started
	// the child: this goroutine keeps that thread until the child is gone,
	// so the signal fires only when this process ends. once returns only
	// after the child has exited.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	key := c.stable
	if key == nil {
		k, err := identity.NewServerKey()
		if err != nil {
			return err
		}
		key = k
	}
	pin := key.Pin()
	client, err := chatclient.NewUnix(c.socket, pin, c.self)
	if err != nil {
		return err
	}
	cmd, stdin, err := c.start(key)
	if c.stable == nil {
		// The handoff is written: the parent needs the pin only.
		key.Drop()
	}
	if err != nil {
		client.Close()
		return err
	}
	c.starts++
	c.pid.Store(int64(cmd.Process.Pid))
	c.pin.Store(&pin)
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	// The old start's client goes; calls now reach this start's key only.
	c.client.swap(client)
	stop := func() {
		c.up.Store(false)
		c.client.swap(nil) // calls fail at once, not on a dead child's socket
		_ = stdin.Close()  // the child exits when its stdin closes
		select {
		case <-exited:
		case <-time.After(chatStopGrace):
			killGroup(cmd)
			<-exited
		}
	}
	if err := c.prove(ctx, client, exited); err != nil {
		stop()
		return err
	}
	sandbox := "unknown"
	sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	if s, err := client.Status(sctx); err == nil {
		// The child's word: bounded before the log and the status file.
		sandbox = boundedReason(errors.New(s.Sandbox))
	} else {
		// Recorded as unknown, never as nothing: doctor's row chat
		// sandbox then warns rather than trusting its own probe.
		c.warn("the chat server's status could not be read, so its sandbox is unknown: " + boundedReason(err))
	}
	cancel()
	// onUp first: a reader that sees the child up in the status file sees
	// what onUp writes too.
	if c.onUp != nil {
		c.onUp()
		c.onUp = nil
	}
	c.writeStatusSandbox(true, "", sandbox)
	c.why.Store(nil)
	c.up.Store(true)
	c.log("the chat server is up (sandbox: " + sandbox + ")")
	if c.sandbox != chatserver.SandboxRequire {
		c.warn("the chat server runs WITHOUT its sandbox (" + sandbox + "): nothing confines it on this system; " +
			"lever doctor (row chat sandbox) says how to get one")
	}
	select {
	case err := <-exited:
		c.up.Store(false)
		// Until the next start every call fails at once: with reused
		// listeners the socket still accepts, and a call would wait out the
		// dial and handshake bounds for a child that is gone.
		c.client.swap(nil)
		if err == nil {
			err = errors.New("it exited")
		}
		return err
	case <-ctx.Done():
		stop()
		return ctx.Err()
	}
}

// start starts one child on the bound listeners and hands it key.
func (c *chatChild) start(key *identity.Identity) (*exec.Cmd, io.WriteCloser, error) {
	// The format file before the store, at every start: a
	// chat/ moved away under a running broker is not made again here, and
	// the store is made in it only beside its format.
	if c.format != nil {
		if err := c.format(); err != nil {
			return nil, nil, err
		}
	}
	if err := os.Mkdir(c.store, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, nil, err
	}
	uf, err := c.sock.File()
	if err != nil {
		return nil, nil, err
	}
	defer uf.Close()
	hr, hw, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	defer hr.Close()
	files := []*os.File{uf, hr}
	argv := []string{"broker", "chat", "--instance", c.self.ID()}
	if c.tcp != nil {
		tf, err := c.tcp.(*net.TCPListener).File()
		if err != nil {
			hw.Close()
			return nil, nil, err
		}
		defer tf.Close()
		files = append(files, tf)
		argv = append(argv, "--tcp")
	}
	if c.sandbox != chatserver.SandboxRequire {
		argv = append(argv, "--sandbox", string(c.sandbox))
	}
	cmd := exec.Command(c.bin, argv...)
	cmd.Dir = c.store
	cmd.Env = chatChildEnv()
	// Its own process group, killed whole; on Linux it dies with this
	// process (Pdeathsig), so a broker that ends leaves no child serving.
	cmd.SysProcAttr = chatChildAttr()
	cmd.ExtraFiles = files
	stdin, err := cmd.StdinPipe()
	if err != nil {
		hw.Close()
		return nil, nil, err
	}
	if c.childLog != nil {
		// A pipe, copied by this process: the child gets no descriptor of
		// the file. Wait closes the pipe a grace after the child ends, even
		// if a process it left holds the other end.
		cmd.Stdout, cmd.Stderr = c.childLog, c.childLog
		cmd.WaitDelay = chatStopGrace
	}
	// Nothing this process inherited reaches the child (it refuses any
	// descriptor it was not given).
	proc.CloseOnExecInherited()
	if err := cmd.Start(); err != nil {
		hw.Close()
		return nil, nil, err
	}
	_ = hw.SetWriteDeadline(time.Now().Add(chatHandoffWait))
	werr := chatserver.WriteHandoff(hw, chatserver.Handoff{Server: key, Supervisor: c.self.Pin(), Served: c.served})
	if cerr := hw.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = stdin.Close()
		killGroup(cmd)
		_ = cmd.Wait()
		return nil, nil, werr
	}
	return cmd, stdin, nil
}

// chatChildEnv is the child's whole environment: the Go runtime's memory
// and thread limits and the zone the parent has, nothing else (the child
// refuses more). GODEBUG, GOTRACEBACK and GORACE, which the child would
// take, are not passed: they change behaviour the server fixes itself.
func chatChildEnv() []string {
	env := []string{}
	for _, k := range []string{"GOGC", "GOMEMLIMIT", "GOMAXPROCS", "TZ"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// prove waits for the new child to answer hello on client with this
// instance as the caller. A server that names another caller, speaks
// another protocol or never answers is stopped.
func (c *chatChild) prove(ctx context.Context, client *chatclient.Client, exited chan error) error {
	deadline := time.Now().Add(c.helloWait)
	for {
		hctx, cancel := context.WithTimeout(ctx, time.Second)
		h, err := client.Hello(hctx)
		cancel()
		switch {
		case err == nil && h.Caller == c.self.ID():
			return nil
		case err == nil:
			return errors.New("the chat server authenticated this broker as another instance")
		case errors.Is(err, chatclient.ErrVersion):
			return err
		}
		select {
		case e := <-exited:
			exited <- e
			return fmt.Errorf("it exited before it answered: %v", e)
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("it did not answer within %s: %v", c.helloWait, err)
		}
	}
}

func (c *chatChild) log(msg string)  { c.logAt(slog.LevelInfo, msg) }
func (c *chatChild) warn(msg string) { c.logAt(slog.LevelWarn, msg) }

func (c *chatChild) logAt(level slog.Level, msg string) {
	if c.logPath == "" {
		return
	}
	f, err := os.OpenFile(c.logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	logging.New(f, "broker").Log(context.Background(), level, msg)
}

// ChatChildState is the chat server child's state as its supervisor last
// wrote it (state.ChatChildStatus), for doctor.
type ChatChildState struct {
	Up  bool `json:"up"`
	PID int  `json:"pid,omitempty"`
	// Parent is the supervisor's process (the broker, or lever hub
	// serve): a child whose parent is gone is not up, whatever PID says.
	Parent  int       `json:"parent,omitempty"`
	Starts  int       `json:"starts"`
	At      time.Time `json:"at"`
	Mode    string    `json:"mode"`
	Sandbox string    `json:"sandbox,omitempty"`
	Why     string    `json:"why,omitempty"`
	Central bool      `json:"central,omitempty"`
}

func (c *chatChild) writeStatus(up bool, why string) { c.writeStatusSandbox(up, why, "") }

func (c *chatChild) writeStatusSandbox(up bool, why, sandbox string) {
	if c.status == "" {
		return
	}
	s := ChatChildState{Up: up, Parent: os.Getpid(), Starts: c.starts, At: time.Now().UTC(), Mode: string(c.sandbox), Sandbox: sandbox, Why: why,
		Central: c.listen != ""}
	if up {
		s.PID = int(c.pid.Load())
	}
	b, err := json.Marshal(s)
	if err != nil {
		return
	}
	_ = fsutil.WriteFileAtomic(c.status, append(b, '\n'), 0o600)
}

// ReadChatChildState reads the status file. An error wrapping
// fs.ErrNotExist means there is none (no child started yet); any other
// error is a file that cannot be read or is malformed.
func ReadChatChildState(st state.State) (ChatChildState, error) {
	f, err := os.Open(st.ChatChildStatus())
	if err != nil {
		return ChatChildState{}, err
	}
	defer f.Close()
	var s ChatChildState
	if err := json.NewDecoder(io.LimitReader(f, 4<<10)).Decode(&s); err != nil {
		return ChatChildState{}, fmt.Errorf("%s is malformed: %w", st.ChatChildStatus(), err)
	}
	return s, nil
}

// swapClient is the broker's chat server: the client of the running start,
// replaced at each start and cleared when a child ends or is stopped.
// Between starts (nil) every call fails at once.
type swapClient struct {
	mu sync.RWMutex
	c  *chatclient.Client
}

var errChatChildDown = errors.New("the chat server is not running")

// swap puts c in place and closes the old client's idle connections.
func (s *swapClient) swap(c *chatclient.Client) {
	s.mu.Lock()
	old := s.c
	s.c = c
	s.mu.Unlock()
	if old != nil {
		old.Close()
	}
}

// Client is the running start's client, or nil.
func (s *swapClient) Client() *chatclient.Client {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.c
}

func (s *swapClient) get() (*chatclient.Client, error) {
	if c := s.Client(); c != nil {
		return c, nil
	}
	return nil, errChatChildDown
}

func (s *swapClient) Post(ctx context.Context, m msgstore.Message) (uint64, error) {
	c, err := s.get()
	if err != nil {
		return 0, err
	}
	return c.Post(ctx, m)
}

func (s *swapClient) History(ctx context.Context, room string, before, after uint64, limit int) ([]msgstore.Message, bool, error) {
	c, err := s.get()
	if err != nil {
		return nil, false, err
	}
	return c.History(ctx, room, before, after, limit)
}

func (s *swapClient) HistoryPage(ctx context.Context, room string, before, after uint64, limit int) (chatserver.Page, error) {
	c, err := s.get()
	if err != nil {
		return chatserver.Page{}, err
	}
	return c.HistoryPage(ctx, room, before, after, limit)
}

func (s *swapClient) States(ctx context.Context, req chatserver.StatesRequest) (chatserver.StatesAnswer, error) {
	c, err := s.get()
	if err != nil {
		return chatserver.StatesAnswer{}, err
	}
	return c.States(ctx, req)
}

func (s *swapClient) Offers(ctx context.Context, req chatserver.OffersRequest) (chatserver.OffersAnswer, error) {
	c, err := s.get()
	if err != nil {
		return chatserver.OffersAnswer{}, err
	}
	return c.Offers(ctx, req)
}

func (s *swapClient) Status(ctx context.Context) (chatserver.Status, error) {
	c, err := s.get()
	if err != nil {
		return chatserver.Status{}, err
	}
	return c.Status(ctx)
}

func (s *swapClient) Mark(ctx context.Context, room string, mark chatclient.Mark) error {
	c, err := s.get()
	if err != nil {
		return err
	}
	return c.Mark(ctx, room, mark)
}

func (s *swapClient) Summary(ctx context.Context, reader string, rooms []string) (map[string]chatclient.Summary, error) {
	c, err := s.get()
	if err != nil {
		return nil, err
	}
	return c.Summary(ctx, reader, rooms)
}

func (s *swapClient) Record(ctx context.Context, id string) ([]byte, error) {
	c, err := s.get()
	if err != nil {
		return nil, err
	}
	return c.Record(ctx, id)
}

func (s *swapClient) PutRecord(ctx context.Context, rec []byte) (uint64, error) {
	c, err := s.get()
	if err != nil {
		return 0, err
	}
	return c.PutRecord(ctx, rec)
}

func (s *swapClient) Rooms(ctx context.Context, owner, after string) ([]chatclient.RoomTriple, bool, error) {
	c, err := s.get()
	if err != nil {
		return nil, false, err
	}
	return c.Rooms(ctx, owner, after)
}

func (s *swapClient) PutFile(ctx context.Context, room, sha string, size int64, r io.Reader) error {
	c, err := s.get()
	if err != nil {
		return err
	}
	return c.PutFile(ctx, room, sha, size, r)
}

func (s *swapClient) GetFile(ctx context.Context, room, sha, message string) (io.ReadCloser, int64, error) {
	c, err := s.get()
	if err != nil {
		return nil, 0, err
	}
	return c.GetFile(ctx, room, sha, message)
}

// RunChatChild is the hidden command `lever broker chat`, the chat server
// child, with its flags in args; it runs in the store its parent chose.
// With --self-test it only sandboxes itself as a child does and tests the
// sandbox (the identity file and a TCP port must be refused), and prints
// what it enforces.
func RunChatChild(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("lever broker chat", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	instance := fs.String("instance", "", "the supervising instance's id")
	tcp := fs.Bool("tcp", false, "descriptor 5 holds the TCP listener (a hub with chat.serve)")
	mode := fs.String("sandbox", string(chatserver.SandboxRequire), "require or best: what to do without an enforced sandbox")
	selfTest := fs.Bool("self-test", false, "sandbox this process as a child, test the sandbox, print what it enforces, and exit")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("broker chat: %w", err)
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("broker chat: unexpected argument %q", fs.Arg(0))
	}
	probe, err := chatChildProbe()
	if err != nil {
		return err
	}
	sm := chatserver.SandboxMode(*mode)
	if *selfTest {
		st, err := chatserver.SandboxSelfTest(sm, probe)
		if err != nil {
			return err
		}
		fmt.Fprintln(out, "chat sandbox: "+st.String())
		return nil
	}
	return chatserver.RunChild(ctx, chatserver.ChildOptions{Instance: *instance, TCP: *tcp, Sandbox: sm, Probes: []string{probe}})
}

// chatChildProbe is the identity file of the state directory whose store
// is the working directory (.lever-state/chat/store): the file the sandbox
// must refuse to open. It must exist, or the self-test fails.
func chatChildProbe() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("broker chat: %w", err)
	}
	stateDir := filepath.Dir(filepath.Dir(wd))
	return identity.Path(identity.Dir(stateDir)), nil
}

// killGroup kills the child's process group (chatChildAttr made it its
// leader), and the child itself should that fail. The child is not reaped
// yet, so the group's id is still its own.
func killGroup(cmd *exec.Cmd) {
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
		_ = cmd.Process.Kill()
	}
}
