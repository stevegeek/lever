package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// The init and reaper tests run in a child copy of the test binary, so a
// wait4(-1) reaper and a child subreaper never touch the test process.
// TestMain sends the child to initHelper.
func TestMain(m *testing.M) {
	if mode := os.Getenv("LEVER_INIT_HELPER"); mode != "" {
		os.Exit(initHelper(mode, os.Getenv("LEVER_INIT_DIR")))
	}
	os.Exit(m.Run())
}

func initHelper(mode, dir string) int {
	logf := func(f string, a ...any) { fmt.Fprintf(os.Stderr, "helper: "+f+"\n", a...) }
	switch mode {
	case "init":
		sigs := make(chan os.Signal, 2)
		signal.Notify(sigs, syscall.SIGTERM)
		return Init(context.Background(), InitConfig{
			StartPath:     filepath.Join(dir, "run", "lever", "start.json"),
			BootstrapPath: filepath.Join(dir, "run", "lever", "bootstrap.json"),
			IDDir:         filepath.Join(dir, "home", ".lever-id"),
			Home:          filepath.Join(dir, "home"),
			SettingsPath:  filepath.Join(dir, "home", ".claude", "settings.json"),
			LLMAuth:       "subscription",
			Log:           logf,
			// First-run state is written before boot: boot's claude mcp add
			// would otherwise create ~/.claude.json and the baseline would
			// never apply.
			Boot: func(context.Context, BootConfig) error {
				_, err := os.Stat(filepath.Join(dir, "home", ".claude.json"))
				return err
			},
			BootRetryDelay: time.Millisecond,
			ClaudeVersion:  func() (string, error) { return "2.1.322 (Claude Code)", nil },
			Tmux:           filepath.Join(dir, "tmux"),
			Self:           filepath.Join(dir, "lever-agent"),
			Signals:        sigs,
			ExitPath:       filepath.Join(dir, "exit"),
			GatewayAddr:    "127.0.0.1:1",
			GatewayWait:    50 * time.Millisecond,
			Grace:          500 * time.Millisecond,
			KillAll:        func() {},
		})
	case "reaper":
		// An orphaned grandchild is reaped: sh starts a sleep and exits, the
		// sleep re-parents to this process, and must not stay a zombie.
		if err := becomeSubreaper(); err != nil {
			logf("%v", err)
			return 1
		}
		chld := make(chan os.Signal, 1)
		signal.Notify(chld, syscall.SIGCHLD)
		r := newReaper()
		go r.Run(context.Background(), chld)
		out, code, err := r.output([]string{"sh", "-c", "sleep 0.3 & echo $!"}, os.Environ(), 64, 5*time.Second)
		if err != nil || code != 0 {
			logf("output: %d %v", code, err)
			return 1
		}
		pid := parsePID(out)
		if pid <= 1 {
			logf("no pid in %q", out)
			return 1
		}
		gone := false
		for i := 0; i < 50 && !gone; i++ {
			if _, err := os.Stat(fmt.Sprintf("/proc/%d", pid)); errors.Is(err, os.ErrNotExist) {
				gone = true
			} else {
				time.Sleep(100 * time.Millisecond)
			}
		}
		if !gone {
			st, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
			logf("orphan %d still there: %s", pid, st)
			return 1
		}
		// Watching a pid reaped before the watch answers from the kept
		// statuses (the tmux server can end before init reads its pid).
		select {
		case ws := <-r.Watch(pid):
			if ws.ExitStatus() != 0 {
				logf("orphan status %d", ws.ExitStatus())
				return 1
			}
		case <-time.After(2 * time.Second):
			logf("Watch on a reaped pid never answered")
			return 1
		}
		if _, _, err := r.output([]string{"sleep", "5"}, os.Environ(), 64, 200*time.Millisecond); err == nil {
			logf("output did not time out")
			return 1
		}
		return 0
	case "sidecars":
		// A sidecar that keeps failing is restarted with backoff, and stop
		// ends a running one.
		sidecarBackoffMin, sidecarBackoffMax = 10*time.Millisecond, 40*time.Millisecond
		sidecarStopGrace = 2 * time.Second
		chld := make(chan os.Signal, 1)
		signal.Notify(chld, syscall.SIGCHLD)
		r := newReaper()
		go r.Run(context.Background(), chld)
		count := filepath.Join(dir, "count")
		pidFile := filepath.Join(dir, "steady.pid")
		var mu sync.Mutex
		var lines []string
		stop := superviseSidecars(context.Background(), r, []sidecar{
			{Name: "flaky", Argv: []string{"sh", "-c", "echo x >> " + count + "; exit 1"}},
			{Name: "steady", Argv: []string{"sh", "-c", "echo $$ > " + pidFile + "; exec sleep 100"}},
		}, os.Environ(), func(f string, a ...any) {
			mu.Lock()
			lines = append(lines, fmt.Sprintf(f, a...))
			mu.Unlock()
		})
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			b, _ := os.ReadFile(count)
			_, err := os.Stat(pidFile)
			if strings.Count(string(b), "x") >= 4 && err == nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		stop()
		b, _ := os.ReadFile(count)
		if n := strings.Count(string(b), "x"); n < 4 {
			logf("flaky ran %d times", n)
			return 1
		}
		mu.Lock()
		defer mu.Unlock()
		restarts := 0
		for _, l := range lines {
			if strings.Contains(l, "flaky exited") {
				restarts++
			}
			if strings.Contains(l, "steady") {
				logf("steady sidecar logged: %s", l)
				return 1
			}
		}
		if restarts < 3 {
			logf("restart lines: %q", lines)
			return 1
		}
		pid := parsePID(must(os.ReadFile(pidFile)))
		if pid <= 1 || syscall.Kill(pid, 0) == nil {
			logf("steady sidecar %d still running after stop", pid)
			return 1
		}
		return 0
	}
	return 2
}

