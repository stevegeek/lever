package agent

import (
	"context"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/stevegeek/lever/internal/wire"
)

// Exit codes of lever-agent init. 0 is a requested stop or a Claude that
// exited 0; any other status is Claude's own.
const (
	ExitBadStart  = 64 // start.json missing or invalid
	ExitBoot      = 65 // enrolment and harness configuration failed
	ExitProvision = 66 // Claude's first-run state could not be written
	ExitTmux      = 67 // tmux did not start
	ExitNoStatus  = 70 // the harness ended with no readable status
)

// bootTries is how often init tries boot before it gives up.
const bootTries = 3

// InitConfig drives Init. Paths come from the container's env in main; the
// rest are seams for tests and default when zero.
type InitConfig struct {
	StartPath, BootstrapPath, IDDir, Home string
	SettingsPath, ManagedSettingsPath     string
	LLMAuth                               string
	Workspace                             string // "/workspace"
	Log                                   func(format string, args ...any)

	// Seams for tests.
	Boot           func(context.Context, BootConfig) error // Boot
	MCPAdd         func(name string, argv ...string) error // nil skips registration
	ClaudeVersion  func() (string, error)                  // claude --version's output
	Tmux           string                                  // wire.AgentTmuxPath
	Self           string                                  // path of lever-agent
	Signals        <-chan os.Signal                        // SIGTERM, SIGINT
	Env            []string                                // os.Environ(); PATH is always wire.AgentPATH
	ExitPath       string                                  // HarnessExitPath
	GatewayAddr    string                                  // LocalGatewayAddr
	GatewayWait    time.Duration                           // 5 s
	BootRetryDelay time.Duration                           // 2 s
	Grace          time.Duration                           // 14 s for the tmux server on a stop
	KillAll        func()                                  // kill(-1, SIGKILL), as PID 1 only
}

func (c *InitConfig) defaults() {
	if c.Workspace == "" {
		c.Workspace = "/workspace"
	}
	if c.Log == nil {
		c.Log = func(string, ...any) {}
	}
	if c.Boot == nil {
		c.Boot = Boot
	}
	if c.ClaudeVersion == nil {
		c.ClaudeVersion = claudeVersion
	}
	if c.Tmux == "" {
		c.Tmux = wire.AgentTmuxPath
	}
	if c.Self == "" {
		c.Self = "lever-agent"
	}
	if c.Env == nil {
		c.Env = os.Environ()
	}
	// Whatever PATH the image or the container's env holds, init and
	// everything it starts run under the fixed one: it names no directory
	// the agent can write, so nothing in the persisted home stands in for a
	// program.
	c.Env = withEnv(c.Env, []string{"PATH=" + wire.AgentPATH})
	if c.ExitPath == "" {
		c.ExitPath = HarnessExitPath
	}
	if c.GatewayAddr == "" {
		c.GatewayAddr = LocalGatewayAddr
	}
	if c.GatewayWait == 0 {
		c.GatewayWait = 5 * time.Second
	}
	if c.BootRetryDelay == 0 {
		c.BootRetryDelay = 2 * time.Second
	}
	if c.Grace == 0 {
		c.Grace = 14 * time.Second
	}
	if c.KillAll == nil {
		c.KillAll = killAllAsPID1
	}
}

// killAllAsPID1 kills every process in the container, and does nothing
// unless this process is PID 1: anywhere else kill(-1) would reach every
// process of the user.
func killAllAsPID1() {
	if os.Getpid() == 1 {
		_ = syscall.Kill(-1, syscall.SIGKILL)
	}
}

// claudeVersion runs claude --version (before the reaper starts), by its
// absolute path.
func claudeVersion() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	guardTestExec(wire.AgentClaudePath)
	cmd := exec.CommandContext(ctx, wire.AgentClaudePath, "--version")
	cmd.Env = withEnv(os.Environ(), []string{"PATH=" + wire.AgentPATH})
	// A grandchild holding stdout open must not hang init.
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.Output()
	if len(out) > 256 {
		out = out[:256]
	}
	return string(out), err
}

