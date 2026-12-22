package host

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/stevegeek/lever/internal/apply"
	"github.com/stevegeek/lever/internal/backend"
	"github.com/stevegeek/lever/internal/backend/registry"
	"github.com/stevegeek/lever/internal/brokerctl"
	"github.com/stevegeek/lever/internal/cli"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/httpjson"
	"github.com/stevegeek/lever/internal/jail"
	"github.com/stevegeek/lever/internal/podmanrt"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/progress"
	"github.com/stevegeek/lever/internal/retry"
	"github.com/stevegeek/lever/internal/state"
	"github.com/stevegeek/lever/internal/termsafe"
	"github.com/stevegeek/lever/internal/wire"
)

// projectKey is an instance's project name: the jail mount's basename,
// which names its containers (jail.ContainerName).
func projectKey(jailMount string) string { return filepath.Base(jailMount) }

// detachedSelfCmd re-execs this binary in its own session (Setsid, no
// controlling TTY), with stdout and stderr appended to outLog so a bind failure
// or panic stays inspectable.
//
// The log's parent is created here: on a fresh apply the state dir is only
// made by EnsureKeys inside the child, too late for this open.
//
// The child runs in configPath's directory: the broker's supervised tools
// inherit it, and config load checks a relative tool path against the
// instance root.
func detachedSelfCmd(self, outLog, configPath string, env []string, args ...string) (*exec.Cmd, *os.File, error) {
	abs, err := filepath.Abs(configPath)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: config path: %w", args[0], err)
	}
	if err := os.MkdirAll(filepath.Dir(outLog), 0o700); err != nil {
		return nil, nil, fmt.Errorf("%s: log dir: %w", args[0], err)
	}
	f, err := os.OpenFile(outLog, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: out log: %w", args[0], err)
	}
	cmd := exec.Command(self, append(args, abs)...)
	cmd.Dir = filepath.Dir(abs)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout = f
	cmd.Stderr = f
	return cmd, f, nil
}

func brokerServeCmd(self, configPath, outLog, aliasV4, runUser, runUID string) (*exec.Cmd, *os.File, error) {
	return detachedSelfCmd(self, outLog, configPath, []string{
		"LEVER_HOST_ALIAS_IP=" + aliasV4,
		"LEVER_JAIL_USER=" + runUser,
		"LEVER_JAIL_UID=" + runUID,
	}, "broker", "serve")
}

// remoteServeCmd adds no env: the proxy resolves its jail identity on its
// first dial (jailPrefixFn in remote.go).
func remoteServeCmd(self, configPath, outLog string) (*exec.Cmd, *os.File, error) {
	return detachedSelfCmd(self, outLog, configPath, nil, "remote", "serve")
}

// logFunc is the sink for apply's user-facing lines. A nil logFunc prints to
// stderr.
type logFunc func(format string, args ...any)

func (f logFunc) printf(format string, args ...any) {
	if f == nil {
		logLine(os.Stderr, format, args...)
		return
	}
	f(format, args...)
}

// logLine sanitizes every line (termsafe.Sanitize): the arguments wrap jail
// errors such as podman's stderr. Lines are serialized because the
// manager start logs its progress from another goroutine.
func logLine(w io.Writer, format string, args ...any) {
	line := termsafe.Sanitize(fmt.Sprintf(format, args...))
	logLineMu.Lock()
	defer logLineMu.Unlock()
	fmt.Fprintln(w, line)
}

var logLineMu sync.Mutex

// remoteController owns the apply-time remote-proxy lifecycle. The spawn is
// fire-and-forget, but Start waits until the proxy has bound its listener, so
// a startup failure (a non-orbstack backend, a port already taken) fails the
// apply with the last line of state.RemoteLog() quoted.
type remoteController struct {
	state      state.State
	configPath string
	selfExe    string // the binary re-exec'd as `remote serve`; see applyOpts.SelfExe
	port       int    // app.EffectiveRemotePort()
	// probeHost is the host of app.RemoteProbeAddr(); "" means 127.0.0.1.
	probeHost string
	version   string // this binary, for the reuse stamp
	// cfgHash is brokerctl.RemoteConfigHash, for the reuse stamp. It is read at
	// Start, so it covers what the run changed before.
	cfgHash func() string
	// startTimeout/startInterval bound the waits for bind and pid file; zero
	// means remoteProxyStartTimeout/Interval.
	startTimeout  time.Duration
	startInterval time.Duration
	log           logFunc // apply's user-facing line sink (applyWiring.log)
	// stateInTree reports whether the state directory, which holds the stamp
	// and remote.pid, is inside the tree. nil reads as inside.
	stateInTree func() bool
}

func newRemoteController(app *config.App, st state.State, configPath, selfExe string, log logFunc) *remoteController {
	return &remoteController{
		state:       st,
		configPath:  configPath,
		selfExe:     selfExe,
		port:        app.EffectiveRemotePort(),
		probeHost:   remoteProbeHost(app),
		version:     cli.VersionString(),
		cfgHash:     func() string { return brokerctl.RemoteConfigHash(app, st) },
		log:         log,
		stateInTree: func() bool { return brokerctl.StateInsideTree(app, st) },
	}
}

func (rc *remoteController) inTree() bool { return rc.stateInTree == nil || rc.stateInTree() }

