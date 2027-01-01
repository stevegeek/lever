package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/agent"
	"github.com/stevegeek/lever/v2/internal/cap/ca"
	"github.com/stevegeek/lever/v2/internal/httpjson"
)

func TestCLICapabilityVerbsValidateArgsBeforeAnythingElse(t *testing.T) {
	// An absent -to would make the broker bind the token to the caller and
	// print it as a success. The checks must run before the identity load, so a
	// bad invocation reports the bad argument.
	missingID := filepath.Join(t.TempDir(), "no-such-id-dir")
	for _, tc := range []struct {
		name, verb, want string
		args             []string
	}{
		{"delegate without -to", "delegate", `"-to"`, []string{"-tool", "db", "-op", "read"}},
		{"delegate blank -to", "delegate", `"-to"`, []string{"-tool", "db", "-op", "read", "-to", "  "}},
		// A positional `to=worker` is a constraint while -to stays empty.
		{"delegate with positional to=", "delegate", `"-to"`, []string{"-tool", "db", "-op", "read", "to=worker"}},
		{"delegate without -tool", "delegate", `"-tool"`, []string{"-op", "read", "-to", "worker"}},
		{"request without -tool", "request", `"-tool"`, []string{"-op", "read"}},
		{"request without -op", "request", `"-op"`, []string{"-tool", "db"}},
		// A positional argument that is not key=value would be dropped,
		// minting a broader token than asked for.
		{"request bare constraint", "request", `"table"`, []string{"-tool", "db", "-op", "read", "table"}},
		{"request empty key", "request", `"=users"`, []string{"-tool", "db", "-op", "read", "=users"}},
		{"call bare constraint", "call", `"table"`, []string{"-tool", "db", "-op", "read", "-token", "x", "table"}},
	} {
		err := cmdCLI(context.Background(), tc.verb, append([]string{"-id-dir", missingID}, tc.args...))
		if err == nil {
			t.Fatalf("%s: must error", tc.name)
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: error = %q, want it to name %s", tc.name, err, tc.want)
		}
		if errors.Is(err, errNoIdentity) {
			t.Fatalf("%s: argument checks must run before the identity load, got %q", tc.name, err)
		}
	}
}

// isFlagParseError reports whether err is the flag package's own rejection of
// an argv: an undefined flag, or -h. Those have no sentinel in package flag
// except flag.ErrHelp, so the undefined-flag case is matched on its wording.
func isFlagParseError(err error) bool {
	return err != nil && (errors.Is(err, flag.ErrHelp) ||
		strings.Contains(err.Error(), "flag provided but not defined"))
}

func TestUnknownSubcommandErrors(t *testing.T) {
	if err := run([]string{"lever-agent", "bogus"}); err == nil {
		t.Fatal("unknown subcommand must error")
	}
}

func TestRunRequiresSubcommand(t *testing.T) {
	if err := run([]string{"lever-agent"}); err == nil {
		t.Fatal("missing subcommand must error")
	}
}

