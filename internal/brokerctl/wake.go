package brokerctl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/stevegeek/lever/v2/internal/chatserver"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/fsutil"
	"github.com/stevegeek/lever/v2/internal/state"
)

// The wake commands of a hub that serves chat (chat.serve.instances[].wake):
// a message is stored for an agent of an instance that does not call, and
// the hub runs that instance's command, so that its host may be woken. The
// chat server child, whose sandbox lets it run no program, only says what waits
// (chatserver.Waiting). The command is the config's words as they are: no
// shell, and nothing of a message, a room or a person.

const (
	wakeEvery = 5 * time.Second
	// wakeGrace is how long the first message waits: an instance that runs
	// reads its rooms every 5 s.
	wakeGrace = 15 * time.Second
	// wakeSilent is how long an instance is silent before it counts as not
	// connected: one that runs says hello every 30 s (chatRemoteEvery), and
	// after an outage tries again within the same time, each try bounded.
	wakeSilent = time.Minute
	// WakeTimeout bounds one run.
	WakeTimeout = 30 * time.Second
	// maxWakeFile bounds the file read: MaxChatInstances entries fit.
	maxWakeFile = 64 << 10
)

// wakeEnv is what a wake command gets of the hub's environment.
var wakeEnv = []string{"PATH", "HOME", "USER", "LOGNAME", "LANG", "TMPDIR", "TZ"}

// The Results that are not the command's own.
const (
	WakeRunning = "running" // it has not ended
	WakeStopped = "stopped with the hub"
)

// Wake is the last run of an instance's wake command.
type Wake struct {
	At     time.Time `json:"at"`
	OK     bool      `json:"ok"`
	Result string    `json:"result"`
}

// waker runs the wake commands. run's goroutine owns nothing else: mu
// guards last and busy.
type waker struct {
	specs  map[string]config.ChatWake // by instance id
	names  map[string]string
	status func(context.Context) (chatserver.Status, error)
	path   string
	log    *slog.Logger

	every, grace, timeout time.Duration
	now                   func() time.Time

	mu   sync.Mutex
	last map[string]Wake
	busy map[string]bool
	wg   sync.WaitGroup
}

// newWaker is nil when no instance has a wake command.
func newWaker(app *config.App, st state.State, status func(context.Context) (chatserver.Status, error), log *slog.Logger) *waker {
	if !app.ServesChat() {
		return nil
	}
	w := &waker{specs: map[string]config.ChatWake{}, names: map[string]string{}, status: status, path: st.ChatWakes(), log: log,
		every: wakeEvery, grace: wakeGrace, timeout: WakeTimeout, now: time.Now, busy: map[string]bool{}}
	for _, in := range app.Chat.Serve.Instances {
		if in.Wake != nil {
			w.specs[in.Instance], w.names[in.Instance] = *in.Wake, in.Name
		}
	}
	if len(w.specs) == 0 {
		return nil
	}
	// The last runs count over a restart, for min_interval too.
	last, err := ReadWakes(st)
	if err != nil {
		log.Warn("wake: the last runs cannot be read; starting with none", "err", err)
	}
	w.last = map[string]Wake{}
	for id := range w.specs {
		if l, ok := last[id]; ok {
			w.last[id] = l
		}
	}
	return w
}

// run checks every few seconds until ctx ends, and then waits for the
// commands, which end with it.
func (w *waker) run(ctx context.Context) {
	defer w.wg.Wait()
	t := time.NewTicker(w.every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		sctx, cancel := context.WithTimeout(ctx, w.every)
		s, err := w.status(sctx)
		cancel()
		if err == nil { // a server that is down is the supervisor's to report
			w.pass(ctx, s.Waiting)
		}
	}
}

// pass starts the command of each instance that is due one.
func (w *waker) pass(ctx context.Context, waiting map[string]chatserver.Waiting) {
	for id, wt := range waiting {
		spec, ok := w.specs[id]
		if !ok || time.Duration(wt.First)*time.Second < w.grace || time.Duration(wt.Seen)*time.Second < wakeSilent ||
			time.Duration(wt.Last)*time.Second > chatserver.WaitKeep {
			continue
		}
		w.mu.Lock()
		now, last := w.now(), w.last[id].At
		// A last run in the future is a clock that was set back.
		due := !w.busy[id] && (last.IsZero() || last.After(now) || now.Sub(last) >= spec.EffectiveMinInterval())
		if due {
			w.busy[id] = true
			w.last[id] = Wake{At: now.UTC(), Result: WakeRunning}
			w.saveLocked()
		}
		w.mu.Unlock()
		if !due {
			continue
		}
		w.log.Info("wake: a message waits for an instance that does not call; running its wake command", "instance", id, "name", w.names[id])
		w.wg.Add(1)
		go func() {
			defer w.wg.Done()
			ok, result := runWake(ctx, spec.Command, w.timeout)
			w.mu.Lock()
			l := w.last[id]
			l.OK, l.Result = ok, result
			w.last[id] = l
			delete(w.busy, id)
			w.saveLocked()
			w.mu.Unlock()
			level := slog.LevelInfo
			if !ok {
				level = slog.LevelWarn
			}
			w.log.Log(context.Background(), level, "wake: the command ended", "instance", id, "name", w.names[id], "result", result)
		}()
	}
}

func (w *waker) saveLocked() {
	b, err := json.Marshal(w.last)
	if err == nil {
		err = fsutil.WriteFileAtomic(w.path, append(b, '\n'), 0o600)
	}
	if err != nil {
		w.log.Warn("wake: the last runs cannot be written", "err", err)
	}
}

// runWake runs argv once. Its output is dropped: it may hold what the
// command is trusted with. It and what it started in its process group end
// with it, at the timeout or with ctx.
func runWake(ctx context.Context, argv []string, timeout time.Duration) (ok bool, result string) {
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(rctx, argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = "/", []string{}
	for _, k := range wakeEnv {
		if v, ok := os.LookupEnv(k); ok {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	kill := func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.Cancel = kill
	if err := cmd.Start(); err != nil {
		return false, "could not start: " + boundedReason(err)
	}
	err := cmd.Wait()
	_ = kill()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return true, "exit 0"
	case ctx.Err() != nil:
		return false, WakeStopped
	case rctx.Err() != nil:
		return false, fmt.Sprintf("stopped after %s", timeout)
	case errors.As(err, &exit):
		return false, boundedReason(errors.New(exit.String())) // "exit status 7", "signal: killed"
	}
	return false, boundedReason(err)
}

// ReadWakes is the last run of each instance's wake command, by instance
// id; none when there is no file yet.
func ReadWakes(st state.State) (map[string]Wake, error) {
	f, err := os.Open(st.ChatWakes())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out map[string]Wake
	if err := json.NewDecoder(io.LimitReader(f, maxWakeFile)).Decode(&out); err != nil {
		return nil, fmt.Errorf("%s is malformed: %w", st.ChatWakes(), err)
	}
	return out, nil
}
