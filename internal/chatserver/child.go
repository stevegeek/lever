package chatserver

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"net"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/stevegeek/lever/v2/internal/identity"
)

// The chat server as a child process. Its parent
// (the broker, or the hub) binds every listener, holds the socket's lock
// for its own life, and starts the child with:
//
//	fd 0  a pipe from the parent; end of file means the parent is gone
//	fd 1, 2  the chat log
//	fd 3  the Unix listener (Socket.File)
//	fd 4  a pipe the child reads once to end of file and closes: the
//	      Handoff (WriteHandoff), the parent closing its end after the write
//	fd 5  the TCP listener, on a hub with chat.serve only (ChildOptions.TCP)
//	working directory: the store, the one place the child may write
//
// Nothing secret is in the argument list or the environment. The child
// refuses an environment or a descriptor beyond these, takes its
// descriptors, sets no-new-privileges and not-dumpable, applies its
// sandbox to the store and tests it, reads fd 4 (watching fd 0 from the
// start), and serves (RunChild).
//
// The filter (sandbox_linux.go) keeps a compromised child from leaving a
// process behind that keeps fds 3 and 5 (and, on a hub, serves with the
// stable key). Where there is none (no seccomp, another arch, another
// system; the status says so) that is the parent's to stop before it
// starts another child on the same listeners: a process group is not
// enough (setsid leaves it), so it ends the child's whole cgroup, or
// binds new listeners rather than reuse ones another process may hold.

// The descriptors a child gets.
const (
	ChildUnixFD    = 3
	ChildHandoffFD = 4
	ChildTCPFD     = 5
)

// SandboxMode is what a child does when its sandbox is not enforced.
type SandboxMode string

const (
	// SandboxRequire: the child refuses to serve without an enforced
	// sandbox that passed its self-test.
	SandboxRequire SandboxMode = "require"
	// SandboxBest: the child applies what the kernel has, serves either
	// way, and says which in GET /v1/status.
	SandboxBest SandboxMode = "best"
)

// SandboxStatus is what a process's sandbox enforces. The zero value is no
// sandbox.
type SandboxStatus struct {
	// ABI is the Landlock ABI version of the domain; 0 for none.
	ABI int
	// Net: every TCP bind and connect is denied.
	Net bool
	// Scoped: signals and abstract Unix sockets outside the domain are
	// out of reach.
	Scoped bool
	// Sockets: the seccomp filter is in force. The process can make no
	// socket (so no bind or connect of any protocol), use no io_uring,
	// reach no other process, make no process and run no program.
	Sockets bool
	// Missing says why a layer is not in force: absent here, or the
	// error it failed with. "" when every layer is.
	Missing string
}

// Enforced reports a sandbox in force: a Landlock domain.
func (s SandboxStatus) Enforced() bool { return s.ABI > 0 }

// String is the status as doctor and GET /v1/status show it.
func (s SandboxStatus) String() string {
	out := "unavailable"
	if s.Enforced() {
		out = "landlock " + strconv.Itoa(s.ABI) + ": the store only"
		if s.Net {
			out += ", no TCP bind or connect"
		}
	}
	switch {
	case s.Sockets:
		out += ", no new sockets or processes"
	case s.Enforced() && !s.Net:
		out += ", network open"
	}
	if s.Enforced() {
		if s.Scoped {
			out += ", signals scoped"
		} else {
			out += ", signals not scoped"
		}
	}
	if s.Missing != "" {
		out += " (" + s.Missing + ")"
	}
	return out
}

// joinWhy joins two of Missing's causes.
func joinWhy(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	return a + "; " + b
}

// Served is one instance a hub's child serves on its TCP listener.
type Served struct {
	Pin identity.Pin
	// Quota is nil for DefaultQuota.
	Quota *Quota
}

// Handoff is what a parent hands its child on fd 4: the server's private
// key, the supervising instance's id and public key, and the served list
// (a hub's chat.serve; empty for a local server). It holds a private key:
// never log or keep it.
type Handoff struct {
	Server     *identity.Identity
	Supervisor identity.Pin
	Served     []Served
}

// maxHandoff bounds what a child reads from fd 4: the served list at
// MaxInstances, with room to spare.
const maxHandoff = 64 << 10

type handoffJSON struct {
	V          int          `json:"v"`
	ServerID   string       `json:"server_id"`
	ServerSeed string       `json:"server_seed"`
	Supervisor pinJSON      `json:"supervisor"`
	Served     []servedJSON `json:"served"`
}

type pinJSON struct {
	ID  string `json:"id"`
	Key string `json:"key"`
}

type servedJSON struct {
	pinJSON
	Quota *Quota `json:"quota,omitempty"`
}

