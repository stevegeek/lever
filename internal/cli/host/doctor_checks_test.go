package host

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/jail"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/apply"
	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/cli"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/proc"
	"github.com/stevegeek/lever/v2/internal/state"
)

func okDial(string) error   { return nil }
func failDial(string) error { return errors.New("connection refused") }

// okProbes/failProbes are doctorProbes whose TCP dial always succeeds/fails.
// Every other probe panics if reached: a check that should never leave the
// host must not silently run a real subprocess or HTTP request in a test.
var (
	okProbes   = doctorProbes{dial: okDial}
	failProbes = doctorProbes{dial: failDial}
)

// healthyRemoteProbes makes the remote-access chain look green. Every probe is
// stubbed: a test must never reach a proxy running on this host.
func healthyRemoteProbes() doctorProbes {
	return doctorProbes{
		dial:          okDial,
		remoteHealthz: func(healthzProbe) (int, error) { return 200, nil },
	}
}

func writePIDFile(t *testing.T, st state.State, path string, pid int) {
	t.Helper()
	if err := os.MkdirAll(st.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strconv.Itoa(pid)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeBrokerPID(t *testing.T, st state.State, pid int) { writePIDFile(t, st, st.PID(), pid) }
func writeRemotePID(t *testing.T, st state.State, pid int) {
	writePIDFile(t, st, st.RemotePID(), pid)
}

func TestCheckBrokerAliveNotStarted(t *testing.T) {
	r := checkBrokerAlive(state.ForConfig(t.TempDir()), 8443, okProbes)
	if r.ok {
		t.Fatal("no broker.pid must fail the check")
	}
	if !strings.Contains(r.fix, "lever apply") {
		t.Fatalf("fix should point at lever apply/start: %q", r.fix)
	}
}

func TestCheckBrokerAliveStalePID(t *testing.T) {
	st := state.ForConfig(t.TempDir())
	writeBrokerPID(t, st, 2147483646) // no such process
	r := checkBrokerAlive(st, 8443, okProbes)
	if r.ok {
		t.Fatal("a stale pid (process gone) must fail even if a dial would succeed")
	}
	if !strings.Contains(r.detail, "gone") {
		t.Fatalf("detail should say the process is gone: %q", r.detail)
	}
}

func TestCheckBrokerAliveAliveButNotListening(t *testing.T) {
	st := state.ForConfig(t.TempDir())
	writeBrokerPID(t, st, os.Getpid()) // alive
	r := checkBrokerAlive(st, 8443, failProbes)
	if r.ok {
		t.Fatal("alive process but nothing on the jail port must fail")
	}
	if !strings.Contains(r.detail, "listening") {
		t.Fatalf("detail should mention nothing is listening: %q", r.detail)
	}
}

func TestCheckBrokerAliveHealthy(t *testing.T) {
	st := state.ForConfig(t.TempDir())
	writeBrokerPID(t, st, os.Getpid())
	r := checkBrokerAlive(st, 8443, okProbes)
	if !r.ok {
		t.Fatalf("alive process + listening port must pass; got %+v", r)
	}
}

func TestCheckToolBackendsNoneDeclared(t *testing.T) {
	r := checkToolBackends(nil, t.TempDir(), failProbes)
	if !r.ok {
		t.Fatalf("no tools declared => pass (nothing to probe); got %+v", r)
	}
}

func TestCheckToolBackendsAllReachable(t *testing.T) {
	tools := []config.Tool{
		{Name: "tasks", External: true, Backend: "127.0.0.1:3300"},
		{Name: "notes", External: true, Backend: "127.0.0.1:3901/mcp"},
		{Name: "db", Command: []string{"true"}, Backend: "127.0.0.1:3201"},
	}
	r := checkToolBackends(tools, t.TempDir(), okProbes)
	if !r.ok {
		t.Fatalf("all external backends reachable + supervised command resolvable => pass; got %+v", r)
	}
}

func TestCheckToolBackendsSomeDown(t *testing.T) {
	var dialed []string
	dial := func(addr string) error {
		dialed = append(dialed, addr)
		if addr == "127.0.0.1:3300" {
			return errors.New("refused")
		}
		return nil
	}
	tools := []config.Tool{
		{Name: "tasks", External: true, Backend: "127.0.0.1:3300"},
		{Name: "notes", External: true, Backend: "127.0.0.1:3901/mcp"},
	}
	r := checkToolBackends(tools, t.TempDir(), doctorProbes{dial: dial})
	if r.ok {
		t.Fatal("a down backend must fail the check")
	}
	if !strings.Contains(r.detail, "tasks") {
		t.Fatalf("detail must name the down tool: %q", r.detail)
	}
	found := false
	for _, a := range dialed {
		if a == "127.0.0.1:3901" {
			found = true
		}
	}
	if !found {
		t.Fatalf("notes backend path must be stripped for the dial; dialed=%v", dialed)
	}
}

func TestCheckToolBackendsSupervisedMissing(t *testing.T) {
	tools := []config.Tool{{Name: "db", Command: []string{"definitely-not-on-path-xyz"}}}
	got := checkToolBackends(tools, t.TempDir(), okProbes)
	if got.ok {
		t.Fatalf("supervised tool with missing binary should fail the check")
	}
}

func TestCheckToolBackendsExternalDown(t *testing.T) {
	tools := []config.Tool{{Name: "x", External: true, Backend: "127.0.0.1:59999"}}
	got := checkToolBackends(tools, t.TempDir(), failProbes)
	if got.ok {
		t.Fatalf("down external backend should fail the check")
	}
}

// TestCheckToolBackendsSupervisedNeverDialed: a supervised tool's Backend is
// never dialed; the dial always fails here, so dialing would fail the check.
func TestCheckToolBackendsSupervisedNeverDialed(t *testing.T) {
	tools := []config.Tool{{Name: "db", Command: []string{"true"}, Backend: "127.0.0.1:59999"}}
	if got := checkToolBackends(tools, t.TempDir(), failProbes); !got.ok {
		t.Fatalf("supervised tool's Backend must never be dialed; got %+v", got)
	}
}

// A missing absolute-path supervised binary fails like a bare name not on
// PATH.
func TestCheckToolBackendsSupervisedAbsolutePathMissing(t *testing.T) {
	tools := []config.Tool{{Name: "db", Command: []string{"/nonexistent/definitely-not-here-xyz"}}}
	got := checkToolBackends(tools, t.TempDir(), okProbes)
	if got.ok {
		t.Fatalf("supervised tool with a missing absolute-path command should fail the check")
	}
}

// A relative supervised command resolves against the instance dir (where
// the supervisor runs the tool), not against doctor's own cwd.
func TestCheckToolBackendsRelativeCommandUsesInstanceDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", "tool"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	tools := []config.Tool{{Name: "rel", Command: []string{"bin/tool"}}}
	if got := checkToolBackends(tools, dir, failProbes); !got.ok {
		t.Fatalf("bin/tool under the instance dir should pass: %+v", got)
	}
	if got := checkToolBackends(tools, t.TempDir(), failProbes); got.ok {
		t.Fatal("bin/tool under another dir should fail")
	}
}

func TestHubProjectKeyMatchesTheTokenMintKey(t *testing.T) {
	// The strip and the check must use the key ensureControllerPAT mints with.
	if got := projectKey("/lever"); got != "lever" {
		t.Fatalf("projectKey(/lever) = %q, want lever", got)
	}
	if projectKey("/lever") != filepath.Base(apply.JailPath("/anything", "/anything", "/lever")) {
		t.Error("hubProjectKey must match the key ensureControllerPAT mints the PAT with")
	}
}

func TestCheckModelCredential(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good")
	if err := os.WriteFile(good, []byte("s3cret"), 0o600); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	loose := filepath.Join(dir, "loose")
	if err := os.WriteFile(loose, []byte("s3cret"), 0o644); err != nil {
		t.Fatal(err)
	}

	readonly := filepath.Join(dir, "readonly")
	if err := os.WriteFile(readonly, []byte("s3cret"), 0o400); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		path string
		ok   bool
	}{
		{"present 0600 non-empty", good, true},
		{"missing file", filepath.Join(dir, "absent"), false},
		{"empty file", empty, false},
		{"group/other readable", loose, false},
		{"owner read only", readonly, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for key, got := range map[string]checkResult{
				"api_key_file": checkModelCredential(tc.path, ""), "oauth_token_file": checkModelCredential("", tc.path)} {
				if got.ok != tc.ok {
					t.Fatalf("%s: ok = %v (detail: %s), want %v", key, got.ok, got.detail, tc.ok)
				}
				if strings.Contains(got.detail+got.fix, "s3cret") {
					t.Fatalf("%s: detail leaked file contents: %s", key, got.detail)
				}
			}
		})
	}
}

// TestCheckMcpJsonInTree: Claude loads a .mcp.json under the tree as project
// scope in every jailed agent, colliding with the brokered user-scope tools.
func TestCheckMcpJsonInTreeNone(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := checkMcpJsonInTree(dir)
	if !r.ok {
		t.Fatalf("no .mcp.json anywhere in the tree => pass; got %+v", r)
	}
}