func must(b []byte, _ error) []byte { return b }

// runHelper runs the test binary as a helper and returns its exit code and
// output.
func runHelper(t *testing.T, mode, dir string, env []string, during func(*exec.Cmd)) (int, string) {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), append([]string{"LEVER_INIT_HELPER=" + mode, "LEVER_INIT_DIR=" + dir}, env...)...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Whatever happens, nothing of the helper's group outlives the test.
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	if during != nil {
		during(cmd)
	}
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done
		t.Fatalf("helper %s did not exit:\n%s", mode, out.String())
	}
	return cmd.ProcessState.ExitCode(), out.String()
}

func TestReaperReapsOrphans(t *testing.T) {
	if code, out := runHelper(t, "reaper", t.TempDir(), nil, nil); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
}

func TestSidecarsRestartWithBackoff(t *testing.T) {
	if code, out := runHelper(t, "sidecars", t.TempDir(), nil, nil); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
}

// initDir lays out what the init helper needs: the start file, a bootstrap
// with a broker URL, a home, a fake tmux and a fake lever-agent. The fake
// tmux runs the pane command under a background "server" shell, as tmux's
// server would, and answers display-message, list-panes and kill-server
// from pid files. Nothing here runs a real tmux.
func initDir(t *testing.T, start string) string {
	t.Helper()
	d := t.TempDir()
	for _, sub := range []string{"run/lever", "home"} {
		if err := os.MkdirAll(filepath.Join(d, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(rel, body string, mode os.FileMode) {
		if err := os.WriteFile(filepath.Join(d, rel), []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("run/lever/start.json", start, 0o600)
	write("run/lever/bootstrap.json", `{"broker_url":"https://broker.invalid:1/"}`, 0o600)
	write("tmux", `#!/bin/sh
D='`+d+`'
for a; do last=$a; done
printf '%s\n' "$*" >> "$D/tmux.log"
case " $* " in
*" new-session "*)
  printf '%s\n' "$@" > "$D/tmux-start.argv"
  sh -c 'sh -c "$1" & echo $! > "$2/pane.pid"; wait' fake-server "$last" "$D" </dev/null >/dev/null 2>&1 &
  echo $! > "$D/server.pid"
  echo $!
  printf '%s\n' "$DBUS_SESSION_BUS_ADDRESS" > "$D/tmux.env"
  ;;
*" list-panes "*) cat "$D/pane.pid" ;;
*" kill-server "*) kill -9 "$(cat "$D/pane.pid")" "$(cat "$D/server.pid")" ;;
esac
exit 0
`, 0o755)
	write("lever-agent", `#!/bin/sh
D='`+d+`'
case "$1" in
gateway|renew)
  echo $$ >> "$D/sidecar.pids"
  printf '%s\n' "$*" >> "$D/sidecars.log"
  exec sleep 100 ;;
harness)
  echo $$ > "$D/harness.pid"
  case "$FAKE_HARNESS" in
  exit7) echo 7 > "$D/exit"; exit 7 ;;
  noexit) exit 3 ;;
  bad) echo abc > "$D/exit"; exit 3 ;;
  term) trap 'echo 0 > "$D/exit"; exit 0' TERM; while :; do sleep 0.05; done ;;
  ignore) trap '' TERM; while :; do sleep 0.05; done ;;
  esac ;;
esac
exit 99
`, 0o755)
	return d
}

// waitFile waits for a file to exist.
func waitFile(t *testing.T, p string) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(p); err == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("%s never appeared", p)
}

// assertGone fails when a pid in the file is still a live process (a zombie
// left for the container's own init to reap counts as gone).
func assertGone(t *testing.T, pidFile string) {
	t.Helper()
	b, err := os.ReadFile(pidFile)
	if err != nil {
		return
	}
	for _, f := range strings.Fields(string(b)) {
		pid, _ := strconv.Atoi(f)
		if pid <= 1 {
			continue
		}
		var st []byte
		for i := 0; i < 40; i++ {
			st, err = os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
			if err != nil || zombie(st) {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if err == nil && !zombie(st) {
			t.Errorf("pid %d from %s is still running: %s", pid, filepath.Base(pidFile), st)
		}
	}
}

func zombie(stat []byte) bool {
	s := string(stat)
	i := strings.LastIndex(s, ")")
	return i >= 0 && strings.HasPrefix(s[i:], ") Z")
}

func TestInitExitsWithClaudesStatus(t *testing.T) {
	d := initDir(t, `{"v":1,"mode":"fresh","instructions":"hi"}`)
	code, out := runHelper(t, "init", d, []string{"FAKE_HARNESS=exit7"}, nil)
	if code != 7 {
		t.Fatalf("exit %d, want 7:\n%s", code, out)
	}
	argv := strings.Split(strings.TrimSpace(string(mustRead(t, filepath.Join(d, "tmux-start.argv")))), "\n")
	if argv[0] != "-f" || argv[1] != "/dev/null" || argv[2] != "start-server" {
		t.Errorf("tmux argv does not start with -f /dev/null start-server: %q", argv)
	}
	if last := argv[len(argv)-1]; last != "exec "+filepath.Join(d, "lever-agent")+" harness" {
		t.Errorf("pane command = %q", last)
	}
	if !slices.Contains(argv, "new-session") || !slices.Contains(argv, "lever") || !slices.Contains(argv, "agent") {
		t.Errorf("tmux argv = %q", argv)
	}
	if env := strings.TrimSpace(string(mustRead(t, filepath.Join(d, "tmux.env")))); env != "disabled:" {
		t.Errorf("DBUS_SESSION_BUS_ADDRESS in tmux's env = %q", env)
	}
	// Both sidecars ran with the bootstrap's broker URL, and are gone.
	logs := string(mustRead(t, filepath.Join(d, "sidecars.log")))
	if !strings.Contains(logs, "gateway --id-dir") || !strings.Contains(logs, "renew --loop") ||
		!strings.Contains(logs, "--broker-url https://broker.invalid:1") {
		t.Errorf("sidecars.log = %q", logs)
	}
	assertGone(t, filepath.Join(d, "sidecar.pids"))
	assertGone(t, filepath.Join(d, "server.pid"))
	// First-run state was written.
	if _, err := os.Stat(filepath.Join(d, "home", ".claude.json")); err != nil {
		t.Error(err)
	}
	if md := string(mustRead(t, filepath.Join(d, "home", ".claude", "CLAUDE.md"))); !strings.Contains(md, "hi") {
		t.Errorf("CLAUDE.md = %q", md)
	}
}

func TestInitNoOrBadStatusIs70(t *testing.T) {
	for _, mode := range []string{"noexit", "bad"} {
		d := initDir(t, `{"v":1,"mode":"fresh"}`)
		if code, out := runHelper(t, "init", d, []string{"FAKE_HARNESS=" + mode}, nil); code != ExitNoStatus {
			t.Errorf("%s: exit %d, want %d:\n%s", mode, code, ExitNoStatus, out)
		}
	}
}

func TestInitSIGTERMStopsClaude(t *testing.T) {
	d := initDir(t, `{"v":1,"mode":"fresh"}`)
	began := time.Now()
	code, out := runHelper(t, "init", d, []string{"FAKE_HARNESS=term"}, func(cmd *exec.Cmd) {
		waitFile(t, filepath.Join(d, "harness.pid"))
		_ = cmd.Process.Signal(syscall.SIGTERM)
	})
	if code != 0 {
		t.Fatalf("exit %d, want 0:\n%s", code, out)
	}
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("took %s", took)
	}
	if strings.Contains(string(mustRead(t, filepath.Join(d, "tmux.log"))), "kill-server") {
		t.Error("kill-server ran for a harness that stopped on SIGTERM")
	}
	assertGone(t, filepath.Join(d, "harness.pid"))
	assertGone(t, filepath.Join(d, "sidecar.pids"))
}

func TestInitKillsAHarnessThatIgnoresSIGTERM(t *testing.T) {
	d := initDir(t, `{"v":1,"mode":"fresh"}`)
	code, out := runHelper(t, "init", d, []string{"FAKE_HARNESS=ignore"}, func(cmd *exec.Cmd) {
		waitFile(t, filepath.Join(d, "harness.pid"))
		_ = cmd.Process.Signal(syscall.SIGTERM)
	})
	if code != 0 {
		t.Fatalf("exit %d, want 0:\n%s", code, out)
	}
	if !strings.Contains(string(mustRead(t, filepath.Join(d, "tmux.log"))), "kill-server") {
		t.Error("kill-server did not run")
	}
	assertGone(t, filepath.Join(d, "harness.pid"))
	assertGone(t, filepath.Join(d, "server.pid"))
}

// The steps before the reaper start no process, so they are tested here.
func inProcessInit(t *testing.T, start string, mod func(*InitConfig)) (int, *InitConfig) {
	t.Helper()
	d := t.TempDir()
	home := filepath.Join(d, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	startPath := startDir(t)
	if start != "" {
		if err := os.WriteFile(startPath, []byte(start), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c := &InitConfig{
		StartPath: startPath, BootstrapPath: filepath.Join(d, "none.json"), Home: home,
		IDDir: filepath.Join(home, ".lever-id"), SettingsPath: filepath.Join(home, ".claude", "settings.json"),
		Boot:           func(context.Context, BootConfig) error { return nil },
		ClaudeVersion:  func() (string, error) { return "2.1.322", nil },
		Tmux:           "/nonexistent/tmux",
		ExitPath:       filepath.Join(d, "exit"),
		BootRetryDelay: time.Millisecond,
		KillAll:        func() {},
	}
	if mod != nil {
		mod(c)
	}
	return Init(context.Background(), *c), c
}

func TestInitBadStartFileIs64(t *testing.T) {
	booted := false
	code, _ := inProcessInit(t, "", func(c *InitConfig) {
		c.Boot = func(context.Context, BootConfig) error { booted = true; return nil }
	})
	if code != ExitBadStart || booted {
		t.Fatalf("missing start file: code %d, booted %v", code, booted)
	}
	if code, _ := inProcessInit(t, `{"v":1,"mode":"guess"}`, nil); code != ExitBadStart {
		t.Fatalf("invalid start file: code %d", code)
	}
}

func TestInitBootFailingThreeTimesIs65(t *testing.T) {
	tries := 0
	code, _ := inProcessInit(t, `{"v":1,"mode":"fresh"}`, func(c *InitConfig) {
		c.Boot = func(_ context.Context, bc BootConfig) error {
			tries++
			if !bc.DiscoverTools || bc.IDDir == "" {
				t.Errorf("boot config = %+v", bc)
			}
			return errors.New("broker down")
		}
	})
	if code != ExitBoot || tries != bootTries {
		t.Fatalf("code %d after %d tries, want %d after %d", code, tries, ExitBoot, bootTries)
	}
}

func TestInitProvisionFailureIs66(t *testing.T) {
	code, _ := inProcessInit(t, `{"v":1,"mode":"fresh"}`, func(c *InitConfig) {
		if err := os.Symlink(t.TempDir(), filepath.Join(c.Home, ".claude")); err != nil {
			t.Fatal(err)
		}
	})
	if code != ExitProvision {
		t.Fatalf("code %d, want %d", code, ExitProvision)
	}
}

func TestTmuxStartArgv(t *testing.T) {
	argv, err := tmuxStartArgv("tmux", "/usr/local/bin/lever-agent", "/workspace")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(argv, " ")
	for _, want := range []string{"tmux -f /dev/null start-server ;", "set-option -g allow-passthrough off", "set-option -s set-clipboard off",
		"set-option -as terminal-features xterm*:extkeys", "new-session -d -P -F #{pid} -s lever -n agent -x 200 -y 50 -c /workspace exec /usr/local/bin/lever-agent harness"} {
		if !strings.Contains(joined, want) {
			t.Errorf("argv lacks %q: %s", want, joined)
		}
	}
	for _, bad := range []string{"lever-agent; rm -rf /", "a b", "$(x)", ""} {
		if _, err := tmuxStartArgv("tmux", bad, "/workspace"); err == nil {
			t.Errorf("self %q accepted", bad)
		}
	}
}

func TestWithEnv(t *testing.T) {
	got := withEnv([]string{"A=1", "DISABLE_AUTOUPDATER=0", "B=2"}, harnessEnv)
	n := 0
	for _, kv := range got {
		if strings.HasPrefix(kv, "DISABLE_AUTOUPDATER=") {
			n++
			if kv != "DISABLE_AUTOUPDATER=1" {
				t.Errorf("kept %s", kv)
			}
		}
		if strings.HasPrefix(kv, "ANTHROPIC_MODEL=") {
			t.Error("ANTHROPIC_MODEL set")
		}
	}
	if n != 1 || !slices.Contains(got, "A=1") || !slices.Contains(got, "DBUS_SESSION_BUS_ADDRESS=disabled:") {
		t.Errorf("got %q", got)
	}
}

func TestInitStopDuringBootIs0(t *testing.T) {
	sigs := make(chan os.Signal, 1)
	began := time.Now()
	code, _ := inProcessInit(t, `{"v":1,"mode":"fresh"}`, func(c *InitConfig) {
		c.Signals = sigs
		c.Boot = func(ctx context.Context, _ BootConfig) error {
			sigs <- syscall.SIGTERM
			<-ctx.Done() // a hung broker call
			return ctx.Err()
		}
	})
	if code != 0 || time.Since(began) > 5*time.Second {
		t.Fatalf("code %d after %s, want 0 at once", code, time.Since(began))
	}
}

// Init runs tmux by its absolute path, and everything under the fixed PATH,
// whatever PATH the container's env held (a home directory first, say).
func TestInitDefaultsFixedPaths(t *testing.T) {
	c := InitConfig{Env: []string{"PATH=/home/lever/go/bin:/usr/bin", "A=1"}}
	c.defaults()
	if c.Tmux != "/usr/bin/tmux" {
		t.Fatalf("Tmux = %q", c.Tmux)
	}
	var paths []string
	for _, kv := range c.Env {
		if strings.HasPrefix(kv, "PATH=") {
			paths = append(paths, kv)
		}
	}
	if len(paths) != 1 || paths[0] != "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/usr/local/go/bin" {
		t.Fatalf("PATH entries = %q", paths)
	}
	if !slices.Contains(c.Env, "A=1") {
		t.Fatalf("env lost a value: %q", c.Env)
	}
}

// T2034: with CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST set Claude Code ignores
// the token and base URL in settings.json, so an api-key agent never gets it,
// not even from the image's environment; a subscription agent keeps it.
func TestAgentEnvProviderManagedOnlyForSubscription(t *testing.T) {
	base := []string{"A=1", providerManagedEnv + "=1"}
	has := func(env []string) bool {
		for _, kv := range env {
			if strings.HasPrefix(kv, providerManagedEnv+"=") {
				return true
			}
		}
		return false
	}
	if env := agentEnv(base, LLMAuthAPIKey); has(env) || !slices.Contains(env, "A=1") || !slices.Contains(env, "DISABLE_AUTOUPDATER=1") {
		t.Errorf("api-key: %q", env)
	}
	if env := agentEnv(nil, LLMAuthSubscription); !has(env) {
		t.Errorf("subscription: %q", env)
	}
}
