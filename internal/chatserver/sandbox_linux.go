//go:build linux

package chatserver

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The chat server child's sandbox on Linux (design 3.3) has two layers,
// applied and reported independently.
//
// Landlock: a domain in which the store (the working directory) is the one
// place the child may read or write; where the kernel has Landlock's
// network rule (ABI 4), every TCP bind and connect is denied; where it has
// scoping (ABI 6), the child may not signal a process outside its domain
// or reach an abstract Unix socket. Landlock does not cover metadata:
// stat, access and chdir still work on every path, so the child can learn
// that a file exists, its size, mode and times, but not open it.
//
// A seccomp filter (on amd64 and arm64, the release targets): the child
// needs no socket and no process of its own (it accepts on the listeners
// it was given), so the filter refuses every call that makes a socket,
// binds or connects one, or reaches another process's descriptors or
// memory, and io_uring, whose operations make and connect sockets without
// those calls. Landlock does not cover a Unix socket connected by path,
// UDP or MPTCP; the filter does. It also refuses fork, vfork, execve and
// any clone that makes a process rather than a thread, so a compromised
// child cannot leave a process behind that keeps the listeners after its
// parent ends it.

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

// landlockTSyncABI is the first Landlock ABI with
// LANDLOCK_RESTRICT_SELF_TSYNC (Linux 7.0).
const landlockTSyncABI = 8

// allThreads reports that syscall.AllThreadsSyscall works here: a build
// without cgo. A build with cgo (go test -race) answers ENOTSUP.
func allThreads() bool {
	_, _, e := syscall.AllThreadsSyscall(syscall.SYS_GETPID, 0, 0, 0)
	return e != syscall.ENOTSUP
}

// seccompFilters reports that the kernel takes a seccomp filter whose
// action is an errno.
func seccompFilters() bool {
	action := uint32(unix.SECCOMP_RET_ERRNO)
	_, _, e := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_GET_ACTION_AVAIL, 0, uintptr(unsafe.Pointer(&action)))
	return e == 0
}

// SandboxSupport is what a chat server child would get here, without
// applying anything: for doctor's row `chat sandbox`. Missing says why a
// layer is not available.
func SandboxSupport() SandboxStatus {
	return supportFor(landlockABI(), allThreads(), seccompArch() != 0 && seccompFilters())
}

