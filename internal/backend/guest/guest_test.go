package guest

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/proc"
)

// orbShaped and limaShaped are two argv-prefix shapes exercised by every test
// below, so the package proves it is genuinely backend-agnostic.
type prefixShape struct {
	name       string
	userPrefix []string
	rootPrefix []string
}

func prefixShapes(machine string) []prefixShape {
	return []prefixShape{
		{"orb-shaped", []string{"orb", "-m", machine}, []string{"orb", "-u", "root", "-m", machine}},
		{"lima-shaped", []string{"limactl", "shell", machine}, []string{"limactl", "shell", machine, "sudo"}},
	}
}

func TestEnsureRuntimesArgv(t *testing.T) {
	for _, shape := range prefixShapes("lever-x") {
		t.Run(shape.name, func(t *testing.T) {
			f := proc.NewFakeRunner()
			f.Script(strings.Join(shape.rootPrefix, " "), proc.Result{})
			f.Script(strings.Join(shape.userPrefix, " "), proc.Result{})
			g := Guest{Host: f, UserPrefix: shape.userPrefix, RootPrefix: shape.rootPrefix, Machine: "lever-x"}

			if err := g.EnsureRuntimes(context.Background(), "devuser"); err != nil {
				t.Fatalf("EnsureRuntimes: %v", err)
			}
			if len(f.Calls) != 6 {
				t.Fatalf("expected 6 calls, got %d: %+v", len(f.Calls), f.Calls)
			}

			// call 0: root apt install — RootPrefix then bash -lc <script>.
			first := f.Calls[0]
			wantFirstPrefix := append(append([]string{}, shape.rootPrefix[1:]...), "bash", "-lc")
			if first.Name != shape.rootPrefix[0] || !equalPrefix(first.Args, wantFirstPrefix) {
				t.Fatalf("call 0 = %+v, want name %q then prefix %v", first, shape.rootPrefix[0], wantFirstPrefix)
			}
			firstScript := first.Args[len(first.Args)-1]
			if !strings.Contains(firstScript, "apt-get install") || !strings.Contains(firstScript, "podman") {
				t.Errorf("call 0 script missing apt-get install/podman: %q", firstScript)
			}

			// call 1: root relax unprivileged userns (rootless-runtime prereq).
			userns := f.Calls[1]
			if userns.Name != shape.rootPrefix[0] {
				t.Fatalf("call 1 should be root-prefixed, got %+v", userns)
			}
			usernsScript := userns.Args[len(userns.Args)-1]
			if !strings.Contains(usernsScript, "apparmor_restrict_unprivileged_userns") {
				t.Errorf("call 1 script missing userns relaxation: %q", usernsScript)
			}

			// call 2: root subuid/subgid/linger — must mention the run user.
			second := f.Calls[2]
			if second.Name != shape.rootPrefix[0] {
				t.Fatalf("call 2 should be root-prefixed, got %+v", second)
			}
			secondScript := second.Args[len(second.Args)-1]
			if !strings.Contains(secondScript, "devuser") || !strings.Contains(secondScript, "loginctl enable-linger") {
				t.Errorf("call 2 script missing subid/linger for runUser: %q", secondScript)
			}

			// call 3: user disables a leftover rootless dockerd.
			third := f.Calls[3]
			if third.Name != shape.userPrefix[0] {
				t.Fatalf("call 3 should be user-prefixed, got %+v", third)
			}
			thirdScript := third.Args[len(third.Args)-1]
			if !strings.Contains(thirdScript, "disable --now docker") {
				t.Errorf("call 3 script does not disable the old dockerd: %q", thirdScript)
			}
			for i, c := range f.Calls {
				script := c.Args[len(c.Args)-1]
				if strings.Contains(script, "get.docker.com") || strings.Contains(script, "dockerd-rootless.sh") || strings.Contains(script, "enable --now docker") {
					t.Errorf("call %d still installs or starts dockerd: %q", i, script)
				}
			}

			// call 4: user stages the pasta drop-in (per-agent netns).
			fifth := f.Calls[4]
			if fifth.Name != shape.userPrefix[0] {
				t.Fatalf("call 4 should be user-prefixed, got %+v", fifth)
			}
			fifthScript := fifth.Args[len(fifth.Args)-1]
			if !strings.Contains(fifthScript, "containers.conf.d") || !strings.Contains(fifthScript, "map-host-loopback") {
				t.Errorf("call 4 script is not the pasta drop-in: %q", fifthScript)
			}

			// call 5: user blocks pulls from lever's agent image registry name.
			sixth := f.Calls[5]
			sixthScript := sixth.Args[len(sixth.Args)-1]
			if sixth.Name != shape.userPrefix[0] || !strings.Contains(sixthScript, "registries.conf.d") ||
				!strings.Contains(sixthScript, `location = "lever.local"`) || !strings.Contains(sixthScript, "blocked = true") {
				t.Errorf("call 5 does not block lever.local pulls: %+v", sixth)
			}
		})
	}
}

