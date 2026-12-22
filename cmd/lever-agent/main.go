// Command lever-agent is the in-jail capability helper: it enrols the agent's
// mTLS identity (the key is generated in the container and never leaves),
// serves the capability MCP tool, renews before expiry, and offers CLI verbs
// to mint, delegate and call capabilities.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/stevegeek/lever/internal/agent"
	"github.com/stevegeek/lever/internal/logging"
	"github.com/stevegeek/lever/internal/wire"
)

func main() { os.Exit(realMain(os.Args, os.Stderr)) }

// logVerbs run unattended (boot under init or the acceptance gate, the others
// as sidecars or as Claude Code's MCP server), so only the container log reads
// their stderr and it takes lever's log line shape. The other verbs answer
// in prose.
var logVerbs = map[string]bool{"boot": true, "serve-capability": true, "renew": true, "gateway": true}

func realMain(argv []string, stderr io.Writer) int {
	if len(argv) > 1 && argv[1] == "hook" {
		return cmdHook(argv[2:], os.Stdin, os.Getenv("TMUX_PANE"))
	}
	if len(argv) > 1 && argv[1] == "statusline" {
		return cmdStatusLine(os.Stdin, os.Stdout, os.Getenv("COLUMNS"))
	}
	if len(argv) > 1 && (argv[1] == "init" || argv[1] == "harness") {
		l := logging.Install(stderr, "lever-agent").With("cmd", argv[1])
		slog.SetDefault(l)
		if argv[1] == "init" {
			return cmdInit(argv[2:], l)
		}
		return cmdHarness(argv[2:], l)
	}
	if len(argv) > 1 && logVerbs[argv[1]] {
		l := logging.Install(stderr, "lever-agent").With("cmd", argv[1])
		slog.SetDefault(l)
		if err := run(argv); err != nil {
			l.Error(err.Error())
			return 1
		}
		return 0
	}
	if err := run(argv); err != nil {
		fmt.Fprintf(stderr, "lever-agent: %v\n", err)
		return 1
	}
	return 0
}

// warnf is boot's Log: what boot reports is a problem it carried on through.
func warnf(format string, args ...any) { slog.Warn(fmt.Sprintf(format, args...)) }

// errNoIdentity means the id-dir holds no enrolled identity.
var errNoIdentity = errors.New("no identity")

func run(argv []string) error {
	if len(argv) < 2 {
		return errors.New("usage: lever-agent <init|harness|boot|serve-capability|renew|gateway|request|delegate|call|after-compact|claude-ready|hook|statusline|version>")
	}
	if argv[1] == "--version" || argv[1] == "-version" {
		fmt.Println(agent.BuildLine("lever-agent", agent.Version))
		return nil
	}
	// SIGINT/SIGTERM cancel ctx. NotifyContext replaces the default terminate
	// disposition, so every long-lived verb MUST return on ctx.Done or it
	// outlives the signal until SIGKILL.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	switch argv[1] {
	case "boot":
		return cmdBoot(ctx, argv[2:])
	case "serve-capability":
		return cmdServeCapability(ctx, argv[2:])
	case "renew":
		return cmdRenew(ctx, argv[2:])
	case "gateway":
		return cmdGateway(ctx, argv[2:])
	case "request", "delegate", "call":
		return cmdCLI(ctx, argv[1], argv[2:])
	case "after-compact":
		return cmdAfterCompact(argv[2:], os.Stdout)
	case "claude-ready":
		return cmdClaudeReady(argv[2:], os.Getenv("TMUX_PANE"))
	case "version":
		return cmdVersion(ctx, argv[2:], os.Stdout)
	default:
		return fmt.Errorf("unknown subcommand %q", argv[1])
	}
}