func supportFor(abi int, allThreads, filter bool) SandboxStatus {
	st := SandboxStatus{Sockets: filter}
	var why []string
	switch {
	case abi == 0:
		why = append(why, "no Landlock")
	case abi < landlockTSyncABI && !allThreads:
		// Landlock restricts one thread per call; without
		// AllThreadsSyscall only its TSYNC flag reaches every thread.
		why = append(why, fmt.Sprintf("this build uses cgo, and Landlock below ABI %d cannot restrict every thread", landlockTSyncABI))
	default:
		st.ABI, st.Net, st.Scoped = abi, abi >= 4, abi >= 6
	}
	if !filter {
		why = append(why, "no seccomp filter")
	}
	st.Missing = strings.Join(why, "; ")
	return st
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

// denied are the system calls the filter refuses with EACCES on every
// arch it has, beside clone (a process, not a thread) and clone3.
var denied = append([]uintptr{
	// Sockets: make, bind, connect, listen, and io_uring, whose
	// operations do all of it without these calls.
	unix.SYS_SOCKET, unix.SYS_SOCKETPAIR, unix.SYS_BIND, unix.SYS_CONNECT, unix.SYS_LISTEN,
	unix.SYS_IO_URING_SETUP, unix.SYS_IO_URING_ENTER, unix.SYS_IO_URING_REGISTER,
	// The send calls and shutdown: shutdown(SHUT_RD) closes a TCP
	// listener, and sendto or sendmsg with MSG_FASTOPEN then connects it
	// without connect(2), past Landlock's connect rule. Go writes to a
	// connected stream with write and writev, and closes one with close.
	unix.SYS_SENDTO, unix.SYS_SENDMSG, unix.SYS_SENDMMSG, unix.SYS_SHUTDOWN,
	// Keyrings, which Landlock does not cover: the user's session
	// keyring is outside the store.
	unix.SYS_KEYCTL, unix.SYS_ADD_KEY, unix.SYS_REQUEST_KEY,
	// Another process's descriptors and memory.
	unix.SYS_PIDFD_GETFD, unix.SYS_PTRACE, unix.SYS_PROCESS_VM_READV, unix.SYS_PROCESS_VM_WRITEV,
	// New programs and namespaces.
	unix.SYS_EXECVE, unix.SYS_EXECVEAT, unix.SYS_UNSHARE, unix.SYS_SETNS,
}, deniedArch...)

// denySockets installs, on every thread (seccomp's TSYNC, which carries
// no-new-privileges too), a filter that refuses the calls in denied, any
// clone without CLONE_THREAD, and every system call of another arch (or
// of x32), with EACCES; and clone3 with ENOSYS, so a C library falls back
// to clone. Go's runtime makes its threads with clone and CLONE_THREAD.
func denySockets() error {
	arch := seccompArch()
	if arch == 0 {
		return errors.New("chatserver: seccomp: no filter for this arch")
	}
	const deny = unix.SECCOMP_RET_ERRNO | uint32(unix.EACCES)
	const nosys = unix.SECCOMP_RET_ERRNO | uint32(unix.ENOSYS)
	ld := func(off uint32) unix.SockFilter {
		return unix.SockFilter{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: off}
	}
	ret := func(k uint32) unix.SockFilter { return unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: k} }
	// After the checks: allow, deny, nosys, then clone's own check.
	// Classic BPF jumps forward only.
	n := len(denied)
	const head = 6 // instructions before the denied list
	allowAt := head + n
	denyAt, nosysAt, cloneAt := allowAt+1, allowAt+2, allowAt+3
	// jmp jumps from instruction at to jt when true, to jf when false
	// (absolute indexes; -1 is the next instruction).
	jmp := func(at int, op uint16, k uint32, jt, jf int) unix.SockFilter {
		rel := func(to int) uint8 {
			if to < 0 {
				return 0
			}
			return uint8(to - at - 1)
		}
		return unix.SockFilter{Code: unix.BPF_JMP | op | unix.BPF_K, K: k, Jt: rel(jt), Jf: rel(jf)}
	}
	// struct seccomp_data: nr at 0, arch at 4, args[0] at 16 (its low
	// half on both little-endian arches).
	prog := []unix.SockFilter{
		ld(4), // 0: arch
		jmp(1, unix.BPF_JEQ, arch, -1, denyAt),
		ld(0), // 2: nr
		jmp(3, unix.BPF_JGE, 0x40000000, denyAt, -1), // x32
		jmp(4, unix.BPF_JEQ, uint32(unix.SYS_CLONE), cloneAt, -1),
		jmp(5, unix.BPF_JEQ, uint32(unix.SYS_CLONE3), nosysAt, -1),
	}
	for i, nr := range denied {
		prog = append(prog, jmp(head+i, unix.BPF_JEQ, uint32(nr), denyAt, -1))
	}
	prog = append(prog,
		ret(unix.SECCOMP_RET_ALLOW), // allowAt
		ret(deny),                   // denyAt
		ret(nosys),                  // nosysAt
		ld(16),                      // cloneAt: the flags
		jmp(cloneAt+1, unix.BPF_JSET, unix.CLONE_THREAD, -1, cloneAt+3),
		ret(unix.SECCOMP_RET_ALLOW), // a thread
		ret(deny),                   // a process
	)
	fp := unix.SockFprog{Len: uint16(len(prog)), Filter: &prog[0]}
	r, _, e := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_TSYNC,
		uintptr(unsafe.Pointer(&fp)))
	runtime.KeepAlive(prog)
	if e != 0 {
		return fmt.Errorf("chatserver: seccomp: %w", e)
	}
	if r != 0 {
		// TSYNC names the thread it could not synchronise, and installs
		// the filter nowhere.
		return fmt.Errorf("chatserver: seccomp: thread %d could not be synchronised", r)
	}
	return nil
}

