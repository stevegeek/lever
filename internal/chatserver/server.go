// Package chatserver is Lever's chat server: the store of every room's
// messages, read marks and delivery states, behind a small HTTP/1.1 JSON
// protocol (proto.go). The broker is its only client, through package
// chatclient.
//
// The server is a store. It decides one thing only: which instance may
// touch which room. A room belongs to the instance whose UUID starts its
// id. Without records required, only that instance may post to it, read it
// or mark it. With records required (Config.RecordsRequired, roomrec.go),
// every room is reached through its owner-signed record, and the matrix of
// design 3.1 says which instance may do what: the owner and the members
// with an open span post and mark, a past member reads inside its span. A
// message's id and sender must carry the caller's UUID too. Who may post or
// read inside an instance is the broker's rule (package rooms), never the
// server's.
//
// Who the caller is comes from the transport only, never from a request.
// Local mode (auth_unix.go) serves one instance on a Unix socket, 0600 in a
// private directory no agent mount holds, and checks each connection's
// peer user (which proves the same host user, not the broker). Central
// mode (auth_tls.go) serves the pinned instances over TLS 1.3, each with a
// store of its own under the state directory and a quota (quota.go); the
// handlers are the same in both modes.
//
// A keyed server (New) is the one the design runs as a child process
// (child.go): it takes its listeners and its key from its caller and binds,
// locks and reads no key file itself. It runs mutual TLS with pinned keys
// on the Unix socket too, where the supervising instance's key is the only
// one accepted, and on a hub's TCP listener, where it is refused. Listen
// is the compat constructor of the standalone server and the old local
// child, which binds and locks for itself.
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

	"github.com/stevegeek/lever/internal/fsutil"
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
	// Listen is the TCP address of central mode.
	Listen string
	// Local is the one instance a local server serves.
	Local string
	// Server is the server's own identity: its card in hello, and its TLS
	// certificate in central mode. A local server may have none.
	Server *identity.Identity
	// Pins are the instances a central server serves.
	Pins []identity.Pin
	// Requests lets an instance the server does not know connect and send a
	// request, which waits for the operator (Server.Approve). Off: only
	// pinned and approved instances connect, as before.
	Requests bool
	// AdminListen is the loopback address (ip:port) of the admin web page;
	// "" leaves it off (admin.go, adminweb.go).
	AdminListen string
	// Quotas is each pinned instance's quota, by its UUID; DefaultQuota
	// for one not named.
	Quotas map[string]Quota
	// Name and Description are the text of the server's card.
	Name, Description string
	// SharedStore bounds the bytes of the shared rooms' store (central
	// mode); 0 is DefaultSharedStore.
	SharedStore int64
	// RecordsRequired: no route reads, posts or marks a room that has no
	// record, every access follows the matrix of design 3.1, and the
	// routes of the shared book (POST /v1/connect, GET /v1/shared) answer
	// 404. Off, the routes of messages and marks work as before; the record
	// routes work either way.
	RecordsRequired bool
	// SupervisorKey is the public key of the local instance (local mode
	// only): the pin the server verifies its records and posts with. A
	// keyed server (New) requires it in both modes: it is the one key its
	// Unix listener accepts, and the hub's key on a hub.
	SupervisorKey ed25519.PublicKey
	// SupervisorPID is the supervising process's id (a keyed server: the
	// child's parent, RunChild), whose handshakes on the Unix listener
	// have slots kept for them; 0 keeps none.
	SupervisorPID int
	// Store is a keyed server's store directory (New): "" is the working
	// directory, which its parent set (design 3.3). A local server's store
	// is the directory itself; a central server keeps one directory per
	// served instance in it, the supervising instance's included. The
	// compat Listen keeps its store under StateDir and ignores Store.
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
// key in central mode, the UUID alone in local mode. In local mode the
// socket's peer check proves only "the same host user", not "the broker";
// the barrier is that no agent mount holds the socket's path. There is no
// key there to check a signature with, so read marks and delivery states
// are unauthenticated, and the broker verifies every message it reads back
// (stage 4 package 4).
type Caller struct {
	Instance string
	Key      ed25519.PublicKey
	// Pending: the key is not one the server serves; it may send a request
	// (POST /v1/connect) and nothing else. Instance is "".
	Pending bool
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
	// local is a keyed central server's Unix transport, beside t (TCP).
	// A keyed local server has its Unix transport in t and none here.
	local     transport
	keyed     bool   // made by New
	root      string // the directory the instances' stores are in
	tenantsMu sync.RWMutex
	tenants   map[string]*tenant // by instance UUID
	// stores are the opened stores by instance UUID. A revoked instance's
	// stays, so approving it again reuses the one store (a second would
	// keep its own room state over the same directory).
	stores   map[string]*msgstore.Store
	reg      *Registry      // central mode: who is served and who asked
	book     *sharedBook    // central mode: the shared rooms
	sharedT  *tenant        // central mode: the store they live in, and its quota
	serverID string         // central mode: the server's own id, which owns shared rooms
	admin    *unixTransport // central mode: the operator's socket
	web      *adminWeb      // central mode: the admin web page (admin_listen), or nil
	card     json.RawMessage
	now      func() time.Time
	// refused is the keys TLS handshakes refused; equalRev the records
	// refused for an equal rev with other content (GET /v1/status).
	refused  *refusedKeys
	equalRev atomic.Uint64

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

// Listen checks cfg, takes the state directory's lock, opens the store (a
// store for each pinned instance in central mode) and binds the transport.
// Once it returns, clients can connect. The caller must run Serve, which
// releases everything when it returns, or Close.
//
// Listen is the compat constructor of the standalone server and of the old
// local child (`lever chat serve`): it binds, locks and serves the Unix
// socket without TLS. A keyed server is made with New, from listeners and a
// key its caller holds. Listen goes when the old commands go (design 10,
// W11).
func Listen(cfg Config) (*Server, error) {
	central := cfg.Listen != ""
	if err := cfg.check(central); err != nil {
		return nil, err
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
	s := &Server{cfg: cfg, unlock: unlock, tenants: map[string]*tenant{}, stores: map[string]*msgstore.Store{}, now: time.Now,
		refused: &refusedKeys{}, root: filepath.Join(cfg.StateDir, storeDir)}
	if cfg.Server != nil {
		name := cfg.Name
		if name == "" {
			name = "chat server"
		}
		s.card = json.RawMessage(cfg.Server.Card(identity.KindServer, name, cfg.Description).Marshal())
	}
	if !central {
		dir := filepath.Join(cfg.StateDir, storeDir)
		st, err := msgstore.Open(dir)
		if err != nil {
			unlock()
			return nil, err
		}
		t := &tenant{instance: cfg.Local, store: st}
		if err := s.openRecords(t, dir); err != nil {
			unlock()
			return nil, err
		}
		s.tenants[cfg.Local] = t
		if s.t, err = listenUnix(cfg.Socket, cfg.Local); err != nil {
			unlock()
			return nil, err
		}
		return s, nil
	}
	// Each instance's store is its own directory, named by its UUID and
	// bound to its pinned key, so one instance's rooms never share a
	// directory, a cache or a quota with another's, nor pass to a later
	// card that claims the same UUID.
	reg, err := openRegistry(cfg.StateDir, cfg.Pins, s.now)
	if err != nil {
		unlock()
		return nil, err
	}
	s.reg = reg
	reg.canServe = func(p identity.Pin) error {
		if p.ID == cfg.Server.ID() {
			return errors.New("an instance cannot have the server's own id")
		}
		return storeBoundTo(filepath.Join(s.root, p.ID), p)
	}
	for _, p := range reg.Pins() {
		if err := s.addTenant(p); err != nil {
			unlock()
			return nil, err
		}
	}
	s.serverID = cfg.Server.ID()
	if s.book, err = openSharedBook(cfg.StateDir, s.serverID, s.now); err != nil {
		unlock()
		return nil, err
	}
	sst, err := msgstore.Open(filepath.Join(cfg.StateDir, sharedStoreDir))
	if err != nil {
		unlock()
		return nil, err
	}
	if err := pruneShared(sst, s.book); err != nil {
		unlock()
		return nil, err
	}
	sst.SetCacheLimit(max(1, totalCachedRooms/MaxInstances))
	sq := sharedQuotaFor(cfg.SharedStore)
	s.sharedT = &tenant{instance: s.serverID, store: sst, quota: &sq}
	adir := filepath.Dir(AdminSocket(cfg.StateDir))
	if err = os.MkdirAll(adir, 0o700); err == nil {
		err = os.Chmod(adir, 0o700)
	}
	if err != nil {
		unlock()
		return nil, fmt.Errorf("chatserver: %w", err)
	}
	if s.admin, err = listenUnix(AdminSocket(cfg.StateDir), adminInstance); err != nil {
		unlock()
		return nil, err
	}
	if cfg.AdminListen != "" {
		if s.web, err = listenAdminWeb(cfg.AdminListen, cfg.StateDir); err != nil {
			_ = s.admin.Close()
			unlock()
			return nil, err
		}
	}
	// With records required no route takes a connection request, so a key
	// no pin lists fails the handshake, and is counted, as 3.1 says.
	requests := cfg.Requests && !cfg.RecordsRequired
	if s.t, err = listenTLS(cfg.Listen, cfg.Server, reg, requests, func(inst string) int { return cfg.quotaOf(inst).Conns }, s.refused.add); err != nil {
		_ = s.admin.Close()
		if s.web != nil {
			_ = s.web.ln.Close()
		}
		unlock()
		return nil, err
	}
	return s, nil
}

// Listeners are a keyed server's bound listeners. Its caller made them:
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

// New is a keyed server on ls (design 1.2, 3.3). It serves mutual TLS 1.3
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
		return nil, errors.New("chatserver: a keyed server needs its Unix listener")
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
	s := &Server{cfg: cfg, keyed: true, unlock: func() {}, tenants: map[string]*tenant{}, stores: map[string]*msgstore.Store{}, now: time.Now,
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
	// The served list is the whole of who is served: no registry file is
	// read, and nothing is ever approved.
	reg := &Registry{path: filepath.Join(root, registryFile), static: append([]identity.Pin(nil), cfg.Pins...), now: s.now,
		canServe: func(identity.Pin) error { return errors.New("this server serves its served list only") }}
	reg.publishLocked()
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
	st.SetCacheLimit(max(1, totalCachedRooms/MaxInstances))
	t := &tenant{instance: cfg.Local, store: st}
	if err := s.openRecords(t, dir); err != nil {
		return nil, err
	}
	s.stores[cfg.Local], s.tenants[cfg.Local] = st, t
	conf, err := serverTLSConfig(cfg.Server, reg, false, s.refused.add)
	if err != nil {
		return nil, err
	}
	u, err := newUnixTLS(ls.Unix, cfg.Server, sup, cfg.SupervisorPID, s.refused.add)
	if err != nil {
		return nil, err
	}
	s.local = u
	s.t = newTLSTransport(ls.TCP, conf, reg, false, func(inst string) int { return cfg.quotaOf(inst).Conns }, false)
	return s, nil
}

// addTenant opens the store of a served instance, bound to its key, and
// serves it. The cache is shared by the most instances one server serves,
// so approving one later never changes another's.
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
		st.SetCacheLimit(max(1, totalCachedRooms/MaxInstances))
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

// openRecords reads the records and guest bytes of t's store in dir,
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
	t.recs = recs
	return nil
}

// storeBoundTo is nil when no store of p's id exists, or the one that does is
// bound to p's key: a card that claims the id of a store another key owns is
// refused when it asks, not when the operator tries to approve it.
func storeBoundTo(dir string, p identity.Pin) error {
	got, err := os.ReadFile(dir + ".key")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if string(got) != base64.StdEncoding.EncodeToString(p.Key)+"\n" {
		return errors.New("a store of this id belongs to another key")
	}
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

// totalCachedRooms is how many parsed rooms a central server keeps in
// memory across its instances (each up to 8 MiB of log), shared evenly,
// at least one each (chat-server.yaml pins at most 64 instances).
const totalCachedRooms = 64

// check refuses a config that does not make a server of its mode.
func (cfg Config) check(central bool) error {
	switch {
	case cfg.StateDir == "" || !filepath.IsAbs(cfg.StateDir):
		return errors.New("chatserver: the state directory must be an absolute path")
	case identity.CheckText("name", cfg.Name, identity.MaxName) != nil ||
		identity.CheckText("description", cfg.Description, identity.MaxDescription) != nil:
		return errors.New("chatserver: the card's name or description holds a control or hidden character, or is too long")
	}
	if !central {
		switch {
		case cfg.Socket == "" || cfg.Local == "":
			return errors.New("chatserver: local mode needs a socket and an instance")
		case !ids.ValidInstance(cfg.Local):
			return fmt.Errorf("chatserver: %q is not an instance id", cfg.Local)
		case len(cfg.Pins) != 0 || len(cfg.Quotas) != 0:
			return errors.New("chatserver: a local server takes no pins and no quotas")
		case len(cfg.SupervisorKey) != 0 && (len(cfg.SupervisorKey) != ed25519.PublicKeySize || identity.LowOrderKey(cfg.SupervisorKey)):
			return errors.New("chatserver: the supervising key is not an Ed25519 public key")
		case cfg.RecordsRequired && len(cfg.SupervisorKey) == 0:
			return errors.New("chatserver: records required needs the supervising instance's key")
		}
		return nil
	}
	switch {
	case cfg.Socket != "" || cfg.Local != "":
		return errors.New("chatserver: a central server takes no socket and no local instance")
	case cfg.Server == nil:
		return errors.New("chatserver: a central server needs its own identity")
	case len(cfg.Pins) == 0 && !cfg.Requests:
		return errors.New("chatserver: a central server needs at least one pinned instance card, or requests: true")
	case cfg.SharedStore < 0:
		return errors.New("chatserver: the shared store's size must be positive")
	case len(cfg.SupervisorKey) != 0:
		return errors.New("chatserver: a central server takes no supervising key")
	}
	if err := identity.CheckPins(cfg.Pins); err != nil {
		return fmt.Errorf("chatserver: %w", err)
	}
	pinned := map[string]bool{}
	for _, p := range cfg.Pins {
		// A card that claims the server's own UUID or key would be the
		// server, or pose as it.
		if err := cfg.Server.CheckNotSelf(p); err != nil {
			return fmt.Errorf("chatserver: %w", err)
		}
		pinned[p.ID] = true
	}
	for inst, q := range cfg.Quotas {
		if !pinned[inst] {
			return fmt.Errorf("chatserver: a quota for %s, which is not pinned", inst)
		}
		if err := q.Check(); err != nil {
			return err
		}
	}
	return nil
}

// checkKeyed refuses a config New cannot serve. Every key is kept apart:
// the server's own, the supervising instance's and each served one differ,
// by id and by key.
func (cfg Config) checkKeyed(central bool) error {
	switch {
	case cfg.StateDir != "" || cfg.Socket != "" || cfg.Listen != "" || cfg.AdminListen != "" || cfg.Requests:
		return errors.New("chatserver: a keyed server takes its listeners and store from its caller: no state directory, socket, address, admin page or requests")
	case cfg.SharedStore != 0:
		return errors.New("chatserver: a keyed server keeps no shared book")
	case identity.CheckText("name", cfg.Name, identity.MaxName) != nil ||
		identity.CheckText("description", cfg.Description, identity.MaxDescription) != nil:
		return errors.New("chatserver: the card's name or description holds a control or hidden character, or is too long")
	case cfg.Server == nil:
		return errors.New("chatserver: a keyed server needs its own key")
	case !ids.ValidInstance(cfg.Local):
		return errors.New("chatserver: a keyed server needs the supervising instance's id")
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
			if s.local != nil {
				if who, ok := s.local.Caller(c); ok {
					return context.WithValue(ctx, callerKey{}, who)
				}
			}
			return ctx
		},
	}
	errc := make(chan error, 2)
	go func() { errc <- hs.Serve(s.t.Listener()) }()
	if s.local != nil {
		go func() { errc <- hs.Serve(s.local.Listener()) }()
	}
	var ads *http.Server
	aerr := make(chan error, 2)
	if s.admin != nil {
		ads = &http.Server{Handler: s.adminHandler(), ReadHeaderTimeout: readHeaderTimeout, ReadTimeout: readTimeout,
			WriteTimeout: writeTimeout, IdleTimeout: idleTimeout, MaxHeaderBytes: maxHeaderBytes,
			ErrorLog: slog.NewLogLogger(slog.Default().Handler(), slog.LevelWarn)}
		go func() { aerr <- ads.Serve(s.admin.Listener()) }()
	}
	var web *http.Server
	if s.web != nil {
		web = &http.Server{Handler: s.webHandler(), ReadHeaderTimeout: readHeaderTimeout, ReadTimeout: readTimeout,
			WriteTimeout: writeTimeout, IdleTimeout: idleTimeout, MaxHeaderBytes: maxHeaderBytes,
			ErrorLog: slog.NewLogLogger(slog.Default().Handler(), slog.LevelWarn)}
		go func() { aerr <- web.Serve(s.web.ln) }()
	}
	select {
	case err := <-errc:
		if ads != nil {
			_ = ads.Close()
		}
		if web != nil {
			_ = web.Close()
		}
		return fmt.Errorf("chatserver: %w", err)
	case err := <-aerr:
		_ = hs.Close()
		if ads != nil {
			_ = ads.Close()
		}
		if web != nil {
			_ = web.Close()
		}
		return fmt.Errorf("chatserver: admin: %w", err)
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if ads != nil {
		_ = ads.Shutdown(sctx)
	}
	if web != nil {
		_ = web.Shutdown(sctx)
	}
	if err := hs.Shutdown(sctx); err != nil {
		_ = hs.Close()
	}
	<-errc // the accept loops have ended
	if s.local != nil {
		<-errc
	}
	return nil
}

// Close releases the transport and the lock. Serve calls it; a caller of
// Listen that never serves calls it itself.
func (s *Server) Close() error {
	var err error
	s.once.Do(func() {
		err = s.t.Close()
		if s.local != nil {
			if lerr := s.local.Close(); err == nil {
				err = lerr
			}
		}
		if s.admin != nil {
			_ = s.admin.Close()
		}
		if s.web != nil {
			_ = s.web.ln.Close()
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
		s.unlock()
	})
	return err
}

type callerKey struct{}

// callerOf is the request's proved caller.
func callerOf(r *http.Request) (Caller, bool) {
	c, ok := r.Context().Value(callerKey{}).(Caller)
	return c, ok && (c.Pending || ids.ValidInstance(c.Instance))
}

// tenantOf is the proved caller and its store, or answers 401. A caller
// the transport proved always has one; the check keeps a route from ever
// reaching another instance's store.
func (s *Server) tenantOf(w http.ResponseWriter, r *http.Request) (Caller, *tenant, bool) {
	who, ok := callerOf(r)
	s.tenantsMu.RLock()
	t := s.tenants[who.Instance]
	s.tenantsMu.RUnlock()
	if !ok || who.Pending || t == nil {
		refuse(w, http.StatusUnauthorized, WordUnauthenticated, "")
		return Caller{}, nil, false
	}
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
	mux.HandleFunc("POST /v1/summary", s.summary)
	mux.HandleFunc("GET /v1/rooms", s.listRooms)
	mux.HandleFunc("GET /v1/rooms/{room}", s.getRecord)
	mux.HandleFunc("PUT /v1/rooms/{room}", s.putRecord)
	mux.HandleFunc("GET /v1/status", s.status)
	// A keyed server serves its served list only: no card is approved and
	// there is no book, so these have no caller there.
	if s.cfg.RecordsRequired || s.keyed {
		mux.HandleFunc("POST /v1/connect", notFound)
		mux.HandleFunc("GET /v1/shared", notFound)
	} else {
		mux.HandleFunc("POST /v1/connect", s.connect)
		mux.HandleFunc("GET /v1/shared", s.directory)
	}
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

// status answers GET /v1/status: the refused keys and the equal-rev count,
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
	writeJSON(w, Status{Refused: s.refused.list(), EqualRev: s.equalRev.Load(), Sandbox: s.cfg.Sandbox})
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
// It also refuses a query on every route but history and the room list,
// which parse their own.
func authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := callerOf(r); !ok {
			w.Header().Set("Connection", "close")
			refuse(w, http.StatusUnauthorized, WordUnauthenticated, "")
			return
		}
		if c, _ := callerOf(r); c.Pending && r.URL.Path != "/v1/hello" && r.URL.Path != "/v1/connect" {
			refuse(w, http.StatusForbidden, WordPending, "this instance asked to connect and the server's operator has not approved it")
			return
		}
		if r.URL.RawQuery != "" && !(r.Method == http.MethodGet && (strings.HasSuffix(r.URL.Path, "/messages") || r.URL.Path == "/v1/rooms")) {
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
	h := Hello{Protocol: Protocol, Caller: who.Instance, Card: s.card}
	if who.Pending {
		h.State = StatePending
		if s.reg != nil {
			// A refused or revoked key is told so; an unknown one is pending.
			if st := s.reg.State(who.Key); st == StateRefused || st == StateRevoked {
				h.State = st
			}
		}
	} else if s.reg != nil {
		h.State = StateApproved
	}
	writeJSON(w, h)
}

// connect takes a connection request: the instance's card, from a key the
// server does not serve yet (or one it serves, which is told so). Nothing
// else about the instance is trusted: the card must be its own, and a
// request that claims another instance's id is refused. The request waits
// for the operator.
func (s *Server) connect(w http.ResponseWriter, r *http.Request) {
	who, _ := callerOf(r)
	if s.reg == nil {
		refuse(w, http.StatusNotFound, WordNotFound, "")
		return
	}
	var req ConnectRequest
	if !decode(w, r, &req) {
		return
	}
	state, card, err := s.reg.Request(req.Card, who.Key, hostOf(remoteAddr(r)))
	switch {
	case errors.Is(err, ErrCardClaim):
		refuse(w, http.StatusBadRequest, WordBadRequest, "the card is not this connection's, or its id or key belongs to another instance")
		return
	case errors.Is(err, ErrRegistryFull):
		refuse(w, http.StatusTooManyRequests, WordQuota, "the server holds as many requests as it keeps")
		return
	case err != nil:
		slog.Error("chat server: registry", "err", err)
		refuse(w, http.StatusInternalServerError, WordStore, "")
		return
	}
	writeJSON(w, ConnectAnswer{State: state, Fingerprint: card.Fingerprint()})
}

// remoteAddr is the peer address of a request.
func remoteAddr(r *http.Request) net.Addr {
	if a, err := net.ResolveTCPAddr("tcp", r.RemoteAddr); err == nil {
		return a
	}
	return &net.TCPAddr{}
}

// Pending lists the requests waiting for the operator.
func (s *Server) Pending() []Pending {
	if s.reg == nil {
		return nil
	}
	return s.reg.Pending()
}

// Members lists the instances the server serves.
func (s *Server) Members() []Member {
	if s.reg == nil {
		return nil
	}
	return s.reg.Members()
}

func (s *Server) refusedList() []AdminRefused {
	out := []AdminRefused{}
	if s.reg == nil {
		return out
	}
	for _, x := range s.reg.Refused() {
		out = append(out, AdminRefused{ID: x.ID, State: x.State, At: x.At})
	}
	return out
}

// SharedRooms lists the shared rooms.
func (s *Server) SharedRooms() []SharedRoom {
	if s.book == nil {
		return nil
	}
	return s.book.list()
}

// CreateSharedRoom makes a shared room with no members.
func (s *Server) CreateSharedRoom(name string) (SharedRoom, error) {
	if s.book == nil {
		return SharedRoom{}, ErrNoRoom
	}
	return s.book.create(name)
}

// OpenSharedRoom makes a room a hub opens, with all its members at once:
// every member is an instance the server serves, none is the server
// itself, none is named twice, and hub is one of them. The room keeps the
// hub shape (MaxHubMembers, MaxHubAgents) from then on.
func (s *Server) OpenSharedRoom(name, hub string, members []SharedMember) (SharedRoom, error) {
	if s.book == nil {
		return SharedRoom{}, ErrNoRoom
	}
	in := map[string]bool{}
	for _, m := range members {
		if in[m.Instance] {
			return SharedRoom{}, ErrBadRoom
		}
		in[m.Instance] = true
		if m.Instance == s.serverID || !s.served(m.Instance) {
			return SharedRoom{}, ErrNotServed
		}
	}
	if !in[hub] {
		return SharedRoom{}, ErrBadRoom
	}
	return s.book.open(name, hub, members)
}

// DeleteSharedRoom stops serving a shared room and deletes its messages.
// It holds the shared store's write lock across both, as a post does across
// its room check and its write, so no post that raced the delete makes the
// room's directory again.
func (s *Server) DeleteSharedRoom(id string) error {
	if s.book == nil {
		return ErrNoRoom
	}
	t := s.sharedT
	t.write.Lock()
	defer t.write.Unlock()
	if err := s.book.remove(id); err != nil {
		return err
	}
	err := t.store.DeleteRoom(id)
	// The store's size is read from disk again at the next post.
	t.mu.Lock()
	t.read = time.Time{}
	t.mu.Unlock()
	if err != nil {
		slog.Error("chat server: delete a shared room's messages", "err", err)
	}
	return err
}

// SetRoomMember adds a served instance to a shared room, or sets which of its
// agents may be named there.
func (s *Server) SetRoomMember(room, instance string, agents []string) error {
	if s.book == nil {
		return ErrNoRoom
	}
	if !s.served(instance) || instance == s.serverID {
		return ErrNotServed
	}
	return s.book.setMember(room, instance, agents)
}

// RemoveRoomMember takes an instance out of a shared room.
func (s *Server) RemoveRoomMember(room, instance string) error {
	if s.book == nil {
		return ErrNoRoom
	}
	return s.book.removeMember(room, instance)
}

// directory answers the caller's shared rooms with their members' keys.
// Members the server no longer serves are left out.
func (s *Server) directory(w http.ResponseWriter, r *http.Request) {
	who, _, ok := s.tenantOf(w, r)
	if !ok || !noBody(w, r) {
		return
	}
	out := SharedDirectory{Rooms: []SharedRoomView{}}
	if s.book != nil {
		keys := map[string][]byte{}
		for _, p := range s.reg.Pins() {
			keys[p.ID] = p.Key
		}
		names := map[string]string{}
		for _, m := range s.reg.Members() {
			names[m.ID] = m.Name
		}
		out = directoryOf(s.book.roomsOf(who.Instance), keys, names)
	}
	writeJSON(w, out)
}

// directoryOf is the directory of rooms: each member the server serves
// (keys) with its key and its card's name.
func directoryOf(rooms []SharedRoom, keys map[string][]byte, names map[string]string) SharedDirectory {
	out := SharedDirectory{Rooms: []SharedRoomView{}}
	for _, sr := range rooms {
		v := SharedRoomView{ID: sr.ID, Name: sr.Name, Members: []SharedMemberView{}}
		for _, m := range sr.Members {
			if k, ok := keys[m.Instance]; ok {
				v.Members = append(v.Members, SharedMemberView{Instance: m.Instance, Name: names[m.Instance], Key: k, Agents: m.Agents})
			}
		}
		out.Rooms = append(out.Rooms, v)
	}
	return out
}

// Approve serves the instance whose request is id, once the operator types
// the fingerprint of the request they compared. Its store is made and it may
// read and post from its next request.
func (s *Server) Approve(id, fingerprint string) error {
	if s.reg == nil {
		return ErrNoRequest
	}
	pin, err := s.reg.Approve(id, fingerprint)
	if err != nil {
		return err
	}
	if err := s.addTenant(pin); err != nil {
		// Not served: the request goes back among the requests, for the
		// operator to look at again.
		s.reg.unapprove(id)
		return err
	}
	if tt, ok := s.t.(*tlsTransport); ok {
		tt.dropPending(pin.Key)
	}
	return nil
}

// Refuse drops a request; its key is remembered as refused.
func (s *Server) Refuse(id string) error {
	if s.reg == nil {
		return ErrNoRequest
	}
	var key ed25519.PublicKey
	for _, p := range s.reg.pendingCards() {
		if p.ID == id {
			key = p.PublicKey()
		}
	}
	if err := s.reg.Refuse(id); err != nil {
		return err
	}
	if tt, ok := s.t.(*tlsTransport); ok && key != nil {
		tt.dropPending(key)
	}
	return nil
}

// Revoke stops serving an approved instance at once: its connections close,
// and its store stays on disk. A pinned instance is revoked by removing its
// pin from chat-server.yaml.
func (s *Server) Revoke(id string) error {
	if s.reg == nil {
		return ErrNoInstance
	}
	if err := s.reg.Revoke(id); err != nil {
		return err
	}
	s.tenantsMu.Lock()
	delete(s.tenants, id)
	s.tenantsMu.Unlock()
	if tt, ok := s.t.(*tlsTransport); ok {
		tt.dropInstance(id)
	}
	return nil
}

// Forget lets a refused or revoked instance ask again.
func (s *Server) Forget(id string) error {
	if s.reg == nil {
		return ErrNoInstance
	}
	return s.reg.Forget(id)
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
