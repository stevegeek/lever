package brokerctl

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/fsutil"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/logging"
	"github.com/stevegeek/lever/internal/state"
)

// ChatConfigured reports whether web chat is configured: remote access is
// on, so allowed_users names an operator (config validation requires one).
// Instances whose state directory is inside the tree still have no web chat:
// the broker binds no operator socket and keeps no message store.
func ChatConfigured(app *config.App) bool {
	return app.RemoteEnabled() && len(app.Remote.AllowedUsers) > 0
}

// StateInsideTree reports whether the state directory is the tree or inside
// it, by real path or by file identity (fsutil.InsideByIdentity), which also
// sees case aliases, firmlinks and bind mounts of the tree. A state directory
// lever cannot place counts as inside.
func StateInsideTree(app *config.App, st state.State) bool {
	inside, _ := StateInsideTreeErr(app, st)
	return inside
}

// StateInsideTreeErr is StateInsideTree with the reason an identity check
// failed, for doctor to name. inside is true whenever err is not nil.
func StateInsideTreeErr(app *config.App, st state.State) (inside bool, err error) {
	if app.IsHub() {
		// A hub has no tree and no agent: nothing could reach its state.
		return false, nil
	}
	tree, dir := realPath(app.Tree), realPath(st.Dir)
	if rel, err := filepath.Rel(tree, dir); err == nil &&
		(rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))) {
		return true, nil
	}
	// A missing state directory is judged by its deepest existing ancestor:
	// where it would be created.
	inside, err = fsutil.InsideByIdentity(st.Dir, app.Tree)
	if err != nil {
		return true, fmt.Errorf("cannot prove the state directory %s is outside the tree %s: %w", st.Dir, app.Tree, err)
	}
	return inside, nil
}

func realPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		return r
	}
	// The state directory may not exist yet: resolve its parent instead.
	if r, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil {
		return filepath.Join(r, filepath.Base(abs))
	}
	return abs
}

// The local chat server, as the broker runs it (plan 1.2): a child process,
// `lever chat serve --local`, started before the broker binds its listeners
// and restarted with backoff (1 s doubling to 30 s). While it is down the
// broker's chat answers 503 and nothing is delivered. The child exits when
// its standard input closes, so it never outlives the broker.

// chatChild runs one local chat server and keeps it up.
type chatChild struct {
	argv     []string // the command line; argv[0] is the binary
	instance string   // the UUID the server must say it serves the broker as
	client   *chatclient.Client
	logPath  string

	first, most time.Duration // backoff
	helloWait   time.Duration // how long a new child has to answer hello
	onUp        func()        // run once, when a child first proves itself (nil: none)

	up   atomic.Bool
	done chan struct{}
}

const (
	chatBackoffFirst = time.Second
	chatBackoffMost  = 30 * time.Second
	chatHelloWait    = 10 * time.Second
	chatStopGrace    = 1500 * time.Millisecond
)

// Ready reports the child up and proved: it answered hello naming this
// instance as the caller.
func (c *chatChild) Ready() bool { return c.up.Load() }

// run starts the child, and starts it again each time it ends, until ctx
// ends; then it stops the child and returns.
func (c *chatChild) run(ctx context.Context) {
	defer close(c.done)
	wait := c.first
	for ctx.Err() == nil {
		started := time.Now()
		err := c.once(ctx)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) >= c.most {
			wait = c.first // it ran well; start the backoff again
		}
		c.log("the chat server stopped; restarting it in " + wait.String() + ": " + boundedReason(err))
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(wait*2, c.most)
	}
}

