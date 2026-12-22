//go:build linux

package brokerctl

import "golang.org/x/sys/unix"

// closeOnExecInherited marks every descriptor above 2 close-on-exec, so a
// child started after it gets only what its exec.Cmd names. Go opens its
// own descriptors close-on-exec; one this process inherited without the
// flag (a shell's redirection, a lock wrapper, socket activation) would
// otherwise reach the chat server child, which refuses to run with it.
// close_range (Linux 5.11) does it in one call; an older kernel walks
// /proc/self/fd.
func closeOnExecInherited() {
	if unix.CloseRange(3, ^uint(0), unix.CLOSE_RANGE_CLOEXEC) == nil {
		return
	}
	closeOnExecWalk("/proc/self/fd")
}
