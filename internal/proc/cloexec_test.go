package proc

import (
	"syscall"
	"testing"
)

// A descriptor this process holds without close-on-exec (a runner's or a
// shell's leftover) is marked by CloseOnExecInherited, so a child started
// afterwards does not get it.
func TestCloseOnExecInherited(t *testing.T) {
	var p [2]int
	if err := syscall.Pipe(p[:]); err != nil {
		t.Skipf("pipe: %v", err)
	}
	defer syscall.Close(p[0])
	defer syscall.Close(p[1])
	flags := func(fd int) uintptr {
		r, _, e := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFD, 0)
		if e != 0 {
			t.Fatalf("fcntl %d: %v", fd, e)
		}
		return r
	}
	if flags(p[0])&syscall.FD_CLOEXEC != 0 {
		t.Fatal("the test's own pipe starts close-on-exec")
	}
	CloseOnExecInherited()
	for _, fd := range p {
		if flags(fd)&syscall.FD_CLOEXEC == 0 {
			t.Errorf("descriptor %d is not close-on-exec after CloseOnExecInherited", fd)
		}
	}
}