func pinOfJSON(p pinJSON) (identity.Pin, error) {
	k, err := base64.StdEncoding.Strict().DecodeString(p.Key)
	if err != nil || len(k) != ed25519.PublicKeySize || base64.StdEncoding.EncodeToString(k) != p.Key {
		return identity.Pin{}, errors.New("chatserver: the handoff holds a key that is not one")
	}
	return identity.Pin{ID: p.ID, Key: ed25519.PublicKey(k)}, nil
}

// WriteHandoff writes h to w, the parent's end of the child's fd 4. The
// parent closes w after it. It clears the copies it can; encoding/json and
// the base64 string keep others until they are collected, so a local
// parent drops the server's private key after the handoff (it needs the
// pin only).
func WriteHandoff(w io.Writer, h Handoff) error {
	if h.Server == nil {
		return errors.New("chatserver: a handoff needs the server's key")
	}
	seed := h.Server.Seed()
	f := handoffJSON{V: 1, ServerID: h.Server.ID(), ServerSeed: base64.StdEncoding.EncodeToString(seed),
		Supervisor: pinJSON{ID: h.Supervisor.ID, Key: base64.StdEncoding.EncodeToString(h.Supervisor.Key)},
		Served:     []servedJSON{}}
	clear(seed)
	for _, s := range h.Served {
		f.Served = append(f.Served, servedJSON{pinJSON: pinJSON{ID: s.Pin.ID, Key: base64.StdEncoding.EncodeToString(s.Pin.Key)}, Quota: s.Quota})
	}
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	defer clear(b)
	if len(b) > maxHandoff {
		return errors.New("chatserver: the served list is too long for a handoff")
	}
	if _, err := w.Write(b); err != nil {
		return fmt.Errorf("chatserver: write the handoff: %w", err)
	}
	return nil
}

// ReadHandoff reads one handoff from r to end of file, strictly. It checks
// the shape only; New checks how the keys stand to each other.
func ReadHandoff(r io.Reader) (Handoff, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxHandoff+1))
	defer clear(b)
	if err != nil {
		return Handoff{}, fmt.Errorf("chatserver: read the handoff: %w", err)
	}
	if len(b) > maxHandoff {
		return Handoff{}, errors.New("chatserver: the handoff is too long")
	}
	var f handoffJSON
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil || f.V != 1 {
		return Handoff{}, errors.New("chatserver: the handoff is not one this version writes")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Handoff{}, errors.New("chatserver: data after the handoff")
	}
	seed, err := base64.StdEncoding.Strict().DecodeString(f.ServerSeed)
	defer clear(seed)
	if err != nil {
		return Handoff{}, errors.New("chatserver: the handoff's server key is not one")
	}
	h := Handoff{}
	if h.Server, err = identity.FromSeed(f.ServerID, seed); err != nil {
		return Handoff{}, fmt.Errorf("chatserver: the handoff's server key: %w", err)
	}
	if h.Supervisor, err = pinOfJSON(f.Supervisor); err != nil {
		return Handoff{}, err
	}
	for _, s := range f.Served {
		p, err := pinOfJSON(s.pinJSON)
		if err != nil {
			return Handoff{}, err
		}
		h.Served = append(h.Served, Served{Pin: p, Quota: s.Quota})
	}
	return h, nil
}

// Config is the server config of h: the supervising instance and its key,
// the server's key, and the served list with its quotas.
func (h Handoff) Config() Config {
	cfg := Config{Server: h.Server, Local: h.Supervisor.ID, SupervisorKey: h.Supervisor.Key}
	for _, s := range h.Served {
		cfg.Pins = append(cfg.Pins, s.Pin)
		if s.Quota != nil {
			if cfg.Quotas == nil {
				cfg.Quotas = map[string]Quota{}
			}
			cfg.Quotas[s.Pin.ID] = *s.Quota
		}
	}
	return cfg
}

// ChildOptions is what a child learns from its argument list: nothing
// secret.
type ChildOptions struct {
	// Instance is the supervising instance; the handoff must name it.
	Instance string
	// TCP: fd 5 holds the TCP listener (a hub with chat.serve).
	TCP bool
	// Sandbox is what to do without an enforced sandbox; "" is
	// SandboxRequire.
	Sandbox SandboxMode
	// Name and Description are the text of the server's card.
	Name, Description string
	// Probes are files outside the store the sandbox must refuse to open
	// (the identity file), each of which must exist: SandboxSelfTest.
	Probes []string
	// Stdin is fd 0; nil is os.Stdin. Its end of file ends the child.
	Stdin io.Reader
}

// handoffWait bounds the read of fd 4: a parent that keeps the pipe's
// write end open does not hold the child at the read.
const handoffWait = 5 * time.Second