// cmdInit is `lever-agent init`, a podman agent's PID 1 (agent.Init). It
// takes no arguments: everything comes from the container's env, which the
// host sets, and from fixed paths. SIGHUP is ignored; SIGTERM and SIGINT
// start a stop.
func cmdInit(args []string, l *slog.Logger) int {
	if len(args) != 0 {
		l.Error("init: takes no arguments")
		return 2
	}
	// init's own lookups use the fixed PATH too (agent.InitConfig.Env).
	if err := os.Setenv("PATH", wire.AgentPATH); err != nil {
		l.Error("init: cannot set PATH")
		return 2
	}
	signal.Ignore(syscall.SIGHUP)
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
	home := os.Getenv("HOME")
	if !filepath.IsAbs(home) {
		home = "/home/lever"
	}
	self, err := os.Executable()
	if err != nil {
		self = "lever-agent"
	}
	return agent.Init(context.Background(), agent.InitConfig{
		StartPath:           envOr("LEVER_START", agent.DefaultStartPath),
		BootstrapPath:       envOr("LEVER_BOOTSTRAP", workerBootstrapPath),
		IDDir:               filepath.Join(home, ".lever-id"),
		Home:                home,
		SettingsPath:        filepath.Join(home, ".claude", "settings.json"),
		ManagedSettingsPath: agent.ManagedSettingsPath,
		LLMAuth:             envOr("LEVER_LLM_AUTH", agent.LLMAuthSubscription),
		Log:                 func(format string, args ...any) { l.Info(fmt.Sprintf(format, args...)) },
		MCPAdd:              newClaudeMCPAt(wire.AgentClaudePath).Add,
		Self:                self,
		Signals:             sigs,
	})
}

// cmdHarness is `lever-agent harness`, the process in init's tmux pane
// (agent.Harness). It takes no arguments.
func cmdHarness(args []string, l *slog.Logger) int {
	if len(args) != 0 {
		l.Error("harness: takes no arguments")
		return 2
	}
	home := os.Getenv("HOME")
	if !filepath.IsAbs(home) {
		home = "/home/lever"
	}
	return agent.Harness(context.Background(), envOr("LEVER_START", agent.DefaultStartPath), home, agent.HarnessExitPath)
}

