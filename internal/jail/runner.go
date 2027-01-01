// Package jail provides a proc.Runner that executes commands inside a jail
// via a backend-supplied argv prefix (["orb","-m",m,"-u",u] for OrbStack,
// ["limactl","shell",vm] for Lima) followed by `env [-C dir] K=V… cmd args`.
// GNU env needs no shell quoting. The host argv is readable by every local
// user, so no caller may put a secret in env or args.
package jail

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"

	"github.com/stevegeek/lever/v2/internal/proc"
)

var _ proc.Runner = (*Runner)(nil)

// Config is everything a Runner needs to reach one jail.
type Config struct {
	Host   proc.Runner // the prefix binary runs on the host
	Prefix []string
	UID    string // run-user uid, for XDG_RUNTIME_DIR
	// OutputLimit caps each of stdout and stderr of a command whose context
	// carries no cap of its own (proc.WithOutputLimit); 0 leaves it uncapped.
	OutputLimit int
}

type Runner struct {
	cfg Config
}

func New(cfg Config) *Runner {
	return &Runner{cfg: cfg}
}

func (r *Runner) jailEnv() []string {
	env := []string{
		"XDG_RUNTIME_DIR=/run/user/" + r.cfg.UID,
		"PATH=/usr/local/bin:/usr/bin:/bin",
	}
	return env
}

func envKVs(env map[string]string) []string {
	kvs := make([]string, 0, len(env))
	for k, v := range env {
		kvs = append(kvs, k+"="+v)
	}
	sort.Strings(kvs)
	return kvs
}

// argv is <prefix> env [-C dir] <jailEnv> K=V… cmd args.
func (r *Runner) argv(dir string, env map[string]string, name string, args []string) []string {
	argv := append([]string{}, r.cfg.Prefix...)
	argv = append(argv, "env")
	if dir != "" {
		argv = append(argv, "-C", dir)
	}
	argv = append(argv, r.jailEnv()...)
	argv = append(argv, envKVs(env)...)
	argv = append(argv, name)
	return append(argv, args...)
}

// A cap the caller set wins over cfg.OutputLimit, larger or smaller: a
// caller that legitimately reads more, such as a conversation capture, sets
// its own, and one that reads partial output at its cap (a log tail) gets it
// unchanged.
func (r *Runner) limitOutput(ctx context.Context) (context.Context, func(proc.Result, error) (proc.Result, error)) {
	if _, ok := proc.OutputLimit(ctx); ok || r.cfg.OutputLimit <= 0 {
		return ctx, keepResult
	}
	return proc.WithOutputLimit(ctx, r.cfg.OutputLimit), r.overLimitResult
}

func keepResult(res proc.Result, err error) (proc.Result, error) { return res, err }

// overLimitResult swaps the partial output of a command stopped at the
// default cap for one line naming the cap. Callers that never chose a cap
// may quote the output in their error, so the error says why it failed
// instead of carrying megabytes of guest text.
func (r *Runner) overLimitResult(res proc.Result, err error) (proc.Result, error) {
	if !errors.Is(err, proc.ErrOutputLimit) {
		return res, err
	}
	msg := fmt.Sprintf("the command's output passed lever's %d-byte limit for a jail command; it was killed", r.cfg.OutputLimit)
	return proc.Result{Stderr: msg, Code: res.Code}, err
}

func (r *Runner) Run(ctx context.Context, env map[string]string, name string, args ...string) (proc.Result, error) {
	return r.RunIn(ctx, "", env, name, args...)
}

func (r *Runner) RunIn(ctx context.Context, dir string, env map[string]string, name string, args ...string) (proc.Result, error) {
	argv := r.argv(dir, env, name, args)
	ctx, done := r.limitOutput(ctx)
	return done(r.cfg.Host.Run(ctx, nil, argv[0], argv[1:]...))
}

func (r *Runner) RunStdin(ctx context.Context, stdin io.Reader, env map[string]string, name string, args ...string) (proc.Result, error) {
	argv := r.argv("", env, name, args)
	ctx, done := r.limitOutput(ctx)
	return done(r.cfg.Host.RunStdin(ctx, stdin, nil, argv[0], argv[1:]...))
}

// AttachArgv builds the host argv to exec an interactive command inside the
// jail; a TTY handover cannot go through the Runner. inner must carry no
// secret: the host argv is readable by every local user.
func (r *Runner) AttachArgv(inner []string) []string {
	return slices.Concat(r.cfg.Prefix, []string{"env"}, r.jailEnv(), inner)
}
