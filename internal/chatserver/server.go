// Package chatserver is Lever's chat server: the store of every room's
// messages, read marks and delivery states, behind a small HTTP/1.1 JSON
// protocol (proto.go). The broker is its only client, through package
// chatclient.
//
// The server is a store. It decides one thing only: which instance may
// touch which room. A room belongs to the instance whose UUID starts its
// id, and is reached through its owner-signed record (roomrec.go). The
// owner and the members with an open span post and mark, a past member
// reads inside its span. A message's id and sender must carry the caller's UUID too. Who may
// post or read inside an instance is the broker's rule, never the server's.
//
// Who the caller is comes from the transport only, never from a request.
// The server (New) runs as a child process (child.go): it takes its
// listeners and its key from its caller and binds, locks and reads no key
// file itself. It runs mutual TLS 1.3 with pinned keys on the Unix socket
// (auth_unix.go), where the supervising instance's key is the only one
// accepted after a peer-user check, and on a hub's TCP listener (central
// mode, auth_tls.go), where that key is refused and each served instance
// has a store of its own and a quota (quota.go). The handlers are the same
// in both modes.
//
// Every request is authenticated before any route runs: a connection the
// transport did not prove answers 401 on every path, hello included.
package chatserver

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/stevegeek/lever/v2/internal/fsutil"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/msgstore"
)

// Config is how one server runs.
type Config struct {
	// Local is the supervising instance: the one instance a local server
	// serves, and the hub's own on a hub.
	Local string
	// Server is the server's own identity: its card in hello, and its TLS
	// certificate.
	Server *identity.Identity
	// Pins are the instances a central server serves.
	Pins []identity.Pin
	// Quotas is each pinned instance's quota, by its UUID; DefaultQuota
	// for one not named.
	Quotas map[string]Quota
	// Name and Description are the text of the server's card.
	Name, Description string
	// SupervisorKey is the public key of the supervising instance: the pin
	// the server verifies its records and posts with, the one key its Unix
	// listener accepts, and the hub's key on a hub.
	SupervisorKey ed25519.PublicKey
	// SupervisorPID is the supervising process's id (the child's parent,
	// RunChild), whose handshakes on the Unix listener have slots kept for
	// them; 0 keeps none.
	SupervisorPID int
	// Store is the server's store directory: "" is the working directory,
	// which its parent set. A local server's store is the
	// directory itself; a central server keeps one directory per served
	// instance in it, the supervising instance's included.
	Store string
	// Sandbox is what the server says of its process's sandbox in GET
	// /v1/status (RunChild sets it); "" for a server outside a child.
	Sandbox string
}

// quotaOf is instance's quota in cfg.
func (cfg Config) quotaOf(instance string) Quota {
	if q, ok := cfg.Quotas[instance]; ok {
		return q
	}
	return DefaultQuota
}

// Caller is who a connection was proved to be: the pinned pair of UUID and
// key.
type Caller struct {
	Instance string
	Key      ed25519.PublicKey
	// Unix: the connection came over the Unix listener.
	Unix bool
}

// transport is how callers reach a server and how it learns who they are.
// Its listener's Accept answers only connections it has proved, and Caller
// names the instance of one it answered. There are two: Unix (auth_unix.go)
// and TLS (auth_tls.go). Accept runs in http.Server's one accept loop, so a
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
	cfg Config
	t   transport
	// local is a central server's Unix transport, beside t (TCP). A local
	// server has its Unix transport in t and none here.
	local     transport
	root      string // the directory the instances' stores are in
	tenantsMu sync.RWMutex
	tenants   map[string]*tenant // by instance UUID
	// stores are the opened stores by instance UUID, one per directory
	// (a second would keep its own room state over the same directory).
	stores map[string]*msgstore.Store
	reg    *Registry // central mode: who is served
	// cache is every store's parsed rooms on a central server.
	cache *msgstore.Cache
	card  json.RawMessage
	now   func() time.Time
	// started is when the server was made (StatesAnswer.Up).
	started time.Time
	// refused is the keys TLS handshakes refused; equalRev the records
	// refused for an equal rev with other content (GET /v1/status).
	refused  *refusedKeys
	equalRev atomic.Uint64

	once sync.Once
}