func TestCheckMcpJsonInTreeAtRoot(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, ".mcp.json")
	if err := os.WriteFile(p, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := checkMcpJsonInTree(dir)
	if r.ok {
		t.Fatal(".mcp.json at the tree root must fail the check")
	}
	if !strings.Contains(r.detail, p) {
		t.Fatalf("detail must name the offending path: %q", r.detail)
	}
	if !strings.Contains(r.fix, "user scope") {
		t.Fatalf("fix should explain the user-scope collision: %q", r.fix)
	}
}

func TestCheckMcpJsonInTreeNested(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "workspace", "assistant")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(sub, ".mcp.json")
	if err := os.WriteFile(p, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := checkMcpJsonInTree(dir)
	if r.ok {
		t.Fatal("a nested .mcp.json must fail the check (walk, not just top-level)")
	}
	if !strings.Contains(r.detail, p) {
		t.Fatalf("detail must name the nested offending path: %q", r.detail)
	}
}

func TestCheckOperatorSkills(t *testing.T) {
	root := t.TempDir()
	tree := filepath.Join(root, "workspace")
	if err := os.MkdirAll(filepath.Join(tree, "workers", "scratch"), 0o755); err != nil {
		t.Fatal(err)
	}
	app := &config.App{Tree: tree, Workers: []config.Worker{{Name: "scratch", Dir: "workers/scratch"}}}
	stateDir := state.ForConfig(root)

	res := checkOperatorSkills(app, stateDir)
	if res.ok {
		t.Fatalf("unscaffolded must fail: %+v", res)
	}
	if !strings.Contains(res.fix, "lever init") {
		t.Fatalf("fix must mention lever init: %+v", res)
	}

	if _, err := syncSkills(app, stateDir, false, false); err != nil {
		t.Fatal(err)
	}
	if _, err := ensureClaudeMDBlock(tree, stateDir, false, false); err != nil {
		t.Fatal(err)
	}
	if res = checkOperatorSkills(app, stateDir); !res.ok {
		t.Fatalf("scaffolded must pass: %+v", res)
	}

	// Owner edit fails, and the hint names both --adopt and --force. The content
	// carries a current lever-version stamp: an adopted file's stamp attests the
	// baseline it was reviewed against.
	op := filepath.Join(tree, ".claude", "skills", "lever-operator", "SKILL.md")
	edited := "---\nname: custom\nlever-version: " + cli.Version + "\n---\nmy own guidance\n"
	if err := os.WriteFile(op, []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	if res = checkOperatorSkills(app, stateDir); res.ok || !strings.Contains(res.fix, "--force") || !strings.Contains(res.fix, "--adopt") {
		t.Fatalf("owner-edit must fail with --adopt and --force hints: %+v", res)
	}

	if _, err := adoptSkills(app, stateDir); err != nil {
		t.Fatal(err)
	}
	if res = checkOperatorSkills(app, stateDir); !res.ok {
		t.Fatalf("adopted must pass: %+v", res)
	}
	if !strings.Contains(res.detail, "adopted") {
		t.Fatalf("detail should name the adoption: %+v", res)
	}

	// An adoption stamped with an old version fails: the baseline may have moved
	// past security-relevant guidance. The "unknown" label covers a missing stamp.
	stale := "---\nname: custom\nlever-version: 0.3.1\n---\nmy own guidance\n"
	if err := os.WriteFile(op, []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := adoptSkills(app, stateDir); err != nil {
		t.Fatal(err)
	}
	res = checkOperatorSkills(app, stateDir)
	if res.ok || !strings.Contains(res.detail, "0.3.1") || !strings.Contains(res.detail, cli.Version) {
		t.Fatalf("stale adopted baseline must fail naming both versions: %+v", res)
	}
	if !strings.Contains(res.fix, "--adopt") || !strings.Contains(res.fix, "--force") {
		t.Fatalf("stale-baseline fix must offer re-adopt and reclaim: %+v", res)
	}

	if err := os.WriteFile(op, []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := adoptSkills(app, stateDir); err != nil {
		t.Fatal(err)
	}

	// Drift past the adopted baseline fails with tamper-aware wording.
	if err := os.WriteFile(op, []byte("edited again"), 0o644); err != nil {
		t.Fatal(err)
	}
	res = checkOperatorSkills(app, stateDir)
	if res.ok || !strings.Contains(res.detail, "modified since adoption") {
		t.Fatalf("post-adoption drift must fail with adoption wording: %+v", res)
	}
	if !strings.Contains(res.fix, "--adopt") || !strings.Contains(res.fix, "--force") {
		t.Fatalf("fix must offer re-adopt and restore: %+v", res)
	}
}

// writeDirectivesConfig omits operator.allowed_signers when signersRel is "".
func writeDirectivesConfig(t *testing.T, signersRel string) *config.App {
	t.Helper()
	if signersRel == "" {
		return loadInstance(t, "")
	}
	return loadInstance(t, "operator:\n  allowed_signers: "+signersRel+"\n")
}

// writeAllowedSigners writes a real ed25519 key for principal
// "operator@demo".
func writeAllowedSigners(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	priv := filepath.Join(t.TempDir(), "opkey")
	if out, err := exec.Command("ssh-keygen", "-t", "ed25519", "-N", "", "-f", priv, "-C", "op", "-q").CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v: %s", err, out)
	}
	pub, err := os.ReadFile(priv + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(pub)) // type key comment
	line := "operator@demo " + fields[0] + " " + fields[1] + "\n"
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCheckDirectivesNotConfigured(t *testing.T) {
	app := writeDirectivesConfig(t, "")
	st := state.ForConfig(t.TempDir())
	r := checkDirectives(app, st)
	if !r.ok {
		t.Fatalf("unset allowed_signers must pass (channel just isn't configured): %+v", r)
	}
	if !strings.Contains(r.detail, "not configured") || !strings.Contains(r.detail, "allowed_signers") {
		t.Fatalf("detail should say not configured and name allowed_signers: %q", r.detail)
	}
}

func TestCheckDirectivesMissingFile(t *testing.T) {
	app := writeDirectivesConfig(t, "operator/allowed_signers")
	st := state.ForConfig(t.TempDir())
	r := checkDirectives(app, st)
	if r.ok {
		t.Fatal("configured but missing allowed_signers file must fail")
	}
	if !strings.Contains(r.fix, "allowed_signers") {
		t.Fatalf("fix should mention allowed_signers: %q", r.fix)
	}
}

func TestCheckDirectivesEmptyFile(t *testing.T) {
	app := writeDirectivesConfig(t, "operator/allowed_signers")
	path := app.OperatorAllowedSignersPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("# no keys yet\n\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st := state.ForConfig(t.TempDir())
	r := checkDirectives(app, st)
	if r.ok {
		t.Fatal("an allowed_signers file with zero key lines must fail")
	}
	if !strings.Contains(r.fix, "allowed_signers") {
		t.Fatalf("fix should mention allowed_signers: %q", r.fix)
	}
}

func TestCheckDirectivesHappyPathBrokerNotRunning(t *testing.T) {
	app := writeDirectivesConfig(t, "operator/allowed_signers")
	writeAllowedSigners(t, app.OperatorAllowedSignersPath())
	st := state.ForConfig(t.TempDir()) // no broker.pid => broker not running
	r := checkDirectives(app, st)
	if !r.ok {
		t.Fatalf("a real key + no broker running must pass: %+v", r)
	}
	if !strings.Contains(r.detail, "1 key") {
		t.Fatalf("detail should report the key count: %q", r.detail)
	}
}

func TestCheckDirectivesBrokerRunningSocketPresent(t *testing.T) {
	app := writeDirectivesConfig(t, "operator/allowed_signers")
	writeAllowedSigners(t, app.OperatorAllowedSignersPath())
	st := state.ForConfig(t.TempDir())
	writeBrokerPID(t, st, os.Getpid())
	if err := os.WriteFile(st.DirectiveSock(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r := checkDirectives(app, st)
	if !r.ok {
		t.Fatalf("broker alive + socket present must pass: %+v", r)
	}
	if !strings.Contains(r.detail, "socket present") {
		t.Fatalf("detail should say socket present: %q", r.detail)
	}
}

func TestCheckDirectivesBrokerRunningSocketAbsent(t *testing.T) {
	app := writeDirectivesConfig(t, "operator/allowed_signers")
	writeAllowedSigners(t, app.OperatorAllowedSignersPath())
	st := state.ForConfig(t.TempDir())
	writeBrokerPID(t, st, os.Getpid()) // alive, but directive.sock never created
	r := checkDirectives(app, st)
	if r.ok {
		t.Fatal("broker alive but directive socket absent must fail")
	}
	if !strings.Contains(r.detail, "socket") {
		t.Fatalf("failure should be about the missing directive socket: %+v", r)
	}
}

func TestCheckRemoteDisabled(t *testing.T) {
	app := loadInstance(t, "")
	st := state.ForConfig(t.TempDir())
	r := checkRemote(context.Background(), app, st, okProbes, nil)
	if !r.ok {
		t.Fatalf("remote disabled must pass: %+v", r)
	}
	if !strings.Contains(r.detail, "disabled") {
		t.Fatalf("detail should say disabled: %q", r.detail)
	}
}

func TestCheckRemoteNoPIDFile(t *testing.T) {
	app := loadInstance(t, "remote:\n  enabled: true\n  base_url: \"https://demo.tailnet.ts.net\"\n  allowed_users: [op@example.com]\n")
	st := state.ForConfig(t.TempDir()) // no remote.pid — never started
	r := checkRemote(context.Background(), app, st, okProbes, nil)
	if r.ok {
		t.Fatal("enabled but never started (no remote.pid) must fail")
	}
	if !strings.Contains(r.fix, "lever apply") {
		t.Fatalf("fix should point at lever apply: %q", r.fix)
	}
}

func TestCheckRemoteHealthz500(t *testing.T) {
	app := loadInstance(t, "remote:\n  enabled: true\n  base_url: \"https://demo.tailnet.ts.net\"\n  allowed_users: [op@example.com]\n")
	st := state.ForConfig(t.TempDir())
	writeRemotePID(t, st, os.Getpid())

	p := healthyRemoteProbes()
	p.remoteHealthz = func(healthzProbe) (int, error) { return 500, nil }

	r := checkRemote(context.Background(), app, st, p, nil)
	if r.ok {
		t.Fatal("a non-200 from the healthz probe must fail")
	}
	if !strings.Contains(r.detail, "500") {
		t.Fatalf("detail should mention the bad status: %q", r.detail)
	}
}

func TestCheckRemoteHealthy(t *testing.T) {
	app := loadInstance(t, "remote:\n  enabled: true\n  base_url: \"https://demo.tailnet.ts.net\"\n  allowed_users: [op@example.com]\n")
	st := state.ForConfig(t.TempDir())
	writeRemotePID(t, st, os.Getpid())

	r := checkRemote(context.Background(), app, st, healthyRemoteProbes(), nil)
	if !r.ok {
		t.Fatalf("pid alive + listening + chat page 200 must pass: %+v", r)
	}
}

// The proxy's allowed_users gate trusts the identity header. Doctor runs
// host-side, as trusted as the state it reads, so it sends the first allowed user, or
// a pinned instance would 403 its own check.
func TestCheckRemoteHealthzProbeUsesFirstAllowedUser(t *testing.T) {
	app := loadInstance(t, "remote:\n  enabled: true\n  base_url: \"https://demo.tailnet.ts.net\"\n  allowed_users: [\"steve@example.com\", \"other@example.com\"]\n")
	st := state.ForConfig(t.TempDir())
	writeRemotePID(t, st, os.Getpid())

	var got healthzProbe
	p := healthyRemoteProbes()
	p.remoteHealthz = func(hp healthzProbe) (int, error) {
		got = hp
		return 200, nil
	}

	if r := checkRemote(context.Background(), app, st, p, nil); !r.ok {
		t.Fatalf("expected pass, got %+v", r)
	}
	if got.Login != "steve@example.com" || got.Header != "Tailscale-User-Login" {
		t.Fatalf("probe should carry the first allowed_users entry in Tailscale-User-Login, got %+v", got)
	}
	if got.Addr != "127.0.0.1:8445" || got.Port != 8445 {
		t.Fatalf("probe should dial the loopback listener, got %+v", got)
	}
}

// With another front, the probe speaks its header and dials the bind address:
// a non-loopback bind has no 127.0.0.1 listener.
func TestCheckRemoteHealthzProbeFollowsIdentityHeaderAndBind(t *testing.T) {
	app := loadInstance(t, "remote:\n  enabled: true\n  base_url: \"https://vm.exe.xyz:8445\"\n"+
		"  identity_header: x-exedev-email\n  bind: 10.0.0.5\n  allowed_users: [\"me@example.com\"]\n")
	st := state.ForConfig(t.TempDir())
	writeRemotePID(t, st, os.Getpid())

	var got healthzProbe
	var dialed string
	p := healthyRemoteProbes()
	p.dial = func(addr string) error { dialed = addr; return nil }
	p.remoteHealthz = func(hp healthzProbe) (int, error) {
		got = hp
		return 200, nil
	}
	if r := checkRemote(context.Background(), app, st, p, nil); !r.ok {
		t.Fatalf("expected pass, got %+v", r)
	}
	if dialed != "10.0.0.5:8445" || got.Addr != "10.0.0.5:8445" {
		t.Fatalf("liveness dialed %q, healthz dialed %q; want the bind address", dialed, got.Addr)
	}
	if got.Header != "X-Exedev-Email" || got.Login != "me@example.com" {
		t.Fatalf("probe identity = %+v, want the configured header in canonical form", got)
	}
}

// The probe's Host is the loopback name the proxy's Host gate admits for
// host-side probes, even when it dials a non-loopback bind address.
func TestRemoteHealthzProbeSendsTheLoopbackHost(t *testing.T) {
	var gotHost, gotHeader string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost, gotHeader = r.Host, r.Header.Get("X-Exedev-Email")
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	status, err := remoteHealthzProbe(healthzProbe{Addr: addr, Port: 8445, Header: "X-Exedev-Email", Login: "me@example.com"})
	if err != nil || status != http.StatusOK {
		t.Fatalf("probe: %d, %v", status, err)
	}
	if gotHost != "127.0.0.1:8445" || gotHeader != "me@example.com" {
		t.Fatalf("Host %q, header %q", gotHost, gotHeader)
	}
}

// Each weakening setting gets a warning row, never a failure; a default
// remote block passes plainly.
func TestCheckRemoteExposure(t *testing.T) {
	base := "remote:\n  enabled: true\n  base_url: \"https://demo.tailnet.ts.net\"\n  allowed_users: [op@example.com]\n"
	if r := checkRemoteExposure(loadInstance(t, base)); !r.ok || r.fix != "" {
		t.Fatalf("default remote: want a plain pass, got %+v", r)
	}
	if r := checkRemoteExposure(loadInstance(t, "")); !r.ok || r.fix != "" {
		t.Fatalf("remote off: want a plain pass, got %+v", r)
	}
	for name, extra := range map[string]string{
		"non-loopback bind":    "  bind: 10.0.0.5\n",
		"wildcard bind":        "  bind: 0.0.0.0\n  allow_wildcard_bind: true\n  identity_header: X-ExeDev-Email\n",
		"trust_forwarded_host": "  trust_forwarded_host: true\n",
	} {
		t.Run(name, func(t *testing.T) {
			r := checkRemoteExposure(loadInstance(t, base+extra))
			if !r.ok || r.fix == "" || r.detail == "" {
				t.Fatalf("want a warning row (ok with a fix), got %+v", r)
			}
		})
	}
}

func TestCheckClaudeVersion(t *testing.T) {
	probes := func(v string, err error) doctorProbes {
		return doctorProbes{claudeVersion: func(string) (string, error) { return v, err }}
	}
	if got := checkClaudeVersion("img", "", probes("2.1.207", nil)); !got.ok || !strings.Contains(got.detail, "2.1.207") {
		t.Fatalf("expected pass reporting the version, got %+v", got)
	}

	if got := checkClaudeVersion("img", "", probes("", nil)); !got.ok {
		t.Fatalf("missing label should be informational, not a failure, got %+v", got)
	}

	if got := checkClaudeVersion("img", "", probes("", fmt.Errorf("no such image"))); got.ok {
		t.Fatalf("inspect error should fail the check")
	}
}

// With an image_tar the label comes from the archive and host docker is never
// consulted; a tar missing the ref fails with the tar named.
func TestCheckClaudeVersionFromTar(t *testing.T) {
	dockerProbe := func(string) (string, error) { return "", fmt.Errorf("docker: command not found") }
	p := doctorProbes{
		claudeVersion:    dockerProbe,
		claudeVersionTar: func(tar, ref string) (string, error) { return "2.1.240", nil },
	}
	got := checkClaudeVersion("img", "/inst/images/img.tar", p)
	if !got.ok || !strings.Contains(got.detail, "2.1.240") || !strings.Contains(got.detail, "img.tar") {
		t.Fatalf("expected pass naming the version and the tar, got %+v", got)
	}
	p.claudeVersionTar = func(tar, ref string) (string, error) { return "", fmt.Errorf("image %q is not in the tar", ref) }
	got = checkClaudeVersion("img", "/inst/images/img.tar", p)
	if got.ok || !strings.Contains(got.detail, "img.tar") {
		t.Fatalf("a tar read failure must fail the check naming the tar, got %+v", got)
	}
}

// TestCheckLeverVersion: the image tag names only the arch, so the label says
// which lever built the in-jail binaries. A different release fails; no label
// or an unreadable image is "not checked".
func TestCheckLeverVersion(t *testing.T) {
	const host, hostFull = "0.28.1", "0.28.1 (21ff051f651f)"
	for _, tc := range []struct {
		name   string
		label  string
		err    error
		ok     bool
		detail string
		fix    string
	}{
		{"same build", "0.28.1 (21ff051f651f)", nil, true, "the same as the host", ""},
		{"same release, other commit", "0.28.1 (0123456789ab-dirty)", nil, true, "same release 0.28.1 (the release is compared, not the commit)", ""},
		{"same release, bare label", "0.28.1\n", nil, true, "same release 0.28.1", ""},
		{"older release", "0.7.0 (26c87cd47dcc)", nil, false, "carries lever 0.7.0 (26c87cd47dcc) but the host lever is 0.28.1 (21ff051f651f)", "make lever-image"},
		{"newer release", "0.29.0", nil, false, "carries lever 0.29.0 but the host lever is", "lever stop && lever start"},
		{"release is a prefix of the host's", "0.28", nil, false, "carries lever 0.28 ", "lever apply"},
		{"no label", "", nil, true, "not checked: no lever_version label on img — the image predates the label", ""},
		{"blank label", "  \n", nil, true, "not checked: no lever_version label", ""},
		{"inspect fails", "", fmt.Errorf("no such image\nsecond line"), true, "not checked (could not inspect image img): no such image", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := doctorProbes{leverVersion: func(string) (string, error) { return tc.label, tc.err }}
			r := checkLeverVersion("img", "", host, hostFull, 3, p)
			if r.name != "agent lever version" || r.ok != tc.ok || !strings.Contains(r.detail, tc.detail) || !strings.Contains(r.fix, tc.fix) {
				t.Fatalf("got %+v, want ok=%v detail~%q fix~%q", r, tc.ok, tc.detail, tc.fix)
			}
			if tc.ok && r.fix != "" {
				t.Fatalf("a passing row carries no fix: %+v", r)
			}
			if strings.Contains(r.detail, "second line") {
				t.Fatalf("only the first line of an inspect error belongs in the detail: %q", r.detail)
			}
		})
	}
}

// With a lever_jail_abi label the ABI decides, not the release: an older
// release with unchanged in-jail code passes and names the difference; a
// different ABI fails.
func TestCheckLeverVersionJailABI(t *testing.T) {
	const host, hostFull, hostABI = "0.34.2", "0.34.2 (21ff051f651f)", 4
	for _, tc := range []struct {
		name    string
		version string
		abi     string
		ok      bool
		detail  string
		not     string
		fix     string
	}{
		{"same ABI, earlier release", "0.34.1 (0123456789ab)", "4\n", true,
			"carries jail ABI 4, built from lever 0.34.1 (0123456789ab), the same as the host lever; host lever is 0.34.2 (21ff051f651f) (info:", "--fresh", ""},
		{"same ABI, same build", hostFull, "4", true, "the same build as the host", "info:", ""},
		{"same ABI, no version label", "", "4", true, "carries jail ABI 4, the same as the host lever", "built from", ""},
		{"other ABI, same release", "0.34.2 (0123456789ab)", "3", false,
			"carries jail ABI 3, built from lever 0.34.2 (0123456789ab) but the host lever (0.34.2 (21ff051f651f)) has jail ABI 4", "", "lever stop && lever start"},
		{"newer ABI", "0.35.0", "5", false, "carries jail ABI 5", "", "make lever-image"},
		{"blank ABI falls back to the release", "0.34.1 (0123456789ab)", "  ", false,
			"carries lever 0.34.1 (0123456789ab) but the host lever is 0.34.2 (21ff051f651f)", "", "make lever-image"},
		{"no ABI label, same release", "0.34.2", "", true, "same release 0.34.2", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := doctorProbes{
				leverVersion: func(string) (string, error) { return tc.version, nil },
				jailABI:      func(string) (string, error) { return tc.abi, nil },
			}
			r := checkLeverVersion("img", "", host, hostFull, hostABI, p)
			if r.ok != tc.ok || !strings.Contains(r.detail, tc.detail) || !strings.Contains(r.fix, tc.fix) ||
				(tc.not != "" && strings.Contains(r.detail+r.fix, tc.not)) {
				t.Fatalf("got %+v, want ok=%v detail~%q (without %q) fix~%q", r, tc.ok, tc.detail, tc.not, tc.fix)
			}
			if tc.ok && r.fix != "" {
				t.Fatalf("a passing row carries no fix: %+v", r)
			}
		})
	}

	p := doctorProbes{
		leverVersion:    func(string) (string, error) { return "", fmt.Errorf("docker: command not found") },
		jailABI:         func(string) (string, error) { return "", fmt.Errorf("docker: command not found") },
		leverVersionTar: func(tar, ref string) (string, error) { return "0.34.1", nil },
		jailABITar:      func(tar, ref string) (string, error) { return "4", nil },
	}
	if r := checkLeverVersion("img", "/inst/images/img.tar", host, hostFull, hostABI, p); !r.ok || !strings.Contains(r.detail, "img.tar") || !strings.Contains(r.detail, "jail ABI 4") {
		t.Fatalf("tar, same ABI: %+v", r)
	}
	p.jailABITar = func(tar, ref string) (string, error) { return "", fmt.Errorf("unreadable") }
	if r := checkLeverVersion("img", "/inst/images/img.tar", host, hostFull, hostABI, p); !r.ok || !strings.Contains(r.detail, "not checked") {
		t.Fatalf("tar, ABI unreadable: %+v", r)
	}
}

func TestCheckLeverVersionFromTar(t *testing.T) {
	p := doctorProbes{
		leverVersion:    func(string) (string, error) { return "", fmt.Errorf("docker: command not found") },
		leverVersionTar: func(tar, ref string) (string, error) { return "0.27.0 (aaaaaaaaaaaa)", nil },
	}
	got := checkLeverVersion("img", "/inst/images/img.tar", "0.28.1", "0.28.1 (21ff051f651f)", 3, p)
	if got.ok || !strings.Contains(got.detail, "0.27.0") || !strings.Contains(got.detail, "img.tar") {
		t.Fatalf("expected a failure naming the version and the tar, got %+v", got)
	}
	p.leverVersionTar = func(tar, ref string) (string, error) { return "", fmt.Errorf("image %q is not in the tar", ref) }
	got = checkLeverVersion("img", "/inst/images/img.tar", "0.28.1", "0.28.1 (21ff051f651f)", 3, p)
	if !got.ok || !strings.Contains(got.detail, "not checked") || !strings.Contains(got.detail, "img.tar") {
		t.Fatalf("a tar read failure is not-checked, naming the tar, got %+v", got)
	}
}

func TestStateRel(t *testing.T) {
	st := state.ForConfig(filepath.Join(t.TempDir(), "inst"))
	if got := stateRel(st, st.RemoteLog()); got != ".lever-state/remote.log" {
		t.Fatalf("stateRel = %q", got)
	}
	if got := stateRel(st, st.Log()); got != ".lever-state/broker.log" {
		t.Fatalf("stateRel = %q", got)
	}
	// A path deeper in it keeps its parents: the chat store is chat/store.
	if got := stateRel(st, st.ChatStore()); got != ".lever-state/chat/store" {
		t.Fatalf("stateRel = %q", got)
	}
	if got := stateDirName(); got != ".lever-state" {
		t.Fatalf("stateDirName = %q", got)
	}
}

func TestCheckListeningProcess(t *testing.T) {
	status := func(pid int, found, alive bool) func() (int, bool, bool) {
		return func() (int, bool, bool) { return pid, found, alive }
	}
	for _, tc := range []struct {
		name   string
		status func() (int, bool, bool)
		dial   dialFunc
		ok     bool
		detail string
		fix    string
	}{
		{"never started", status(0, false, false), okDial, false, "no x.pid — the thing was never started", "start it"},
		{"stale pid", status(42, true, false), okDial, false, "x.pid names pid 42, but that process is gone", "start it"},
		{"not listening", status(42, true, true), failDial, false, "pid 42 is alive but nothing is listening on 127.0.0.1:1", "inspect .lever-state/x.log, then restart"},
		{"healthy", status(42, true, true), okDial, true, "pid 42, serving on 127.0.0.1:1", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := checkListeningProcess("n", "x.pid", "the thing", ".lever-state/x.log", "start it", tc.status, "127.0.0.1:1", tc.dial)
			if r.ok != tc.ok || !strings.Contains(r.detail, tc.detail) || !strings.Contains(r.fix, tc.fix) {
				t.Fatalf("got %+v, want ok=%v detail~%q fix~%q", r, tc.ok, tc.detail, tc.fix)
			}
		})
	}
}

func TestImageLabelProbe(t *testing.T) {
	r := proc.NewFakeRunner()
	r.Script("docker image inspect --format {{index .Config.Labels \"claude_code_version\"}} labelled", proc.Result{Stdout: "2.1.207\n"})
	r.Script("docker image inspect --format {{index .Config.Labels \"claude_code_version\"}} bare", proc.Result{Stdout: "<no value>\n"})
	r.Script("docker image inspect --format {{index .Config.Labels \"lever_version\"}} labelled", proc.Result{Stdout: "0.28.1 (21ff051f651f)\n"})
	if v, err := imageLabelProbe(r, "labelled", claudeVersionLabel); err != nil || v != "2.1.207" {
		t.Fatalf("labelled: %q, %v", v, err)
	}
	if v, err := imageLabelProbe(r, "labelled", leverVersionLabel); err != nil || v != "0.28.1 (21ff051f651f)" {
		t.Fatalf("lever label: %q, %v", v, err)
	}
	if v, err := imageLabelProbe(r, "bare", claudeVersionLabel); err != nil || v != "" {
		t.Fatalf("bare: %q, %v", v, err)
	}
	if _, err := imageLabelProbe(r, "missing", claudeVersionLabel); err == nil {
		t.Fatal("an inspect failure must be an error")
	}
}

// A nil probe would panic the first time a real check reached it.
func TestProductionProbesWiresEveryField(t *testing.T) {
	p := productionProbes(proc.NewFakeRunner())
	if p.dial == nil || p.claudeVersion == nil ||
		p.claudeVersionTar == nil || p.leverVersion == nil || p.leverVersionTar == nil ||
		p.jailABI == nil || p.jailABITar == nil ||
		p.remoteHealthz == nil || p.portHolder == nil {
		t.Fatalf("productionProbes left a probe nil: %+v", p)
	}
}

func TestCheckManagerLive(t *testing.T) {
	now := time.Date(2026, 9, 12, 8, 0, 0, 0, time.UTC)
	listing := func(agents ...agentrt.Agent) agentLister {
		return func(context.Context, string) ([]agentrt.Agent, error) { return agents, nil }
	}
	exited := func(code int) exitReader {
		return func(_ context.Context, agent string) (int, bool, error) {
			if agent != "assistant" {
				t.Fatalf("exit read for %q", agent)
			}
			return code, true, nil
		}
	}
	cases := []struct {
		label      string
		list       agentLister
		exit       exitReader
		ok         bool
		wantDetail string
		wantFix    string
	}{
		{"running", listing(agentrt.Agent{Slug: "assistant", Phase: "running", ContainerStatus: "Up 4 days"}), nil, true, "Up 4 days", ""},
		// Crashed and offline fail even with the container up. Stalled passes: an
		// idle manager reads stalled too.
		{"running, completed", listing(agentrt.Agent{Slug: "assistant", Phase: "running", ContainerStatus: "Up 4 days", Activity: "completed", LastActivityEvent: now.Add(-3 * time.Minute)}), nil, true, "activity completed, 3m0s ago", ""},
		{"running, working long", listing(agentrt.Agent{Slug: "assistant", Phase: "running", ContainerStatus: "Up 4 days", Activity: "working", LastActivityEvent: now.Add(-40 * time.Minute)}), nil, true, "activity working, 40m0s ago", ""},
		{"running, no event time", listing(agentrt.Agent{Slug: "assistant", Phase: "running", ContainerStatus: "Up 4 days", Activity: "waiting_for_input"}), nil, true, "activity waiting_for_input)", ""},
		{"running, stalled", listing(agentrt.Agent{Slug: "assistant", Phase: "running", ContainerStatus: "Up 4 days", Activity: "stalled", LastActivityEvent: now.Add(-6 * time.Minute)}), nil, true, "idle at its prompt, or a turn that never finished", ""},
		{"running, offline", listing(agentrt.Agent{Slug: "assistant", Phase: "running", ContainerStatus: "Up 4 days", Activity: "offline"}), nil, false, "offline", "lever attach"},
		{"running, crashed", listing(agentrt.Agent{Slug: "assistant", Phase: "running", ContainerStatus: "Up 4 days", Activity: "crashed"}), nil, false, "crashed", "lever attach"},
		{"running, idle", listing(agentrt.Agent{Slug: "assistant", Phase: "running", ContainerStatus: "Up 4 days", Activity: "idle", LastActivityEvent: now.Add(-2 * time.Hour)}), nil, true, "activity idle, 2h0m0s ago", ""},
		{"running, harness error", listing(agentrt.Agent{Slug: "assistant", Phase: "running", ContainerStatus: "Up 4 days", Activity: "harness_error", LastActivityEvent: now.Add(-5 * time.Minute)}), nil, false, "model, API or auth error", "credential row"},
		{"running, quota exhausted", listing(agentrt.Agent{Slug: "assistant", Phase: "running", ContainerStatus: "Up 4 days", Activity: "quota_exhausted", LastActivityEvent: now.Add(-5 * time.Minute)}), nil, false, "rate-limit or quota error", "lever usage"},
		{"absent", listing(agentrt.Agent{Slug: "scratch", Phase: "running", ContainerStatus: "Up 1 second"}), nil, false, "no record", "lever start"},
		{"suspended", listing(agentrt.Agent{Slug: "assistant", Phase: "suspended"}), nil, false, `phase "suspended"`, "on its conversation"},
		{"stopped", listing(agentrt.Agent{Slug: "assistant", Phase: "stopped"}), nil, false, `phase "stopped"`, "/resume"},
		{"starting", listing(agentrt.Agent{Slug: "assistant", Phase: "starting"}), nil, false, `phase "starting"`, "lever start"},
		// An exited container: its code picks the fixed hint.
		{"exited 70", listing(agentrt.Agent{Slug: "assistant", Phase: "error", ContainerStatus: "Exited (70) 3 seconds ago"}), exited(70), false, "exited with code 70: the tmux server ended", "on its conversation"},
		{"exited, unknown code", listing(agentrt.Agent{Slug: "assistant", Phase: "error"}), exited(3), false, "exited with code 3", "lever start"},
		{"error, no container", listing(agentrt.Agent{Slug: "assistant", Phase: "error"}), func(context.Context, string) (int, bool, error) { return 0, false, nil }, false, `phase "error"`, "lever start"},
	}
	for _, c := range cases {
		r := checkManagerLive(context.Background(), "/lever", "assistant", c.list, c.exit, now)
		if r.ok != c.ok {
			t.Fatalf("%s: ok=%v, want %v (%+v)", c.label, r.ok, c.ok, r)
		}
		if !strings.Contains(r.detail, c.wantDetail) {
			t.Errorf("%s: detail %q should mention %q", c.label, r.detail, c.wantDetail)
		}
		if c.wantFix != "" && !strings.Contains(r.fix, c.wantFix) {
			t.Errorf("%s: fix %q should mention %q", c.label, r.fix, c.wantFix)
		}
	}
	// A listing failure is "not checked", never a pass and never a finding.
	r := checkManagerLive(context.Background(), "/lever", "assistant", func(context.Context, string) ([]agentrt.Agent, error) {
		return nil, errors.New("connection refused\nusage: podman ps ...")
	}, nil, now)
	if !r.ok || !strings.Contains(r.detail, "not checked") || strings.Contains(r.detail, "usage") {
		t.Fatalf("list error must read as not-checked with only the first line: %+v", r)
	}
}

// TestCheckManagerImage: a resume never moves the record's image, so a changed
// manager.image looks healthy on the version row alone.
func TestCheckManagerImage(t *testing.T) {
	listing := func(agents ...agentrt.Agent) agentLister {
		return func(context.Context, string) ([]agentrt.Agent, error) { return agents, nil }
	}
	cases := []struct {
		label      string
		list       agentLister
		ok         bool
		wantDetail string
		wantFix    string
	}{
		{"same", listing(agentrt.Agent{Slug: "assistant", Phase: "running", Image: "lever.local/lever-claude:arm64"}), true, "lever.local/lever-claude:arm64", ""},
		{"created by an older lever on the bare name", listing(agentrt.Agent{Slug: "assistant", Phase: "running", Image: "oldlocal/lever-claude:arm64"}), false, "assistant (oldlocal/lever-claude:arm64) recorded on an unqualified image name", "lever stop && lever start"},
		{"same, podman-qualified bare", listing(agentrt.Agent{Slug: "assistant", Phase: "running", Image: "localhost/oldlocal/lever-claude:arm64"}), false, "unqualified", "lever stop && lever start"},
		{"unqualified, configured bare", listing(agentrt.Agent{Slug: "assistant", Phase: "running", Image: "lever-claude:arm64"}), false, "unqualified", "lever stop && lever start"},
		{"a worker on a bare name", listing(agentrt.Agent{Slug: "assistant", Phase: "running", Image: "lever.local/lever-claude:arm64"}, agentrt.Agent{Slug: "w", Image: "oldlocal/lever-claude:arm64"}), false, "w (oldlocal/lever-claude:arm64)", "lever worker recycle NAME"},
		{"a worker with no image", listing(agentrt.Agent{Slug: "assistant", Phase: "running", Image: "lever.local/lever-claude:arm64"}, agentrt.Agent{Slug: "w"}), false, "w (no image)", "lever worker purge NAME --force"},
		{"a worker on a digest", listing(agentrt.Agent{Slug: "assistant", Phase: "running", Image: "lever.local/lever-claude:arm64"}, agentrt.Agent{Slug: "w", Image: "x@sha256:aa"}), true, "as configured", ""},
		{"drifted", listing(agentrt.Agent{Slug: "assistant", Phase: "suspended", Image: "oldlocal/lever-claude:v1"}), false, "oldlocal/lever-claude:v1", "lever stop && lever start"},
		{"no manager record, a worker on a bare name", listing(agentrt.Agent{Slug: "w", Image: "oldlocal/lever-claude:arm64"}), false, "w (oldlocal/lever-claude:arm64) recorded on an unqualified", "lever worker recycle NAME"},
		{"drifted manager, a worker on a bare name", listing(agentrt.Agent{Slug: "assistant", Phase: "running", Image: "lever.local/other:arm64"}, agentrt.Agent{Slug: "w", Image: "oldlocal/lever-claude:arm64"}), false, "w (oldlocal/lever-claude:arm64)", "lever stop && lever start"},
		{"no record", listing(agentrt.Agent{Slug: "scratch", Phase: "running", Image: "lever.local/x:1"}), true, "not checked", ""},
		{"record without image", listing(agentrt.Agent{Slug: "assistant", Phase: "running"}), false, "assistant (no image)", "lever stop && lever start"},
		{"list fails", func(context.Context, string) ([]agentrt.Agent, error) { return nil, fmt.Errorf("hub down") }, true, "not checked", ""},
	}
	if r := checkManagerImage(context.Background(), "/lever", "assistant", "", listing()); r.ok || !strings.Contains(r.fix, "manager.image") {
		t.Errorf("no manager.image: %+v", r)
	}
	for _, c := range cases {
		configured := "lever.local/lever-claude:arm64"
		if strings.HasPrefix(c.label, "unqualified, configured bare") {
			configured = "lever-claude:arm64"
		}
		r := checkManagerImage(context.Background(), "/lever", "assistant", configured, c.list)
		if c.label == "same" && r.fix != "" {
			t.Fatalf("same: a fix %q on a healthy row", r.fix)
		}
		if r.ok != c.ok {
			t.Fatalf("%s: ok=%v, want %v (%+v)", c.label, r.ok, c.ok, r)
		}
		if !strings.Contains(r.detail, c.wantDetail) {
			t.Errorf("%s: detail %q should mention %q", c.label, r.detail, c.wantDetail)
		}
		if !strings.Contains(r.fix, c.wantFix) {
			t.Errorf("%s: fix %q should mention %q", c.label, r.fix, c.wantFix)
		}
	}
}

// The advice names the manager's next start, which takes the image the
// config names; --fresh is not needed for that.
func TestCheckClaudeVersionAdvisesNextStart(t *testing.T) {
	p := doctorProbes{claudeVersion: func(string) (string, error) { return "2.1.240", nil }}
	got := checkClaudeVersion("img", "", p)
	if !strings.Contains(got.detail, "lever stop && lever start") || strings.Contains(got.detail, "--fresh") {
		t.Fatalf("detail = %q", got.detail)
	}
}

// Doctor is read-only: a missing tree fails pointing at `lever init` and is
// never created.
func TestCheckOperatorSkillsMissingTreeFailsWithoutCreating(t *testing.T) {
	root := t.TempDir()
	tree := filepath.Join(root, "workspace")
	app := &config.App{Tree: tree, Workers: []config.Worker{{Name: "scratch", Dir: "workers/scratch"}}}
	res := checkOperatorSkills(app, state.ForConfig(root))
	if res.ok {
		t.Fatalf("missing tree must fail: %+v", res)
	}
	if !strings.Contains(res.fix, "lever init") {
		t.Fatalf("fix must point at lever init: %+v", res)
	}
	if _, err := os.Lstat(tree); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("doctor must not create the tree (err=%v)", err)
	}
}

func TestCheckWorkerTicketMounts(t *testing.T) {
	listing := func(agents ...agentrt.Agent) agentLister {
		return func(context.Context, string) ([]agentrt.Agent, error) { return agents, nil }
	}
	mountsOf := func(m map[string][]string, broken ...string) mountLister {
		return func(_ context.Context, ref string) ([]string, error) {
			if slices.Contains(broken, ref) {
				return nil, fmt.Errorf("podman exploded")
			}
			targets, ok := m[ref]
			if !ok {
				return nil, fmt.Errorf("inspect %s: %w", ref, jail.ErrNoContainer)
			}
			return targets, nil
		}
	}
	both := listing(
		agentrt.Agent{Slug: "a", Phase: "running", ContainerID: "ca"},
		agentrt.Agent{Slug: "b", Phase: "suspended", ContainerID: "cb"},
		agentrt.Agent{Slug: "assistant", Phase: "running", ContainerID: "cm"})
	cases := []struct {
		label      string
		workers    []string
		list       agentLister
		mounts     mountLister
		ok         bool
		wantDetail string
		wantFix    string
	}{
		{"all mounted", []string{"a", "b"}, both,
			mountsOf(map[string][]string{"ca": {"/workspace", "/run/lever"}, "cb": {"/run/lever"}}), true, "2 worker container(s) mount /run/lever", ""},
		{"one pre-channel", []string{"a", "b"}, both,
			mountsOf(map[string][]string{"ca": {"/workspace", "/run/lever"}, "cb": {"/workspace"}}), false, "worker b runs in a container without the /run/lever mount", "lever worker purge b --force"},
		{"both pre-channel", []string{"a", "b"}, both,
			mountsOf(map[string][]string{"ca": {"/workspace"}, "cb": {"/workspace"}}), false, "worker {a,b}", "purge {a,b}"},
		{"manager mount never inspected", []string{"a"}, both,
			mountsOf(map[string][]string{"ca": {"/run/lever"}}), true, "1 worker", ""},
		{"no record", []string{"ghost"}, both, mountsOf(nil), true, "no worker container", ""},
		// No id in the listing: the container is found by its name.
		{"no container id, found by name", []string{"a"}, listing(agentrt.Agent{Slug: "a", Phase: "running"}),
			mountsOf(map[string][]string{"lever--a": {"/workspace"}}), false, "worker a runs in a container without the /run/lever mount", "purge a"},
		{"no container at all", []string{"a"}, listing(agentrt.Agent{Slug: "a", Phase: "stopped"}), mountsOf(nil), true, "no worker container", ""},
		{"inspect fails", []string{"a"}, both, mountsOf(map[string][]string{}, "ca"), true, "not checked for worker a", ""},
		{"list fails", []string{"a"}, func(context.Context, string) ([]agentrt.Agent, error) { return nil, fmt.Errorf("hub down") }, mountsOf(nil), true, "not checked", ""},
		{"no workers", nil, both, mountsOf(nil), true, "no workers declared", ""},
		{"nil probes", []string{"a"}, nil, nil, true, "not checked", ""},
	}
	for _, c := range cases {
		r := checkWorkerTicketMounts(context.Background(), "/lever", c.workers, c.list, c.mounts)
		if r.name != "worker ticket mounts" {
			t.Fatalf("%s: name = %q", c.label, r.name)
		}
		if r.ok != c.ok {
			t.Fatalf("%s: ok=%v, want %v (%+v)", c.label, r.ok, c.ok, r)
		}
		if !strings.Contains(r.detail, c.wantDetail) {
			t.Errorf("%s: detail %q should mention %q", c.label, r.detail, c.wantDetail)
		}
		if !strings.Contains(r.fix, c.wantFix) {
			t.Errorf("%s: fix %q should mention %q", c.label, r.fix, c.wantFix)
		}
	}
}

func TestCheckManagerReadOnly(t *testing.T) {
	listing := func(agents ...agentrt.Agent) agentLister {
		return func(context.Context, string) ([]agentrt.Agent, error) { return agents, nil }
	}
	inspectOf := func(m map[string][]jail.Mount, broken ...string) mountInspector {
		return func(_ context.Context, ref string) ([]jail.Mount, error) {
			if slices.Contains(broken, ref) {
				return nil, fmt.Errorf("podman exploded")
			}
			mounts, ok := m[ref]
			if !ok {
				return nil, fmt.Errorf("inspect %s: %w", ref, jail.ErrNoContainer)
			}
			return mounts, nil
		}
	}
	// probeOf: targets in replaced cover another directory than the host's.
	probeOf := func(err error, replaced ...string) liveMountChecker {
		return func(_ context.Context, _ string, want []jail.LiveMount) ([]jail.LiveMountProblem, error) {
			if err != nil {
				return nil, err
			}
			var out []jail.LiveMountProblem
			for _, w := range want {
				if slices.Contains(replaced, w.Target) {
					out = append(out, jail.LiveMountProblem{Target: w.Target, Reason: jail.LiveMountReplaced})
				}
			}
			return out, nil
		}
	}
	refused := probeOf(nil)
	want := []config.TreeMount{{Rel: "assistant"}, {Rel: "workers", WorkerPin: true}, {Rel: "assistant/tools", ReadOnly: true}, {Rel: "workers/w", WorkerPin: true}}
	mgr := listing(agentrt.Agent{Slug: "assistant", Phase: "running", ContainerStatus: "Up 3 hours", ContainerID: "cm"})
	ws := jail.Mount{Source: "/lever", Destination: "/workspace", RW: true}
	pin := jail.Mount{Source: "/lever/assistant", Destination: "/workspace/assistant", RW: true}
	ro := jail.Mount{Source: "/lever/assistant/tools", Destination: "/workspace/assistant/tools", RW: false}
	wpins := []jail.Mount{
		{Source: "/lever/workers", Destination: "/workspace/workers", RW: true},
		{Source: "/lever/workers/w", Destination: "/workspace/workers/w", RW: true},
	}
	full := append([]jail.Mount{ws, pin, ro}, wpins...)
	with := func(ms ...jail.Mount) []jail.Mount { return append(append([]jail.Mount{}, ms...), wpins...) }
	cases := []struct {
		label      string
		want       []config.TreeMount
		list       agentLister
		inspect    mountInspector
		probe      liveMountChecker
		ok         bool
		warn       bool
		wantDetail string
		wantFix    string
	}{
		{"all mounted, probe refused", want, mgr, inspectOf(map[string][]jail.Mount{"cm": full}), refused, true, false, "1 path(s) read-only in \"assistant\", 3 pin(s) mounted (checked live from the guest", ""},
		{"created before the setting", want, mgr, inspectOf(map[string][]jail.Mount{"cm": {ws}}), refused, false, false,
			"assistant/tools not mounted read-only: the agent can write it", "lever stop && lever start"},
		{"entry pin missing", want, mgr, inspectOf(map[string][]jail.Mount{"cm": with(ws, ro)}), refused, false, false, "assistant not pinned: the agent can rename it away", "lever stop && lever start"},
		{"worker pin missing", want, mgr, inspectOf(map[string][]jail.Mount{"cm": {ws, pin, ro, wpins[0]}}), refused, false, false,
			"workers/w (a worker dir) not pinned: the manager can replace it with a symbolic link and have that worker mount a protected directory", "lever stop && lever start"},
		{"entry mounted rw", want, mgr, inspectOf(map[string][]jail.Mount{"cm": with(ws, pin, jail.Mount{Source: "/lever/assistant/tools", Destination: "/workspace/assistant/tools", RW: true})}), refused, false, false,
			"assistant/tools mounted read-write", "lever stop && lever start"},
		{"entry from another source", want, mgr, inspectOf(map[string][]jail.Mount{"cm": with(ws, pin, jail.Mount{Source: "/elsewhere", Destination: "/workspace/assistant/tools"})}), refused, false, false,
			"assistant/tools mounted from another source", "lever stop && lever start"},
		// The false OK the inspect alone gave: the mount is listed, but the host
		// replaced the directory and writes land in the new one.
		{"entry replaced on the host", want, mgr, inspectOf(map[string][]jail.Mount{"cm": full}), probeOf(nil, "/workspace/assistant/tools"), false, false,
			"assistant/tools covers another directory than the host has there now", "edit protected directories in place"},
		{"pin replaced on the host", want, mgr, inspectOf(map[string][]jail.Mount{"cm": full}), probeOf(nil, "/workspace/assistant"), false, false,
			"assistant covers another directory than the host has there now", "edit protected directories in place"},
		{"probe cannot run", want, mgr, inspectOf(map[string][]jail.Mount{"cm": full}), probeOf(errors.New("cannot read the running container's mounts from the guest")), true, true, "live check could not run", "re-run doctor"},
		// The first process sits in a namespace made inside the container: a staged
		// view.
		{"foreign namespace", want, mgr, inspectOf(map[string][]jail.Mount{"cm": full}), probeOf(jail.ErrForeignNamespace), false, false, "mount namespace made inside the container", "compromised"},
		{"probe not wired", want, mgr, inspectOf(map[string][]jail.Mount{"cm": full}), nil, true, true, "live check is not wired", "lever wiring gap"},
		{"container not running", want, listing(agentrt.Agent{Slug: "assistant", Phase: "suspended", ContainerStatus: "Exited (0) 2 minutes ago", ContainerID: "cm"}),
			inspectOf(map[string][]jail.Mount{"cm": full}), refused, true, true, "live check did not run (the manager container is not running)", "lever start"},
		// No id in the listing: the container is found by its name.
		{"no container id, found by name", want, listing(agentrt.Agent{Slug: "assistant", Phase: "running", ContainerStatus: "running"}),
			inspectOf(map[string][]jail.Mount{"lever--assistant": full}), refused, true, false, "checked live from the guest", ""},
		{"none configured", nil, mgr, inspectOf(nil), refused, true, false, "none configured", ""},
		{"none configured, nothing mounted", nil, mgr, inspectOf(map[string][]jail.Mount{"cm": {ws}}), refused, true, false, "none configured", ""},
		{"none configured, list fails", nil, func(context.Context, string) ([]agentrt.Agent, error) { return nil, fmt.Errorf("hub down") }, inspectOf(nil), refused, true, false, "none configured", ""},
		{"no record", want, listing(), inspectOf(nil), refused, true, false, "not checked (no manager record)", ""},
		{"no container", want, mgr, inspectOf(nil), refused, true, false, "not checked (no manager container)", ""},
		{"inspect fails", want, mgr, inspectOf(map[string][]jail.Mount{}, "cm"), refused, true, false, "not checked (could not inspect", ""},
		{"list fails", want, func(context.Context, string) ([]agentrt.Agent, error) { return nil, fmt.Errorf("hub down") }, inspectOf(nil), refused, true, false, "not checked", ""},
		{"nil probes", want, nil, nil, nil, true, false, "not checked", ""},
	}
	for _, c := range cases {
		r := checkManagerReadOnly(context.Background(), "/lever", "assistant", c.want, c.list, c.inspect, c.probe)
		if r.name != "manager read-only paths" {
			t.Fatalf("%s: name = %q", c.label, r.name)
		}
		if r.ok != c.ok {
			t.Fatalf("%s: ok=%v, want %v (%+v)", c.label, r.ok, c.ok, r)
		}
		if c.warn && (r.fix == "" || !strings.Contains(r.detail, "not") || strings.Contains(r.detail, "refused,")) {
			t.Errorf("%s: a probe that did not run must not read as confirmed: %q", c.label, r.detail)
		}
		if !strings.Contains(r.detail, c.wantDetail) {
			t.Errorf("%s: detail %q should mention %q", c.label, r.detail, c.wantDetail)
		}
		if !strings.Contains(r.fix, c.wantFix) {
			t.Errorf("%s: fix %q should mention %q", c.label, r.fix, c.wantFix)
		}
	}
}

func TestCheckGuestDNS(t *testing.T) {
	const probe = "timeout 10 getent ahosts api.anthropic.com"
	answered := proc.NewFakeRunner()
	answered.Script(probe, proc.Result{Stdout: "160.79.104.10 STREAM api.anthropic.com\n"})
	if got := checkGuestDNS(context.Background(), false, answered); !got.ok || !strings.Contains(got.detail, "resolves") {
		t.Fatalf("an answered lookup must pass, got %+v", got)
	}

	// getent exits 2 with no output when the name does not resolve.
	silent := proc.NewFakeRunner()
	silent.Script(probe, proc.Result{Code: 2})
	got := checkGuestDNS(context.Background(), false, silent)
	if got.ok || !strings.Contains(got.detail, "cannot resolve") || !strings.Contains(got.fix, "LIMADNS") {
		t.Fatalf("a failed lookup must fail naming the lima resolver path, got %+v", got)
	}

	// A resolver that never answers hits the probe's timeout (exit 124).
	hung := proc.NewFakeRunner()
	hung.Script(probe, proc.Result{Code: 124})
	if got := checkGuestDNS(context.Background(), false, hung); got.ok || !strings.Contains(got.detail, "timed out") {
		t.Fatalf("a hung lookup must fail as a timeout, got %+v", got)
	}

	// Closed egress: DNS is dropped by design, so the row is informational and
	// the guest is never probed.
	never := proc.NewFakeRunner()
	if got := checkGuestDNS(context.Background(), true, never); !got.ok || !strings.Contains(got.detail, "not checked") {
		t.Fatalf("closed egress must be informational, got %+v", got)
	}
	if len(never.Calls) != 0 {
		t.Fatalf("closed egress must not probe the guest: %+v", never.Calls)
	}
}

func TestCheckAgentNetwork(t *testing.T) {
	listing := func(agents ...agentrt.Agent) agentLister {
		return func(context.Context, string) ([]agentrt.Agent, error) { return agents, nil }
	}
	modesOf := func(m map[string]string, broken ...string) netModeLister {
		return func(_ context.Context, ref string) (string, error) {
			if slices.Contains(broken, ref) {
				return "", fmt.Errorf("podman exploded")
			}
			mode, ok := m[ref]
			if !ok {
				return "", fmt.Errorf("inspect %s: %w", ref, jail.ErrNoContainer)
			}
			return mode, nil
		}
	}
	fleet := listing(
		agentrt.Agent{Slug: "assistant", Phase: "running", ContainerID: "cm"},
		agentrt.Agent{Slug: "w1", Phase: "running", ContainerID: "c1"},
		agentrt.Agent{Slug: "w2", Phase: "running"}) // no id: found by container name
	agents := []string{"assistant", "w1", "w2", "never-started"}
	cases := []struct {
		label      string
		list       agentLister
		modes      netModeLister
		ok         bool
		wantDetail string
		wantFix    string
	}{
		{"all pasta", fleet, modesOf(map[string]string{"cm": "pasta", "c1": "pasta", "proj--w2": "pasta"}), true, "3 agent container(s) run pasta", ""},
		{"slirp4netns manager (lever#35)", fleet, modesOf(map[string]string{"cm": "slirp4netns", "c1": "pasta"}), false, "assistant (slirp4netns)", "lever stop`, then `lever start"},
		{"pasta with its own options reaches loopback", fleet, modesOf(map[string]string{"cm": "pasta:--map-host-loopback,169.254.1.2", "c1": "pasta"}), false, "can reach the guest's loopback", "lever stop`, then `lever start"},
		{"slirp4netns loopback is refused", fleet, modesOf(map[string]string{"cm": "pasta", "c1": "slirp4netns:allow_host_loopback=true"}), false, "w1 (slirp4netns:allow_host_loopback=true)", "lever stop`, then `lever start"},
		{"pasta lookalike", fleet, modesOf(map[string]string{"cm": "pastax", "c1": "pasta"}), false, "assistant (pastax)", "lever stop`, then `lever start"},
		{"host network worker by container name", fleet, modesOf(map[string]string{"cm": "pasta", "proj--w2": "host"}), false, "w2 (host)", "recreated"},
		{"loopback and host both named", fleet, modesOf(map[string]string{"cm": "slirp4netns", "proj--w2": "host"}), false, "w2 (host)", "lever start"},
		{"no containers", fleet, modesOf(nil), true, "no agent containers", ""},
		{"inspect failure is not a finding", fleet, modesOf(map[string]string{"cm": "pasta"}, "c1"), true, "could not inspect w1", ""},
		{"list failure", func(context.Context, string) ([]agentrt.Agent, error) { return nil, fmt.Errorf("hub down") }, modesOf(nil), true, "not checked (could not list agents)", ""},
		{"no probes", nil, nil, true, "not checked", ""},
	}
	for _, c := range cases {
		t.Run(c.label, func(t *testing.T) {
			r := checkAgentNetwork(context.Background(), "/lever/proj", agents, c.list, c.modes)
			if r.ok != c.ok || !strings.Contains(r.detail, c.wantDetail) || !strings.Contains(r.fix, c.wantFix) {
				t.Fatalf("got ok=%v detail=%q fix=%q; want ok=%v detail~%q fix~%q", r.ok, r.detail, r.fix, c.ok, c.wantDetail, c.wantFix)
			}
		})
	}
}

func TestNetworkCheckedAgentsIncludesManager(t *testing.T) {
	got := networkCheckedAgents("assistant", []string{"w1", "w2"})
	if !slices.Equal(got, []string{"assistant", "w1", "w2"}) {
		t.Fatalf("got %v; the manager must be inspected too", got)
	}
}

// TestCheckWorkerTreeBootstraps: a bootstrap.json under a worker's tree fails
// and names the file; the tree root's is the manager's. A path through a
// planted symlink fails too but gets no rm line, which could delete the
// manager's bootstrap.
func TestCheckWorkerTreeBootstraps(t *testing.T) {
	tree := t.TempDir()
	dirs := map[string]string{"a": filepath.Join(tree, "workers", "a"), "b": filepath.Join(tree, "workers", "b"), "c": filepath.Join(tree, "workers", "c")}
	for _, d := range []string{tree, dirs["a"], dirs["b"]} {
		if err := os.MkdirAll(filepath.Join(d, ".lever"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	managers := filepath.Join(tree, ".lever", "bootstrap.json")
	if err := os.WriteFile(managers, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := checkWorkerTreeBootstraps(tree, dirs); !r.ok {
		t.Fatalf("no worker copy: %+v, want a pass", r)
	}
	stray := filepath.Join(dirs["b"], ".lever", "bootstrap.json")
	if err := os.WriteFile(stray, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := checkWorkerTreeBootstraps(tree, dirs)
	if r.ok || !strings.Contains(r.detail, "worker b ") || !strings.Contains(r.fix, "rm -- "+shellQuote(stray)) {
		t.Fatalf("a copy in worker b's tree: %+v, want a failure that names b and the quoted file", r)
	}
	// Worker c plants `.lever` as a link to the manager's directory.
	if err := os.MkdirAll(dirs["c"], 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(tree, ".lever"), filepath.Join(dirs["c"], ".lever")); err != nil {
		t.Fatal(err)
	}
	r = checkWorkerTreeBootstraps(tree, dirs)
	viaLink := filepath.Join(dirs["c"], ".lever", "bootstrap.json")
	if r.ok || !strings.Contains(r.detail, "symbolic link") || strings.Contains(r.fix, viaLink) || !strings.Contains(r.fix, "do NOT delete through the path") {
		t.Fatalf("a planted .lever link: %+v, want a failure with no rm line for %s", r, viaLink)
	}
	if !strings.Contains(r.fix, shellQuote(stray)) {
		t.Fatalf("the real copy in worker b must still get its rm line: %q", r.fix)
	}
	if _, err := os.Stat(managers); err != nil {
		t.Fatalf("the manager's bootstrap must be untouched: %v", err)
	}
	if r := checkWorkerTreeBootstraps(tree, nil); !r.ok {
		t.Fatalf("no workers: %+v", r)
	}
}

// TestShellQuote: a pasted rm line must not expand anything a path contains.
func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{
		"/a/b":             `'/a/b'`,
		"/a/$(touch x)/b":  `'/a/$(touch x)/b'`,
		"/a/it's`id`/b":    `'/a/it'\''s` + "`id`" + `/b'`,
		"/a/new\nline -rf": `'/a/new` + "\n" + `line -rf'`,
	} {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestCheckNestedVirt(t *testing.T) {
	ctx := context.Background()
	if r := checkNestedVirt(ctx, false, false, nil, "", nil); !r.ok || !strings.Contains(r.detail, "not applicable") {
		t.Fatalf("off, not lima: %+v", r)
	}
	guestOK := func() *proc.FakeRunner {
		f := proc.NewFakeRunner()
		f.Script("stat -c %F %a /dev/kvm", proc.Result{Stdout: "character special file 666\n"})
		return f
	}
	has := func(ctx context.Context, ref, p string) (bool, error) { return true, nil }
	lacks := func(ctx context.Context, ref, p string) (bool, error) { return false, nil }

	if r := checkNestedVirt(ctx, true, true, guestOK(), "p--m", has); !r.ok {
		t.Fatalf("all good: %+v", r)
	}
	if r := checkNestedVirt(ctx, true, true, guestOK(), "p--m", lacks); r.ok || !strings.Contains(r.fix, "lever stop && lever start") {
		t.Fatalf("container lacks kvm: %+v", r)
	}
	bad := proc.NewFakeRunner()
	bad.Script("stat -c %F %a /dev/kvm", proc.Result{Stdout: "character special file 660\n"})
	if r := checkNestedVirt(ctx, true, true, bad, "p--m", has); r.ok || !strings.Contains(r.detail, "660") {
		t.Fatalf("wrong mode: %+v", r)
	}
	// Off on Lima: the manager created while it was on keeps the device.
	if r := checkNestedVirt(ctx, false, true, guestOK(), "p--m", has); r.ok || !strings.Contains(r.detail, "still has /dev/kvm") || !strings.Contains(r.fix, "lever stop && lever start") {
		t.Fatalf("off, manager has kvm: %+v", r)
	}
	if r := checkNestedVirt(ctx, false, true, guestOK(), "p--m", lacks); !r.ok {
		t.Fatalf("off, manager lacks kvm: %+v", r)
	}
}

func TestCheckRecyclableWorkers(t *testing.T) {
	if r := checkRecyclableWorkers(nil); !r.ok || r.detail != "no workers declared" {
		t.Fatalf("no workers: %+v", r)
	}
	ws := []config.Worker{{Name: "deal-2", Recyclable: true}, {Name: "scratch"}, {Name: "deal-1", Recyclable: true}}
	r := checkRecyclableWorkers(ws)
	if !r.ok || !strings.Contains(r.detail, "worker {deal-1,deal-2} recyclable") || strings.Contains(r.detail, "scratch") {
		t.Fatalf("two recyclable: %+v", r)
	}
	if r := checkRecyclableWorkers(ws[1:2]); !r.ok || !strings.Contains(r.detail, "no worker is recyclable") {
		t.Fatalf("none recyclable: %+v", r)
	}
}

func TestCheckMemoryBudget(t *testing.T) {
	cases := []struct {
		app  config.App
		want string
	}{
		{config.App{}, "none (memory is unset)"},
		{config.App{Memory: "32GiB", Manager: config.Manager{Resources: config.Resources{Memory: "2GiB"}}}, "29GiB for running agents (memory 32GiB less"},
		{config.App{Memory: "32GiB", Broker: config.Broker{MemoryBudget: "20GiB"}}, "20GiB for running agents (broker.memory_budget)"},
		{config.App{Memory: "16GiB", Templates: []config.Template{{Resources: config.Resources{Memory: "4GiB"}, MemorySizes: []string{"4GiB", "8GiB"}, MaxRunning: 3}}},
			"would need 24GiB"},
	}
	for _, c := range cases {
		r := checkMemoryBudget(&c.app, nil)
		if !r.ok || !strings.Contains(r.detail, c.want) {
			t.Errorf("%+v: %+v, want %q", c.app.Memory, r, c.want)
		}
	}
}

// The model credential row fails when the broker saw the model API refuse
// the credential, and names the file and the way out, never the content.
func TestModelCredentialRefused(t *testing.T) {
	p := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(p, []byte("s3cret"), 0o600); err != nil {
		t.Fatal(err)
	}
	ref := &broker.ModelRefusal{Status: 403, Revoked: true, Since: time.Now(), Calls: 3}
	read := func(r *broker.ModelRefusal, err error) refusalReader {
		return func(context.Context) (*broker.ModelRefusal, error) { return r, err }
	}
	ctx := context.Background()
	oauth := checkModelCredentialAccepted(ctx, "", p, read(ref, nil))
	if oauth.ok || !strings.Contains(oauth.detail, "revoked") || !strings.Contains(oauth.detail, p) || !strings.Contains(oauth.fix, "setup-token") {
		t.Errorf("oauth: %+v", oauth)
	}
	key := checkModelCredentialAccepted(ctx, p, "", read(&broker.ModelRefusal{Status: 401, Calls: 1}, nil))
	if key.ok || !strings.Contains(key.detail, "HTTP 401") || !strings.Contains(key.fix, "lever reload") {
		t.Errorf("api key: %+v", key)
	}
	if strings.Contains(oauth.detail+oauth.fix+key.detail+key.fix, "s3cret") {
		t.Error("a row holds the credential")
	}
	if r := checkModelCredentialAccepted(ctx, "", p, read(nil, nil)); !r.ok {
		t.Errorf("not refused: %+v", r)
	}
	if r := checkModelCredentialAccepted(ctx, "", p, read(nil, errors.New("no socket"))); !r.ok || !strings.Contains(r.detail, "not asked") {
		t.Errorf("no broker: %+v", r)
	}
	if r := checkModelCredentialAccepted(ctx, "", p+"-missing", read(ref, nil)); r.ok || !strings.Contains(r.detail, "missing") {
		t.Errorf("missing file: %+v", r)
	}
}
