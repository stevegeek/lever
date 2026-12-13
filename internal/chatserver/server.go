// Package chatserver is Lever's chat server: the store of every room's
// messages, read marks and delivery states, behind a small HTTP/1.1 JSON
// protocol (proto.go). The broker is its only client, through package
// chatclient.
//
// The server is a store. It decides one thing only: which instance may
// touch which room. A room belongs to the instance whose UUID starts its
// id, and only that instance may post to it, read it or mark it. A
// message's id and sender must carry the caller's UUID too. Who may post or
// read inside an instance is the broker's rule (package rooms), never the
// server's.
//
// Who the caller is comes from the transport only, never from a request.
// Local mode (auth_unix.go) serves one instance on a Unix socket, 0600 in a
// private directory no agent mount holds, and checks each connection's
// peer user (which proves the same host user, not the broker). Central mode (stage 4 package 13) adds a TLS transport with pinned
// cards; the handlers here do not change for it.
//
// Every request is authenticated before any route runs: a connection the
// transport did not prove answers 401 on every path, hello included.
package chatserver

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/hostledger"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
)

// Config is how one server runs.
type Config struct {
	// StateDir holds the server's lock and its store (StateDir/store). It
	// is made 0700 when missing, and must be a directory only this user can
	// write.
	StateDir string
	// Socket is the Unix socket of local mode.
	Socket string
	// Listen is the TCP address of central mode (package 13; refused here).
	Listen string
	// Local is the one instance a local server serves.
	Local string
	// Server is the server's own identity: its card in hello, and its TLS
	// certificate in central mode. A local server may have none.
	Server *identity.Identity
	// Pins are the instances a central server serves (package 13).
	Pins []identity.Pin
}

// Caller is who a connection was proved to be: the pinned pair of UUID and
// key in central mode, the UUID alone in local mode. In local mode the
// socket's peer check proves only "the same host user", not "the broker";
// the barrier is that no agent mount holds the socket's path. There is no
// key there to check a signature with, so read marks and delivery states
// are unauthenticated, and the broker verifies every message it reads back
// (stage 4 package 4).
type Caller struct {
	Instance string
	Key      ed25519.PublicKey
}

// transport is how callers reach a server and how it learns who they are.
// Its listener's Accept answers only connections it has proved, and Caller
// names the instance of one it answered. Package 13 adds the TLS transport
// beside the Unix one. Accept runs in http.Server's one accept loop, so a
// transport whose proof takes time (a TLS handshake, up to 10 s) must prove
// connections in parallel and hand the proved ones to Accept from a queue;
// one slow client must not hold up the rest.
type transport interface {
	Listener() net.Listener
	Caller(c net.Conn) (Caller, bool)
	Close() error
}

// Server is a bound chat server; Serve runs it.
type Server struct {
	cfg   Config
	t     transport
	store *msgstore.Store
	card  json.RawMessage

	unlock func()
	once   sync.Once
}

const (
	lockFile = "serve.lock"
	storeDir = "store"
)

// Timeouts and bounds of the HTTP server.
const (
	readHeaderTimeout = 10 * time.Second
	readTimeout       = 30 * time.Second
	writeTimeout      = 30 * time.Second
	idleTimeout       = 2 * time.Minute
	maxHeaderBytes    = 16 << 10
	shutdownTimeout   = 5 * time.Second
)

// Serve binds a server for cfg and runs it until ctx ends.
func Serve(ctx context.Context, cfg Config) error {
	s, err := Listen(cfg)
	if err != nil {
		return err
	}
	return s.Serve(ctx)
}

// Listen checks cfg, takes the state directory's lock, opens the store and
// binds the transport. Once it returns, clients can connect. The caller
// must run Serve, which releases everything when it returns, or Close.
func Listen(cfg Config) (*Server, error) {
	switch {
	case cfg.Listen != "":
		return nil, errors.New("chatserver: central mode is not built yet")
	case cfg.Socket == "" || cfg.Local == "":
		return nil, errors.New("chatserver: local mode needs a socket and an instance")
	case !ids.ValidInstance(cfg.Local):
		return nil, fmt.Errorf("chatserver: %q is not an instance id", cfg.Local)
	case len(cfg.Pins) != 0:
		return nil, errors.New("chatserver: a local server takes no pins")
	case cfg.StateDir == "" || !filepath.IsAbs(cfg.StateDir):
		return nil, errors.New("chatserver: the state directory must be an absolute path")
	}
	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		return nil, fmt.Errorf("chatserver: %w", err)
	}
	if err := hostledger.CheckDir(cfg.StateDir, "chat server"); err != nil {
		return nil, err
	}
	unlock, err := hostledger.TryLockFile(filepath.Join(cfg.StateDir, lockFile))
	if errors.Is(err, hostledger.ErrLocked) {
		return nil, fmt.Errorf("chatserver: another chat server runs on %s", cfg.StateDir)
	}
	if err != nil {
		return nil, fmt.Errorf("chatserver: lock: %w", err)
	}
	s := &Server{cfg: cfg, unlock: unlock}
	if cfg.Server != nil {
		s.card = json.RawMessage(cfg.Server.Card(identity.KindServer, "chat server", "").Marshal())
	}
	if s.store, err = msgstore.Open(filepath.Join(cfg.StateDir, storeDir)); err != nil {
		unlock()
		return nil, err
	}
	if s.t, err = listenUnix(cfg.Socket, cfg.Local); err != nil {
		unlock()
		return nil, err
	}
	return s, nil
}