// Timeouts and bounds of the HTTP server.
const (
	readHeaderTimeout = 10 * time.Second
	readTimeout       = 30 * time.Second
	writeTimeout      = 30 * time.Second
	idleTimeout       = 2 * time.Minute
	maxHeaderBytes    = 16 << 10
	shutdownTimeout   = 5 * time.Second
)

// Listeners are a server's bound listeners. Its caller made them:
// the child takes them from the descriptors its parent passed (RunChild).
// The server never binds, locks or unlinks one.
type Listeners struct {
	// Unix is the local socket's listener. Only the supervising instance's
	// key completes a handshake on it.
	Unix net.Listener
	// TCP is a hub's central listener (chat.serve), for the served list
	// only; nil for a local server.
	TCP net.Listener
}

// New is a server on ls. It serves mutual TLS 1.3
// with cfg.Server's key on every listener: on Unix (after the peer-user
// check) to cfg.Local with cfg.SupervisorKey and nobody else, and on TCP
// (central mode, ls.TCP set) to cfg.Pins and nobody else, so the
// supervising key is refused on TCP and a pinned instance's key on Unix.
// It opens its store under cfg.Store, binds nothing, takes no lock and
// reads no key file. Serve runs it; Close (or the end of Serve) closes the
// listeners it was given.
func New(cfg Config, ls Listeners) (*Server, error) {
	central := ls.TCP != nil
	if ls.Unix == nil {
		return nil, errors.New("chatserver: a server needs its Unix listener")
	}
	if err := cfg.checkKeyed(central); err != nil {
		return nil, err
	}
	root := cfg.Store
	if root == "" {
		root = "."
	}
	name := cfg.Name
	if name == "" {
		name = "chat server"
	}
	s := &Server{cfg: cfg, started: time.Now(), tenants: map[string]*tenant{}, stores: map[string]*msgstore.Store{}, now: time.Now,
		refused: &refusedKeys{}, root: root,
		card: json.RawMessage(cfg.Server.Card(identity.KindServer, name, cfg.Description).Marshal())}
	sup := identity.Pin{ID: cfg.Local, Key: cfg.SupervisorKey}
	if !central {
		st, err := msgstore.Open(root)
		if err != nil {
			return nil, err
		}
		t := &tenant{instance: cfg.Local, store: st}
		if err := s.openRecords(t, root); err != nil {
			return nil, err
		}
		s.tenants[cfg.Local] = t
		u, err := newUnixTLS(ls.Unix, cfg.Server, sup, cfg.SupervisorPID, s.refused.add)
		if err != nil {
			return nil, err
		}
		s.t = u
		return s, nil
	}
	s.cache = msgstore.NewCache(hubCache)
	// The served list is the whole of who is served.
	reg := newRegistry(cfg.Pins)
	s.reg = reg
	for _, p := range reg.Pins() {
		if err := s.addTenant(p); err != nil {
			return nil, err
		}
	}
	// The hub's own store, bound to its key like any other; the hub is not
	// charged a quota on its own server, as a local instance is not.
	dir := filepath.Join(root, cfg.Local)
	if err := bindStore(dir, sup); err != nil {
		return nil, err
	}
	st, err := msgstore.Open(dir)
	if err != nil {
		return nil, err
	}
	st.ShareCache(s.cache)
	t := &tenant{instance: cfg.Local, store: st}
	if err := s.openRecords(t, dir); err != nil {
		return nil, err
	}
	s.stores[cfg.Local], s.tenants[cfg.Local] = st, t
	conf, err := serverTLSConfig(cfg.Server, reg, s.refused.add)
	if err != nil {
		return nil, err
	}
	u, err := newUnixTLS(ls.Unix, cfg.Server, sup, cfg.SupervisorPID, s.refused.add)
	if err != nil {
		return nil, err
	}
	s.local = u
	s.t = newTLSTransport(ls.TCP, conf, reg, func(inst string) int { return cfg.quotaOf(inst).Conns }, false)
	return s, nil
}

// addTenant opens the store of a served instance, bound to its key, and
// serves it.
func (s *Server) addTenant(p identity.Pin) error {
	dir := filepath.Join(s.root, p.ID)
	if err := bindStore(dir, p); err != nil {
		return err
	}
	s.tenantsMu.Lock()
	st := s.stores[p.ID]
	s.tenantsMu.Unlock()
	if st == nil {
		var err error
		if st, err = msgstore.Open(dir); err != nil {
			return err
		}
		st.ShareCache(s.cache)
	}
	q := s.cfg.quotaOf(p.ID)
	t := &tenant{instance: p.ID, store: st, quota: &q}
	if err := s.openRecords(t, dir); err != nil {
		return err
	}
	s.tenantsMu.Lock()
	s.stores[p.ID] = st
	s.tenants[p.ID] = t
	s.tenantsMu.Unlock()
	return nil
}