func (rc *remoteController) addr() string {
	return net.JoinHostPort(cmp.Or(rc.probeHost, "127.0.0.1"), strconv.Itoa(rc.port))
}

// Start spawns `lever remote serve <config>` as a daemonized child.
//
// A proxy that is alive, listening on the configured port, this instance's
// `lever remote serve` (state.State.RemoteStatus), and stamped with this
// binary and remote config is reused; a duplicate would fail to bind and
// clobber remote.pid with a dead pid.
//
// The stamp check is required: the proxy caches its whole config at startup
// (ServeHost, the allowed-user set, the ports), so without it a security
// change such as enabling allowed_users would silently not take effect. The
// proxy must not grow an /epoch-style endpoint to compare against, since any
// listener of its own is reachable by whatever reaches the proxy; hence a
// host-side stamp file.
func (rc *remoteController) Start(ctx context.Context) error {
	hash := rc.cfgHash()
	if _, found, alive := rc.state.RemoteStatus(); found && alive {
		// With the state directory inside the tree the stamp is the agents' to
		// forge, so it vouches for nothing and the proxy is always replaced.
		if !rc.inTree() && rc.state.RemoteStampMatches(rc.version, hash) && tcpDial(rc.addr()) == nil {
			progress.From(ctx).Note("reused")
			return nil // already serving: this binary, this config, this port
		}
		// A live proxy that is not the one this config asks for is stopped first, or
		// the replacement cannot bind. This must stay outside the tcpDial check: a
		// changed remote.port makes the dial fail, and skipping the stop then would
		// leak the old proxy on the old port with remote.pid overwritten.
		rc.log.printf("lever: the remote proxy predates this binary or its remote config changed — restarting it")
		if err := brokerctl.StopRemoteProxy(rc.state); err != nil {
			return fmt.Errorf("restarting the remote proxy: %w", err)
		}
	}
	cmd, logf, err := remoteServeCmd(rc.selfExe, rc.configPath, rc.state.RemoteLog())
	if err != nil {
		return err
	}
	defer logf.Close()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("lever remote serve: %w", err)
	}
	child := watchChild(cmd.Process)
	if err := rc.awaitListening(ctx, child); err != nil {
		if !errors.Is(err, errChildGone) {
			// Alive but never listening (or the wait was cancelled): a
			// half-started proxy must not linger outside remote.pid's control.
			_ = cmd.Process.Kill()
			child.awaitExit(childReapTimeout)
		}
		return err
	}
	// A proxy with no matching stamp costs the next bring-up a restart, never
	// a stale process kept alive, so only a warning. A child that never wrote
	// remote.pid never bound the port: what answered the dial is another
	// process, which may enforce another config. With the state directory
	// inside the tree remote.pid is the agents' to write, so it decides
	// nothing there.
	if err := rc.awaitStamp(ctx, cmd.Process.Pid, hash); err != nil {
		if errors.Is(err, errRemoteProxyNotRecorded) && !rc.inTree() {
			_ = cmd.Process.Kill()
			child.awaitExit(childReapTimeout)
			return fmt.Errorf("lever remote serve: %w; another process may hold %s (see `lever doctor`)", err, rc.addr())
		}
		rc.log.printf("lever: the remote proxy runs, but it did not stamp this config (%v) — the next bring-up restarts it", err)
	}
	return nil
}

var errRemoteProxyNotRecorded = errors.New("the new proxy never recorded itself in remote.pid, so it is not the one serving the port")

// awaitStamp waits until remote.pid names pid and the proxy has stamped the
// config apply converged. The proxy is the stamp's only writer: it records
// the config it loaded, which an edit made since this apply hashed it would
// make another.
func (rc *remoteController) awaitStamp(ctx context.Context, pid int, hash string) error {
	timeout := cmp.Or(rc.startTimeout, remoteProxyStartTimeout)
	interval := cmp.Or(rc.startInterval, remoteProxyStartInterval)
	var last error
	recorded := false
	err := retry.Until(ctx, int(timeout/interval)+1, interval, func() (bool, error) {
		got, err := state.ReadPID(rc.state.RemotePID())
		switch {
		case err != nil:
			last = err
		case got != pid:
			last = fmt.Errorf("%s names pid %d, not the new proxy %d", rc.state.RemotePID(), got, pid)
		case !rc.state.RemoteStampMatches(rc.version, hash):
			recorded = true
			last = errors.New("the proxy has not stamped the remote config this apply converged")
		default:
			return true, nil
		}
		return false, nil
	})
	if errors.Is(err, retry.ErrExhausted) {
		if !recorded {
			return fmt.Errorf("after %s: %w: %w", timeout, errRemoteProxyNotRecorded, last)
		}
		return fmt.Errorf("after %s: %w", timeout, last)
	}
	return err
}

// remoteProxyStartTimeout/Interval are the default bounds on the waits for the
// spawned proxy to bind and to write its pid file. Both are host loopback
// operations that happen before the proxy touches the jail.
const (
	remoteProxyStartTimeout  = 5 * time.Second
	remoteProxyStartInterval = 50 * time.Millisecond
)

var errChildGone = errors.New("child exited")

// childReapTimeout bounds the wait for a killed child to be reaped.
const childReapTimeout = 5 * time.Second