// applySandbox applies each layer SandboxSupport finds, independently:
// the filter (denySockets) and a Landlock domain whose one writable and
// readable place is dir. The caller has run harden on its locked thread.
// The status is what is in force, with Missing saying why the rest is
// not; the error is a layer the kernel has and refused.
func applySandbox(dir string) (SandboxStatus, error) {
	want := SandboxSupport()
	st := SandboxStatus{Missing: want.Missing}
	var errs []error
	if want.Sockets {
		if err := denySockets(); err != nil {
			errs = append(errs, err)
		} else {
			st.Sockets = true
		}
	}
	if want.ABI > 0 {
		if err := landlock(dir, want); err != nil {
			errs = append(errs, err)
		} else {
			st.ABI, st.Net, st.Scoped = want.ABI, want.Net, want.Scoped
		}
	}
	err := errors.Join(errs...)
	if err != nil {
		st.Missing = joinWhy(st.Missing, err.Error())
	}
	return st, err
}

// landlock puts the whole process into a domain of want's ABI whose one
// writable and readable place is dir.
func landlock(dir string, want SandboxStatus) error {
	abi := want.ABI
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
	if want.Net {
		// No rule allows a port: every TCP bind and connect is denied.
		attr.Access_net = unix.LANDLOCK_ACCESS_NET_BIND_TCP | unix.LANDLOCK_ACCESS_NET_CONNECT_TCP
	}
	if want.Scoped {
		attr.Scoped = unix.LANDLOCK_SCOPE_ABSTRACT_UNIX_SOCKET | unix.LANDLOCK_SCOPE_SIGNAL
	}
	// An older kernel reads a shorter struct and requires the rest zero,
	// which the fields it does not know are.
	rfd, _, e := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr), 0)
	if e != 0 {
		return fmt.Errorf("chatserver: landlock ruleset: %w", e)
	}
	defer unix.Close(int(rfd))
	d, err := unix.Open(dir, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("chatserver: landlock: open the store: %w", err)
	}
	defer unix.Close(d)
	rule := unix.LandlockPathBeneathAttr{Allowed_access: storeAccess & handled, Parent_fd: int32(d)}
	if _, _, e := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, rfd, unix.LANDLOCK_RULE_PATH_BENEATH,
		uintptr(unsafe.Pointer(&rule)), 0, 0, 0); e != 0 {
		return fmt.Errorf("chatserver: landlock rule: %w", e)
	}
	return restrictSelf(int(rfd))
}

// restrictSelf enters the domain on every thread of the process: through
// AllThreadsSyscall in a build without cgo, else with Landlock's TSYNC flag
// (ABI 8; SandboxSupport offers no Landlock to a cgo build below it).
func restrictSelf(rfd int) error {
	_, _, e := syscall.AllThreadsSyscall(unix.SYS_LANDLOCK_RESTRICT_SELF, uintptr(rfd), 0, 0)
	if e == 0 {
		return nil
	}
	if e != syscall.ENOTSUP {
		return fmt.Errorf("chatserver: landlock restrict: %w", e)
	}
	if _, _, e := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, uintptr(rfd), unix.LANDLOCK_RESTRICT_SELF_TSYNC, 0); e != 0 {
		return fmt.Errorf("chatserver: landlock restrict (every thread): %w", e)
	}
	return nil
}

