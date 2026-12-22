//go:build linux

package chatserver

import (
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The chat server child's sandbox on Linux (design 3.3): no new
// privileges, not dumpable, and a Landlock domain in which the store (the
// working directory) is the one place it may read or write, and, where the
// kernel has Landlock's network rule (ABI 4), every TCP bind and connect is
// denied. Where the kernel has scoping (ABI 6), the child may not signal a
// process outside its domain or reach an abstract Unix socket. Landlock
// does not cover connecting to a Unix socket by path; the peer checks of
// other sockets of this user are what stand there.
//
// Landlock's network rule covers TCP sockets only, and Go makes MPTCP
// listeners by default, which it does not cover: a seccomp filter
// therefore refuses socket(2) altogether (on amd64 and arm64, the release
// targets). The child needs no socket of its own: it accepts on the
// listeners it was given.

// fsAccess is every file-system right Landlock ABI 1 handles (EXECUTE to
// MAKE_SYM); later ABIs add REFER (2), TRUNCATE (3) and IOCTL_DEV (5).
const fsAccessV1 = unix.LANDLOCK_ACCESS_FS_EXECUTE | unix.LANDLOCK_ACCESS_FS_WRITE_FILE |
	unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_READ_DIR |
	unix.LANDLOCK_ACCESS_FS_REMOVE_DIR | unix.LANDLOCK_ACCESS_FS_REMOVE_FILE |
	unix.LANDLOCK_ACCESS_FS_MAKE_CHAR | unix.LANDLOCK_ACCESS_FS_MAKE_DIR |
	unix.LANDLOCK_ACCESS_FS_MAKE_REG | unix.LANDLOCK_ACCESS_FS_MAKE_SOCK |
	unix.LANDLOCK_ACCESS_FS_MAKE_FIFO | unix.LANDLOCK_ACCESS_FS_MAKE_BLOCK |
	unix.LANDLOCK_ACCESS_FS_MAKE_SYM

// storeAccess is what the store needs: its files and directories, and
// nothing that executes, makes a device, a FIFO, a socket or a link.
const storeAccess = unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_READ_DIR |
	unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_REMOVE_DIR |
	unix.LANDLOCK_ACCESS_FS_REMOVE_FILE | unix.LANDLOCK_ACCESS_FS_MAKE_DIR |
	unix.LANDLOCK_ACCESS_FS_MAKE_REG | unix.LANDLOCK_ACCESS_FS_REFER |
	unix.LANDLOCK_ACCESS_FS_TRUNCATE

// landlockABI is the kernel's Landlock ABI version; 0 when it has none (an
// old kernel, Landlock off, or a seccomp filter that refuses the call).
func landlockABI() int {
	v, _, e := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if e != 0 || int(v) < 1 {
		return 0
	}
	return int(v)
}

// SandboxSupport is what a chat server child would get here, without
// applying anything: for doctor's row `chat sandbox`.
func SandboxSupport() SandboxStatus {
	st := supportFor(landlockABI())
	st.Sockets = seccompArch() != 0
	return st
}

func supportFor(abi int) SandboxStatus {
	return SandboxStatus{ABI: abi, Net: abi >= 4, Scoped: abi >= 6}
}

// SetNotDumpable makes this process not dumpable: no core file, and no
// ptrace attach or /proc/<pid>/mem read by another process of the user
// (with ptrace_scope 0 the user's other processes could otherwise read the
// process's memory). The broker and the hub set it on themselves too.
func SetNotDumpable() error {
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		return fmt.Errorf("chatserver: not dumpable: %w", err)
	}
	return nil
}

// harden sets not-dumpable, and no-new-privileges on every thread: at
// once in a build without cgo, else on the calling thread, which the
// caller has locked, and seccomp's TSYNC (denySockets) carries it to the
// rest. Every thread must have it before Landlock's restrict runs on each.
func harden() error {
	if _, _, e := syscall.AllThreadsSyscall(syscall.SYS_PRCTL, unix.PR_SET_NO_NEW_PRIVS, 1, 0); e != 0 {
		if e != syscall.ENOTSUP {
			return fmt.Errorf("chatserver: no new privileges: %w", e)
		}
		if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
			return fmt.Errorf("chatserver: no new privileges: %w", err)
		}
	}
	return SetNotDumpable()
}

// seccompArch is the audit arch of this build's system calls; 0 where no
// filter is made.
func seccompArch() uint32 {
	switch runtime.GOARCH {
	case "amd64":
		return unix.AUDIT_ARCH_X86_64
	case "arm64":
		return unix.AUDIT_ARCH_AARCH64
	}
	return 0
}