// watchedChild is a spawned daemon whose exit this process notices. Its one
// goroutine is the only caller of Process.Wait: an exited child that nobody
// reaps stays a zombie, and signal 0 still reaches a zombie, so probing with
// it never saw a child that died at once. A child that keeps running leaves
// the goroutine blocked until this process exits, which reaps nothing early
// and keeps nothing else alive.
type watchedChild struct {
	proc   *os.Process
	exited chan struct{} // closed once the child has exited and been reaped
}

func watchChild(p *os.Process) *watchedChild {
	c := &watchedChild{proc: p, exited: make(chan struct{})}
	go func() {
		_, _ = p.Wait()
		close(c.exited)
	}()
	return c
}

// gone reports whether the child has exited.
func (c *watchedChild) gone() bool {
	select {
	case <-c.exited:
		return true
	default:
		return false
	}
}

// awaitExit waits up to d for the child to exit; it reports whether it did.
func (c *watchedChild) awaitExit(d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-c.exited:
		return true
	case <-t.C:
		return false
	}
}

// awaitListening fails the apply when the spawned proxy does not bind (a port
// already taken), quoting the log's tail: the child owns that file and this
// process never sees its stderr. A listener alone is not enough: child must
// still be alive, since another process (a leaked older proxy) may hold the
// port, and stamping then would record a config nothing enforces.
func (rc *remoteController) awaitListening(ctx context.Context, child *watchedChild) error {
	timeout := cmp.Or(rc.startTimeout, remoteProxyStartTimeout)
	interval := cmp.Or(rc.startInterval, remoteProxyStartInterval)
	attempts := int(timeout/interval) + 1
	err := retry.Until(ctx, attempts, interval, func() (bool, error) {
		if child.gone() {
			return false, errChildGone
		}
		return tcpDial(rc.addr()) == nil, nil
	})
	if err == nil {
		return nil
	}
	if !errors.Is(err, errChildGone) && !errors.Is(err, retry.ErrExhausted) {
		return err // the apply's own ctx ended
	}
	if tail := lastLogLine(rc.state.RemoteLog()); tail != "" {
		return fmt.Errorf("%w on %s: %s (see %s)",
			errRemoteProxyNotListening, rc.addr(), tail, rc.state.RemoteLog())
	}
	return fmt.Errorf("%w on %s — see %s",
		errRemoteProxyNotListening, rc.addr(), rc.state.RemoteLog())
}

func lastLogLine(path string) string { return lastFileLine(path, 4<<10) }

// applySignalContext returns a context that SIGINT or SIGTERM cancels, so the
// step in flight fails and its cleanup runs. Without it a signal kills lever
// at once, mid-step. The first signal restores the default action, so a second
// Ctrl-C still kills lever. stop must be called.
func applySignalContext(parent context.Context) (ctx context.Context, stop func()) {
	ctx, stop = signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		<-ctx.Done()
		stop()
	}()
	return ctx, stop
}

// preBringupChecks is what `lever apply`, `lever up` and `lever reload` run
// once they hold the lifecycle lock and before they change anything else:
// restate the remote-exposure warnings, fence the remote logins (write the
// grants, and stop the proxy when remote access is off) before anything that
// can refuse, then refuse a contact login the agents cannot yet tell from
// lever (checkContactGate) and name each agent session a contact would reach
// on an old skill. A refusal leaves the broker and the agents as they were.
func preBringupChecks(cmd *cobra.Command, app *config.App, st state.State) error {
	// Chat state this version does not read refuses before anything
	// starts (design 5.3).
	if err := brokerctl.CheckChatState(app, st); err != nil {
		return err
	}
	printRemoteWarnings(cmd, app)
	if err := fenceNow(app, st); err != nil {
		return err
	}
	if err := checkContactGate(app, st); err != nil {
		return err
	}
	printContactSessionWarnings(cmd, app, st)
	if line := brokerctl.ChatServerChange(app, st); line != "" {
		fmt.Fprintln(cmd.ErrOrStderr(), "warning: "+line)
	}
	if line := identityMovedWarning(st); line != "" {
		fmt.Fprintln(cmd.ErrOrStderr(), "warning: "+line)
	}
	return nil
}

