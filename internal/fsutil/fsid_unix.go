//go:build linux || darwin

package fsutil

import (
	"os"

	"golang.org/x/sys/unix"
)

// FSID is the id statfs gives f's filesystem (f_fsid), or 0 when it has
// none. Unlike st_dev it survives a reboot on most filesystems: btrfs gives each subvolume an
// anonymous st_dev drawn at mount time, while its f_fsid comes from the
// filesystem's UUID and the subvolume's id.
func FSID(f *os.File) (uint64, error) {
	var s unix.Statfs_t
	rc, err := f.SyscallConn()
	if err != nil {
		return 0, err
	}
	var serr error
	if err := rc.Control(func(fd uintptr) { serr = unix.Fstatfs(int(fd), &s) }); err != nil {
		return 0, err
	}
	if serr != nil {
		return 0, serr
	}
	return uint64(uint32(s.Fsid.Val[0]))<<32 | uint64(uint32(s.Fsid.Val[1])), nil
}