func TestRenewOnceNoIdentityErrors(t *testing.T) {
	tmp := t.TempDir()
	err := renewOnce(context.Background(), renewOpts{idDir: tmp})
	if err == nil {
		t.Fatal("renewOnce with empty dir must return an error")
	}
	if !errors.Is(err, errNoIdentity) {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestRenewNonLoopReturnsErrorImmediately(t *testing.T) {
	tmp := t.TempDir()
	err := run([]string{"lever-agent", "renew", "--id-dir", tmp})
	if err == nil {
		t.Fatal("renew with no identity must error")
	}
	if !errors.Is(err, errNoIdentity) {
		t.Errorf("unexpected error message: %v", err)
	}
}

// TestRenewLoopFlagsAcceptedByRealCmd: cmdRenew accepts --loop and
// --interval through the real dispatch. Loop mode exits only on a signal, so
// the test sends itself SIGINT.
func TestRenewLoopFlagsAcceptedByRealCmd(t *testing.T) {
	tmp := t.TempDir()

	go func() {
		time.Sleep(50 * time.Millisecond)
		_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
	}()

	err := run([]string{"lever-agent", "renew", "--id-dir", tmp, "--loop", "--interval", "24h"})
	if isFlagParseError(err) {
		t.Fatalf("real cmdRenew rejected --loop/--interval (manifest sidecar would break): %v", err)
	}
}

// A failed renewal is retried after the short backoff, not a whole interval
// later; a success goes back to the interval.
func TestRenewLoopRetriesAFailureSoon(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls []time.Time
	done := make(chan struct{})
	go func() {
		_ = renewLoop(ctx, time.Hour, 10*time.Millisecond, 40*time.Millisecond, func(context.Context) error {
			calls = append(calls, time.Now())
			if len(calls) == 3 {
				close(done)
			}
			if len(calls) < 3 {
				return errors.New("broker restarting")
			}
			return nil
		})
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("two failures were not retried within 5s (calls %d); the interval is an hour", len(calls))
	}
	cancel()
}

func TestRenewLoopRefusesANonPositiveInterval(t *testing.T) {
	err := run([]string{"lever-agent", "renew", "--id-dir", t.TempDir(), "--loop", "--interval", "0s"})
	if err == nil || !strings.Contains(err.Error(), "-interval must be positive") {
		t.Fatalf("err = %v", err)
	}
}

// captureStdout returns what fn printed. Small outputs only: the pipe is not
// drained concurrently.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stdout
	os.Stdout = w
	fn()
	os.Stdout = orig
	w.Close()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(r); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// callVerbWorkerID writes a loadable worker identity to a temp dir. The
// `call` verb only needs id.Client(); the server it dials is plain HTTP.
func callVerbWorkerID(t *testing.T) string {
	t.Helper()
	caInst, err := ca.Generate()
	if err != nil {
		t.Fatal(err)
	}
	csrPEM, keyPEM, err := agent.GenerateCSR("worker")
	if err != nil {
		t.Fatal(err)
	}
	certPEM, err := caInst.SignCSR(csrPEM)
	if err != nil {
		t.Fatal(err)
	}
	idDir := t.TempDir()
	id := agent.Identity{CertPEM: certPEM, KeyPEM: keyPEM, CAPEM: caInst.CertPEM()}
	if err := id.Write(idDir); err != nil {
		t.Fatalf("write identity: %v", err)
	}
	return idDir
}

// TestCallVerbSemantics pins the `call` verb's contract: it POSTs a JSON-RPC
// tools/call to /mcp/<tool>/ with the token in arguments._capability, prints
// the raw body to stdout even on a non-200, and returns a non-200 as an
// error carrying the status.
func TestCallVerbSemantics(t *testing.T) {
	idDir := callVerbWorkerID(t)

	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"success", http.StatusOK, `{"result":"ok"}`},
		{"denied", http.StatusForbidden, `{"error":"denied"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotPath, gotCT, gotBody string
			// id.Client's TLS config is inert for an http:// URL.
			stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				gotCT = r.Header.Get("Content-Type")
				var b bytes.Buffer
				b.ReadFrom(r.Body)
				gotBody = b.String()
				w.WriteHeader(tc.status)
				w.Write([]byte(tc.body))
			}))
			defer stub.Close()

			var err error
			out := captureStdout(t, func() {
				err = cmdCLI(context.Background(), "call", []string{
					"-id-dir", idDir,
					"-broker-url", stub.URL,
					"-tool", "db",
					"-op", "read",
					"-token", "tok_xyz",
					"table=users",
				})
			})

			if gotPath != "/mcp/db/" {
				t.Errorf("POST path = %q, want /mcp/db/", gotPath)
			}
			if gotCT != "application/json" {
				t.Errorf("Content-Type = %q, want application/json", gotCT)
			}
			if !strings.Contains(gotBody, `"_capability":"tok_xyz"`) {
				t.Errorf("request body missing _capability token: %s", gotBody)
			}
			if !strings.Contains(gotBody, `"table":"users"`) {
				t.Errorf("request body missing constraint arg: %s", gotBody)
			}
			if !strings.Contains(out, tc.body) {
				t.Errorf("stdout = %q, want it to contain response body %q", out, tc.body)
			}
			if tc.status == http.StatusOK {
				if err != nil {
					t.Errorf("unexpected error: %v", err)
				}
			} else if httpjson.Status(err) != tc.status {
				t.Errorf("error = %v, want one carrying status %d", err, tc.status)
			}
		})
	}
}

// TestMCPAddArgsUsesUserScope: the pre-start hook runs `claude mcp add` from
// the agent home, but the session runs in /workspace and the default local
// scope is keyed by cwd, so both the broker tools and the stdio capability
// server must be user-scoped.
func TestMCPAddArgsUsesUserScope(t *testing.T) {
	got := mcpAddArgs("db", []string{"--transport", "http", "https://broker/mcp/db/"})
	want := []string{"mcp", "add", "--scope", "user", "db", "--transport", "http", "https://broker/mcp/db/"}
	if !slices.Equal(got, want) {
		t.Fatalf("http tool args = %v, want %v", got, want)
	}
	cap := mcpAddArgs("lever-capability", []string{"lever-agent", "serve-capability"})
	if strings.Join(cap[:4], " ") != "mcp add --scope user" {
		t.Fatalf("capability server args must lead with `mcp add --scope user`, got %v", cap)
	}
	if cap[4] != "lever-capability" {
		t.Fatalf("scope must precede the server name, got %v", cap)
	}
}

func TestMCPRemoveArgsUserScope(t *testing.T) {
	got := mcpRemoveArgs("db")
	want := []string{"mcp", "remove", "--scope", "user", "db"}
	if !slices.Equal(got, want) {
		t.Fatalf("mcpRemoveArgs = %v, want %v", got, want)
	}
}

// TestClaudeMCPAddIsIdempotent: Add removes before adding and ignores a
// failing remove, so a restart cannot fail init on "already exists".
func TestClaudeMCPAddIsIdempotent(t *testing.T) {
	var calls [][]string
	c := claudeMCP{run: func(name string, args ...string) ([]byte, error) {
		calls = append(calls, append([]string{name}, args...))
		if len(args) > 1 && args[1] == "remove" {
			return []byte("No MCP server named \"db\""), errors.New("exit status 1") // absent → non-zero
		}
		return nil, nil
	}}
	if err := c.Add("db", "--transport", "http", "https://broker/mcp/db/"); err != nil {
		t.Fatalf("a failing remove must be ignored; claudeMCP.Add returned %v", err)
	}
	if len(calls) != 2 {
		t.Fatalf("want remove then add (2 calls), got %d: %v", len(calls), calls)
	}
	if calls[0][2] != "remove" || calls[1][2] != "add" {
		t.Fatalf("must remove before add; got %v then %v", calls[0], calls[1])
	}
	if calls[0][5] != "db" || calls[1][5] != "db" {
		t.Fatalf("both must target the same server name; got %v / %v", calls[0], calls[1])
	}
}

// TestClaudeMCPAddSurfacesAddError: a failing ADD (not remove) must surface.
func TestClaudeMCPAddSurfacesAddError(t *testing.T) {
	c := claudeMCP{run: func(name string, args ...string) ([]byte, error) {
		if len(args) > 1 && args[1] == "add" {
			return []byte("boom"), errors.New("exit status 1")
		}
		return nil, nil
	}}
	if err := c.Add("db", "--transport", "http", "u"); err == nil {
		t.Fatal("a failing add must return an error")
	}
}

// TestToolsFlagDistinguishesOmittedFromEmpty: omitted means auto-discover;
// an explicit empty value is an empty list; a CSV is trimmed and blanks
// dropped.
func TestToolsFlagDistinguishesOmittedFromEmpty(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		wantSet bool
		want    []string
	}{
		{"omitted", nil, false, nil},
		{"explicit empty", []string{"-tools", ""}, true, nil},
		{"csv", []string{"-tools", " db, ,mail "}, true, []string{"db", "mail"}},
	} {
		fs := flag.NewFlagSet("boot", flag.ContinueOnError)
		var tools toolsFlag
		fs.Var(&tools, "tools", "")
		if err := fs.Parse(tc.args); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if tools.set != tc.wantSet || !slices.Equal(tools.tools, tc.want) {
			t.Errorf("%s: set=%v tools=%v, want set=%v tools=%v", tc.name, tools.set, tools.tools, tc.wantSet, tc.want)
		}
	}
}

// TestCommonFlagsDefinesTrio pins the flag names, help strings and defaults
// commonFlags registers.
func TestCommonFlagsDefinesTrio(t *testing.T) {
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	idDir, brokerURL, bootstrap := commonFlags(fs, "id help", "bootstrap help")

	wantIDDir := filepath.Join(os.Getenv("HOME"), ".lever-id")
	if *idDir != wantIDDir {
		t.Errorf("id-dir default: got %q, want %q", *idDir, wantIDDir)
	}
	if *brokerURL != "" {
		t.Errorf("broker-url default: got %q, want empty", *brokerURL)
	}
	if *bootstrap != "" {
		t.Errorf("bootstrap default: got %q, want empty", *bootstrap)
	}

	for _, tc := range []struct {
		name, usage string
	}{
		{"id-dir", "id help"},
		{"broker-url", "broker URL (overrides bootstrap)"},
		{"bootstrap", "bootstrap help"},
	} {
		f := fs.Lookup(tc.name)
		if f == nil {
			t.Errorf("flag %q not defined", tc.name)
			continue
		}
		if f.Usage != tc.usage {
			t.Errorf("flag %q usage: got %q, want %q", tc.name, f.Usage, tc.usage)
		}
	}
}

// TestResolveBrokerURLFallbackChain: an explicit --broker-url wins without
// touching any file; otherwise the URL is read from the bootstrap file found
// by --bootstrap, then $LEVER_BOOTSTRAP, then the ticket mount
// (workerBootstrapPath), whatever the current directory, and never the tree.
func TestResolveBrokerURLFallbackChain(t *testing.T) {
	writeBootstrap := func(t *testing.T, dir, url string) string {
		t.Helper()
		p := filepath.Join(dir, "bootstrap.json")
		data, err := json.Marshal(agent.Bootstrap{BrokerURL: url})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	t.Run("explicit broker-url wins without reading any file", func(t *testing.T) {
		// A nonexistent $LEVER_BOOTSTRAP would error if it were consulted.
		t.Setenv("LEVER_BOOTSTRAP", filepath.Join(t.TempDir(), "does-not-exist.json"))
		got, err := resolveBrokerURL("https://explicit.example", "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "https://explicit.example" {
			t.Errorf("got %q, want the explicit flag value", got)
		}
	})

	t.Run("bootstrap flag path is read when broker-url is empty", func(t *testing.T) {
		t.Setenv("LEVER_BOOTSTRAP", filepath.Join(t.TempDir(), "wrong.json"))
		p := writeBootstrap(t, t.TempDir(), "https://from-flag.example")
		got, err := resolveBrokerURL("", p)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "https://from-flag.example" {
			t.Errorf("got %q, want the URL from the --bootstrap file", got)
		}
	})

	t.Run("LEVER_BOOTSTRAP is used when both flags are empty", func(t *testing.T) {
		p := writeBootstrap(t, t.TempDir(), "https://from-env.example")
		t.Setenv("LEVER_BOOTSTRAP", p)
		got, err := resolveBrokerURL("", "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "https://from-env.example" {
			t.Errorf("got %q, want the URL from $LEVER_BOOTSTRAP", got)
		}
	})

	t.Run("defaults to the ticket mount from any directory, never the tree", func(t *testing.T) {
		t.Setenv("LEVER_BOOTSTRAP", "")
		root := t.TempDir()
		// A ticket at the tree's old path, and one under the current
		// directory: agents write the tree, so neither is ever read.
		leverDir := filepath.Join(root, "workspace", ".lever")
		if err := os.MkdirAll(leverDir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeBootstrap(t, leverDir, "https://from-tree.example")
		sub := filepath.Join(root, "workspace", "repo")
		if err := os.MkdirAll(filepath.Join(sub, ".lever"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeBootstrap(t, filepath.Join(sub, ".lever"), "https://from-cwd.example")
		t.Chdir(sub)
		oldW := workerBootstrapPath
		workerBootstrapPath = filepath.Join(root, "run", "lever", "bootstrap.json")
		t.Cleanup(func() { workerBootstrapPath = oldW })
		if got, err := resolveBrokerURL("", ""); err == nil {
			t.Fatalf("with no ticket mount the tree's copy was read: %q", got)
		}
		wdir := filepath.Dir(workerBootstrapPath)
		if err := os.MkdirAll(wdir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeBootstrap(t, wdir, "https://from-ticket-mount.example")
		got, err := resolveBrokerURL("", "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "https://from-ticket-mount.example" {
			t.Errorf("got %q, want the URL from the ticket mount", got)
		}
	})

	t.Run("a missing default names the path and the overrides", func(t *testing.T) {
		t.Setenv("LEVER_BOOTSTRAP", "")
		oldW := workerBootstrapPath
		tmp := t.TempDir()
		workerBootstrapPath = filepath.Join(tmp, "run", "lever", "bootstrap.json")
		t.Cleanup(func() { workerBootstrapPath = oldW })
		_, err := resolveBrokerURL("", "")
		if err == nil {
			t.Fatal("want an error for a missing bootstrap")
		}
		for _, want := range []string{workerBootstrapPath, "--bootstrap", "$LEVER_BOOTSTRAP", "--broker-url"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not name %q", err, want)
			}
		}
	})
}

// TestGatewayVerbStopsOnContextCancel: with ctx already cancelled the gateway
// verb returns nil promptly instead of serving until SIGKILL.
func TestGatewayVerbStopsOnContextCancel(t *testing.T) {
	idDir := callVerbWorkerID(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan error, 1)
	go func() {
		done <- cmdGateway(ctx, []string{"-id-dir", idDir, "-broker-url", "https://broker.invalid", "-listen", addr})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("gateway verb with a cancelled ctx = %v, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("gateway verb did not return within 2s of ctx cancel")
	}
}

func TestAfterCompactPrintsHookJSON(t *testing.T) {
	var out strings.Builder
	if err := cmdAfterCompact([]string{"--note-b64", base64.StdEncoding.EncodeToString([]byte("Re-read NOTES.md"))}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"additionalContext":"[after compaction: note from this instance's lever.yaml] Re-read NOTES.md"`) {
		t.Fatalf("output = %s", out.String())
	}
	if err := cmdAfterCompact(nil, &out); err == nil {
		t.Fatal("no note must be an error")
	}
}

// Outside a tmux pane the hook is a no-op that succeeds (Claude Code shows a
// failing SessionStart hook to the session); with arguments it refuses.
func TestClaudeReadyOutsideAPaneIsANoOp(t *testing.T) {
	if err := cmdClaudeReady(nil, ""); err != nil {
		t.Fatalf("outside a pane: %v", err)
	}
	if err := cmdClaudeReady([]string{"x"}, "%0"); err == nil {
		t.Fatal("arguments were accepted")
	}
}

// TestVersionVerbs: --version prints the local build line only; version
// prints it, then the host's answer to GET /version and the verdict.
func TestVersionVerbs(t *testing.T) {
	local := agent.BuildLine("lever-agent", agent.Version)
	out := captureStdout(t, func() {
		if err := run([]string{"lever-agent", "--version"}); err != nil {
			t.Error(err)
		}
	})
	if out != local+"\n" {
		t.Fatalf("--version printed %q, want %q", out, local+"\n")
	}

	t.Setenv("LEVER_BOOTSTRAP", "")
	var method, path string
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path = r.Method, r.URL.Path
		w.Write([]byte(`{"version":"0.0.1","jail_abi":-1}`))
	}))
	defer stub.Close()
	var err error
	out = captureStdout(t, func() {
		err = cmdVersion(context.Background(), []string{"-id-dir", callVerbWorkerID(t), "-broker-url", stub.URL}, os.Stdout)
	})
	if err != nil {
		t.Fatal(err)
	}
	if method != http.MethodGet || path != "/version" {
		t.Fatalf("asked %s %s, want GET /version", method, path)
	}
	if !strings.HasPrefix(out, local+"\nhost lever 0.0.1, jail ABI -1\nmismatch: ") {
		t.Fatalf("version printed %q", out)
	}
}