// envOr is the env var name's value, or def when it is unset or empty.
func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// cmdVersion prints this binary's build, then the host lever's (GET /version)
// and whether the two match.
func cmdVersion(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	idDir, brokerURL, bootstrapPath := commonFlags(fs, "directory for the agent identity", "path to bootstrap.json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("version: unexpected argument %q", fs.Arg(0))
	}
	fmt.Fprintln(stdout, agent.BuildLine("lever-agent", agent.Version))
	id, ok := agent.LoadIdentity(*idDir)
	if !ok {
		return fmt.Errorf("version: %w in %s", errNoIdentity, *idDir)
	}
	bURL, err := resolveBrokerURL(*brokerURL, *bootstrapPath)
	if err != nil {
		return fmt.Errorf("version: %w", err)
	}
	client, err := id.Client()
	if err != nil {
		return fmt.Errorf("version: build mTLS client: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	host, err := agent.HostVersion(ctx, bURL, client)
	report, err := agent.VersionReport(agent.Version, host, err, os.Getenv("LEVER_BOOTSTRAP") != "")
	if err != nil {
		return fmt.Errorf("version: %w", err)
	}
	fmt.Fprintln(stdout, report)
	return nil
}

// workerBootstrapPath is the enrolment ticket's read-only mount, the
// agent's start directory: every agent's, the manager's included. It is
// absolute, so a command run from a subdirectory of the workspace finds its
// file. A var for tests.
var workerBootstrapPath = "/run/lever/bootstrap.json"

// defaultBootstrapPath picks the file: $LEVER_BOOTSTRAP (lever sets it for
// every agent), else the ticket mount. It never falls back to a path in the
// tree, which agents can write, and never depends on the current
// directory. Anything else (the VM acceptance gate) passes --bootstrap.
func defaultBootstrapPath() string {
	if p := os.Getenv("LEVER_BOOTSTRAP"); p != "" {
		return p
	}
	return workerBootstrapPath
}

func defaultIDDir() string {
	return filepath.Join(os.Getenv("HOME"), ".lever-id")
}

// toolsFlag is the -tools flag: a comma-separated list that also records
// whether the flag was given, distinguishing omitted (auto-discover from the
// broker) from an explicit empty list.
type toolsFlag struct {
	set   bool
	tools []string
}

func (f *toolsFlag) String() string { return strings.Join(f.tools, ",") }

func (f *toolsFlag) Set(v string) error {
	f.set = true
	f.tools = nil
	for _, t := range strings.Split(v, ",") {
		if t = strings.TrimSpace(t); t != "" {
			f.tools = append(f.tools, t)
		}
	}
	return nil
}

// cmdBoot wires the real `claude mcp add` exec into agent.Boot. init runs
// boot itself and starts the sidecars; the VM acceptance gate runs this verb
// with --enrol-only.
func cmdBoot(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("boot", flag.ContinueOnError)
	bootstrapPath := fs.String("bootstrap", defaultBootstrapPath(), "path to bootstrap.json")
	idDir := fs.String("id-dir", defaultIDDir(), "directory for the agent identity (cert+key+ca)")
	settingsPath := fs.String("settings", "", "path to the claude settings.json whose env block receives ANTHROPIC_AUTH_TOKEN/BASE_URL (api-key mode)")
	managedPath := fs.String("managed-settings", "", "path to Claude Code's managed-settings.json, which receives the bootstrap's claude block (auto_compact_window, after_compact_note); empty skips it")
	var tools toolsFlag
	fs.Var(&tools, "tools", "comma-separated broker tool names to register via claude mcp add")
	llmAuth := fs.String("llm-auth", agent.LLMAuthSubscription, "LLM auth mode: 'api-key' obtains a capability(llm) token and writes ANTHROPIC_AUTH_TOKEN/BASE_URL into the claude settings.json env block; 'subscription' (default) leaves those keys absent and uses the user's own key")
	enrolOnly := fs.Bool("enrol-only", false, "enrol + write the identity only; skip the claude mcp registration and env overlay (no `claude` binary required — used by the VM-level acceptance gate, which drives lever-agent's CLI verbs directly)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg := agent.BootConfig{
		BootstrapPath: *bootstrapPath,
		IDDir:         *idDir,
		BrokerTools:   tools.tools,
		// An explicit -tools (even empty) wins over auto-discovery.
		DiscoverTools:       !tools.set,
		SettingsPath:        *settingsPath,
		ManagedSettingsPath: *managedPath,
		Log:                 warnf,
		LLMAuth:             *llmAuth,
		MCPAdd:              newClaudeMCP().Add,
	}
	if *enrolOnly {
		// Enrol only: no env overlay, llm token or `claude mcp add` (there is no
		// claude in the bare VM).
		cfg.BrokerTools = nil
		cfg.DiscoverTools = false
		cfg.SettingsPath = ""
		cfg.ManagedSettingsPath = ""
		cfg.Log = nil
		cfg.LLMAuth = ""
		cfg.MCPAdd = nil
	}
	return agent.Boot(ctx, cfg)
}

// cmdAfterCompact is lever's after-compaction hook (written by
// agent.WriteManagedSettings): Claude Code runs it at the session start after
// a compaction, and it prints the operator's note as SessionStart hook
// context. It reads nothing but its flag (the hook input on stdin is ignored)
// and reaches nothing outside the container.
func cmdAfterCompact(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("after-compact", flag.ContinueOnError)
	noteB64 := fs.String("note-b64", "", "the operator's note, base64 (standard encoding)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	b, err := agent.AfterCompactOutput(*noteB64)
	if err != nil {
		return err
	}
	_, err = out.Write(append(b, '\n'))
	return err
}

// cmdClaudeReady is lever's claude-ready hook (written by
// agent.WriteManagedSettings): Claude Code runs it at every session start,
// and it writes the marker the manager gate waits for
// (agent.WriteReadyMarker). A session outside a tmux pane is not lever's
// harness and writes nothing. It prints nothing on stdout (Claude Code would
// add it to the session's context) and takes no flags: the command line is
// in a file the agent can rewrite, so nothing it passes may change what the
// marker says.
func cmdClaudeReady(args []string, pane string) error {
	if len(args) != 0 {
		return errors.New("claude-ready: takes no arguments")
	}
	err := agent.WriteReadyMarker(agent.ReadyMarkerPath, "/proc", pane)
	if errors.Is(err, agent.ErrNotHarness) {
		return nil
	}
	return err
}

// cmdHook is lever's status hook (written by agent.WriteManagedSettings):
// `lever-agent hook <event>` posts the event to the broker through the
// gateway (agent.Hook). It always exits 0 and prints nothing, whatever
// happens: Claude Code adds a SessionStart or UserPromptSubmit hook's output
// to the conversation, and a failing hook must never block a turn.
func cmdHook(args []string, stdin io.Reader, pane string) int {
	if len(args) != 1 {
		return 0
	}
	_ = agent.Hook(context.Background(), args[0], stdin, pane, agent.LocalGatewayURL)
	return 0
}

// cmdStatusLine is lever's status line (written by
// agent.WriteManagedSettings): Claude Code runs `lever-agent statusline` with
// its status JSON on stdin and shows what it prints. It always exits 0 and
// ignores its arguments; on any problem it prints nothing (a missing value is
// left out of the line). It reads only stdin and local files, and gives up
// after one second.
func cmdStatusLine(stdin io.Reader, stdout io.Writer, columns string) int {
	cols, _ := strconv.Atoi(columns)
	agent.RunStatusLine(stdin, stdout, agent.StatusLineEnv{
		Now:            time.Now(),
		Columns:        cols,
		RateLimitsPath: agent.RateLimitsPath,
	}, time.Second)
	return 0
}

// mcpAddArgs forces --scope user: boot runs from the agent HOME but the session runs in /workspace, and the default local scope is
// keyed by the working directory, so a local registration would be invisible
// to the session. --scope precedes the server name.
func mcpAddArgs(name string, argv []string) []string {
	return append([]string{"mcp", "add", "--scope", "user", name}, argv...)
}

// mcpRemoveArgs targets the same user scope as mcpAddArgs.
func mcpRemoveArgs(name string) []string {
	return []string{"mcp", "remove", "--scope", "user", name}
}

// claudeMCP registers MCP servers through the `claude` CLI. run returns one
// command's combined output; tests substitute a recorder. bin is the claude
// it runs: "claude" by PATH for `lever-agent boot`, wire.AgentClaudePath in
// init.
type claudeMCP struct {
	bin string
	run func(name string, args ...string) ([]byte, error)
}

func newClaudeMCP() claudeMCP { return newClaudeMCPAt("claude") }

func newClaudeMCPAt(bin string) claudeMCP {
	return claudeMCP{bin: bin, run: func(name string, args ...string) ([]byte, error) {
		return exec.Command(name, args...).CombinedOutput()
	}}
}

func (c claudeMCP) claude() string {
	if c.bin == "" {
		return "claude"
	}
	return c.bin
}

// Add registers an MCP server idempotently. `claude mcp add` exits non-zero
// if the server exists, and boot runs on every start, so a resume would fail
// it. Removing first (ignoring the
// non-zero "no such server") makes it an upsert.
func (c claudeMCP) Add(name string, argv ...string) error {
	_, _ = c.run(c.claude(), mcpRemoveArgs(name)...) // ignore: absent is fine
	out, err := c.run(c.claude(), mcpAddArgs(name, argv)...)
	if err != nil {
		return fmt.Errorf("claude mcp add %s: %w: %s", name, err, out)
	}
	return nil
}

// cmdServeCapability serves the capability MCP server over stdio
// (agent.ServeStdio); boot registers it as a command-mode MCP server.
func cmdServeCapability(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("serve-capability", flag.ContinueOnError)
	idDir, brokerURL, bootstrapPath := commonFlags(fs, "directory for the agent identity", "path to bootstrap.json (for broker URL)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	id, ok := agent.LoadIdentity(*idDir)
	if !ok {
		return fmt.Errorf("serve-capability: %w in %s — run 'lever-agent boot' first", errNoIdentity, *idDir)
	}
	bURL, err := resolveBrokerURL(*brokerURL, *bootstrapPath)
	if err != nil {
		return fmt.Errorf("serve-capability: %w", err)
	}
	// A long-lived sidecar: re-read the rotating leaf per handshake.
	// id.Client()'s static boot cert expires after 24h and would break every
	// capability mint.
	client, err := agent.NewReloadingClient(*idDir, id.CAPEM)
	if err != nil {
		return fmt.Errorf("serve-capability: build mTLS client: %w", err)
	}
	agentCN, err := id.CN()
	if err != nil {
		return fmt.Errorf("serve-capability: %w", err)
	}
	srv := agent.NewMCPServer(agent.MCPConfig{
		BrokerURL: bURL,
		AgentCN:   agentCN,
		Client:    client,
	})
	return agent.ServeStdio(ctx, os.Stdin, os.Stdout, srv)
}

type renewOpts struct {
	idDir, brokerURL, bootstrapPath string
	// llmAuth "api-key" also requests a fresh ANTHROPIC_AUTH_TOKEN after the
	// cert is renewed and rewrites the claude settings.json env block.
	llmAuth      string
	settingsPath string
}

func renewOnce(ctx context.Context, opts renewOpts) error {
	id, ok := agent.LoadIdentity(opts.idDir)
	if !ok {
		return fmt.Errorf("renew: %w in %s", errNoIdentity, opts.idDir)
	}
	bURL, err := resolveBrokerURL(opts.brokerURL, opts.bootstrapPath)
	if err != nil {
		return fmt.Errorf("renew: %w", err)
	}
	return agent.RenewOnce(ctx, agent.RenewConfig{
		Identity:     id,
		IDDir:        opts.idDir,
		BrokerURL:    bURL,
		LLMAuth:      opts.llmAuth,
		SettingsPath: opts.settingsPath,
	})
}

// cmdRenew renews the agent certificate. With -loop it runs as a sidecar,
// renewing every -interval until signalled; errors in loop mode are logged
// and the loop continues.
func cmdRenew(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("renew", flag.ContinueOnError)
	idDir, brokerURL, bootstrapPath := commonFlags(fs, "directory for the agent identity", "path to bootstrap.json")
	loop := fs.Bool("loop", false, "run as a renewal daemon (renew then sleep -interval, repeat until signal)")
	interval := fs.Duration("interval", 12*time.Hour, "renewal interval in loop mode (default 12h; cert TTL is 24h)")
	llmAuth := fs.String("llm-auth", agent.LLMAuthSubscription, "LLM auth mode: 'api-key' refreshes ANTHROPIC_AUTH_TOKEN after each cert renewal")
	settingsPath := fs.String("settings", "", "path to the claude settings.json whose env block is rewritten on -llm-auth api-key refresh")
	if err := fs.Parse(args); err != nil {
		return err
	}
	opts := renewOpts{
		idDir:         *idDir,
		brokerURL:     *brokerURL,
		bootstrapPath: *bootstrapPath,
		llmAuth:       *llmAuth,
		settingsPath:  *settingsPath,
	}
	if !*loop {
		return renewOnce(ctx, opts)
	}

	if *interval <= 0 {
		return fmt.Errorf("renew: -interval must be positive, got %s", *interval)
	}
	return renewLoop(ctx, *interval, renewRetryMin, renewRetryMax, func(ctx context.Context) error { return renewOnce(ctx, opts) })
}

// A failed renewal is tried again after renewRetryMin, doubling up to
// renewRetryMax (never past the interval), not a whole interval later: a
// broker restarting during an apply would otherwise leave a 24 h leaf 12 h
// older, and a resumed container could then find it lapsed.
const (
	renewRetryMin = time.Minute
	renewRetryMax = 30 * time.Minute
)

// renewLoop calls once now and then every interval until ctx ends, retrying
// a failure after a backoff from retryMin doubling to retryMax.
func renewLoop(ctx context.Context, interval, retryMin, retryMax time.Duration, once func(context.Context) error) error {
	backoff := retryMin
	for {
		wait := interval
		if err := once(ctx); err != nil {
			wait = min(backoff, interval)
			slog.Warn("renewal failed; trying again", "err", err, "in", wait)
			backoff = min(backoff*2, retryMax)
		} else {
			backoff = retryMin
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-t.C:
		}
	}
}

// cmdGateway runs the loopback reverse proxy that presents the always-current
// agent leaf to the broker on Claude's behalf: Claude caches a cert for its
// process lifetime, so it cannot follow the 24h leaf's rotation. Claude
// talks plaintext to --listen (loopback only); the proxy re-reads
// <id-dir>/agent.{crt,key} per handshake.
func cmdGateway(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("gateway", flag.ContinueOnError)
	idDir, brokerURL, bootstrapPath := commonFlags(fs, "directory for the agent identity (cert+key+ca)", "path to bootstrap.json (for broker URL + CA)")
	listen := fs.String("listen", agent.LocalGatewayAddr, "loopback address to serve plaintext MCP/LLM traffic on")
	if err := fs.Parse(args); err != nil {
		return err
	}
	bURL, err := resolveBrokerURL(*brokerURL, *bootstrapPath)
	if err != nil {
		return fmt.Errorf("gateway: %w", err)
	}
	// Trust the identity's pinned ca.crt, falling back to the bootstrap's
	// BrokerCA before enrolment.
	var caPEM []byte
	if id, ok := agent.LoadIdentity(*idDir); ok {
		caPEM = id.CAPEM
	} else if bs, berr := agent.LoadBootstrap(bootstrapPathOrDefault(*bootstrapPath)); berr == nil {
		caPEM = []byte(bs.BrokerCA)
	}
	if len(caPEM) == 0 {
		return fmt.Errorf("gateway: no CA found in %s or bootstrap", *idDir)
	}
	return agent.Gateway(ctx, agent.GatewayConfig{Listen: *listen, BrokerURL: bURL, CAPEM: caPEM, IDDir: *idDir})
}

// bootstrapPathOrDefault resolves an empty --bootstrap as resolveBrokerURL
// does, so the gateway's CA fallback reads the same file.
func bootstrapPathOrDefault(path string) string {
	if path != "" {
		return path
	}
	return defaultBootstrapPath()
}

type cliArgs struct {
	verb                            string
	idDir, brokerURL, bootstrapPath string
	tool, op, to, token             string
	constraints                     map[string]string
}

type cliSession struct {
	cliArgs
	id        agent.Identity
	brokerURL string
	client    *http.Client
}

var cliVerbs = map[string]func(context.Context, cliSession) error{
	"request":  cliRequest,
	"delegate": cliDelegate,
	"call":     cliCall,
}

func cmdCLI(ctx context.Context, verb string, args []string) error {
	a, err := parseCLIArgs(verb, args)
	if err != nil {
		return err
	}
	if err := validateCLIArgs(a); err != nil {
		return err
	}
	id, ok := agent.LoadIdentity(a.idDir)
	if !ok {
		return fmt.Errorf("%s: %w in %s", verb, errNoIdentity, a.idDir)
	}
	bURL, err := resolveBrokerURL(a.brokerURL, a.bootstrapPath)
	if err != nil {
		return fmt.Errorf("%s: %w", verb, err)
	}
	client, err := id.Client()
	if err != nil {
		return fmt.Errorf("%s: build mTLS client: %w", verb, err)
	}
	return cliVerbs[verb](ctx, cliSession{cliArgs: a, id: id, brokerURL: bURL, client: client})
}

// parseCLIArgs parses a verb's flags; extra positional key=value args become
// constraints.
func parseCLIArgs(verb string, args []string) (cliArgs, error) {
	fs := flag.NewFlagSet(verb, flag.ContinueOnError)
	idDir, brokerURL, bootstrapPath := commonFlags(fs, "directory for the agent identity", "path to bootstrap.json")
	a := cliArgs{verb: verb, constraints: map[string]string{}}
	switch verb {
	case "request", "delegate":
		fs.StringVar(&a.tool, "tool", "", "tool name")
		fs.StringVar(&a.op, "op", "", "operation")
		if verb == "delegate" {
			fs.StringVar(&a.to, "to", "", "recipient agent CN")
		}
	case "call":
		fs.StringVar(&a.tool, "tool", "", "tool name")
		fs.StringVar(&a.op, "op", "", "operation name (maps to params.name in the JSON-RPC envelope)")
		fs.StringVar(&a.token, "token", "", "base64url capability token")
	}
	if err := fs.Parse(args); err != nil {
		return cliArgs{}, err
	}
	a.idDir, a.brokerURL, a.bootstrapPath = *idDir, *brokerURL, *bootstrapPath
	// Every positional argument is a key=value constraint. One that is not
	// is refused, never dropped: a dropped constraint mints a broader token
	// than the caller asked for and reports success.
	for _, arg := range fs.Args() {
		k, v, ok := strings.Cut(arg, "=")
		if !ok || k == "" {
			return cliArgs{}, fmt.Errorf("%s: %q is not a key=value constraint", verb, arg)
		}
		a.constraints[k] = v
	}
	return a, nil
}

// validateCLIArgs checks the caller's own arguments before anything touches
// the identity, the filesystem or the network, so a bad invocation names the
// bad argument. These verbs are on $PATH in every jail and mint like the
// capability MCP tool: an empty delegate target would make the broker bind
// the token to the caller and print it as a success. The checks are not
// shared with internal/agent/mcpserver.go because here flags and constraints
// are separate namespaces, so a positional `to=...` is unambiguously a
// constraint.
func validateCLIArgs(a cliArgs) error {
	switch a.verb {
	case "request", "delegate":
		if strings.TrimSpace(a.tool) == "" {
			return fmt.Errorf(`%s: missing required argument "-tool"`, a.verb)
		}
		if strings.TrimSpace(a.op) == "" {
			return fmt.Errorf(`%s: missing required argument "-op"`, a.verb)
		}
		if a.verb == "delegate" && strings.TrimSpace(a.to) == "" {
			return errors.New(`delegate: missing required argument "-to" (the recipient agent CN); use "request" to mint a token for yourself`)
		}
	}
	return nil
}

func cliRequest(ctx context.Context, s cliSession) error {
	cn, err := s.id.CN()
	if err != nil {
		return err
	}
	tok, err := agent.Request(ctx, s.brokerURL, s.client, s.tool, s.op, cn, s.constraints)
	if err != nil {
		return err
	}
	fmt.Println(tok)
	return nil
}

// cliDelegate mints a token bound to another agent and prints it. As in the
// MCP tool, naming yourself routes through the obtain policy, not the
// delegate one, and audits like a self-obtain.
func cliDelegate(ctx context.Context, s cliSession) error {
	cn, err := s.id.CN()
	if err != nil {
		return err
	}
	if s.to == cn {
		return errors.New(`delegate: "-to" names this agent; use "request" to mint a token for yourself`)
	}
	tok, err := agent.Request(ctx, s.brokerURL, s.client, s.tool, s.op, s.to, s.constraints)
	if err != nil {
		return err
	}
	fmt.Println(tok)
	return nil
}

// cliCall POSTs a tools/call to the gateway and prints the body before a
// non-200 error surfaces: callers rely on both the output and the non-zero
// exit.
func cliCall(ctx context.Context, s cliSession) error {
	out, err := agent.Call(ctx, s.brokerURL, s.client, s.tool, s.op, s.token, s.constraints)
	fmt.Print(out)
	return err
}

// resolveBrokerURL returns brokerURL if set, else reads it from the bootstrap
// file (bootstrapPathOrDefault).
func resolveBrokerURL(brokerURL, bootstrapPath string) (string, error) {
	if brokerURL != "" {
		return brokerURL, nil
	}
	bs, err := agent.LoadBootstrap(bootstrapPathOrDefault(bootstrapPath))
	if err != nil {
		if bootstrapPath == "" && os.Getenv("LEVER_BOOTSTRAP") == "" {
			return "", fmt.Errorf("resolve broker URL: %w (the default is %s; name another file with --bootstrap or $LEVER_BOOTSTRAP, or the broker with --broker-url)", err, workerBootstrapPath)
		}
		return "", fmt.Errorf("resolve broker URL: %w", err)
	}
	return bs.BrokerURL, nil
}

// commonFlags registers the id-dir/broker-url/bootstrap flags of the
// lazy-resolving subcommands. cmdBoot does not use it: it has no
// --broker-url and resolves its --bootstrap default eagerly.
func commonFlags(fs *flag.FlagSet, idDirHelp, bootstrapHelp string) (idDir, brokerURL, bootstrap *string) {
	idDir = fs.String("id-dir", defaultIDDir(), idDirHelp)
	brokerURL = fs.String("broker-url", "", "broker URL (overrides bootstrap)")
	bootstrap = fs.String("bootstrap", "", bootstrapHelp)
	return idDir, brokerURL, bootstrap
}