// openRecords reads the records, guest bytes and files of t's store in dir,
// removes the tombstones past their keep time, and drops the rows of every
// tombstone and the rows before each live record's cut (a write that
// stopped between the record and the rows).
func (s *Server) openRecords(t *tenant, dir string) error {
	recs, err := openRecords(dir, t.instance, t.store.Top)
	if err != nil {
		return err
	}
	now := s.now()
	recs.prune(now)
	for id, e := range recs.rooms {
		switch {
		case e.deleted:
			if err := t.store.DeleteRoom(id); err != nil {
				return err
			}
		case !e.cut.IsZero():
			if _, err := t.store.DeleteBefore(id, e.cut); err != nil {
				return err
			}
		}
	}
	if t.guests, err = openGuests(dir, t.instance, t.store, recs, now); err != nil {
		return err
	}
	if t.files, err = openFiles(dir); err != nil {
		return err
	}
	t.recs = recs
	return nil
}

// bindStore ties an instance's store to its pinned key: the store's
// directory holds a file naming the key (dir + ".key"), written before the
// store is first made. A card that claims the UUID with another key (a new
// pin after an unpin) cannot read the old key's history: the server
// refuses to start until the operator moves that store away.
func bindStore(dir string, p identity.Pin) error {
	keyFile := dir + ".key"
	want := base64.StdEncoding.EncodeToString(p.Key) + "\n"
	got, err := os.ReadFile(keyFile)
	switch {
	case err == nil:
		if string(got) != want {
			return fmt.Errorf("chatserver: the store of %s belongs to another key than the pinned card's (fingerprint %s); "+
				"move %s and %s away to start that instance afresh", p.ID, p.Fingerprint(), dir, keyFile)
		}
		return nil
	case !errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("chatserver: %w", err)
	}
	if _, err := os.Lstat(dir); err == nil {
		return fmt.Errorf("chatserver: the store of %s names no key (%s is missing); move %s away", p.ID, keyFile, dir)
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return fmt.Errorf("chatserver: %w", err)
	}
	if err := fsutil.WriteFileAtomic(keyFile, []byte(want), 0o600); err != nil {
		return fmt.Errorf("chatserver: %w", err)
	}
	return nil
}

// hubCache bounds the parsed rooms a central server keeps in memory, those
// of every instance together and those being read included.
const hubCache = 32 << 20

// checkKeyed refuses a config New cannot serve. Every key is kept apart:
// the server's own, the supervising instance's and each served one differ,
// by id and by key.
func (cfg Config) checkKeyed(central bool) error {
	switch {
	case identity.CheckText("name", cfg.Name, identity.MaxName) != nil ||
		identity.CheckText("description", cfg.Description, identity.MaxDescription) != nil:
		return errors.New("chatserver: the card's name or description holds a control or hidden character, or is too long")
	case cfg.Server == nil:
		return errors.New("chatserver: a server needs its own key")
	case !ids.ValidInstance(cfg.Local):
		return errors.New("chatserver: a server needs the supervising instance's id")
	case len(cfg.SupervisorKey) != ed25519.PublicKeySize || identity.LowOrderKey(cfg.SupervisorKey):
		return errors.New("chatserver: the supervising key is not an Ed25519 public key")
	case !central && (len(cfg.Pins) != 0 || len(cfg.Quotas) != 0):
		return errors.New("chatserver: a local server takes no pins and no quotas")
	case len(cfg.Pins) > MaxInstances:
		return fmt.Errorf("chatserver: a server serves at most %d instances", MaxInstances)
	}
	sup := identity.Pin{ID: cfg.Local, Key: cfg.SupervisorKey}
	if err := cfg.Server.CheckNotSelf(sup); err != nil {
		return fmt.Errorf("chatserver: the supervising instance: %w", err)
	}
	if !central {
		return nil
	}
	if err := identity.CheckPins(append([]identity.Pin{sup}, cfg.Pins...)); err != nil {
		return fmt.Errorf("chatserver: the served list and the supervising instance: %w", err)
	}
	pinned := map[string]bool{}
	for _, p := range cfg.Pins {
		if err := cfg.Server.CheckNotSelf(p); err != nil {
			return fmt.Errorf("chatserver: %w", err)
		}
		pinned[p.ID] = true
	}
	for inst, q := range cfg.Quotas {
		if !pinned[inst] {
			return fmt.Errorf("chatserver: a quota for %s, which is not served", inst)
		}
		if err := q.Check(); err != nil {
			return err
		}
	}
	return nil
}

