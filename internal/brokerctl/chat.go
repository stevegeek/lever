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

// CheckChatState refuses a state directory whose chat state this version
// does not read (design 5.3), with one line that says what to do: chat
// state an earlier 2.0 pre-release left (chat/store with no chat/format,
// or rooms/ at any time: this version keeps rooms made on the page as
// records and never makes a room book), with the count of queued room
// posts the first start will drop, or a format file of another format.
// lever up, apply, reload and hub serve call it before anything starts;
// the broker calls it again before it writes the format file. A state
// directory inside the tree has no chat state; a hub on another's server
// keeps no chat/, and keeps the rooms made on its page as records there
// (W9), so its rooms/ is an earlier pre-release's too.
func CheckChatState(app *config.App, st state.State) error {
	if !app.IsHub() && StateInsideTree(app, st) {
		return nil
	}
	hubNoChat := app.IsHub() && !app.ServesChat()
	cs := st.ReadChatState(true)
	moveTo := "for example to chat.old and rooms.old"
	if app.IsHub() {
		moveTo = "out of the state directory, which holds nothing else on a hub"
	}
	switch cs.Kind {
	case state.ChatStateEarlier:
		if k := st.ReadChatState(false).Kind; hubNoChat || k == state.ChatStateCurrent || k == state.ChatStateNew {
			// The store is this version's, or there is none (N7 of gate C):
			// only the room book is not. With no store, earlier queued
			// messages are dropped too.
			dropped := ""
			if k == state.ChatStateNew && !hubNoChat {
				if q, err := broker.ReadQueue(st.MessageQueue()); err == nil && q.Earlier() > 0 {
					dropped = fmt.Sprintf("; %d queued chat messages will be dropped", q.Earlier())
				}
			}
			return fmt.Errorf("%s holds rooms/, the room book of an earlier 2.0 pre-release, which this version does not read "+
				"(rooms made on the page are room records now)%s: move it away (%s) and run again", state.DirName, dropped, roomsMoveTo(app))
		}
		q, err := broker.ReadQueue(st.MessageQueue())
		if err != nil {
			return fmt.Errorf("%s holds chat state of an earlier 2.0 pre-release (chat/store, rooms/), which this version does not read, "+
				"and its message queue cannot be read (%v): move chat and rooms away (%s) and run again", state.DirName, err, moveTo)
		}
		return fmt.Errorf("%s holds chat state of an earlier 2.0 pre-release (chat/store, rooms/), which this version does not read; "+
			"%d queued chat messages will be dropped: move both away (%s) and run again", state.DirName, q.Earlier(), moveTo)
	case state.ChatStateOther:
		if cs.Err != nil {
			what := "a file of yours with mode 0600"
			if cs.Path != "chat/format" {
				what = "a directory of yours with mode 0700"
			}
			return fmt.Errorf("%s/%s cannot be read (%v): check that it is %s and run again", state.DirName, strings.TrimSuffix(cs.Path, "/"), cs.Err, what)
		}
		return fmt.Errorf("%s/chat/format says format %q and this version reads format %s only: run the lever version that wrote it, "+
			"or move chat and rooms away (%s) and run again", state.DirName, cs.Format, state.ChatFormatVersion, moveTo)
	}
	return nil
}

// roomsMoveTo is where CheckChatState says to move rooms/ alone.
func roomsMoveTo(app *config.App) string {
	if app.IsHub() {
		return "out of the state directory, which holds nothing else on a hub"
	}
	return "for example to rooms.old"
}

