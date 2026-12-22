package brokerctl

import (
	"os"
	"strconv"
	"syscall"
)

// closeOnExecWalk sets close-on-exec on each descriptor above 2 listed in
// dir (/proc/self/fd or /dev/fd), best effort: a descriptor closed
// meanwhile needs nothing.
func closeOnExecWalk(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	defer d.Close()
	names, _ := d.Readdirnames(-1)
	for _, name := range names {
		if fd, err := strconv.Atoi(name); err == nil && fd > 2 {
			syscall.CloseOnExec(fd)
		}
	}
}
