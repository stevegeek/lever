package chatserver

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/hostledger"
)

// The local transport: a Unix socket, 0600, in a private directory (mode
// 0700 or tighter, owned by this user) that no agent mount holds (the
// broker's host state directory). Each connection's peer user is checked as
// it is accepted, and any user but the server's own is closed before a byte
// is read.
//
// The peer check proves "the same host user", not "the broker": any process
// of that user could connect. The barrier is that no agent mount holds the
// socket's path, so nothing in a jail can reach it. Read marks and delivery
// states are therefore unauthenticated beyond that. Messages are signed,
// and the broker verifies every message it reads back (stage 4 package 4).

// MaxSocketPath is the longest Unix socket path every host platform binds
// (macOS's sun_path holds 104 bytes with the NUL; Linux's 108).
const MaxSocketPath = 103

// maxLocalConns bounds the connections a local server holds at once. Its
// one client, the broker, needs a few.
const maxLocalConns = 16

// dialProbe bounds the check that nothing serves on a socket left behind.
const dialProbe = time.Second

// peerUID is the user id of a Unix connection's peer (SO_PEERCRED or
// LOCAL_PEERCRED); a variable so a test can play another user.
var peerUID = peerCredUID

// PeerUID is the user id of a Unix connection's peer, as the local server
// reads it; it fails where the platform cannot say.
func PeerUID(c *net.UnixConn) (int, error) { return peerCredUID(c) }

// ownUID is the server's own user id; a variable for tests.
var ownUID = os.Getuid

type unixTransport struct {
	ln       *peerListener
	instance string
	socket   string
	unlock   func() // releases <socket>.lock

	once sync.Once
	err  error
}

// listenUnix binds socket for the one instance. The socket's directory
// must pass hostledger.CheckDir and be private (no group or other bits), so
// the socket is never reachable by another user, even in the moment between
// bind and chmod. The server holds <socket>.lock for its lifetime: a second
// server is turned away at the lock, a stale socket is removed only while
// holding it, and Close unlinks the socket only while holding it. Any other
// file at the path is refused.
func listenUnix(socket, instance string) (*unixTransport, error) {
	if !filepath.IsAbs(socket) {
		return nil, errors.New("chatserver: the socket must be an absolute path")
	}
	if len(socket) > MaxSocketPath {
		return nil, fmt.Errorf("chatserver: %s is %d bytes, longer than a Unix socket path may be (%d); move the state directory to a shorter path",
			socket, len(socket), MaxSocketPath)
	}
	dir := filepath.Dir(socket)
	if err := hostledger.CheckDir(dir, "chat server socket directory"); err != nil {
		return nil, err
	}
	if fi, err := os.Lstat(dir); err != nil {
		return nil, fmt.Errorf("chatserver: %w", err)
	} else if fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("chatserver: the socket directory %s is %v; it must be private (0700)",
			dir, fi.Mode().Perm())
	}
	unlock, err := hostledger.TryLockFile(socket + ".lock")
	if errors.Is(err, hostledger.ErrLocked) {
		return nil, fmt.Errorf("chatserver: a server already serves on %s", socket)
	}
	if err != nil {
		return nil, fmt.Errorf("chatserver: lock the socket: %w", err)
	}
	t, err := bindUnix(socket, instance)
	if err != nil {
		unlock()
		return nil, err
	}
	t.unlock = unlock
	return t, nil
}

// bindUnix binds socket; the caller holds the socket's lock.
func bindUnix(socket, instance string) (*unixTransport, error) {
	fi, err := os.Lstat(socket)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, fmt.Errorf("chatserver: %w", err)
	case fi.Mode()&fs.ModeSocket == 0:
		return nil, fmt.Errorf("chatserver: %s exists and is not a socket", socket)
	default:
		// Every server holds the lock while it serves, so a socket here is
		// stale; one that answers anyway (a server outside the lock) keeps
		// its socket.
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
	return &unixTransport{
		ln:       &peerListener{Listener: ln, slots: make(chan struct{}, maxLocalConns)},
		instance: instance,
		socket:   socket,
	}, nil
}

func (t *unixTransport) Listener() net.Listener { return t.ln }

func (t *unixTransport) Caller(c net.Conn) (Caller, bool) {
	if _, ok := c.(*provedConn); !ok {
		return Caller{}, false
	}
	return Caller{Instance: t.instance}, true
}

// Close stops the listener, unlinks the socket while still holding its
// lock, then releases the lock.
func (t *unixTransport) Close() error {
	t.once.Do(func() {
		// The HTTP server's Shutdown may have closed the listener already.
		if err := t.ln.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.err = err
		}
		if err := os.Remove(t.socket); err != nil && !errors.Is(err, fs.ErrNotExist) && t.err == nil {
			t.err = err
		}
		if t.unlock != nil {
			t.unlock()
		}
	})
	return t.err
}

// peerListener answers only connections from the server's own user, at
// most cap(slots) at once.
type peerListener struct {
	net.Listener
	slots chan struct{}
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
		uid, err := peerUID(uc)
		if err != nil || uid != ownUID() {
			slog.Warn("chat server: refused a connection from another user", "uid", uid, "err", err)
			_ = c.Close()
			continue
		}
		select {
		case l.slots <- struct{}{}:
		default:
			slog.Warn("chat server: refused a connection over the limit", "limit", cap(l.slots))
			_ = c.Close()
			continue
		}
		return &provedConn{Conn: c, release: func() { <-l.slots }}, nil
	}
}

// provedConn is a connection whose peer was checked. Only the listener
// makes one, so its type is the proof.
type provedConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *provedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}