// Serve answers requests until ctx ends, then shuts down and releases the
// socket and the lock.
func (s *Server) Serve(ctx context.Context) error {
	defer s.Close()
	hs := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(slog.Default().Handler(), slog.LevelWarn),
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			if who, ok := s.t.Caller(c); ok {
				return context.WithValue(ctx, callerKey{}, who)
			}
			return ctx
		},
	}
	errc := make(chan error, 1)
	go func() { errc <- hs.Serve(s.t.Listener()) }()
	select {
	case err := <-errc:
		return fmt.Errorf("chatserver: %w", err)
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := hs.Shutdown(sctx); err != nil {
		_ = hs.Close()
	}
	<-errc // the accept loop has ended
	return nil
}

// Close releases the transport and the lock. Serve calls it; a caller of
// Listen that never serves calls it itself.
func (s *Server) Close() error {
	var err error
	s.once.Do(func() {
		err = s.t.Close()
		s.unlock()
	})
	return err
}

type callerKey struct{}

// callerOf is the request's proved caller.
func callerOf(r *http.Request) (Caller, bool) {
	c, ok := r.Context().Value(callerKey{}).(Caller)
	return c, ok && ids.ValidInstance(c.Instance)
}

// Handler is the server's routes behind the authentication check.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/hello", s.hello)
	mux.HandleFunc("POST /v1/rooms/{room}/messages", s.post)
	mux.HandleFunc("GET /v1/rooms/{room}/messages", s.history)
	mux.HandleFunc("POST /v1/rooms/{room}/marks", s.mark)
	mux.HandleFunc("POST /v1/summary", s.summary)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		refuse(w, http.StatusNotFound, WordNotFound, "")
	})
	return authenticate(mux)
}

// authenticate answers 401, and closes the connection, for a request whose
// connection proved no instance. It runs before any route, so no route
// answers an unproved caller. (net/http itself answers "OPTIONS *" and
// malformed requests without a handler; neither carries any data. On the
// Unix transport an unproved connection is closed at Accept anyway.)
//
// It also refuses a query on every route but history, which parses its
// own.
func authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := callerOf(r); !ok {
			w.Header().Set("Connection", "close")
			refuse(w, http.StatusUnauthorized, WordUnauthenticated, "")
			return
		}
		if r.URL.RawQuery != "" && !(r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/messages")) {
			refuse(w, http.StatusBadRequest, WordBadRequest, "this route takes no query")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) hello(w http.ResponseWriter, r *http.Request) {
	who, _ := callerOf(r)
	if !noBody(w, r) {
		return
	}
	writeJSON(w, Hello{Protocol: Protocol, Caller: who.Instance, Card: s.card})
}

// noBody refuses a GET that carries a body.
func noBody(w http.ResponseWriter, r *http.Request) bool {
	if r.ContentLength != 0 {
		refuse(w, http.StatusBadRequest, WordBadRequest, "a GET takes no body")
		return false
	}
	return true
}

// decode reads a request body strictly into v: JSON content, at most
// MaxBody bytes, one value, no unknown field, no repeated key and no key
// that differs from its field's name (CheckKeys). It answers the refusal
// itself and reports whether v was filled.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		refuse(w, http.StatusBadRequest, WordBadRequest, "the body must be application/json")
		return false
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBody))
	if err == nil {
		err = CheckKeys(raw, v)
	}
	if err == nil {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		err = dec.Decode(v)
		if err == nil {
			if _, terr := dec.Token(); !errors.Is(terr, io.EOF) {
				err = errors.New("data after the body")
			}
		}
	}
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			refuse(w, http.StatusRequestEntityTooLarge, WordTooLarge, fmt.Sprintf("the body is over %d bytes", MaxBody))
			return false
		}
		refuse(w, http.StatusBadRequest, WordBadRequest, "the body is not one valid request")
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, v any) {
	writeStatus(w, http.StatusOK, v)
}

func writeStatus(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func refuse(w http.ResponseWriter, code int, word, detail string) {
	writeStatus(w, code, ErrorAnswer{Error: word, Detail: detail})
}

// storeErr answers an error of the store: a refused value is 400 with its
// reason; anything else is 500 with no detail (it may name a path), and is
// logged.
func storeErr(w http.ResponseWriter, what string, err error) {
	switch {
	case errors.Is(err, msgstore.ErrInvalid):
		refuse(w, http.StatusBadRequest, WordBadRequest, err.Error())
	case errors.Is(err, msgstore.ErrConflict):
		refuse(w, http.StatusConflict, WordConflict, "the room holds another message with this id")
	case errors.Is(err, msgstore.ErrState):
		refuse(w, http.StatusConflict, WordFinal, err.Error())
	default:
		slog.Error("chat server: store", "what", what, "err", err)
		refuse(w, http.StatusInternalServerError, WordStore, "")
	}
}