// filterProbes are calls the filter must refuse, each with arguments the
// kernel itself would refuse with another errno (or, for socket, answer
// with a descriptor that is closed), so a probe never makes a process or
// runs a program when the filter is missing.
var filterProbes = []struct {
	name string
	nr   uintptr
	args func() [3]uintptr
	want syscall.Errno
}{
	{"socket", unix.SYS_SOCKET, func() [3]uintptr { return [3]uintptr{unix.AF_UNIX, unix.SOCK_STREAM | unix.SOCK_CLOEXEC, 0} }, unix.EACCES},
	// sv NULL: EFAULT without the filter.
	{"socketpair", unix.SYS_SOCKETPAIR, func() [3]uintptr { return [3]uintptr{unix.AF_UNIX, unix.SOCK_STREAM, 0} }, unix.EACCES},
	// fd -1: EBADF without the filter.
	{"connect", unix.SYS_CONNECT, func() [3]uintptr { return [3]uintptr{^uintptr(0), 0, 0} }, unix.EACCES},
	{"bind", unix.SYS_BIND, func() [3]uintptr { return [3]uintptr{^uintptr(0), 0, 0} }, unix.EACCES},
	{"sendto", unix.SYS_SENDTO, func() [3]uintptr { return [3]uintptr{^uintptr(0), 0, 0} }, unix.EACCES},
	{"sendmsg", unix.SYS_SENDMSG, func() [3]uintptr { return [3]uintptr{^uintptr(0), 0, 0} }, unix.EACCES},
	{"sendmmsg", unix.SYS_SENDMMSG, func() [3]uintptr { return [3]uintptr{^uintptr(0), 0, 0} }, unix.EACCES},
	{"shutdown", unix.SYS_SHUTDOWN, func() [3]uintptr { return [3]uintptr{^uintptr(0), 0, 0} }, unix.EACCES},
	// An unknown operation: EOPNOTSUPP without the filter.
	{"keyctl", unix.SYS_KEYCTL, func() [3]uintptr { return [3]uintptr{^uintptr(0) >> 33, 0, 0} }, unix.EACCES},
	// type NULL: EFAULT without the filter.
	{"add_key", unix.SYS_ADD_KEY, func() [3]uintptr { return [3]uintptr{0, 0, 0} }, unix.EACCES},
	{"request_key", unix.SYS_REQUEST_KEY, func() [3]uintptr { return [3]uintptr{0, 0, 0} }, unix.EACCES},
	// params NULL: EFAULT without the filter.
	{"io_uring_setup", unix.SYS_IO_URING_SETUP, func() [3]uintptr { return [3]uintptr{1, 0, 0} }, unix.EACCES},
	{"io_uring_enter", unix.SYS_IO_URING_ENTER, func() [3]uintptr { return [3]uintptr{^uintptr(0), 0, 0} }, unix.EACCES},
	{"io_uring_register", unix.SYS_IO_URING_REGISTER, func() [3]uintptr { return [3]uintptr{^uintptr(0), 0, 0} }, unix.EACCES},
	{"pidfd_getfd", unix.SYS_PIDFD_GETFD, func() [3]uintptr { return [3]uintptr{^uintptr(0), 0, 0} }, unix.EACCES},
	// An unknown flag: EINVAL without the filter.
	{"unshare", unix.SYS_UNSHARE, func() [3]uintptr { return [3]uintptr{1, 0, 0} }, unix.EACCES},
	{"setns", unix.SYS_SETNS, func() [3]uintptr { return [3]uintptr{^uintptr(0), 0, 0} }, unix.EACCES},
	// CLONE_SIGHAND without CLONE_VM: EINVAL without the filter.
	{"clone", unix.SYS_CLONE, func() [3]uintptr { return [3]uintptr{unix.CLONE_SIGHAND, 0, 0} }, unix.EACCES},
	// args NULL: EFAULT (or EINVAL) without the filter.
	{"clone3", unix.SYS_CLONE3, func() [3]uintptr { return [3]uintptr{0, 0, 0} }, unix.ENOSYS},
	// An empty path: ENOENT without the filter.
	{"execve", unix.SYS_EXECVE, func() [3]uintptr { return [3]uintptr{uintptr(unsafe.Pointer(&emptyPath[0])), 0, 0} }, unix.EACCES},
	// dirfd -1, an empty path, no AT_EMPTY_PATH: ENOENT without the filter.
	{"execveat", unix.SYS_EXECVEAT, func() [3]uintptr { return [3]uintptr{^uintptr(0), uintptr(unsafe.Pointer(&emptyPath[0])), 0} }, unix.EACCES},
}