func newApplyCmd(bf BackendFactory) *cobra.Command {
	var dryRun bool
	var progressMode string
	var lockWait time.Duration
	c := &cobra.Command{
		Use:   "apply [CONFIG]",
		Args:  cobra.MaximumNArgs(1),
		Short: "Bring an agent-manager application up from a config",
		RunE: func(cmd *cobra.Command, args []string) (err error) {
			path, app, err := loadAppPath(args)
			if err != nil {
				return err
			}
			if err := refuseLever1x(stateFor(path), !dryRun); err != nil {
				return err
			}
			if dryRun {
				if p, ok := registry.ProfileFor(app.Backend); ok {
					cmd.Printf("backend: %s\n", p.Summary())
				}
				if err := brokerctl.CheckChatState(app, stateFor(path)); err != nil {
					return err
				}
				printRemoteWarnings(cmd, app)
				if err := checkContactGate(app, stateFor(path)); err != nil {
					return err
				}
				printContactSessionWarnings(cmd, app, stateFor(path))
				for _, s := range apply.Plan(app, apply.PlanOpts{}) {
					if s.TarPath != "" {
						cmd.Printf("  %-16s %s (from %s)\n", s.Kind, s.Target, s.TarPath)
						continue
					}
					cmd.Printf("  %-16s %s\n", s.Kind, s.Target)
				}
				return nil
			}
			unlock, err := lockLifecycle(cmd.Context(), app, stateFor(path), "lever apply", lockWait, lockNotice(cmd))
			if err != nil {
				return err
			}
			defer unlock()
			run, pctx, err := startBringup(cmd, app, stateFor(path), "apply", progressMode)
			if err != nil {
				return err
			}
			defer run.finishOnReturn(&err)
			if err := preBringupChecks(cmd, app, stateFor(path)); err != nil {
				return err
			}
			if msg := stage1StoreNotice(stateFor(path)); msg != "" {
				run.rep.Log(msg)
			}
			ctx, stop := applySignalContext(pctx)
			defer stop()
			run.rep.Group("jail", 0)
			w, err := buildApplyDeps(ctx, app, path, bf, applyOpts{Cmd: cmd, Rep: run.rep, Locked: true})
			if err != nil {
				return err
			}
			if err := apply.Run(ctx, app, w.deps, apply.PlanOpts{}); err != nil {
				return err
			}
			recordConverge(app, stateFor(path), "apply", w.log)
			run.finish(nil)
			cmd.Printf("application %q is up.\n", app.Name)
			return nil
		},
	}
	c.Flags().BoolVar(&dryRun, "dry-run", false, "print the bring-up plan and exit")
	c.Flags().StringVar(&progressMode, "progress", "", progressFlagUsage)
	addLockWaitFlag(c, &lockWait, 0)
	return c
}

// brokerReusable reports whether a running broker's /epoch identity matches
// this binary and broker config. A broker that reports empty identity fields
// mismatches, so it is restarted rather than trusted.
func brokerReusable(got wire.EpochResponse, wantVersion, wantHash string) bool {
	return got.Version == wantVersion && got.ConfigHash == wantHash
}

// brokerController owns the apply-time broker lifecycle: spawning `lever
// broker serve`, polling it healthy, and minting the manager's one-time
// bootstrap ticket. Its methods back the like-named Deps funcs, and Rearm
// combines them for the re-arm-on-create path. Built after EnsureUp and
// HostAliasV4 have resolved the run user and host alias.
type brokerController struct {
	app        *config.App // EffectiveJailPort, ManagerCN, ConfigHash, Tree (Rearm)
	state      state.State // pid file, out log, CA cert, StopBroker
	configPath string      // passed to `lever broker serve`
	adminURL   string      // http://127.0.0.1:<admin port>
	aliasV4    string      // resolved host-alias IP (LEVER_HOST_ALIAS_IP for the child)
	brokerHost string      // host agents dial the broker by (IP if resolved, else hostname)
	runUser    string      // in-machine run user for the broker child
	runUID     string      // in-machine run uid for the broker child
	selfExe    string      // the binary re-exec'd as `broker serve`; see applyOpts.SelfExe
	log        logFunc     // apply's user-facing line sink (applyWiring.log)
	// admin's timeout bounds every /epoch and /bootstrap call, so a wedged broker
	// cannot hang an apply step whose ctx has no deadline.
	admin *http.Client
	// stage stages a re-armed ticket (Deps.StageManagerTicket); nil stages
	// into the tree (the broker-only plan).
	stage func(ctx context.Context, m apply.BootstrapMaterial) error
}

const brokerAdminTimeout = 5 * time.Second

// Start spawns `lever broker serve <config>` as a daemonized child.
//
// A broker already serving is reused only when it is this instance's and
// matches this binary and broker config; otherwise it is stopped and a new one
// spawned, since a duplicate would fail to bind and clobber broker.pid with a
// dead pid. Another instance's broker on the same ports is never stopped or
// used: apply fails and names the ports to change (judgeRunningBroker).
func (bc *brokerController) Start(ctx context.Context) error {
	ours, err := bc.state.EnsureInstanceID()
	if err != nil {
		return err
	}
	probeCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	// Anything but a decodable epoch 200 means no lever broker is serving. Something
	// else holding a port makes the child's bind fail, which Healthy reports.
	if er, err := readBrokerIdentity(probeCtx, bc.admin, bc.adminURL); err == nil {
		switch judgeRunningBroker(er, ours, cli.VersionString(), brokerctl.ConfigHash(bc.app)) {
		case brokerReuse:
			progress.From(ctx).Note("reused")
			return nil // same instance, binary and broker config; keep the process + PID
		case brokerRefuse:
			return foreignBrokerError(bc.app.EffectiveAdminPort(), er, ours)
		}
		bc.log.printf("lever: broker predates this binary or its tool config changed — restarting it (was %q)", er.Version)
		if err := brokerctl.StopBroker(bc.state); err != nil {
			return fmt.Errorf("stopping the stale broker before restart: %w", err)
		}
		// StopBroker stops only the process broker.pid names. A broker still answering
		// once the port had time to fall silent was not that process; the health check
		// must not adopt it, so refuse.
		still, ok := bc.stillAnswering(ctx, brokerQuietWait)
		if err := ctx.Err(); err != nil {
			return err // a cancelled probe proves nothing: spawn nothing
		}
		if ok {
			if still.InstanceID == ours {
				return fmt.Errorf("this instance's broker still answers on 127.0.0.1:%d after the stop: %s names another process or none; stop the broker by hand (find it with lsof -nP -iTCP:%d -sTCP:LISTEN), then run this again",
					bc.app.EffectiveAdminPort(), stateRel(bc.state, bc.state.PID()), bc.app.EffectiveAdminPort())
			}
			return fmt.Errorf("a broker still answers on 127.0.0.1:%d after this instance's broker was stopped: %w",
				bc.app.EffectiveAdminPort(), foreignBrokerError(bc.app.EffectiveAdminPort(), still, ours))
		}
	}
	cmd, logf, err := brokerServeCmd(bc.selfExe, bc.configPath, bc.state.OutLog(), bc.aliasV4, bc.runUser, bc.runUID)
	if err != nil {
		return err
	}
	defer logf.Close()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("lever broker serve: %w", err)
	}
	return nil
}

