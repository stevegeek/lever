package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// maxUnclaimed bounds the statuses kept for reaped processes nobody waits
// for yet (orphans re-parented to init, mostly). An agent that forks many
// can only push its own statuses out.
const maxUnclaimed = 4096

// reaper owns every wait in init. As PID 1 (or a child subreaper) init must
// reap whatever is re-parented to it, with wait4(-1), and that would steal
// the status exec.Cmd.Wait waits for. So once the reaper runs, init starts
// children only through Start, which records the pid under the same lock
// the reaping takes: no status can be reaped before its pid is known.
type reaper struct {
	mu        sync.Mutex
	waits     map[int]chan syscall.WaitStatus
	unclaimed map[int]syscall.WaitStatus
	// foreign are watched pids that may not be init's to reap; they are
	// polled for existence.
	foreign map[int]bool
}

func newReaper() *reaper {
	return &reaper{
		waits:     map[int]chan syscall.WaitStatus{},
		unclaimed: map[int]syscall.WaitStatus{},
		foreign:   map[int]bool{},
	}
}

// Start starts argv with env and returns its pid and a channel that gets its
// status once. pgid puts it in a process group of its own.
func (r *reaper) Start(argv []string, env []string, pgid bool) (int, <-chan syscall.WaitStatus, error) {
	return r.start(argv, env, pgid, nil)
}

func (r *reaper) start(argv []string, env []string, pgid bool, files []*os.File) (int, <-chan syscall.WaitStatus, error) {
	if len(argv) == 0 {
		return 0, nil, errors.New("reaper: empty argv")
	}
	path, err := exec.LookPath(argv[0])
	if err != nil {
		return 0, nil, fmt.Errorf("reaper: %w", err)
	}
	if files == nil {
		files = []*os.File{nil, os.Stderr, os.Stderr}
	}
	if files[0] == nil {
		devnull, err := os.Open(os.DevNull)
		if err != nil {
			return 0, nil, err
		}
		defer devnull.Close()
		files[0] = devnull
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	p, err := os.StartProcess(path, argv, &os.ProcAttr{
		Env:   env,
		Files: files,
		Sys:   &syscall.SysProcAttr{Setpgid: pgid},
	})
	if err != nil {
		return 0, nil, fmt.Errorf("reaper: start %s: %w", argv[0], err)
	}
	pid := p.Pid
	_ = p.Release()
	ch := make(chan syscall.WaitStatus, 1)
	r.waits[pid] = ch
	return pid, ch, nil
}

// Watch returns a channel that gets pid's status once: for a process init
// did not start itself (the tmux server, which re-parents to init when its
// client exits). A pid already reaped is answered from the kept statuses;
// one that is not init's to reap is answered with status 0 once it is gone.
func (r *reaper) Watch(pid int) <-chan syscall.WaitStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	ch := make(chan syscall.WaitStatus, 1)
	if ws, ok := r.unclaimed[pid]; ok {
		delete(r.unclaimed, pid)
		ch <- ws
		return ch
	}
	r.waits[pid] = ch
	r.foreign[pid] = true
	return ch
}

// Run reaps on every signal from sig (SIGCHLD) and once a second, until ctx
// ends.
func (r *reaper) Run(ctx context.Context, sig <-chan os.Signal) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		r.reap()
		select {
		case <-ctx.Done():
			return
		case <-sig:
		case <-t.C:
		}
	}
}

// reap collects every exited child without blocking and hands each status
// to its waiter, or keeps it.
func (r *reaper) reap() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for {
		var ws syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &ws, syscall.WNOHANG, nil)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil || pid <= 0 {
			break
		}
		if ch, ok := r.waits[pid]; ok {
			ch <- ws
			delete(r.waits, pid)
			delete(r.foreign, pid)
			continue
		}
		if len(r.unclaimed) >= maxUnclaimed {
			for k := range r.unclaimed {
				delete(r.unclaimed, k)
				break
			}
		}
		r.unclaimed[pid] = ws
	}
	for pid := range r.foreign {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			r.waits[pid] <- 0
			delete(r.waits, pid)
			delete(r.foreign, pid)
		}
	}
}

// output runs argv and returns at most max bytes of its stdout and its exit
// status. It kills the process at the timeout.
func (r *reaper) output(argv, env []string, max int64, timeout time.Duration) ([]byte, int, error) {
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, 0, err
	}
	defer pr.Close()
	pid, done, err := r.start(argv, env, false, []*os.File{nil, pw, os.Stderr})
	pw.Close()
	if err != nil {
		return nil, 0, err
	}
	read := make(chan []byte, 1)
	go func() {
		var buf bytes.Buffer
		_, _ = io.Copy(&buf, io.LimitReader(pr, max))
		read <- buf.Bytes()
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var ws syscall.WaitStatus
	select {
	case ws = <-done:
	case <-timer.C:
		_ = syscall.Kill(pid, syscall.SIGKILL)
		<-done
		return nil, 0, fmt.Errorf("%s timed out after %s", argv[0], timeout)
	}
	// A grandchild may hold the pipe open; take what is there by now.
	_ = pr.SetReadDeadline(time.Now().Add(time.Second))
	out := <-read
	return out, statusCode(ws), nil
}

// run runs argv and returns its exit status, killing it at the timeout.
func (r *reaper) run(argv, env []string, timeout time.Duration) (int, error) {
	pid, done, err := r.Start(argv, env, false)
	if err != nil {
		return 0, err
	}
	select {
	case ws := <-done:
		return statusCode(ws), nil
	case <-time.After(timeout):
		_ = syscall.Kill(pid, syscall.SIGKILL)
		<-done
		return 0, fmt.Errorf("%s timed out after %s", argv[0], timeout)
	}
}

// statusCode is a wait status as a shell reports it.
func statusCode(ws syscall.WaitStatus) int {
	if ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return ws.ExitStatus()
}