// once runs one child until it exits or ctx ends.
func (c *chatChild) once(ctx context.Context) error {
	cmd := exec.Command(c.argv[0], c.argv[1:]...)
	cmd.Env = []string{"PATH=" + config.ToolSupervisorPATH}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if c.logPath != "" {
		if lf, err := os.OpenFile(c.logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
			defer lf.Close()
			cmd.Stdout, cmd.Stderr = lf, lf
		}
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	stop := func() {
		c.up.Store(false)
		_ = stdin.Close() // the child exits when its stdin closes
		select {
		case <-exited:
		case <-time.After(chatStopGrace):
			_ = cmd.Process.Kill()
			<-exited
		}
		c.client.Close()
	}
	if err := c.prove(ctx, exited); err != nil {
		stop()
		return err
	}
	c.up.Store(true)
	if c.onUp != nil {
		c.onUp()
		c.onUp = nil
	}
	c.log("the chat server is up")
	select {
	case err := <-exited:
		c.up.Store(false)
		c.client.Close()
		if err == nil {
			err = errors.New("it exited")
		}
		return err
	case <-ctx.Done():
		stop()
		return ctx.Err()
	}
}

// prove waits for the new child to answer hello with this instance as the
// caller. A server that names another caller, speaks another protocol or
// never answers is stopped.
func (c *chatChild) prove(ctx context.Context, exited chan error) error {
	deadline := time.Now().Add(c.helloWait)
	for {
		hctx, cancel := context.WithTimeout(ctx, time.Second)
		h, err := c.client.Hello(hctx)
		cancel()
		switch {
		case err == nil && h.Caller == c.instance:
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

func (c *chatChild) log(msg string) {
	if c.logPath == "" {
		return
	}
	f, err := os.OpenFile(c.logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	logging.New(f, "broker").Info(msg)
}

// chatBinary is the binary the chat server runs from: this one (a test
// sets another, never the test binary itself).
var chatBinary = os.Executable

// chatSetup is the broker's chat: the config it hands the broker, and what
// to release when it stops (the identity lock, the child).
type chatSetup struct {
	cfg  broker.ChatConfig
	stop func()
	// off is why chat is off ("" when it is on): lever hub serve exits
	// with it, since a hub serves nothing without chat.
	off string
}

// startChat takes the identity lock, loads or makes the identity, and
// starts the local chat server, or connects to the central one pinned in
// lever.yaml (never one for the other). It holds the lock for the broker's whole
// life (stop releases it), so the identity never changes under a running
// broker. Any reason for no chat is logged and leaves cfg without a server:
// chat answers 503, and the broker serves everything else.
func startChat(ctx context.Context, app *config.App, st state.State, env ServeEnv) chatSetup {
	off := func(why string) chatSetup {
		slog.Warn("no chat: "+why, "state", st.Dir)
		return chatSetup{stop: func() {}, off: why}
	}
	// The store and the socket must lie outside every mount an agent can
	// see. Every agent mount is in the tree (the workspaces, the shared
	// folders, the manager's tree), so a state directory outside the tree
	// is outside them all.
	if inside, err := StateInsideTreeErr(app, st); inside {
		if err != nil {
			return off(err.Error())
		}
		return off("the state directory is inside the tree, where agents could reach the chat store")
	}
	if !app.Chat.Central() && len(st.ChatSock()) > maxSocketPath {
		return off(fmt.Sprintf("the chat socket %s is longer than a UNIX socket path may be (%d bytes); move the state directory to a shorter path", st.ChatSock(), maxSocketPath))
	}
	instanceID, err := st.EnsureInstanceID()
	if err != nil {
		return off(err.Error())
	}
	held, err := identity.Lock(identity.Dir(st.Dir))
	if errors.Is(err, identity.ErrBusy) && app.IsHub() {
		// ErrBusy's own text says lever stop, which a hub refuses.
		return off("another lever command holds the hub's identity lock (lever identity rotate, new or keep); let it finish, then restart the hub")
	}
	if err != nil {
		return off(err.Error())
	}
	id, err := identity.LoadOrCreate(held, instanceID)
	if errors.Is(err, identity.ErrOtherInstance) {
		held.Unlock()
		return off("this state directory was moved or copied. Chat and agent messages are off. Run `lever identity keep` if you moved it, or `lever identity new` if it is a copy")
	}
	if err != nil {
		held.Unlock()
		return off(err.Error())
	}
	if h := app.Chat.Hub; h != nil && h.Instance == id.ID() {
		// Config cannot check it (the id is this state directory's): an
		// instance is never its own hub.
		held.Unlock()
		return off("chat.hub.instance is this instance's own id; name the instance that makes the rooms, or remove chat.hub")
	}
	if app.Chat.Central() {
		card, ok := app.ChatServerCard()
		if !ok {
			held.Unlock()
			return off("the pinned chat server card is not loaded")
		}
		client, pin, err := centralClient(app.Chat.Server.URL, card, id)
		if err != nil {
			held.Unlock()
			return off(err.Error())
		}
		remote := &chatRemote{client: client, instance: id.ID(), server: pin, logPath: st.Log(),
			card:  id.Card(identity.KindInstance, app.Name, app.Description).Marshal(),
			first: chatBackoffFirst, most: chatBackoffMost, every: chatRemoteEvery, done: make(chan struct{}),
			onUp: func() { recordChatServer(app, st, st.Log()) }}
		cfg := broker.ChatConfig{Server: client, Identity: id, Ready: remote.Ready, Why: remote.Why, ContactSession: env.ContactSession,
			Central: true, OperatorSeenPath: OperatorSeenPath(st)}
		if sock := app.Chat.Server.AdminSocket; sock != "" {
			// The hub: rooms are made on the pinned server through its
			// admin socket, checked to be that server's before each call.
			cfg.RoomsAdmin = newRoomsAdmin(sock, card.ID, id.ID(), hubPins(app))
		}
		cctx, cancel := context.WithCancel(ctx)
		go remote.run(cctx)
		return chatSetup{
			cfg: cfg,
			stop: func() {
				cancel()
				<-remote.done
				held.Unlock()
			},
		}
	}
	self, err := chatBinary()
	if err != nil {
		held.Unlock()
		return off(err.Error())
	}
	child := &chatChild{
		argv:     []string{self, "chat", "serve", "--local", "--state", st.ChatDir(), "--socket", st.ChatSock(), "--instance", id.ID()},
		instance: id.ID(), client: chatclient.NewLocal(st.ChatSock()), logPath: st.Log(),
		first: chatBackoffFirst, most: chatBackoffMost, helloWait: chatHelloWait, done: make(chan struct{}),
	}
	child.onUp = func() { recordChatServer(app, st, st.Log()) }
	cctx, cancel := context.WithCancel(ctx)
	go child.run(cctx)
	return chatSetup{
		cfg: broker.ChatConfig{Server: child.client, Identity: id, Ready: child.Ready, ContactSession: env.ContactSession},
		stop: func() {
			cancel()
			<-child.done
			held.Unlock()
		},
	}
}
