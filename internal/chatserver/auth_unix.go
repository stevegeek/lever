package chatserver

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/hostledger"
	"github.com/stevegeek/lever/internal/identity"
)

// The local transport: a Unix socket, 0600, in a private directory (mode
// 0700 or tighter, owned by this user) that no agent mount holds (the
// broker's host state directory). Each connection's peer user is checked as
// it is accepted, and any user but the server's own is closed before a byte
// is read.
//
// On a keyed server (New, design 1.2) the peer check is followed by mutual
// TLS 1.3 with pinned keys (newUnixTLS): the server presents the key its
// parent handed it, and only the supervising instance's key is accepted.
// The peer check alone proves "the same host user", not "the broker"; the
// handshake proves the key. The plain transport of the compat Listen has
// the peer check only: there the barrier is that no agent mount holds the
// socket's path, read marks and delivery states are unauthenticated beyond
// that, and the broker verifies every message it reads back.
//
// The socket is bound by its holder (BindSocket): on a keyed server, the
// parent, which keeps it across the child's restarts.

// MaxSocketPath is the longest Unix socket path every host platform binds
// (macOS's sun_path holds 104 bytes with the NUL; Linux's 108).
const MaxSocketPath = 103

// maxLocalConns bounds the connections a local server holds at once. Its
// one client, the broker, needs a few.
const maxLocalConns = 16

// dialProbe bounds the check that nothing serves on a socket left behind.
const dialProbe = time.Second

// peerCred is the user and process ids of a Unix connection's peer
// (SO_PEERCRED, or LOCAL_PEERCRED and LOCAL_PEERPID); a variable so a test
// can play another user.
var peerCred = peerCreds

// PeerUID is the user id of a Unix connection's peer, as the local server
// reads it; it fails where the platform cannot say.
func PeerUID(c *net.UnixConn) (int, error) {
	uid, _, err := peerCreds(c)
	return uid, err
}

// ownUID is the server's own user id; a variable for tests.
var ownUID = os.Getuid

// unixTransport is the plain local transport of the compat Listen: the
// peer check and nothing else. A keyed server (New) runs TLS over the
// socket instead (newUnixTLS).
type unixTransport struct {
	ln       *peerListener
	instance string
	sock     *Socket
}

// Socket is a Unix socket bound by the process that holds its lock: in
// the design's model the parent of the chat server (the broker, or the
// hub), which hands the listener to its child as a descriptor and keeps it
// across the child's restarts (design 3.3). The server itself never binds
// one: only the compat Listen calls BindSocket for it.
type Socket struct {
	ln     *net.UnixListener
	path   string
	unlock func() // releases <socket>.lock

	once sync.Once
	err  error
}

// BindSocket binds the Unix socket at path, 0600. The socket's directory
// must pass hostledger.CheckDir and be private (no group or other bits), so
// the socket is never reachable by another user, even in the moment between
// bind and chmod. The caller holds <socket>.lock until Close: a second
// holder is turned away at the lock, a stale socket is removed only while
// holding it, and Close unlinks the socket only while holding it. Any other
// file at the path is refused.
func BindSocket(path string) (*Socket, error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("chatserver: the socket must be an absolute path")
	}
	if len(path) > MaxSocketPath {
		return nil, fmt.Errorf("chatserver: %s is %d bytes, longer than a Unix socket path may be (%d); move the state directory to a shorter path",
			path, len(path), MaxSocketPath)
	}
	dir := filepath.Dir(path)
	if err := hostledger.CheckDir(dir, "chat server socket directory"); err != nil {
		return nil, err
	}
	if fi, err := os.Lstat(dir); err != nil {
		return nil, fmt.Errorf("chatserver: %w", err)
	} else if fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("chatserver: the socket directory %s is %v; it must be private (0700)",
			dir, fi.Mode().Perm())
	}
	unlock, err := hostledger.TryLockFile(path + ".lock")
	if errors.Is(err, hostledger.ErrLocked) {
		return nil, fmt.Errorf("chatserver: a server already serves on %s", path)
	}
	if err != nil {
		return nil, fmt.Errorf("chatserver: lock the socket: %w", err)
	}
	ln, err := bindUnix(path)
	if err != nil {
		unlock()
		return nil, err
	}
	return &Socket{ln: ln, path: path, unlock: unlock}, nil
}

// bindUnix binds socket; the caller holds the socket's lock.
func bindUnix(socket string) (*net.UnixListener, error) {
	fi, err := os.Lstat(socket)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, fmt.Errorf("chatserver: %w", err)
	case fi.Mode()&fs.ModeSocket == 0:
		return nil, fmt.Errorf("chatserver: %s exists and is not a socket", socket)
	default:
		// Every holder keeps the lock while it serves, so a socket here
		// is stale; one that answers anyway (a server outside the lock)
		// keeps its socket.
		if c, err := net.DialTimeout("unix", socket, dialProbe); err == nil {
			_ = c.Close()
			return nil, fmt.Errorf("chatserver: a server already serves on %s", socket)
		}
		if err := os.Remove(socket); err != nil {
			return nil, fmt.Errorf("chatserver: remove a stale socket: %w", err)
		}
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		return nil, fmt.Errorf("chatserver: bind: %w", err)
	}
	ul := ln.(*net.UnixListener)
	// Close unlinks the socket itself, under the lock.
	ul.SetUnlinkOnClose(false)
	if err := os.Chmod(socket, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(socket)
		return nil, fmt.Errorf("chatserver: chmod: %w", err)
	}
	return ul, nil
}