// brokerHealthTimeout bounds Healthy's poll on the wall clock, since each probe
// can itself take up to brokerAdminTimeout.
const (
	brokerHealthTimeout  = 10 * time.Second
	brokerHealthInterval = 200 * time.Millisecond
)

// Healthy polls GET /epoch until this instance's broker, with this binary's
// version and this config's hash, answers or brokerHealthTimeout elapses. Any
// other broker answering fails at once rather than being adopted: minting from
// another instance's broker would hand this manager the wrong broker.
func (bc *brokerController) Healthy(ctx context.Context) error {
	ours, err := bc.state.ReadInstanceID()
	if err != nil {
		return fmt.Errorf("broker health: %w", err)
	}
	pollCtx, cancel := context.WithTimeout(ctx, brokerHealthTimeout)
	defer cancel()
	wantV, wantH := cli.VersionString(), brokerctl.ConfigHash(bc.app)
	var last error
	err = retry.Until(pollCtx, 0, brokerHealthInterval, func() (bool, error) {
		got, gerr := readBrokerIdentity(pollCtx, bc.admin, bc.adminURL)
		if gerr != nil {
			last = gerr
			return false, nil
		}
		if err := heldBrokerErr(got, ours, wantV, wantH, bc.app.EffectiveAdminPort()); err != nil {
			return false, err
		}
		return true, nil
	})
	if err != nil && ctx.Err() == nil && pollCtx.Err() != nil {
		return fmt.Errorf("broker did not become healthy within %s (last err: %v); if another process holds 127.0.0.1:%d or 127.0.0.1:%d, the broker could not bind it: see %s",
			brokerHealthTimeout, last, bc.app.EffectiveJailPort(), bc.app.EffectiveAdminPort(), stateRel(bc.state, bc.state.OutLog()))
	}
	return err
}

// Mint obtains the one-time manager enrolment ticket from /bootstrap plus the
// CA PEM. A 403 means the single-use latch was already consumed and is returned
// as apply.ErrBootstrapLatched, which a re-apply tolerates.
func (bc *brokerController) Mint(ctx context.Context) (apply.BootstrapMaterial, error) {
	var result wire.BootstrapResponse
	switch err := httpjson.Post(ctx, bc.admin, bc.adminURL+wire.PathBootstrap, nil, &result); {
	case err == nil:
	case httpjson.Status(err) == http.StatusForbidden:
		return apply.BootstrapMaterial{}, apply.ErrBootstrapLatched
	default:
		return apply.BootstrapMaterial{}, fmt.Errorf("broker /bootstrap: %w", err)
	}
	caPEM, err := os.ReadFile(bc.state.CACert())
	if err != nil {
		return apply.BootstrapMaterial{}, fmt.Errorf("reading broker CA cert: %w", err)
	}
	return apply.BootstrapMaterial{
		Ticket:    result.Ticket,
		BrokerCA:  string(caPEM),
		BrokerURL: fmt.Sprintf("https://%s:%d", bc.brokerHost, bc.app.EffectiveJailPort()),
		AgentCN:   bc.app.ManagerCN(),
		Claude:    bc.app.ManagerClaude(),
	}, nil
}

// Rearm backs Deps.RearmBootstrap: a start with no fresh ticket would find
// the single-use latch spent. It restarts the broker to re-arm the latch
// (the CA and signing keys are on disk, so existing certs and tokens keep
// working), waits for health, mints, and stages the result as
// Deps.StageManagerTicket does (bc.stage); with none (the broker-only plan)
// into app.Tree/.lever/bootstrap.json.
func (bc *brokerController) Rearm(ctx context.Context) error {
	if err := brokerctl.StopBroker(bc.state); err != nil {
		return fmt.Errorf("stopping the broker to re-arm its bootstrap latch: %w", err)
	}
	if err := bc.Start(ctx); err != nil {
		return fmt.Errorf("restarting the broker to re-arm its bootstrap latch: %w", err)
	}
	if err := bc.Healthy(ctx); err != nil {
		return fmt.Errorf("waiting for the re-armed broker to become healthy: %w", err)
	}
	m, err := bc.Mint(ctx)
	if err != nil {
		return fmt.Errorf("minting bootstrap material from the re-armed broker: %w", err)
	}
	stage := bc.stage
	if stage == nil {
		stage = func(_ context.Context, m apply.BootstrapMaterial) error {
			return apply.StageBootstrapMaterial(bc.app.Tree, m)
		}
	}
	if err := stage(ctx, m); err != nil {
		return fmt.Errorf("staging re-armed bootstrap material: %w", err)
	}
	return nil
}