// Addr is the address a central server listens on (for a test that binds
// port 0); nil for a local server.
func (s *Server) Addr() net.Addr {
	if t, ok := s.t.(*tlsTransport); ok && !t.unix {
		return t.Addr()
	}
	return nil
}

// Serve answers requests until ctx ends, then shuts down and closes the
// listeners.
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
			if s.local != nil {
				if who, ok := s.local.Caller(c); ok {
					return context.WithValue(ctx, callerKey{}, who)
				}
			}
			return ctx
		},
	}
	sctx, stopSweep := context.WithCancel(ctx)
	swept := make(chan struct{})
	go func() { defer close(swept); s.sweepLoop(sctx) }()
	defer func() { stopSweep(); <-swept }()
	errc := make(chan error, 2)
	go func() { errc <- hs.Serve(s.t.Listener()) }()
	if s.local != nil {
		go func() { errc <- hs.Serve(s.local.Listener()) }()
	}
	select {
	case err := <-errc:
		return fmt.Errorf("chatserver: %w", err)
	case <-ctx.Done():
	}
	dctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := hs.Shutdown(dctx); err != nil {
		_ = hs.Close()
	}
	<-errc // the accept loops have ended
	if s.local != nil {
		<-errc
	}
	return nil
}

// Close releases the transports. Serve calls it; a caller of New that
// never serves calls it itself.
func (s *Server) Close() error {
	var err error
	s.once.Do(func() {
		err = s.t.Close()
		if s.local != nil {
			if lerr := s.local.Close(); err == nil {
				err = lerr
			}
		}
		s.tenantsMu.RLock()
		for _, t := range s.tenants {
			if t.guests != nil {
				t.write.Lock()
				t.guests.close(s.now())
				t.write.Unlock()
			}
		}
		s.tenantsMu.RUnlock()
	})
	return err
}

type callerKey struct{}

// callerOf is the request's proved caller.
func callerOf(r *http.Request) (Caller, bool) {
	c, ok := r.Context().Value(callerKey{}).(Caller)
	return c, ok && ids.ValidInstance(c.Instance)
}

// tenantOf is the proved caller and its store, or answers 401. A caller
// the transport proved always has one; the check keeps a route from ever
// reaching another instance's store.
func (s *Server) tenantOf(w http.ResponseWriter, r *http.Request) (Caller, *tenant, bool) {
	who, ok := callerOf(r)
	s.tenantsMu.RLock()
	t := s.tenants[who.Instance]
	s.tenantsMu.RUnlock()
	if !ok || t == nil {
		refuse(w, http.StatusUnauthorized, WordUnauthenticated, "")
		return Caller{}, nil, false
	}
	t.presence.heard(s.now())
	return who, t, true
}

// Handler is the server's routes behind the authentication check.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	notFound := func(w http.ResponseWriter, _ *http.Request) {
		refuse(w, http.StatusNotFound, WordNotFound, "")
	}
	mux.HandleFunc("GET /v1/hello", s.hello)
	mux.HandleFunc("POST /v1/rooms/{room}/messages", s.post)
	mux.HandleFunc("GET /v1/rooms/{room}/messages", s.history)
	mux.HandleFunc("POST /v1/rooms/{room}/marks", s.mark)
	mux.HandleFunc("PUT /v1/rooms/{room}/files/{sha256}", s.putFile)
	mux.HandleFunc("GET /v1/rooms/{room}/files/{sha256}", s.getFile)
	mux.HandleFunc("POST /v1/summary", s.summary)
	mux.HandleFunc("POST /v1/states", s.states)
	mux.HandleFunc("POST /v1/offers", s.offers)
	mux.HandleFunc("GET /v1/rooms", s.listRooms)
	mux.HandleFunc("GET /v1/rooms/{room}", s.getRecord)
	mux.HandleFunc("PUT /v1/rooms/{room}", s.putRecord)
	mux.HandleFunc("GET /v1/status", s.status)
	mux.HandleFunc("/", notFound)
	return protocol(authenticate(mux))
}

