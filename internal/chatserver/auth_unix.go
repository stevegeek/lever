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

// The local transport: a Unix socket, 0600, in a directory only this user
// can write, outside every mount an agent sees (the broker's host state
// directory). Each connection's peer user is checked as it is accepted, and
// any user but the server's own is closed before a byte is read. The
// connection is then the one instance the server serves.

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

// ownUID is the server's own user id; a variable for tests.
var ownUID = os.Getuid

type unixTransport struct {
	ln       *peerListener
	instance string
}

// listenUnix binds socket for the one instance. The socket's directory
// must pass hostledger.CheckDir; a stale socket is removed (the caller
// holds the state directory's lock, so no live server owns it), and any
// other file there is refused.
func listenUnix(socket, instance string) (*unixTransport, error) {
	if !filepath.IsAbs(socket) {
		return nil, errors.New("chatserver: the socket must be an absolute path")
	}
	if len(socket) > MaxSocketPath {
		return nil, fmt.Errorf("chatserver: %s is %d bytes, longer than a Unix socket path may be (%d); move the state directory to a shorter path",
			socket, len(socket), MaxSocketPath)
	}
	if err := hostledger.CheckDir(filepath.Dir(socket), "chat server socket directory"); err != nil {
		return nil, err
	}
	fi, err := os.Lstat(socket)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, fmt.Errorf("chatserver: %w", err)
	case fi.Mode()&fs.ModeSocket == 0:
		return nil, fmt.Errorf("chatserver: %s exists and is not a socket", socket)
	default:
		// The caller's lock covers its state directory, not this path: a
		// server on another state directory may serve here. One that answers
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
	if err := os.Chmod(socket, 0o600); err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("chatserver: chmod: %w", err)
	}
	return &unixTransport{
		ln:       &peerListener{Listener: ln, slots: make(chan struct{}, maxLocalConns)},
		instance: instance,
	}, nil
}

func (t *unixTransport) Listener() net.Listener { return t.ln }

func (t *unixTransport) Caller(c net.Conn) (Caller, bool) {
	if _, ok := c.(*provedConn); !ok {
		return Caller{}, false
	}
	return Caller{Instance: t.instance}, true
}

func (t *unixTransport) Close() error { return t.ln.Close() }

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