// applyWiring is what buildApplyDeps resolved for one apply. Its methods are
// the Deps closures that need more than a one-line forward.
type applyWiring struct {
	deps apply.Deps
	b    backend.Backend
	// pr is the one podman runtime, the manager's included; nil for a
	// broker-only plan.
	pr    *podmanrt.Runtime
	app   *config.App
	jr    proc.Runner
	state state.State
	// instanceID names the instance (state.EnsureInstanceID).
	instanceID string
	// brokerHost is what agents dial the host by:
	// the host-alias IP when the backend has one. Under closed-internet egress DNS
	// is dropped; the IP is allowlisted and is a SAN on the broker cert.
	brokerHost string
	cmd        *cobra.Command // for Log; nil ⇒ stderr
	// rep, when set, takes the Log lines so they print above its live line.
	rep *progress.Reporter
}

type applyOpts struct {
	// Cmd wires Deps.Log; nil means stderr.
	Cmd *cobra.Command
	// Rep is the bring-up's progress list; nil prints Log lines directly.
	Rep *progress.Reporter
	// Locked: the command holds the lifecycle lock for its whole run, so
	// Deps.ManagerLock is apply.HeldManagerLock. Otherwise it is nil and
	// apply.EnsureManager refuses.
	Locked bool
	// BrokerOnly: the VM acceptance gate's plan, which starts no manager, so
	// no runtime is built and the ticket goes into the tree.
	BrokerOnly bool
	// SelfExe is the executable re-exec'd as `broker serve` / `remote serve`;
	// empty means os.Args[0]. Tests must set it: under `go test` os.Args[0] is the
	// test binary, and the Setsid child outlives the run with nothing to reap it.
	SelfExe string
}

// buildApplyDeps wires the live dependencies for apply.Run. It calls EnsureUp
// first so the run user and uid are known before the jail runner is built;
// that is why the plan has no jail-up step.
func buildApplyDeps(ctx context.Context, app *config.App, configPath string, bf BackendFactory, opts applyOpts) (*applyWiring, error) {
	// Every command that converges (up, apply, reload, the conversation and
	// manager verbs) refuses a 1.x install before the jail is touched.
	if err := refuseLever1x(stateFor(configPath), true); err != nil {
		return nil, err
	}
	// The manager's record would be manager-writable inside the tree: refuse
	// before the jail is touched.
	if !opts.BrokerOnly {
		if err := refuseStateInTree(app, stateFor(configPath)); err != nil {
			return nil, err
		}
	}
	b, err := bringUpBackend(ctx, app, bf, stateFor(configPath), (&applyWiring{cmd: opts.Cmd, rep: opts.Rep}).log)
	if err != nil {
		return nil, err
	}
	jr := b.JailRunner()
	if err := refuseLever1xGuest(ctx, jr); err != nil {
		return nil, err
	}

	st := stateFor(configPath)
	w := &applyWiring{b: b, app: app, jr: jr, state: st, cmd: opts.Cmd, rep: opts.Rep}
	if w.instanceID, err = st.EnsureInstanceID(); err != nil {
		return nil, err
	}
	aliasV4 := b.HostAliasV4()
	w.brokerHost = cmp.Or(aliasV4, b.HostToolAlias())
	selfExe := cmp.Or(opts.SelfExe, os.Args[0])

	bc := &brokerController{
		app:        app,
		state:      st,
		configPath: configPath,
		adminURL:   fmt.Sprintf("http://127.0.0.1:%d", app.EffectiveAdminPort()),
		aliasV4:    aliasV4,
		brokerHost: w.brokerHost,
		runUser:    b.RunUser(),
		runUID:     b.RunUID(),
		selfExe:    selfExe,
		log:        w.log,
		admin:      &http.Client{Timeout: brokerAdminTimeout},
	}

	rc := newRemoteController(app, st, configPath, selfExe, w.log)

	w.deps = w.newDeps(bc, rc)
	if opts.Locked {
		w.deps.ManagerLock = apply.HeldManagerLock
	}
	if !opts.BrokerOnly {
		// The instance id is made above, so the runtime is never nil here.
		pr, err := brokerctl.HostRuntime(app, st, jr, b.RunUID(), w.instanceID, aliasV4)
		if err != nil {
			return nil, err
		}
		if pr == nil {
			return nil, errors.New("internal error: no agent runtime after the instance id was made")
		}
		w.wireManager(pr)
		bc.stage = w.deps.StageManagerTicket
	}
	return w, nil
}

// refuseStateInTree refuses a command that would run the manager while the
// state directory is inside the tree: the manager mounts the tree
// read-write and could rewrite its own record there.
func refuseStateInTree(app *config.App, st state.State) error {
	inside, err := brokerctl.StateInsideTreeErr(app, st)
	if err != nil {
		return fmt.Errorf("%w (%v)", brokerctl.ErrStateInTree, err)
	}
	if inside {
		return brokerctl.ErrStateInTree
	}
	return nil
}