// Listener is the bound listener. A parent that hands it to a child never
// accepts on it itself.
func (s *Socket) Listener() *net.UnixListener { return s.ln }

// Path is the socket's path.
func (s *Socket) Path() string { return s.path }

// File is a duplicate of the listener's descriptor, for a child's
// ExtraFiles (exec.Cmd); the caller closes it once the child has started.
func (s *Socket) File() (*os.File, error) { return s.ln.File() }

// Close stops the listener, unlinks the socket while still holding its
// lock, then releases the lock. A child that holds a duplicate of the
// listener keeps it, on a socket no path reaches any more: a parent ends
// its child first.
func (s *Socket) Close() error {
	s.once.Do(func() {
		// The HTTP server's Shutdown may have closed the listener already.
		if err := s.ln.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			s.err = err
		}
		if err := os.Remove(s.path); err != nil && !errors.Is(err, fs.ErrNotExist) && s.err == nil {
			s.err = err
		}
		s.unlock()
	})
	return s.err
}

// listenUnix binds socket for the one instance, with the peer check and no
// TLS (the compat Listen and the admin socket).
func listenUnix(socket, instance string) (*unixTransport, error) {
	sock, err := BindSocket(socket)
	if err != nil {
		return nil, err
	}
	return &unixTransport{ln: newPeerListener(sock.ln), instance: instance, sock: sock}, nil
}

func (t *unixTransport) Listener() net.Listener { return t.ln }

func (t *unixTransport) Caller(c net.Conn) (Caller, bool) {
	if _, ok := c.(*provedConn); !ok {
		return Caller{}, false
	}
	return Caller{Instance: t.instance, Unix: true}, true
}

// Close closes the socket (Socket.Close).
func (t *unixTransport) Close() error { return t.sock.Close() }

// newUnixTLS is the keyed local transport (design 1.2): over the inherited
// Unix listener ln, each connection's peer user is checked first, before a
// byte is read, and then it must complete mutual TLS 1.3 with the
// supervising instance's key and no other. A pinned instance's key (the
// served list) is refused here as any unknown key is, and counted. The
// handshake is the proof that the caller holds the key: a process of the
// same user that reaches the socket without it gets nowhere.
//
// parent is the supervising process's id (0: none known): its handshakes
// have maxPerPeer slots kept for them (maxOtherHandshakes).
func newUnixTLS(ln net.Listener, self *identity.Identity, supervisor identity.Pin, parent int, refused func(ed25519.PublicKey)) (*tlsTransport, error) {
	conf, err := serverTLSConfig(self, staticPins{supervisor}, false, refused)
	if err != nil {
		return nil, err
	}
	t := newTLSTransport(newPeerListener(ln), conf, staticPins{supervisor}, false,
		func(string) int { return maxLocalConns }, true)
	if parent > 0 {
		t.mu.Lock()
		t.parent = "pid " + strconv.Itoa(parent)
		t.mu.Unlock()
	}
	return t, nil
}

// peerListener answers only connections from the server's own user, at
// most cap(slots) at once.
type peerListener struct {
	net.Listener
	slots chan struct{}

	mu    sync.Mutex
	shown map[string]*logMark // refusal logs, once a minute each (rateLog)
}

func newPeerListener(ln net.Listener) *peerListener {
	return &peerListener{Listener: ln, slots: make(chan struct{}, maxLocalConns), shown: map[string]*logMark{}}
}

// warn logs one refusal of cause, once a minute with the count since.
func (l *peerListener) warn(cause, msg string, args ...any) {
	l.mu.Lock()
	n, show := rateLog(l.shown, cause)
	l.mu.Unlock()
	if show {
		slog.Warn(msg, append(args, "count", n)...)
	}
}

func (l *peerListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		uc, ok := c.(*net.UnixConn)
		if !ok {
			_ = c.Close()
			continue
		}
		uid, pid, err := peerCred(uc)
		if err != nil || uid != ownUID() {
			l.warn("user", "chat server: refused a connection from another user", "uid", uid, "err", err)
			_ = c.Close()
			continue
		}
		select {
		case l.slots <- struct{}{}:
		default:
			l.warn("limit", "chat server: refused a connection over the limit", "limit", cap(l.slots))
			_ = c.Close()
			continue
		}
		return &provedConn{Conn: c, pid: pid, release: func() { <-l.slots }}, nil
	}
}

// provedConn is a connection whose peer was checked. Only the listener
// makes one, so its type is the proof.
type provedConn struct {
	net.Conn
	pid     int // the peer's process id, as the kernel reports it
	once    sync.Once
	release func()
}

func (c *provedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}