func equalPrefix(args, want []string) bool {
	if len(args) < len(want) {
		return false
	}
	for i, w := range want {
		if args[i] != w {
			return false
		}
	}
	return true
}

// TestInstallRootBinaryClosesSingleQuoteInjectionInDestPath proves destPath
// (and its derived .tmp) are safe to interpolate even with an embedded `'`.
// It uses the REAL runner with an `env` RootPrefix stand-in, so bash
// genuinely parses the script rather than it being string-matched.
func TestInstallRootBinaryClosesSingleQuoteInjectionInDestPath(t *testing.T) {
	dir := t.TempDir()
	local := filepath.Join(dir, "src-bin")
	if err := os.WriteFile(local, []byte("bin-content"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The marker is a bare, slash-free name: a "/" in destPath would make a
	// correctly quoted mv fail with ENOENT and muddy the check. A vulnerable
	// injection lands it in the package directory (go test's cwd).
	const marker = "PWNED-marker-should-not-exist-guest-test"
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(wd, marker)
	defer os.Remove(sentinel)
	// The embedded `'` is the injection; `; touch <marker> #` is the payload
	// that runs as a separate command if the quote isn't neutralized.
	dest := filepath.Join(dir, "dst") + "'; touch " + marker + " #"

	g := Guest{Host: proc.RealRunner{}, RootPrefix: []string{"env"}, Machine: "test"}
	if err := g.InstallRootBinary(context.Background(), local, dest); err != nil {
		t.Fatalf("InstallRootBinary: %v", err)
	}

	if _, err := os.Stat(sentinel); err == nil {
		t.Fatal("destPath injection ran an extra command (sentinel file was created): shell injection via destPath")
	}
	data, err := os.ReadFile(dest)
	if err != nil {
		t.Fatalf("expected the binary installed at the literal (quote-laden) destPath %q: %v", dest, err)
	}
	if string(data) != "bin-content" {
		t.Fatalf("installed file content = %q, want %q", data, "bin-content")
	}
	fi, err := os.Stat(dest)
	if err != nil || fi.Mode().Perm()&0o111 == 0 {
		t.Fatalf("installed file should be executable: mode=%v err=%v", fi.Mode(), err)
	}
}

func TestShellSingleQuote(t *testing.T) {
	if got := shellSingleQuote("ab"); got != "'ab'" {
		t.Errorf("shellSingleQuote(ab): want 'ab' got %q", got)
	}
	if got := shellSingleQuote("a'b"); got != `'a'\''b'` {
		t.Errorf(`shellSingleQuote(a'b): want 'a'\''b' got %q`, got)
	}
}

// aptPrereqScript returns the root apt-prereq script EnsureRuntimes runs first.
func aptPrereqScript(t *testing.T) string {
	t.Helper()
	shape := prefixShapes("lever-x")[0]
	f := proc.NewFakeRunner()
	f.Script(strings.Join(shape.rootPrefix, " "), proc.Result{})
	f.Script(strings.Join(shape.userPrefix, " "), proc.Result{})
	g := Guest{Host: f, UserPrefix: shape.userPrefix, RootPrefix: shape.rootPrefix, Machine: "lever-x"}
	if err := g.EnsureRuntimes(context.Background(), "devuser"); err != nil {
		t.Fatalf("EnsureRuntimes: %v", err)
	}
	return f.Calls[0].Args[len(f.Calls[0].Args)-1]
}

// pkgsAfter reads the package list that follows marker in a shell command,
// stopping at the first token that is shell syntax rather than a package name.
func pkgsAfter(t *testing.T, script, marker string) []string {
	t.Helper()
	_, rest, ok := strings.Cut(script, marker)
	if !ok {
		t.Fatalf("script does not contain %q: %s", marker, script)
	}
	var pkgs []string
	for _, tok := range strings.Fields(rest) {
		if i := strings.IndexAny(tok, ">;&|{}"); i >= 0 {
			if i > 0 {
				pkgs = append(pkgs, tok[:i])
			}
			break
		}
		pkgs = append(pkgs, tok)
	}
	return pkgs
}

// TestAptPrereqsGuardMatchesInstallList: the dpkg presence guard and the
// apt-get install list must name exactly the same packages. One missing from
// the guard never reaches a provisioned guest; one missing from the install
// list makes the guard never pass, and apt hangs once the egress chain is up.
func TestAptPrereqsGuardMatchesInstallList(t *testing.T) {
	script := aptPrereqScript(t)
	guard := pkgsAfter(t, script, "dpkg -s ")
	install := pkgsAfter(t, script, "apt-get install -y -qq ")
	if len(guard) == 0 {
		t.Fatal("parsed no packages out of the dpkg guard")
	}
	if !slices.Equal(guard, install) {
		t.Fatalf("guard and install lists differ:\n guard   = %v\n install = %v", guard, install)
	}
}

// TestAptPrereqsDeclareLeverToolDependencies: lever runs these inside the jail
// itself, so a base image that stopped shipping one would break a lever
// feature with no other signal.
func TestAptPrereqsDeclareLeverToolDependencies(t *testing.T) {
	guard := pkgsAfter(t, aptPrereqScript(t), "dpkg -s ")
	for _, pkg := range []string{"curl", "netcat-openbsd"} {
		if !slices.Contains(guard, pkg) {
			t.Errorf("%q is not declared in the guest prereqs (%v) — lever runs it in the jail", pkg, guard)
		}
	}
}

// TestInstallRootBinaryRefusesShortStream pins the doc claim that a stream
// ending early cannot install a truncated binary: `cat` treats the early end
// as a plain EOF, so only the byte-count check stops the swap. Like the
// injection test above, this runs the real script through `env` so bash
// evaluates it.
func TestInstallRootBinaryRefusesShortStream(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "dst")
	script := installRootBinaryScript(dest, 11) // claims 11 bytes; stream 5
	g := Guest{Host: proc.RealRunner{}, RootPrefix: []string{"env"}, Machine: "test"}
	if err := g.pipeInto(context.Background(), g.RootPrefix, strings.NewReader("short"), script); err == nil {
		t.Fatal("expected the short stream to fail the install")
	}
	if _, err := os.Stat(dest); err == nil {
		t.Fatalf("truncated binary was installed at %s", dest)
	}
	if err := g.pipeInto(context.Background(), g.RootPrefix, strings.NewReader("bin-content"), script); err != nil {
		t.Fatalf("full stream: %v", err)
	}
	if data, err := os.ReadFile(dest); err != nil || string(data) != "bin-content" {
		t.Fatalf("installed = %q, %v", data, err)
	}
}

type limitRunner struct {
	*proc.FakeRunner
	limits []int
}

func (l *limitRunner) note(ctx context.Context) {
	n, _ := proc.OutputLimit(ctx)
	l.limits = append(l.limits, n)
}

func (l *limitRunner) Run(ctx context.Context, env map[string]string, name string, args ...string) (proc.Result, error) {
	l.note(ctx)
	return l.FakeRunner.Run(ctx, env, name, args...)
}

func (l *limitRunner) RunStdin(ctx context.Context, stdin io.Reader, env map[string]string, name string, args ...string) (proc.Result, error) {
	l.note(ctx)
	return l.FakeRunner.RunStdin(ctx, stdin, env, name, args...)
}

// Every way the guest helpers reach the guest carries the cap.
func TestGuestCallsRunUnderTheOutputLimit(t *testing.T) {
	r := &limitRunner{FakeRunner: proc.NewFakeRunner()}
	r.Script("orb", proc.Result{})
	g := orbGuest(r, "m")
	ctx := context.Background()
	_, _ = g.RootRun(ctx, "true")
	_, _ = g.UserRun(ctx, "true")
	_ = g.pipeInto(ctx, g.RootPrefix, strings.NewReader("x"), "cat")
	_, _ = g.probeCall(ctx, g.UserPrefix, "true", nil)
	if len(r.limits) < 4 {
		t.Fatalf("%d calls recorded", len(r.limits))
	}
	for i, n := range r.limits {
		if n != OutputLimit {
			t.Errorf("call %d (%s) ran with cap %d, want %d", i, r.Calls[i].Argv(), n, OutputLimit)
		}
	}
}

func TestLimitOutputKeepsASmallerCap(t *testing.T) {
	if n, _ := proc.OutputLimit(LimitOutput(proc.WithOutputLimit(context.Background(), 64))); n != 64 {
		t.Errorf("a 64-byte cap became %d", n)
	}
	if n, _ := proc.OutputLimit(LimitOutput(proc.WithOutputLimit(context.Background(), 1<<30))); n != OutputLimit {
		t.Errorf("a 1 GiB cap became %d, want %d", n, OutputLimit)
	}
}

// A guest that streams past the cap is killed and its step fails, through
// the real runner.
func TestHardeningStepFailsOnHugeGuestOutput(t *testing.T) {
	for name, script := range map[string]string{
		"stdout": "head -c 20000000 /dev/zero",
		"stderr": "head -c 20000000 /dev/zero >&2",
	} {
		t.Run(name, func(t *testing.T) {
			g := Guest{Host: proc.RealRunner{}, RootPrefix: []string{"/bin/sh", "-c", script, "sh"}}
			_, err := g.EnsureCrashRecovery(context.Background())
			if !errors.Is(err, proc.ErrOutputLimit) || !strings.Contains(err.Error(), "guest crash recovery") {
				t.Fatalf("err = %v, want the crash-recovery step failing with ErrOutputLimit", err)
			}
		})
	}
	g := Guest{Host: proc.RealRunner{}, RootPrefix: []string{"/bin/sh", "-c", "printf 'warn: hello\\n'", "sh"}}
	rep, err := g.EnsureCrashRecovery(context.Background())
	if err != nil || len(rep.Warn) != 1 || rep.Warn[0] != "hello" {
		t.Fatalf("normal output: %+v %v", rep, err)
	}
}

func TestValidRunUser(t *testing.T) {
	for _, ok := range [][2]string{
		{"alice", "1000"}, {"lima", "501"}, {"_svc", "999"}, {"first.last", "502"},
		{"Alice", "501"}, {"a-b_c", "4294967294"}, {"u" + strings.Repeat("x", 31), "1"},
	} {
		if err := ValidRunUser(ok[0], ok[1]); err != nil {
			t.Errorf("ValidRunUser(%q, %q) = %v", ok[0], ok[1], err)
		}
	}
	for _, bad := range [][2]string{
		{"", "1000"}, {"a b", "1000"}, {"a;id", "1000"}, {"a'b", "1000"}, {"$(id)", "1000"},
		{"../etc", "1000"}, {"a/b", "1000"}, {"-rf", "1000"}, {".hidden", "1000"}, {"a:b", "1000"},
		{"a\nb", "1000"}, {"\x1b]0;x\x07", "1000"}, {"é", "1000"}, {"u" + strings.Repeat("x", 32), "1"},
		{"alice", ""}, {"alice", "0"}, {"alice", "-1"}, {"alice", "+5"}, {"alice", "01000"},
		{"alice", "1000 "}, {"alice", "4294967295"}, {"alice", "4294967296"}, {"alice", "1e3"}, {"alice", "0x10"},
	} {
		if err := ValidRunUser(bad[0], bad[1]); err == nil {
			t.Errorf("ValidRunUser(%q, %q) accepted", bad[0], bad[1])
		} else if strings.ContainsAny(err.Error(), "\x1b\x07\n") {
			t.Errorf("error carries control bytes: %q", err)
		}
	}
}

// A probe reporting a run user that does not validate is not used: the
// caller resolves it in full, which refuses it.
func TestSnapshotRunUserRefusesAnInvalidUser(t *testing.T) {
	snap := &Snapshot{items: map[string]probeItem{"user": {out: "x;reboot"}, "uid": {out: "1000"}}}
	if _, _, ok := snap.RunUser(); ok {
		t.Fatal("an invalid probed run user was accepted")
	}
	snap.items["user"] = probeItem{out: "alice\n"}
	if u, uid, ok := snap.RunUser(); !ok || u != "alice" || uid != "1000" {
		t.Fatalf("RunUser = %q %q %v", u, uid, ok)
	}
}

// Guest stderr quoted in an error is one bounded, printable line.
func TestHardeningErrorsBoundGuestStderr(t *testing.T) {
	huge := "\x1b]0;owned\x07" + strings.Repeat("e", 1<<20)
	f := proc.NewFakeRunner()
	f.Script("orb -u root -m m bash -c", proc.Result{Code: 1, Stderr: huge})
	g := orbGuest(f, "m")
	_, err1 := g.EnsureCrashRecovery(context.Background())
	_, err2 := g.EnsureGuestKernel(context.Background(), GuestKernelGA, KernelOpts{})
	_, err3 := g.EnsureGuestProfile(context.Background(), GuestProfileSmall)
	for i, err := range []error{err1, err2, err3} {
		if err == nil {
			t.Fatalf("step %d: no error", i)
		}
		if len(err.Error()) > 4*stderrMax+200 || strings.ContainsAny(err.Error(), "\x1b\x07") {
			t.Errorf("step %d: error is %d bytes or carries escapes", i, len(err.Error()))
		}
	}
}

// A dot in the run user must match itself in the subuid check, not any byte.
func TestEnsureRuntimesMatchesADottedUserLiterally(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("orb", proc.Result{})
	if err := orbGuest(f, "m").EnsureRuntimes(context.Background(), "first.last"); err != nil {
		t.Fatal(err)
	}
	if !f.Called(proc.ArgvContains(`grep -q '^first\.last:' /etc/subuid || echo 'first.last:100000:65536' >> /etc/subuid`)) {
		t.Fatalf("subuid line not matched literally: %+v", f.Calls)
	}
}