// bringUpBackend brings the jail up so the run user and host alias are known
// before anything is built over the jail runner.
func bringUpBackend(ctx context.Context, app *config.App, bf BackendFactory, st state.State, warn logFunc) (backend.Backend, error) {
	machine := machineName(app.Name)
	b, err := bf(app.Backend, machine)
	if err != nil {
		return nil, err
	}
	cfg := backendConfigFor(app, machine)
	cfg.Warn = warn
	if st.Dir != "" {
		cfg.HWEFailStamp = st.HWEFailStamp()
		// An agent could read, forge or delete them there.
		if !brokerctl.StateInsideTree(app, st) {
			cfg.GuestLogDir = st.GuestLogs()
		} else {
			warn("jail: warning: the state directory (%s) is inside the tree the agents mount, so lever saves no copy of the VM's console logs", state.DirName)
		}
	}
	if err := b.EnsureUp(ctx, cfg); err != nil {
		return nil, err
	}
	return b, nil
}

func backendConfigFor(app *config.App, machine string) backend.Config {
	return backend.Config{
		MachineName:    machine,
		ProjectTree:    app.Tree,
		AllowedPorts:   app.EffectiveAllowedPorts(),
		ClosedInternet: app.ClosedInternetEgress(),
		Disk:           app.Disk,
		CPUs:           app.CPUs,
		Memory:         app.Memory,
		NestedVirt:     app.NestedVirt,
		HostSwap:       app.HostSwap,
		GuestKernel:    app.EffectiveGuestKernel(),
		GuestProfile:   app.EffectiveGuestProfile(),
	}
}

func (w *applyWiring) newDeps(bc *brokerController, rc *remoteController) apply.Deps {
	b, st := w.b, w.state
	d := apply.Deps{
		LoadImage: b.LoadImage,
		// ImageLoaded skips a re-import when the jail holds the same image ID.
		// Fail-open in the backend, so a check failure just loads.
		ImageLoaded:    b.ImageLoaded,
		LoadImageTar:   b.LoadImageTar,
		ImageLoadedTar: b.ImageLoadedTar,
		// Every tag in an image_tar archive is held to the registry allowlist, not
		// only the configured ref.
		ImageTagPolicy: w.app.Security.ImageTagPolicy(),
		// Best-effort: the step logs and never fails on error.
		PruneImages: b.PruneJailImages,
		// WarmImage builds podman's id-mapped layer copy before the first agent
		// start needs it. Best-effort.
		WarmImage:    b.WarmJailImage,
		Fingerprints: stepFingerprints(w.app, st),
		JailMount:    b.MountDest(),

		StartBroker:          bc.Start,
		BrokerHealthy:        bc.Healthy,
		MintManagerBootstrap: bc.Mint,

		RearmBootstrap: bc.Rearm,

		// StopRemoteProxy needs no controller: teardown is by pid file.
		StartRemoteProxy: rc.Start,
		AutostartWorker: func(ctx context.Context, worker string) error {
			return autostartWorker(ctx, w.app, st, worker)
		},
		StopRemoteProxy: func(context.Context) error { return brokerctl.StopRemoteProxy(st) },
		FenceRemoteLogins: func(context.Context) error {
			return fenceRemoteLogins(w.app, st, func() error { return brokerctl.StopRemoteProxy(st) })
		},
		// BeginSession records the manager's fresh starts for the contact gate (see
		// sessionrec and remoteContactSession).
		BeginSession: func(agent string) func() error {
			return brokerctl.BeginSession(w.app, st, cli.VersionString(), agent)
		},
		// A new session lever starts on its own (a stopped manager's resume)
		// does not carry the last session's skill over to a skill the
		// manager may have written since.
		FenceUnattendedSession: func(agent string) error {
			return brokerctl.FenceUnattendedSession(w.app, st, cli.VersionString(), agent)
		},
		// InspectContainerMounts and CheckLiveMounts let apply warn when a manager
		// it kept running lacks the manager.read_only mounts the config asks for
		// now; a start checks its own mounts in podmanrt.
		InspectContainerMounts: func(ctx context.Context, ref string) ([]jail.Mount, error) {
			return jail.ContainerMounts(ctx, b.JailRunner(), ref)
		},
		CheckLiveMounts: func(ctx context.Context, ref string, want []jail.LiveMount) ([]jail.LiveMountProblem, error) {
			return jail.ContainerLiveMounts(ctx, b.JailRunner(), ref, want)
		},
		ProbeContainerDevice: func(ctx context.Context, ref, path string) (bool, error) {
			return jail.ContainerHasCharDevice(ctx, b.JailRunner(), ref, path)
		},
		ReadClaudeSettings: jail.AgentProbe{R: b.JailRunner()}.ClaudeSettings,
		AgentSession:       jail.AgentProbe{R: b.JailRunner()},
		// ContainerRunning asks podman itself.
		ContainerRunning: func(ctx context.Context, ref string) (bool, error) {
			return jail.ContainerRunning(ctx, b.JailRunner(), ref)
		},

		Log:      w.log,
		StepTail: w.stepTail,
	}
	wireImageBuilds(&d, b, st)
	return d
}

