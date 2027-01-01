package broker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/stevegeek/lever/v2/internal/chatserver"
	"github.com/stevegeek/lever/v2/internal/rooms"
)

// A hub's broker (config hub:, lever hub serve): no manager, no agents, no
// jail. A hub keeps the rooms made on its page as its own records
// (roomspage.go), with the instances it pins as members, on its own chat
// server (chat.serve) or another's. It serves the chat and rooms routes of
// the operator socket, nothing else. There is no jail or admin listener,
// no /llm proxy, no usage meter, no capability or tool route, no
// supervisor and no agent, queue, healer or host-watch loop: NewHub gives
// it no identity, runtime, LLM, usage, queue or directive config; the
// records loops Start starts are its only background work.

// HubConfig is what a hub's broker is built from.
type HubConfig struct {
	// Chat must hold a central chat server, the instance identity and the
	// records: a hub without chat has nothing to serve.
	Chat ChatConfig
	// Rooms is the hub's rooms config: NoManager, its operators and their
	// handles, the server's id and the pins.
	Rooms rooms.Config
	// Files is the hub's remote.files, for its page (no workspace).
	Files FilesConfig
	// Log receives the audit decisions; nil: a discard logger.
	Log        *slog.Logger
	Version    string
	InstanceID string
}

// NewHub builds a hub's broker. It refuses a config with chat off or a
// rooms config that is not a hub's, so lever hub serve can exit non-zero.
func NewHub(c HubConfig) (*Broker, error) {
	if err := hubChatOn(c.Chat); err != nil {
		return nil, err
	}
	if !c.Rooms.NoManager || c.Rooms.Manager != "" {
		return nil, errors.New("broker: hub: the rooms config is not a hub's (it names a manager)")
	}
	b := New(Config{
		Chat:       c.Chat,
		Files:      c.Files,
		Dispatch:   DispatchConfig{Rooms: c.Rooms},
		Log:        c.Log,
		Version:    c.Version,
		InstanceID: c.InstanceID,
	})
	if b.rooms == nil {
		return nil, errors.New("broker: hub: the rooms could not be built (see the log)")
	}
	return b, nil
}

// hubChatOn says why chat is off for a hub, or nil. A chat server that is
// only unreachable now is not off: Ready answers that, and the routes retry.
func hubChatOn(c ChatConfig) error {
	switch {
	case c.Server == nil:
		return errors.New("broker: hub: chat is off (no chat server client); a hub serves nothing without it")
	case c.Identity == nil:
		return errors.New("broker: hub: chat is off (no instance identity); a hub serves nothing without it")
	case !c.Central:
		return errors.New("broker: hub: chat is not on a central chat server; a hub needs chat.server")
	}
	return nil
}

// isHub reports a hub's broker (NewHub).
func (b *Broker) isHub() bool { return b.roomsCfg.NoManager }

// HubRoutes are the only routes of a hub's operator socket: web chat and
// the page rooms. The rest of OperatorHandler (note, worker and agent verbs,
// terminal, live, info, health) needs an agent runtime.
var HubRoutes = []string{
	"GET " + PathOperatorChatRooms,
	"POST " + PathOperatorChatSend,
	"GET " + PathOperatorChatHistory,
	"POST " + PathOperatorChatRead,
	"GET " + PathOperatorChatEvents,
	"GET " + PathOperatorChatDropped,
	"POST " + PathOperatorChatFiles,
	"DELETE " + PathOperatorChatFiles,
	"GET " + PathOperatorChatFiles,
	"POST " + PathOperatorRoomsCreate,
	"POST " + PathOperatorRoomsAdd,
	"POST " + PathOperatorRoomsRemove,
	"POST " + PathOperatorRoomsDelete,
	"POST " + PathOperatorRoomsRename,
	"POST " + PathOperatorRoomsClear,
	"GET " + PathOperatorRoomsCands,
	"GET " + PathOperatorRoomsInstances,
}

