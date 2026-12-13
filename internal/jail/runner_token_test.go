package jail

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/proc"
)

// The controller PAT must never appear on the HOST command line: every
// argument of `orb`/`limactl` is readable by any local host user via `ps`.
// The runner hands it to the guest on the child's stdin instead, where a
// wrapper exports it and execs the real command; the public env keys keep
// their `env K=V` prefix.
func TestRunKeepsHubTokenOffHostArgv(t *testing.T) {
	host := proc.NewFakeRunner()
	host.Script("orb", proc.Result{Stdout: "ok"})
	jr := New(Config{Host: host, Prefix: orbPrefix("lever-jail", "leveruser"), UID: "501"})
	_, err := jr.Run(context.Background(),
		map[string]string{"SCION_HUB_TOKEN": "pat-secret-value", "SCION_HUB_ENDPOINT": "http://127.0.0.1:8080"},
		"scion", "list", "--format", "json")
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	call := host.Calls[0]
	argv := append([]string{call.Name}, call.Args...)
	if strings.Contains(strings.Join(argv, " "), "pat-secret-value") {
		t.Fatalf("token on the host argv: %q", argv)
	}
	if len(call.Env) != 0 {
		t.Fatalf("host env must stay empty (the prefix binary is not the consumer), got %v", call.Env)
	}
	want := []string{"orb", "-m", "lever-jail", "-u", "leveruser", "env",
		"XDG_RUNTIME_DIR=/run/user/501", "PATH=/usr/local/bin:/usr/bin:/bin",
		"sh", "-c", hubTokenStdinScript, "_",
		"env", "SCION_HUB_ENDPOINT=http://127.0.0.1:8080", "scion", "list", "--format", "json"}
	if !reflect.DeepEqual(argv, want) {
		t.Fatalf("argv =\n %q\nwant\n %q", argv, want)
	}
	if call.Stdin != "pat-secret-value\n" {
		t.Fatalf("stdin = %q, want the token line", call.Stdin)
	}
}

// RunIn keeps `env -C <dir>` inside the wrapper, so the exec'd command still
// runs in the requested directory.
func TestRunInKeepsDirBehindHubTokenWrapper(t *testing.T) {
	host := proc.NewFakeRunner()
	host.Script("limactl", proc.Result{})
	jr := New(Config{Host: host, Prefix: []string{"limactl", "shell", "lever-x"}, UID: "501"})
	_, err := jr.RunIn(context.Background(), "/lever/workers/a", map[string]string{"SCION_HUB_TOKEN": "pat-secret-value"}, "scion", "init")
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	got := strings.Join(host.Calls[0].Args, " ")
	if !strings.HasSuffix(got, " _ env -C /lever/workers/a scion init") {
		t.Fatalf("argv %q must end with the wrapped env -C command", got)
	}
	if strings.Contains(got, "pat-secret-value") {
		t.Fatalf("token on the host argv: %q", got)
	}
}

// A stdin payload (an inline config for `--config -`, an image archive)
// follows the token line on the same stream; the guest wrapper consumes only
// the first line.
func TestRunStdinPrependsHubTokenLineToPayload(t *testing.T) {
	host := proc.NewFakeRunner()
	host.Script("orb", proc.Result{})
	jr := New(Config{Host: host, Prefix: orbPrefix("lever-x", "u"), UID: "501"})
	_, err := jr.RunStdin(context.Background(), strings.NewReader(`{"agent_instructions":"m"}`),
		map[string]string{"SCION_HUB_TOKEN": "pat-secret-value"}, "scion", "start", "--config", "-", "--", "a", "t")
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := host.Calls[0].Stdin; got != "pat-secret-value\n"+`{"agent_instructions":"m"}` {
		t.Fatalf("stdin = %q", got)
	}
	if strings.Contains(strings.Join(host.Calls[0].Args, " "), "pat-secret-value") {
		t.Fatalf("token on the host argv: %q", host.Calls[0].Args)
	}
}

// Without a token nothing changes: no wrapper, no stdin, the argv
// TestPrefixIsBackendShaped pins.
func TestRunWithoutHubTokenHasNoWrapper(t *testing.T) {
	host := proc.NewFakeRunner()
	host.Script("orb", proc.Result{})
	jr := New(Config{Host: host, Prefix: orbPrefix("lever-x", "u"), UID: "501"})
	if _, err := jr.Run(context.Background(), map[string]string{"A": "1"}, "true"); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := strings.Join(host.Calls[0].Args, " "); strings.Contains(got, "sh -c") {
		t.Fatalf("no wrapper without a token, got %q", got)
	}
	if host.Calls[0].Stdin != "" {
		t.Fatalf("no stdin without a token, got %q", host.Calls[0].Stdin)
	}
}

// The wrapper reads ONE line, so a token holding a line break could only
// reach the guest truncated. Refuse it rather than authenticate with half a
// credential.
func TestRunRefusesHubTokenWithLineBreak(t *testing.T) {
	host := proc.NewFakeRunner()
	host.Script("orb", proc.Result{})
	jr := New(Config{Host: host, Prefix: orbPrefix("lever-x", "u"), UID: "501"})
	for _, tok := range []string{"a\nb", "a\r", "\n"} {
		if _, err := jr.Run(context.Background(), map[string]string{"SCION_HUB_TOKEN": tok}, "true"); err == nil {
			t.Fatalf("token %q: want an error", tok)
		}
	}
	if len(host.Calls) != 0 {
		t.Fatalf("nothing may run with a malformed token; got %d call(s)", len(host.Calls))
	}
}

// The wrapper run through the host's sh exports the token and hands the
// rest of stdin on untouched: `read` on a pipe must consume exactly one line.
// On Linux CI this is dash, the guest's sh; on macOS it is bash in sh mode.
func TestHubTokenStdinScriptWithRealShell(t *testing.T) {
	jr := New(Config{Host: proc.RealRunner{}, Prefix: nil, UID: "501"})
	res, err := jr.RunStdin(context.Background(), strings.NewReader("payload line 1\npayload line 2"),
		map[string]string{"SCION_HUB_TOKEN": "pat-secret-value"},
		"sh", "-c", `printf '%s|' "$SCION_HUB_TOKEN"; cat`)
	if err != nil {
		t.Fatalf("run: %v (stderr %q)", err, res.Stderr)
	}
	if res.Stdout != "pat-secret-value|payload line 1\npayload line 2" {
		t.Fatalf("stdout = %q", res.Stdout)
	}
}