var emptyPath = [1]byte{0}

// probeThread fails unless this thread has no-new-privileges and, with
// sb.Sockets, the filter, which refuses each of filterProbes.
func probeThread(sb SandboxStatus) error {
	if v, err := unix.PrctlRetInt(unix.PR_GET_NO_NEW_PRIVS, 0, 0, 0, 0); err != nil || v != 1 {
		return fmt.Errorf("chatserver: sandbox self-test: a thread without no-new-privileges (%d, %v)", v, err)
	}
	if !sb.Sockets {
		return nil
	}
	if v, err := unix.PrctlRetInt(unix.PR_GET_SECCOMP, 0, 0, 0, 0); err != nil || v != unix.SECCOMP_MODE_FILTER {
		return fmt.Errorf("chatserver: sandbox self-test: a thread without the filter (%d, %v)", v, err)
	}
	for _, p := range filterProbes {
		a := p.args()
		r, _, e := unix.Syscall(p.nr, a[0], a[1], a[2])
		runtime.KeepAlive(&emptyPath)
		if e == 0 {
			if p.nr == unix.SYS_SOCKET {
				_ = unix.Close(int(r))
			}
			return fmt.Errorf("chatserver: sandbox self-test: %s went through", p.name)
		}
		if e != p.want {
			return fmt.Errorf("chatserver: sandbox self-test: %s: %w, not refused by the filter", p.name, e)
		}
	}
	return nil
}

// checkChildFDs refuses a descriptor a child was not given: anything but
// 0 to 4, 5 with tcp, and the Go runtime's own (its poller's epoll and
// eventfd, and the cgroup CPU limit it reads, runtimeCgroupFile). Landlock does not restrict a descriptor already open, so a
// parent's leak would pass the sandbox whole. It runs before the sandbox,
// which refuses /proc.
func checkChildFDs(tcp bool) error {
	d, err := os.Open("/proc/self/fd")
	if err != nil {
		return fmt.Errorf("chatserver: list the descriptors: %w", err)
	}
	defer d.Close()
	names, err := d.Readdirnames(-1)
	if err != nil {
		return fmt.Errorf("chatserver: list the descriptors: %w", err)
	}
	own := int(d.Fd())
	for _, name := range names {
		fd, err := strconv.Atoi(name)
		if err != nil || fd == own || fd <= ChildHandoffFD || (tcp && fd == ChildTCPFD) {
			continue
		}
		link, _ := os.Readlink("/proc/self/fd/" + name)
		if link == "anon_inode:[eventpoll]" || link == "anon_inode:[eventfd]" || runtimeCgroupFile(fd) {
			continue
		}
		return fmt.Errorf("chatserver: descriptor %d (%s) is open; a child is given 0 to 4, and 5 with a TCP listener, only", fd, link)
	}
	return nil
}

// runtimeCgroupFile reports a descriptor open read-only on a cgroup file
// system: the CPU limit Go's runtime keeps open to size GOMAXPROCS.
func runtimeCgroupFile(fd int) bool {
	var fs unix.Statfs_t
	if unix.Fstatfs(fd, &fs) != nil || (fs.Type != unix.CGROUP2_SUPER_MAGIC && fs.Type != unix.CGROUP_SUPER_MAGIC) {
		return false
	}
	fl, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
	return err == nil && fl&unix.O_ACCMODE == unix.O_RDONLY
}