// The image contract (image/contract/in-image.sh) calls both verbs with an
// argument to learn they exist without starting anything.
func TestInitAndHarnessTakeNoArguments(t *testing.T) {
	for _, verb := range []string{"init", "harness"} {
		var buf bytes.Buffer
		if code := realMain([]string{"lever-agent", verb, "--contract-probe"}, &buf); code != 2 {
			t.Errorf("%s: exit %d, want 2", verb, code)
		}
		if !strings.Contains(buf.String(), verb+": takes no arguments") {
			t.Errorf("%s: output %q", verb, buf.String())
		}
	}
}

// The status hook verb exits 0 and prints nothing, whatever its arguments.
func TestHookVerbIsSilent(t *testing.T) {
	t.Setenv("TMUX_PANE", "")
	for _, argv := range [][]string{{"lever-agent", "hook"}, {"lever-agent", "hook", "stop"}, {"lever-agent", "hook", "nope", "x"}} {
		var stderr bytes.Buffer
		if code := realMain(argv, &stderr); code != 0 || stderr.Len() != 0 {
			t.Fatalf("%v: code %d, stderr %q", argv, code, stderr.String())
		}
	}
}

// Init's claudeMCP runs Claude Code by its absolute path, never by PATH.
func TestClaudeMCPAtRunsTheGivenBinary(t *testing.T) {
	var names []string
	c := newClaudeMCPAt("/usr/local/share/npm-global/bin/claude")
	c.run = func(name string, args ...string) ([]byte, error) {
		names = append(names, name)
		return nil, nil
	}
	if err := c.Add("db", "u"); err != nil {
		t.Fatal(err)
	}
	if len(names) != 2 || names[0] != "/usr/local/share/npm-global/bin/claude" || names[1] != names[0] {
		t.Fatalf("ran %q", names)
	}
}

// The status line always exits 0; on bad input it prints nothing. The last
// case carries rate_limits, so the machine's own rate-limits file is not read.
func TestCmdStatusLine(t *testing.T) {
	var out strings.Builder
	if code := cmdStatusLine(strings.NewReader(""), &out, ""); code != 0 || out.Len() != 0 {
		t.Fatalf("empty stdin: code %d, output %q; want 0 and nothing", code, out.String())
	}
	if code := cmdStatusLine(strings.NewReader("\x1b[2J garbage"), &out, "x"); code != 0 || out.Len() != 0 {
		t.Fatalf("garbage stdin: code %d, output %q; want 0 and nothing", code, out.String())
	}
	if code := cmdStatusLine(strings.NewReader(`{"model":{"id":"claude-opus-5-5"},"context_window":{"used_percentage":42},"rate_limits":{}}`), &out, "80"); code != 0 || out.String() != "opus-5.5 · ctx 42%\n" {
		t.Fatalf("code %d, output %q; want 0 and %q", code, out.String(), "opus-5.5 · ctx 42%\n")
	}
}