// markChatFormat checks the chat state and writes the format file, before
// the room book or the chat store is made: from here on chat/store and
// rooms/ are this version's. Nothing is written for a state directory
// inside the tree (it has no chat) or for a hub on another's server (it
// keeps no chat/).
func markChatFormat(app *config.App, st state.State) error {
	if err := CheckChatState(app, st); err != nil {
		return err
	}
	if (!app.IsHub() && StateInsideTree(app, st)) || (app.IsHub() && !app.ServesChat()) {
		return nil
	}
	return st.WriteChatFormat()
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

// chat.instances[] on an instance with agents pins an instance by
// fingerprint, and optionally by card; chat.serve.instances[] always by
// card. A fingerprint commits to one key, so a pin with no card is
// resolved by the broker without one (broker/pins.go): only from the
// instance's own entry in a record or from pins.json, only on a full
// match, stored in pins.json; until then that instance is unpinned. Trust
// comes from the pin, never from the record.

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
		// Every room of this instance is a record it owns on the central
		// server (its standing rooms, the rooms made on its page), and the
		// rooms of the instances it pins are read from their records.
		records, err := chatRecords(st, client)
		if err != nil {
			held.Unlock()
			return off(err.Error())
		}
		instancePins(app, records)
		cfg := broker.ChatConfig{Server: client, Identity: id, Ready: remote.Ready, Why: remote.Why, ContactSession: env.ContactSession,
			Central: true, OperatorSeenPath: OperatorSeenPath(st), Records: records}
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
	// chat/ and its format file before the store (design 5.3): the child
	// makes chat/store only after this.
	if err := markChatFormat(app, st); err != nil {
		return fail(err.Error())
	}
	child.format = func() error {
		if cs := st.ReadChatState(true); cs.Kind != state.ChatStateCurrent {
			return fmt.Errorf("%s does not hold chat format %s; the chat server is not started on it (lever up says why)", st.ChatDir(), state.ChatFormatVersion)
		}
		return nil
	}
	records, err := chatRecords(st, child.client)
	if err != nil {
		return fail(err.Error())
	}
	if app.ServesChat() {
		// A hub's rooms made on its page may hold the instances it serves.
		records.Pins, records.PinNames = servedPins(app)
	}
	// The first bind runs here, not in the supervisor's loop: an address
	// that cannot be bound (not this host's, in use) is a reason for no
	// chat, and lever hub serve exits with it, rather than a retry for ever.
	// It is tried again for a few seconds (chatBindWait): the child of a
	// broker that just stopped may still hold them.
	if err := child.bindFirst(ctx); err != nil {
		return fail(err.Error())
	}
	child.onUp = func() { recordChatServer(app, st, st.Log()) }
	cctx, cancel := context.WithCancel(ctx)
	go child.run(cctx)
	// An instance with agents keeps its standing rooms and the rooms made
	// on its page on records on its keyed local server (design 4.1 to 4.4);
	// a hub that serves chat keeps the rooms made on its page (it has no
	// standing rooms).
	cfg := broker.ChatConfig{Server: child.client, Identity: id, Ready: child.Ready, Why: child.Why, ContactSession: env.ContactSession,
		Records: records}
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
	return &broker.ChatRecords{Dir: st.ChatRecords(), Server: srv, Retired: retired, PinHistory: pins,
		SavePins: func(h identity.PinHistory) error { return identity.WritePins(dir, h) }}, nil
}

// instancePins fills the pins of chat.instances (an instance or a hub on a
// central server): each by its card's key when it has a card (verified
// against its fingerprint at load), else by its fingerprint (the broker
// resolves the key, broker/pins.go); the local name config gives it; and
// the joins.
func instancePins(app *config.App, records *broker.ChatRecords) {
	records.PinNames = map[string]string{}
	for _, p := range app.Chat.Instances {
		if pin, ok := p.Pin(); ok {
			records.Pins = append(records.Pins, pin)
		} else {
			if records.Fingerprints == nil {
				records.Fingerprints = map[string]string{}
			}
			records.Fingerprints[p.Instance] = p.Fingerprint
		}
		if p.Name != "" {
			records.PinNames[p.Instance] = p.Name
		}
	}
	records.Joins = ChatJoins(app)
}

// servedPins is the pins of chat.serve.instances and the local name config
// gives each.
func servedPins(app *config.App) ([]identity.Pin, map[string]string) {
	var pins []identity.Pin
	names := map[string]string{}
	for _, in := range app.Chat.Serve.Instances {
		if pin, ok := in.Pin(); ok {
			pins = append(pins, pin)
			if in.Name != "" {
				names[pin.ID] = in.Name
			}
		}
	}
	return pins, names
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
