//go:build !linux && !darwin

package chatserver

import (
	"errors"
	"net"
)

// peerCredUID refuses every connection where the peer's user cannot be
// read: the local server fails closed.
func peerCredUID(*net.UnixConn) (int, error) {
	return -1, errors.New("chatserver: this platform cannot read a socket peer's user")
}