// childEnvAllowed are the environment variables a child may have: the Go
// runtime's own settings and the zone. Nothing else of its parent's
// environment reaches it.
var childEnvAllowed = map[string]bool{
	"GODEBUG": true, "GOGC": true, "GOMEMLIMIT": true, "GOMAXPROCS": true, "GOTRACEBACK": true, "GORACE": true, "TZ": true,
}

// checkChildEnv refuses an environment with anything outside
// childEnvAllowed, naming the variable and never its value.
func checkChildEnv() error {
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if !childEnvAllowed[name] {
			return fmt.Errorf("chatserver: the environment holds %q; a child is started with none of its parent's environment", name)
		}
	}
	return nil
}

// RunChild is the chat server child: it checks it was given its
// descriptors and nothing else (checkChildFDs) and no environment, takes
// the descriptors, hardens and sandboxes itself and tests the sandbox
// against o.Probes, reads its key, and serves until ctx ends or its
// standard input closes. It refuses to serve when the sandbox mode
// requires a sandbox that is not enforced, or one that fails its
// self-test.
func RunChild(ctx context.Context, o ChildOptions) error {
	if err := checkChildEnv(); err != nil {
		return err
	}
	if err := checkChildFDs(o.TCP); err != nil {
		return err
	}
	unixLn, tcpLn, handoff, err := childFiles(o.TCP)
	if err != nil {
		return err
	}
	closeAll := func() {
		_ = unixLn.Close()
		if tcpLn != nil {
			_ = tcpLn.Close()
		}
	}
	sb, err := SandboxSelfTest(o.Sandbox, o.Probes...)
	if err != nil {
		_ = handoff.Close()
		closeAll()
		return err
	}
	// The parent's end of file ends the child from here on, the read of
	// the handoff included.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stdin := o.Stdin
	if stdin == nil {
		stdin = os.Stdin
	}
	go func() {
		_, _ = io.Copy(io.Discard, stdin)
		cancel()
		_ = handoff.SetReadDeadline(time.Now())
	}()
	_ = handoff.SetReadDeadline(time.Now().Add(handoffWait))
	h, err := ReadHandoff(handoff)
	// fd 4 is read once: closed whatever it held.
	_ = handoff.Close()
	if err != nil {
		closeAll()
		return err
	}
	if h.Supervisor.ID != o.Instance {
		closeAll()
		return errors.New("chatserver: the handoff names another supervising instance than --instance")
	}
	cfg := h.Config()
	cfg.Name, cfg.Description, cfg.Sandbox = o.Name, o.Description, sb.String()
	cfg.SupervisorPID = os.Getppid()
	if o.TCP {
		limitMemory()
	}
	srv, err := New(cfg, Listeners{Unix: unixLn, TCP: tcpLn})
	if err != nil {
		closeAll()
		return err
	}
	slog.Info("chat server: serving", "sandbox", sb.String(), "central", tcpLn != nil)
	return srv.Serve(ctx)
}

// hubMemory is the Go memory limit of a hub's child: hubCache, its indexes
// and the replies being written, with less garbage kept than by default, so
// the process stays under 64 MiB while it reads full rooms. It is a target
// the collector works to, not a cap.
const hubMemory = 48 << 20

// limitMemory sets hubMemory, unless GOMEMLIMIT set another limit.
func limitMemory() {
	if debug.SetMemoryLimit(-1) == math.MaxInt64 {
		debug.SetMemoryLimit(hubMemory)
	}
}

// childFiles takes fds 3, 4 and, with tcp, 5. Each listener must be a
// listening socket of its kind. The descriptors themselves are closed: the
// listeners hold duplicates, and the handoff is the returned file, made
// non-blocking so its read takes a deadline.
func childFiles(tcp bool) (unixLn, tcpLn net.Listener, handoff *os.File, err error) {
	take := func(fd int, name string) (net.Listener, error) {
		if v, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_ACCEPTCONN); err != nil || v == 0 {
			return nil, fmt.Errorf("chatserver: descriptor %d (%s) is not a listening socket", fd, name)
		}
		f := os.NewFile(uintptr(fd), name)
		if f == nil {
			return nil, fmt.Errorf("chatserver: descriptor %d (%s) is not open", fd, name)
		}
		defer f.Close()
		ln, err := net.FileListener(f)
		if err != nil {
			return nil, fmt.Errorf("chatserver: descriptor %d (%s): %w", fd, name, err)
		}
		return ln, nil
	}
	if unixLn, err = take(ChildUnixFD, "unix listener"); err != nil {
		return nil, nil, nil, err
	}
	if _, ok := unixLn.(*net.UnixListener); !ok {
		_ = unixLn.Close()
		return nil, nil, nil, errors.New("chatserver: descriptor 3 is not a Unix listener")
	}
	if tcp {
		if tcpLn, err = take(ChildTCPFD, "tcp listener"); err != nil {
			_ = unixLn.Close()
			return nil, nil, nil, err
		}
		if _, ok := tcpLn.(*net.TCPListener); !ok {
			_ = unixLn.Close()
			_ = tcpLn.Close()
			return nil, nil, nil, errors.New("chatserver: descriptor 5 is not a TCP listener")
		}
	}
	if err := unix.SetNonblock(ChildHandoffFD, true); err != nil {
		_ = unixLn.Close()
		if tcpLn != nil {
			_ = tcpLn.Close()
		}
		return nil, nil, nil, errors.New("chatserver: descriptor 4 (the handoff) is not open")
	}
	return unixLn, tcpLn, os.NewFile(ChildHandoffFD, "handoff"), nil
}