// HubOperatorHandler serves a hub's operator socket: HubRoutes only, each
// with the handler OperatorHandler gives it. Anything else is 404.
func (b *Broker) HubOperatorHandler() http.Handler {
	handlers := map[string]http.HandlerFunc{
		"GET " + PathOperatorChatRooms:      b.handleOperatorChatRooms,
		"POST " + PathOperatorChatSend:      b.handleOperatorChatSend,
		"GET " + PathOperatorChatHistory:    b.handleOperatorChatHistory,
		"POST " + PathOperatorChatRead:      b.handleOperatorChatRead,
		"GET " + PathOperatorChatEvents:     b.handleOperatorChatEvents,
		"GET " + PathOperatorChatDropped:    b.handleOperatorChatDropped,
		"POST " + PathOperatorChatFiles:     b.handleOperatorChatUpload,
		"DELETE " + PathOperatorChatFiles:   b.handleOperatorChatUploadDrop,
		"GET " + PathOperatorChatFiles:      b.handleOperatorChatFile,
		"POST " + PathOperatorRoomsCreate:   b.handleOperatorRoomsCreate,
		"POST " + PathOperatorRoomsAdd:      b.handleOperatorRoomsAdd,
		"POST " + PathOperatorRoomsRemove:   b.handleOperatorRoomsRemove,
		"POST " + PathOperatorRoomsDelete:   b.handleOperatorRoomsDelete,
		"POST " + PathOperatorRoomsRename:   b.handleOperatorRoomsRename,
		"POST " + PathOperatorRoomsClear:    b.handleOperatorRoomsClear,
		"GET " + PathOperatorRoomsCands:     b.handleOperatorRoomsCandidates,
		"GET " + PathOperatorRoomsInstances: b.handleOperatorRoomsInstances,
	}
	mux := http.NewServeMux()
	for _, route := range HubRoutes {
		mux.HandleFunc(route, handlers[route])
	}
	return mux
}

// ServeHub runs a hub's broker on operatorLn, which must be a unix socket
// (its 0600 mode is the gate), until ctx is cancelled. It refuses a broker
// that NewHub did not build or whose chat is off. Nothing else runs here.
func (b *Broker) ServeHub(ctx context.Context, operatorLn net.Listener) error {
	if operatorLn == nil {
		return errors.New("broker: hub: no operator socket")
	}
	if _, ok := operatorLn.(*net.UnixListener); !ok {
		_ = operatorLn.Close()
		return fmt.Errorf("broker: hub: the operator listener must be a unix socket, got %T", operatorLn)
	}
	// Every route takes the login from the request, so whoever connects is
	// every operator: only the hub's own user may.
	operatorLn = ownUserListener{Listener: operatorLn, uid: os.Geteuid()}
	var err error
	switch {
	case !b.isHub() || b.managerSlug != "":
		err = errors.New("broker: hub: ServeHub serves only a hub's broker (NewHub)")
	case b.rooms == nil:
		err = errors.New("broker: hub: no rooms")
	case b.chat == nil || b.chatID == nil || !b.central:
		err = errors.New("broker: hub: chat is off; a hub serves nothing without it")
	}
	if err != nil {
		_ = operatorLn.Close()
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	b.bgMu.Lock()
	b.bgCtx = ctx
	b.bgMu.Unlock()
	b.Start()
	srv := &http.Server{
		Handler:           b.HubOperatorHandler(),
		ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 1 << 16,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(operatorLn) }()
	select {
	case err = <-errc:
	case <-ctx.Done():
		shutCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		_ = srv.Shutdown(shutCtx)
		stop()
		// Shutdown leaves the chat event streams open past its timeout.
		_ = srv.Close()
		err = <-errc
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// hubPeerUID reads a connection's peer user; a test plays another user.
var hubPeerUID = chatserver.PeerUID

// ownUserListener accepts only connections whose peer is the user uid, as
// the chat server's local listener does; any other is closed before a byte
// is read.
type ownUserListener struct {
	net.Listener
	uid int
}

func (l ownUserListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if l.ownUser(c) {
			return c, nil
		}
		_ = c.Close()
	}
}

// ownUser reports whether c's peer is the user l.uid.
func (l ownUserListener) ownUser(c net.Conn) bool {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return false
	}
	uid, err := hubPeerUID(uc)
	if err != nil || uid != l.uid {
		slog.Warn("hub: refused an operator socket connection from another user", "uid", uid, "err", err)
		return false
	}
	return true
}
