//go:build !linux && !darwin

package chatserver

import (
	"errors"
	"net"
)

// peerCreds refuses every connection where the peer's user cannot be
// read: the local server fails closed.
func peerCreds(*net.UnixConn) (int, int, error) {
	return -1, 0, errors.New("chatserver: this platform cannot read a socket peer's user")
}
