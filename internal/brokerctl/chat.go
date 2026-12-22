package brokerctl

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/fsutil"
	"github.com/stevegeek/lever/internal/identity"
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
	// child is the chat server child's supervisor; nil on a central server.
	child *chatChild
}

// TODO(W9, design v3 sections 1.5 and 5.1; t2098-w4-w6-review.md, "The W9
// gap"): chat.instances[] on an instance with agents pins an instance by
// fingerprint only, while chat.serve.instances[] carries a card. A
// fingerprint commits to one key (identity/card.go Fingerprint: the id and
// the key), so W9 resolves the key without a card, and must:
//   - take a candidate key only from the record's own entry for that
//     instance (or the server's word), never from elsewhere;
//   - accept it only when Fingerprint(instance, key) equals the pinned
//     fingerprint, compared in full, with low-order keys refused;
//   - treat "no key seen yet" as unpinned: unverified, nothing for an
//     agent;
//   - store the resolved key in pins.json (pin history needs the key);
//   - keep the pin, never the record, as the reason for trust.
// The other way is a card on chat.instances[], as chat.serve.instances[]
// has. Nothing here resolves those pins yet.

// startChat takes the identity lock, loads or makes the identity, and
// starts the chat server child (the local server, or a hub's central one
// with chat.serve), or connects to the central one pinned in lever.yaml
// (never one for the other). It holds the lock for the broker's whole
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
	if (app.ServesChat() || !app.Chat.Central()) && len(st.ChatSock()) > maxSocketPath {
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
	// The broker (or lever hub serve) now holds the instance key, on every
	// path (local, a hub's chat.serve, a central server): no other process
	// of this user reads its memory or gets a core file of it (design 3.3;
	// a no-op where the system has no such setting).
	if err := chatserver.SetNotDumpable(); err != nil {
		slog.Warn("chat: not-dumpable", "err", err)
	}
	if h := app.Chat.Hub; h != nil && h.Instance == id.ID() {
		// Config cannot check it (the id is this state directory's): an
		// instance is never its own hub.
		held.Unlock()
		return off("chat.hub.instance is this instance's own id; name the instance that makes the rooms, or remove chat.hub")
	}
	if app.Chat.Central() && !app.ServesChat() {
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
	return startChatChild(ctx, app, st, env, id, held, off)
}

// startChatChild starts the supervised chat server child (chatsupervise.go):
// the local server of an instance, or a hub's central one (chat.serve). It
// is the one path both take. held is released at the stop, or here when
// chat is off.
func startChatChild(ctx context.Context, app *config.App, st state.State, env ServeEnv, id *identity.Identity, held *identity.Held, off func(string) chatSetup) chatSetup {
	fail := func(why string) chatSetup {
		held.Unlock()
		return off(why)
	}
	self, err := chatBinary()
	if err != nil {
		return fail(err.Error())
	}
	child := &chatChild{
		bin: self, self: id, socket: st.ChatSock(), store: st.ChatStore(), logPath: st.Log(), childLog: newBoundedLog(st.ChatLog()),
		status:  st.ChatChildStatus(),
		sandbox: ChatSandboxMode(), client: &swapClient{},
		first: chatBackoffFirst, most: chatBackoffMost, helloWait: chatHelloWait, done: make(chan struct{}),
	}
	support := chatserver.SandboxSupport()
	child.reuse.Store(support.Sockets)
	if child.sandbox != chatserver.SandboxRequire {
		slog.Warn("chat: the chat server runs without its sandbox on this system; see lever doctor (row chat sandbox)", "sandbox", support.String())
	}
	if app.ServesChat() {
		key, served, err := hubServerKey(app, st, id)
		if err != nil {
			return fail(err.Error())
		}
		child.stable, child.served, child.listen = key, served, app.Chat.Serve.Listen
	}
	if err := os.MkdirAll(st.ChatDir(), 0o700); err != nil {
		return fail(err.Error())
	}
	var records *broker.ChatRecords
	if !app.IsHub() {
		if records, err = chatRecords(st, child.client); err != nil {
			return fail(err.Error())
		}
	}
	// The first bind runs here, not in the supervisor's loop: an address
	// that cannot be bound (not this host's, in use) is a reason for no
	// chat, and lever hub serve exits with it, rather than a retry for ever.
	if err := child.listeners(); err != nil {
		child.closeListeners()
		return fail(err.Error())
	}
	child.onUp = func() { recordChatServer(app, st, st.Log()) }
	cctx, cancel := context.WithCancel(ctx)
	go child.run(cctx)
	cfg := broker.ChatConfig{Server: child.client, Identity: id, Ready: child.Ready, Why: child.Why, ContactSession: env.ContactSession}
	if !app.IsHub() {
		// An instance with agents keeps its standing rooms on records on
		// its keyed local server (design 4.1 to 4.3). A hub keeps the rooms
		// table until W8 and W9: it has no standing rooms.
		cfg.Records = records
	}
	if app.ServesChat() {
		// The hub's own broker is a client of the server it runs, on the
		// socket; its rooms are the hub's.
		cfg.Central, cfg.OperatorSeenPath = true, OperatorSeenPath(st)
	}
	return chatSetup{
		cfg:   cfg,
		child: child,
		stop: func() {
			cancel()
			<-child.done
			held.Unlock()
		},
	}
}

// chatRecords is the broker's records config: the records directory, the
// record routes of the chat server, and the key history. A retired.json
// that does not read stops chat (it is needed to trust the instance's own
// past rows and records); a pins.json that does not read counts as empty,
// so rows of other instances are only unverified.
func chatRecords(st state.State, srv broker.RecordServer) (*broker.ChatRecords, error) {
	dir := identity.Dir(st.Dir)
	retired, err := identity.ReadRetired(dir)
	if err != nil {
		return nil, fmt.Errorf("%v: retired.json cannot be read; check its owner and mode (0600), or restore it", err)
	}
	pins, err := identity.ReadPins(dir)
	if err != nil {
		slog.Warn("chat: pins.json cannot be read; rows of other instances count as unverified", "err", err)
		pins = identity.PinHistory{}
	}
	return &broker.ChatRecords{Dir: st.ChatRecords(), Server: srv, Retired: retired, PinHistory: pins}, nil
}

// hubServerKey is a hub's chat server key, the stable one in
// identity/server/ (made at the first start, replaced by lever identity
// rotate --server), and its served list from chat.serve. The caller holds
// the identity lock, so no rotation runs meanwhile.
func hubServerKey(app *config.App, st state.State, id *identity.Identity) (*identity.Identity, []chatserver.Served, error) {
	instanceID, err := st.ReadInstanceID()
	if err != nil {
		return nil, nil, err
	}
	sh, err := identity.Lock(identity.ServerDir(identity.Dir(st.Dir)))
	if err != nil {
		return nil, nil, fmt.Errorf("the chat server key: %w", err)
	}
	key, err := identity.LoadOrCreate(sh, instanceID)
	sh.Unlock()
	if errors.Is(err, identity.ErrOtherInstance) {
		// The instance key loaded, so only the server key is another state
		// directory's (one kept by an older lever's identity keep).
		return nil, nil, errors.New("the chat server key in identity/server/ belongs to another state directory: " +
			"run `lever identity keep` if this one was moved, or `lever identity rotate --server` for a new key " +
			"(every instance this hub serves must then pin the new server card)")
	}
	if err != nil {
		return nil, nil, fmt.Errorf("the chat server key: %w", err)
	}
	if err := id.CheckNotSelf(key.Pin()); err != nil {
		return nil, nil, fmt.Errorf("the chat server key: %w", err)
	}
	var served []chatserver.Served
	for _, in := range app.Chat.Serve.Instances {
		pin, ok := in.Pin()
		if !ok {
			return nil, nil, errors.New("the cards of chat.serve.instances are not loaded")
		}
		// Config cannot check these: the ids are this state directory's.
		if id.CheckNotSelf(pin) != nil || key.CheckNotSelf(pin) != nil {
			return nil, nil, fmt.Errorf("chat.serve.instances: instance %s is this hub itself or its chat server", in.Instance)
		}
		var q config.ChatServerQuota
		if in.Quota != nil {
			q = *in.Quota
		}
		quota := chatQuota(q)
		served = append(served, chatserver.Served{Pin: pin, Quota: &quota})
	}
	return key, served, nil
}

// chatQuota fills the defaults of the fields config left out.
func chatQuota(q config.ChatServerQuota) chatserver.Quota {
	out := chatserver.DefaultQuota
	if q.Posts > 0 {
		out.Posts = q.Posts
	}
	if q.BytesMiB > 0 {
		out.Bytes = int64(q.BytesMiB) << 20
	}
	if q.Rooms > 0 {
		out.Rooms = q.Rooms
	}
	if q.StoreMiB > 0 {
		out.Store = int64(q.StoreMiB) << 20
	}
	return out
}