// Init is `lever-agent init`, the container's PID 1 for a podman agent: it
// reads the start file, writes Claude's first-run state, boots (enrolment,
// settings, MCP registrations), starts the sidecars and the tmux session
// whose pane runs `lever-agent harness`, then reaps every child until the
// tmux server exits, and exits with Claude's status. See the stage 2 plan,
// section 1.5.
//
// First-run state is written before boot, not after: boot's
// `claude mcp add` creates ~/.claude.json when it is absent, and the
// baseline is for an absent file. Steps up to boot run commands through
// os/exec; after them the reaper owns every wait.
func Init(ctx context.Context, c InitConfig) int {
	c.defaults()
	logf := c.Log

	sf, err := LoadStartFile(c.StartPath)
	if err != nil {
		logf("bad start file, not starting: %v", err)
		return ExitBadStart
	}
	if pendingSignal(c.Signals) {
		return 0
	}
	if err := removeExitStatus(c.ExitPath); err != nil {
		logf("stale harness exit status not removed: %v", err)
	}

	version := ""
	if out, err := c.ClaudeVersion(); err != nil {
		logf("claude --version failed, version keys not written: %v", err)
	} else if version = ParseClaudeVersion(out); version == "" {
		logf("claude --version printed no version, version keys not written")
	}
	err = ProvisionClaude(ProvisionConfig{
		Home: c.Home, Workspace: c.Workspace, Instructions: sf.Instructions,
		ClaudeVersion: version, Log: logf,
	})
	if err != nil {
		logf("Claude first-run state not written: %v", err)
		return ExitProvision
	}

	bc := BootConfig{
		BootstrapPath:       c.BootstrapPath,
		IDDir:               c.IDDir,
		DiscoverTools:       true,
		SettingsPath:        c.SettingsPath,
		ManagedSettingsPath: c.ManagedSettingsPath,
		Log:                 logf,
		LLMAuth:             c.LLMAuth,
		MCPAdd:              c.MCPAdd,
	}
	// A stop asked for during boot cancels it: a hung broker call must not
	// outlast podman's stop timeout.
	bootCtx, bootCancel := context.WithCancel(ctx)
	stoppedInBoot, bootDone, watcherDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(watcherDone)
		select {
		case <-c.Signals:
			close(stoppedInBoot)
			bootCancel()
		case <-bootDone:
		}
	}()
	bootCode := -1
	for try := 1; ; try++ {
		if err = c.Boot(bootCtx, bc); err == nil {
			break
		}
		if bootCtx.Err() != nil {
			bootCode = 0
			break
		}
		logf("boot failed (try %d of %d): %v", try, bootTries, err)
		if try == bootTries {
			bootCode = ExitBoot
			break
		}
		select {
		case <-bootCtx.Done():
			bootCode = 0
		case <-time.After(c.BootRetryDelay):
		}
		if bootCode >= 0 {
			break
		}
	}
	close(bootDone)
	<-watcherDone
	bootCancel()
	select {
	case <-stoppedInBoot:
		logf("stop asked for during boot")
		return 0
	default:
	}
	if bootCode >= 0 {
		return bootCode
	}
	// The broker URL is read once, here; the sidecars get it on their
	// command line and never read the bootstrap, which holds the ticket.
	brokerURL := ""
	if bs, err := LoadBootstrap(c.BootstrapPath); err != nil {
		logf("bootstrap unreadable after boot, no sidecars: %v", err)
	} else if brokerURL = bs.BrokerURL; brokerURL == "" {
		logf("bootstrap names no broker, no sidecars")
	}

	if err := becomeSubreaper(); err != nil {
		logf("not a child subreaper: %v", err)
	}
	chld := make(chan os.Signal, 1)
	signal.Notify(chld, syscall.SIGCHLD)
	defer signal.Stop(chld)
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r := newReaper()
	go r.Run(rctx, chld)

	stopSidecars := func() {}
	if brokerURL != "" {
		guardTestExec(c.Self)
		stopSidecars = superviseSidecars(rctx, r,
			initSidecars(c.Self, c.IDDir, brokerURL, c.LLMAuth, c.SettingsPath), c.Env, logf)
		if !waitTCP(c.GatewayAddr, c.GatewayWait) {
			logf("gateway not accepting on %s after %s; starting Claude anyway", c.GatewayAddr, c.GatewayWait)
		}
	}
	if pendingSignal(c.Signals) {
		stopSidecars()
		return 0
	}

	env := withEnv(c.Env, harnessEnv)
	guardTestExec(c.Tmux)
	argv, err := tmuxStartArgv(c.Tmux, c.Self, c.Workspace)
	if err != nil {
		logf("%v", err)
		stopSidecars()
		return ExitTmux
	}
	// new-session prints the server's pid (-P -F '#{pid}') in the same
	// command, so a Claude that exits at once still leaves a pid to watch;
	// its status is then among the reaper's kept ones.
	out, code, err := r.output(argv, env, 64, 30*time.Second)
	serverPID := parsePID(out)
	if err != nil || code != 0 || serverPID <= 1 {
		logf("tmux did not start (status %d, pid %d): %v", code, serverPID, err)
		stopSidecars()
		return ExitTmux
	}
	logf("Claude started in tmux %s (server pid %d, mode %s)", tmuxTarget, serverPID, sf.Mode)
	serverDone := r.Watch(serverPID)

	select {
	case <-serverDone:
		stopSidecars()
		status := readExitStatus(c.ExitPath)
		logf("the harness ended; exiting %d", status)
		return status
	case s := <-c.Signals:
		logf("%v: stopping Claude", s)
	case <-ctx.Done():
		logf("stopping Claude")
	}

	// A requested stop: SIGTERM to the pane's process (the harness passes it
	// to Claude), the grace for the tmux server, then kill-server, then kill
	// everything.
	// The budget stays under podman's --stop-timeout 20: 1 s here, the
	// grace (14 s), 2 s for kill-server and 1 s after it. -t names the
	// session, so a renamed window does not hide the pane.
	out, _, err = r.output([]string{c.Tmux, "list-panes", "-t", TmuxSession, "-F", "#{pane_pid}"}, env, 256, time.Second)
	if pane := parsePID(out); err == nil && pane > 1 {
		_ = syscall.Kill(pane, syscall.SIGTERM)
	} else {
		logf("pane pid not readable: %v", err)
	}
	select {
	case <-serverDone:
	case <-time.After(c.Grace):
		logf("Claude did not stop within %s; killing the tmux server", c.Grace)
		if _, err := r.run([]string{c.Tmux, "kill-server"}, env, 2*time.Second); err != nil {
			logf("tmux kill-server: %v", err)
		}
		select {
		case <-serverDone:
		case <-time.After(time.Second):
		}
	}
	// As PID 1, KillAll ends the sidecars too, so stopping them after it
	// costs no time.
	c.KillAll()
	stopSidecars()
	return 0
}

// pendingSignal reports whether a stop was asked for already.
func pendingSignal(sigs <-chan os.Signal) bool {
	select {
	case <-sigs:
		return true
	default:
		return false
	}
}

// parsePID reads the first line of tmux's output as a pid; 0 when it is
// not one.
func parsePID(out []byte) int {
	line, _, _ := strings.Cut(string(out), "\n")
	n, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// waitTCP reports whether addr accepts a connection within wait.
func waitTCP(addr string, wait time.Duration) bool {
	deadline := time.Now().Add(wait)
	for {
		conn, err := net.DialTimeout("tcp", addr, 250*time.Millisecond)
		if err == nil {
			conn.Close()
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
}