// denySockets installs, on every thread (seccomp's TSYNC, which carries
// no-new-privileges too), a filter that refuses socket(2) with EACCES,
// and every system call of another arch (or of x32) the same way. It
// reports false where this arch has no filter.
func denySockets() (bool, error) {
	arch := seccompArch()
	if arch == 0 {
		return false, nil
	}
	const deny = unix.SECCOMP_RET_ERRNO | uint32(unix.EACCES)
	ld := func(off uint32) unix.SockFilter {
		return unix.SockFilter{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: off}
	}
	jmp := func(op uint16, k uint32, jt, jf uint8) unix.SockFilter {
		return unix.SockFilter{Code: unix.BPF_JMP | op | unix.BPF_K, K: k, Jt: jt, Jf: jf}
	}
	ret := func(k uint32) unix.SockFilter { return unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: k} }
	// struct seccomp_data: nr at 0, arch at 4.
	prog := []unix.SockFilter{
		ld(4),                               // 0: arch
		jmp(unix.BPF_JEQ, arch, 1, 0),       // 1: this arch: 3, else 2
		ret(deny),                           // 2
		ld(0),                               // 3: nr
		jmp(unix.BPF_JGE, 0x40000000, 2, 0), // 4: x32: 7
		jmp(unix.BPF_JEQ, uint32(unix.SYS_SOCKET), 1, 0), // 5: socket: 7
		ret(unix.SECCOMP_RET_ALLOW),                      // 6
		ret(deny),                                        // 7
	}
	fp := unix.SockFprog{Len: uint16(len(prog)), Filter: &prog[0]}
	if _, _, e := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_TSYNC,
		uintptr(unsafe.Pointer(&fp))); e != 0 {
		return false, fmt.Errorf("chatserver: seccomp: %w", e)
	}
	runtime.KeepAlive(prog)
	return true, nil
}

// applySandbox refuses new sockets (denySockets) and puts the whole
// process into a Landlock domain whose one writable and readable place is
// dir. The caller has run harden on its locked thread. With no Landlock it
// applies the socket filter only and says so (a status that is not
// Enforced); a kernel that has Landlock and refuses the domain is an error.
func applySandbox(dir string) (SandboxStatus, error) {
	sockets, err := denySockets()
	if err != nil {
		return SandboxStatus{}, err
	}
	abi := landlockABI()
	st := supportFor(abi)
	st.Sockets = sockets
	if abi == 0 {
		return SandboxStatus{Sockets: sockets}, nil
	}
	handled := uint64(fsAccessV1)
	if abi >= 2 {
		handled |= unix.LANDLOCK_ACCESS_FS_REFER
	}
	if abi >= 3 {
		handled |= unix.LANDLOCK_ACCESS_FS_TRUNCATE
	}
	if abi >= 5 {
		handled |= unix.LANDLOCK_ACCESS_FS_IOCTL_DEV
	}
	attr := unix.LandlockRulesetAttr{Access_fs: handled}
	if st.Net {
		// No rule allows a port: every TCP bind and connect is denied.
		attr.Access_net = unix.LANDLOCK_ACCESS_NET_BIND_TCP | unix.LANDLOCK_ACCESS_NET_CONNECT_TCP
	}
	if st.Scoped {
		attr.Scoped = unix.LANDLOCK_SCOPE_ABSTRACT_UNIX_SOCKET | unix.LANDLOCK_SCOPE_SIGNAL
	}
	// An older kernel reads a shorter struct and requires the rest zero,
	// which the fields it does not know are.
	rfd, _, e := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr), 0)
	if e != 0 {
		return SandboxStatus{}, fmt.Errorf("chatserver: landlock ruleset: %w", e)
	}
	defer unix.Close(int(rfd))
	d, err := unix.Open(dir, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return SandboxStatus{}, fmt.Errorf("chatserver: landlock: open the store: %w", err)
	}
	defer unix.Close(d)
	rule := unix.LandlockPathBeneathAttr{Allowed_access: storeAccess & handled, Parent_fd: int32(d)}
	if _, _, e := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, rfd, unix.LANDLOCK_RULE_PATH_BENEATH,
		uintptr(unsafe.Pointer(&rule)), 0, 0, 0); e != 0 {
		return SandboxStatus{}, fmt.Errorf("chatserver: landlock rule: %w", e)
	}
	if err := restrictSelf(int(rfd)); err != nil {
		return SandboxStatus{}, err
	}
	return st, nil
}

// restrictSelf enters the domain on every thread of the process: through
// AllThreadsSyscall in a build without cgo, else with Landlock's TSYNC flag
// (a kernel without it refuses, and the sandbox is not applied).
func restrictSelf(rfd int) error {
	_, _, e := syscall.AllThreadsSyscall(unix.SYS_LANDLOCK_RESTRICT_SELF, uintptr(rfd), 0, 0)
	if e == 0 {
		return nil
	}
	if e != syscall.ENOTSUP {
		return fmt.Errorf("chatserver: landlock restrict: %w", e)
	}
	if _, _, e := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, uintptr(rfd), unix.LANDLOCK_RESTRICT_SELF_TSYNC, 0); e != 0 {
		return fmt.Errorf("chatserver: landlock restrict (every thread): %w", errors.Join(e, errNoTSync))
	}
	return nil
}

var errNoTSync = errors.New("this build uses cgo, and the kernel cannot restrict every thread at once")
