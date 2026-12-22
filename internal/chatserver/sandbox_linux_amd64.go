package chatserver

import "golang.org/x/sys/unix"

// deniedArch are the calls of this arch alone that the filter refuses:
// fork and vfork, which arm64 has not.
var deniedArch = []uintptr{unix.SYS_FORK, unix.SYS_VFORK}
