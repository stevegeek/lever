package chatserver

import (
	"net"

	"golang.org/x/sys/unix"
)

// peerCreds reads the peer's user id with LOCAL_PEERCRED and its process
// id with LOCAL_PEERPID.
func peerCreds(c *net.UnixConn) (uid, pid int, err error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return -1, 0, err
	}
	var cred *unix.Xucred
	var cerr, perr error
	if err := raw.Control(func(fd uintptr) {
		cred, cerr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
		pid, perr = unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID)
	}); err != nil {
		return -1, 0, err
	}
	if cerr != nil {
		return -1, 0, cerr
	}
	if perr != nil {
		return -1, 0, perr
	}
	return int(cred.Uid), pid, nil
}