// protocol refuses, with 426, a call that does not carry this protocol's
// version in ProtocolHeader: a caller of another version, or of protocol
// 1, which sent none. It runs before everything, hello included, and says
// the same words on both sides.
func protocol(next http.Handler) http.Handler {
	want := strconv.Itoa(Protocol)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		vs := r.Header.Values(ProtocolHeader)
		if len(vs) == 1 && vs[0] == want {
			next.ServeHTTP(w, r)
			return
		}
		caller := 1
		if len(vs) == 1 {
			n, err := strconv.Atoi(vs[0])
			if err != nil || n < 0 {
				n = 0
			}
			caller = n
		} else if len(vs) > 1 {
			caller = 0
		}
		w.Header().Set("Connection", "close")
		refuse(w, http.StatusUpgradeRequired, WordProtocol, VersionText(Protocol, caller))
	})
}

// status answers GET /v1/status: the refused keys, the equal-rev count and
// the instances with messages waiting,
// for the supervising instance on the Unix listener only. Any other caller
// is answered as if the route did not exist.
func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	who, _, ok := s.tenantOf(w, r)
	if !ok || !noBody(w, r) {
		return
	}
	if !who.Unix || s.cfg.Local == "" || who.Instance != s.cfg.Local {
		refuse(w, http.StatusNotFound, WordNotFound, "")
		return
	}
	writeJSON(w, Status{Refused: s.refused.list(), EqualRev: s.equalRev.Load(), Sandbox: s.cfg.Sandbox, Waiting: s.waiting()})
}

// refusedKeys is the last MaxRefusedKeys keys no pin lists, with counts.
type refusedKeys struct {
	mu   sync.Mutex
	keys []RefusedKey // newest first
	now  func() time.Time
}

// add counts one refused handshake of key.
func (k *refusedKeys) add(key ed25519.PublicKey) {
	if k == nil || len(key) == 0 {
		return
	}
	sum := sha256.Sum256(key)
	fp := hex.EncodeToString(sum[:])
	now := time.Now()
	if k.now != nil {
		now = k.now()
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	rk := RefusedKey{Key: fp}
	for i, x := range k.keys {
		if x.Key == fp {
			rk = x
			k.keys = append(k.keys[:i], k.keys[i+1:]...)
			break
		}
	}
	rk.Count++
	rk.Last = now.UTC()
	k.keys = append([]RefusedKey{rk}, k.keys...)
	if len(k.keys) > MaxRefusedKeys {
		k.keys = k.keys[:MaxRefusedKeys]
	}
}

func (k *refusedKeys) list() []RefusedKey {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]RefusedKey{}, k.keys...)
}

// authenticate answers 401, and closes the connection, for a request whose
// connection proved no instance. It runs before any route, so no route
// answers an unproved caller. (net/http itself answers "OPTIONS *" and
// malformed requests without a handler; neither carries any data. On the
// Unix transport an unproved connection is closed at Accept anyway.)
//
// It also refuses a query on every route but history, a file and the room
// list, which parse their own.
func authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := callerOf(r); !ok {
			w.Header().Set("Connection", "close")
			refuse(w, http.StatusUnauthorized, WordUnauthenticated, "")
			return
		}
		if r.URL.RawQuery != "" && !(r.Method == http.MethodGet && (strings.HasSuffix(r.URL.Path, "/messages") || strings.Contains(r.URL.Path, "/files/") || r.URL.Path == "/v1/rooms")) {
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
	// Every broker says hello each 30 s, one with no shared room too.
	if t := s.tenant(who.Instance); t != nil {
		t.presence.heard(s.now())
	}
	h := Hello{Protocol: Protocol, Caller: who.Instance, Card: s.card}
	if s.reg != nil {
		h.State = StateApproved
	}
	writeJSON(w, h)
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
	_, ok := decodeN(w, r, v)
	return ok
}

// decodeN is decode that also answers the body's size.
func decodeN(w http.ResponseWriter, r *http.Request, v any) (int, bool) {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		refuse(w, http.StatusBadRequest, WordBadRequest, "the body must be application/json")
		return 0, false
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
			return 0, false
		}
		refuse(w, http.StatusBadRequest, WordBadRequest, "the body is not one valid request")
		return 0, false
	}
	return len(raw), true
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