// wireImageBuilds gives the build-image step its collaborators: the jail
// builds, and the agents' records say which built images are in use.
func wireImageBuilds(d *apply.Deps, b backend.Backend, st state.State) {
	ib, ok := b.(backend.ImageBuilder)
	if !ok {
		return
	}
	d.BuildImage = func(ctx context.Context, r apply.BuildRequest) (string, error) {
		return ib.BuildImage(ctx, jail.BuildSpec{Ref: r.Ref, Base: r.Base, Dir: r.Dir, Containerfile: r.Containerfile, Args: r.Args, Digest: r.Digest})
	}
	d.ImageHeld = ib.ImageHeld
	d.ListBuiltImages = ib.ListBuiltImages
	d.RemoveImage = ib.RemoveBuiltImage
	d.BuildLogDir = st.ImageBuildLogs()
	d.UsedImages = func() ([]string, error) {
		store, err := podmanrt.OpenStore(st.RuntimeAgents(), st.RuntimeLock())
		if err != nil {
			return nil, err
		}
		f, err := store.Load()
		if err != nil {
			return nil, err
		}
		var out []string
		for _, r := range f.Agents {
			out = append(out, r.Image)
		}
		return out, nil
	}
}

// wireManager wires the manager's lifecycle on the one podman runtime pr:
// its verbs, its record and the ticket staged in its start directory in the
// guest. Only lever up and apply build it,
// with the config in hand, so only they write the record's shape.
func (w *applyWiring) wireManager(pr *podmanrt.Runtime) {
	name, jr := w.app.Name, w.jr
	w.pr = pr
	w.deps.ManagerVerbs = pr
	w.deps.ManagerRecord = brokerctl.ManagerRecord(pr, name)
	w.deps.StageManagerTicket = managerTicketStager(jr, name)
}

// managerTicketStager stages the manager's enrolment ticket in its start
// directory in the guest (mounted read-only into its container only),
// never in the tree.
func managerTicketStager(jr proc.Runner, name string) func(ctx context.Context, m apply.BootstrapMaterial) error {
	return func(ctx context.Context, m apply.BootstrapMaterial) error {
		raw, err := json.Marshal(m)
		if err != nil {
			return fmt.Errorf("encoding the enrolment ticket: %w", err)
		}
		return jail.StageWorkerTicket(ctx, jr, name, raw)
	}
}

// stepFingerprints is the lifecycle record's step fingerprints, or nil (a
// converge skips nothing) with the state directory inside the tree, where an
// agent could forge them.
func stepFingerprints(app *config.App, st state.State) apply.StepFingerprints {
	if brokerctl.StateInsideTree(app, st) {
		return nil
	}
	return lifecycleSteps{st}
}

type lifecycleSteps struct{ st state.State }

func (l lifecycleSteps) Matches(step, inputs string) bool { return l.st.StepMatches(step, inputs) }
func (l lifecycleSteps) Record(step, inputs string) error {
	return l.st.RecordStep(step, inputs, time.Now())
}
func (l lifecycleSteps) Forget(step string) error { return l.st.ForgetStep(step) }

// convergeDigest is the config a bring-up converges on, as lever loaded it.
func convergeDigest(app *config.App) string { return state.HashJSON(app) }

// convergeNotice says, before up, what changed since the last bring-up that
// ran the whole plan: up converges on the config as it is now, so an edit
// takes effect without an apply, and this keeps that visible. "" when
// nothing changed, nothing is recorded, or the state directory is inside
// the tree (where an agent could write the record).
func convergeNotice(app *config.App, st state.State) string {
	if brokerctl.StateInsideTree(app, st) {
		return ""
	}
	l, err := st.LoadLifecycle()
	if err != nil || l.LastConverge == nil {
		return ""
	}
	last := l.LastConverge
	var changed []string
	if last.Config != convergeDigest(app) {
		changed = append(changed, "the config")
	}
	if last.Version != cli.VersionString() {
		changed = append(changed, "the lever binary")
	}
	if len(changed) == 0 {
		return ""
	}
	return fmt.Sprintf("lever: %s changed since the last bring-up (`lever %s`, %s); this up applies it",
		strings.Join(changed, " and "), termsafe.Sanitize(last.By), last.At.Local().Format("2006-01-02 15:04 MST"))
}

// recordConverge notes a bring-up that ran the whole plan, for the next
// one's convergeNotice and for the chat page's manager runs, which refuse
// a config or binary that differs from it (configApplied). A failure only
// warns: with no record those runs refuse, which is the safe side.
func recordConverge(app *config.App, st state.State, by string, log func(string, ...any)) {
	if brokerctl.StateInsideTree(app, st) {
		return
	}
	if err := st.RecordConverge(by, convergeDigest(app), cli.VersionString(), time.Now()); err != nil {
		log("lever: warning: could not record this bring-up in %s: %v", st.LifecycleFile(), err)
	}
}

// log prints user-facing lines on the command's stderr, or os.Stderr when cmd
// is nil.
func (w *applyWiring) log(format string, args ...any) {
	if w.rep != nil {
		w.rep.Log(fmt.Sprintf(format, args...))
		return
	}
	if w.cmd != nil {
		logLine(w.cmd.ErrOrStderr(), format, args...)
		return
	}
	logLine(os.Stderr, format, args...)
}