// SandboxSelfTest hardens this process (no new privileges, not dumpable)
// and sandboxes it to the working directory (applySandbox), then tests
// what it claims, on several threads at once: with Landlock, opening the
// root, the parent of the working directory and each of probes (the
// identity file) must be refused with a permission error, so a probe that
// does not exist fails the test; with the filter, every thread has it and
// it refuses a socket, io_uring, a process and a program (probeThread) and
// a TCP bind; with either, a TCP connect. With SandboxRequire (or ""), a
// sandbox that is not enforced, or a layer the kernel has and refused, is
// an error; with SandboxBest it is the status that says so. A sandbox that
// fails a test is an error in both modes.
func SandboxSelfTest(mode SandboxMode, probes ...string) (SandboxStatus, error) {
	if mode != SandboxRequire && mode != SandboxBest && mode != "" {
		return SandboxStatus{}, fmt.Errorf("chatserver: sandbox mode %q is not require or best", mode)
	}
	// time.Local reads the zone file once, on first use: before the
	// sandbox, which would refuse it.
	_, _ = time.Now().Zone()
	// One thread sets no-new-privileges and installs the filters, which
	// carry both to every thread.
	runtime.LockOSThread()
	herr := harden()
	sb, err := applySandbox(".")
	runtime.UnlockOSThread()
	if herr != nil {
		sb.Missing = joinWhy(sb.Missing, herr.Error())
	}
	if err := errors.Join(herr, err); err != nil {
		if mode != SandboxBest {
			return SandboxStatus{}, err
		}
		// What did apply stays in force, and the status says what.
		slog.Warn("chat server: a sandbox layer failed", "err", err)
	}
	if !sb.Enforced() && mode != SandboxBest {
		return sb, errors.New("chatserver: sandbox: " + sb.String() + ", and the mode requires one")
	}
	if err := probeSandbox(sb, probes); err != nil {
		return SandboxStatus{}, err
	}
	return sb, nil
}

// probeSandbox fails unless every probe is refused, on probeThreads
// threads at once.
func probeSandbox(sb SandboxStatus, probes []string) error {
	const probeThreads = 4
	errs := make([]error, probeThreads)
	var wg sync.WaitGroup
	for i := range probeThreads {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Each locked goroutine holds a thread of its own while the
			// others run.
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			errs[i] = probeOnce(sb, probes)
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

func probeOnce(sb SandboxStatus, probes []string) error {
	if err := probeThread(sb); err != nil {
		return err
	}
	if sb.Enforced() {
		for _, p := range append([]string{"/", ".."}, probes...) {
			f, err := os.Open(p)
			if err == nil {
				_ = f.Close()
				return fmt.Errorf("chatserver: sandbox self-test: %s could be opened", p)
			}
			// Only a refusal proves the sandbox: a probe that does not
			// exist proves nothing, and fails.
			if !errors.Is(err, fs.ErrPermission) {
				return fmt.Errorf("chatserver: sandbox self-test: %s: %w", p, err)
			}
		}
	}
	if sb.Sockets {
		// Go listens with MPTCP where it can, which Landlock's TCP rule
		// does not cover; the filter covers both.
		if ln, err := net.Listen("tcp", "127.0.0.1:0"); err == nil {
			_ = ln.Close()
			return errors.New("chatserver: sandbox self-test: a TCP port could be bound")
		} else if !errors.Is(err, fs.ErrPermission) {
			return fmt.Errorf("chatserver: sandbox self-test: a TCP bind: %w", err)
		}
	}
	if sb.Sockets || sb.Net {
		if c, err := net.DialTimeout("tcp", "127.0.0.1:1", time.Second); err == nil {
			_ = c.Close()
			return errors.New("chatserver: sandbox self-test: a TCP connect went through")
		} else if !errors.Is(err, fs.ErrPermission) {
			return fmt.Errorf("chatserver: sandbox self-test: a TCP connect: %w", err)
		}
	}
	return nil
}
