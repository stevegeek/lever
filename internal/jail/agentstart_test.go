package jail

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/proc"
)

// guestArgs strips the guest timeout(1) wrapper from a recorded call.
func guestArgs(t *testing.T, c proc.Call) []string {
	t.Helper()
	if c.Name != "timeout" || len(c.Args) < 3 {
		t.Fatalf("call %q is not under the guest's timeout", c.Argv())
	}
	return c.Args[2:]
}

func TestStageAgentStartArgv(t *testing.T) {
	fr := proc.NewFakeRunner()
	fr.Script("timeout", proc.Result{})
	if err := StageAgentStart(context.Background(), fr, "worker", []byte(`{"v":1}`)); err != nil {
		t.Fatal(err)
	}
	if len(fr.Calls) != 1 {
		t.Fatalf("calls = %d", len(fr.Calls))
	}
	got := guestArgs(t, fr.Calls[0])
	want := []string{"sh", "-c", stageAgentStartScript, "_", "worker"}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("argv = %q", got)
	}
	if fr.Calls[0].Stdin != `{"v":1}` {
		t.Fatalf("stdin = %q", fr.Calls[0].Stdin)
	}
	for _, bad := range []struct {
		name    string
		payload []byte
	}{
		{"../x", []byte("x")},
		{"-x", []byte("x")},
		{"worker", nil},
		{"worker", make([]byte, AgentStartMaxBytes+1)},
	} {
		if err := StageAgentStart(context.Background(), fr, bad.name, bad.payload); err == nil {
			t.Errorf("%q with %d bytes accepted", bad.name, len(bad.payload))
		}
	}
	if len(fr.Calls) != 1 {
		t.Fatal("a refused stage reached the guest")
	}
}

func TestStageAgentEnvArgvAndChecks(t *testing.T) {
	fr := proc.NewFakeRunner()
	fr.Script("timeout", proc.Result{Stdout: "/run/user/501/lever/env/worker.env"})
	const secret = "sk-ant-oat01-SECRET"
	p, err := StageAgentEnv(context.Background(), fr, "worker", []byte("CLAUDE_CODE_OAUTH_TOKEN="+secret+"\n"))
	if err != nil || p != "/run/user/501/lever/env/worker.env" {
		t.Fatalf("StageAgentEnv = %q, %v", p, err)
	}
	c := fr.Calls[0]
	if strings.Contains(c.Argv(), secret) || !strings.Contains(c.Stdin, secret) {
		t.Fatal("the secret must ride stdin only")
	}
	if got := guestArgs(t, c); got[len(got)-1] != "worker" || got[2] != stageAgentEnvScript {
		t.Fatalf("argv = %q", got)
	}
	for _, lines := range []string{
		"", "A=b", "A=b\nC=d", "A=\n", "a=b\n", "A=b\rC=d\n", "A=b\n\nC=d\n", "=b\n", "A\n",
	} {
		if _, err := StageAgentEnv(context.Background(), fr, "worker", []byte(lines)); err == nil {
			t.Errorf("lines %q accepted", lines)
		}
	}
	if len(fr.Calls) != 1 {
		t.Fatal("refused lines reached the guest")
	}
	// The guest must name the agent's own file.
	for _, out := range []string{"", "/tmp/worker.env", "/run/user/501/lever/env/other.env", "/run/user/501/lever/env/worker.env\nx"} {
		fr := proc.NewFakeRunner()
		fr.Script("timeout", proc.Result{Stdout: out})
		if _, err := StageAgentEnv(context.Background(), fr, "worker", []byte("A=b\n")); err == nil {
			t.Errorf("guest path %q accepted", out)
		}
	}
}

func TestAgentStartScriptsWithRealShell(t *testing.T) {
	dir := t.TempDir()
	r := proc.RealRunner{}
	env := map[string]string{"XDG_RUNTIME_DIR": dir}
	ctx := context.Background()
	if _, err := r.RunStdin(ctx, strings.NewReader(`{"v":1}`), env, "sh", "-c", stageAgentStartScript, "_", "w"); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(dir, "lever", "tickets", "w", "start.json")
	if b, _ := os.ReadFile(f); string(b) != `{"v":1}` {
		t.Fatalf("start.json = %q", b)
	}
	if got := mode(t, f).Perm(); got != 0o600 {
		t.Fatalf("start.json mode %o", got)
	}
	// A link planted at the file is replaced, never written through.
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	os.Remove(f)
	if err := os.Symlink(victim, f); err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunStdin(ctx, strings.NewReader(`{"v":2}`), env, "sh", "-c", stageAgentStartScript, "_", "w"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Fatal("written through a link")
	}

	res, err := r.RunStdin(ctx, strings.NewReader("A=b\n"), env, "sh", "-c", stageAgentEnvScript, "_", "w")
	if err != nil {
		t.Fatal(err)
	}
	ef := filepath.Join(dir, "lever", "env", "w.env")
	if res.Stdout != ef {
		t.Fatalf("printed %q, want %q", res.Stdout, ef)
	}
	if got := mode(t, ef).Perm(); got != 0o600 {
		t.Fatalf("env file mode %o", got)
	}
	if got := mode(t, filepath.Dir(ef)).Perm(); got != 0o700 {
		t.Fatalf("env dir mode %o", got)
	}
	for range 2 { // the second removal finds nothing and is still fine
		if _, err := r.Run(ctx, env, "sh", "-c", removeAgentEnvScript, "_", "w"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Lstat(ef); !os.IsNotExist(err) {
		t.Fatalf("env file still there: %v", err)
	}
	for _, s := range []string{stageAgentStartScript, stageAgentEnvScript} {
		if _, err := r.RunStdin(ctx, strings.NewReader("A=b\n"), map[string]string{"XDG_RUNTIME_DIR": ""}, "sh", "-c", s, "_", "w"); err == nil {
			t.Error("a script ran without XDG_RUNTIME_DIR")
		}
	}
	if _, err := r.Run(ctx, map[string]string{"XDG_RUNTIME_DIR": ""}, "sh", "-c", removeAgentEnvScript, "_", "w"); err == nil {
		t.Error("the removal ran without XDG_RUNTIME_DIR")
	}
}

// The sweep at broker start removes every env file a crash left, and an
// absent directory is fine.
func TestSweepAgentEnvScript(t *testing.T) {
	r := proc.RealRunner{}
	ctx := context.Background()
	dir := t.TempDir()
	env := map[string]string{"XDG_RUNTIME_DIR": dir}
	for _, n := range []string{"a", "b"} {
		if _, err := r.RunStdin(ctx, strings.NewReader("A=b\n"), env, "sh", "-c", stageAgentEnvScript, "_", n); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if _, err := r.Run(ctx, env, "sh", "-c", sweepAgentEnvScript); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Lstat(filepath.Join(dir, "lever", "env")); !os.IsNotExist(err) {
		t.Fatalf("env directory still there: %v", err)
	}
	if _, err := r.Run(ctx, map[string]string{"XDG_RUNTIME_DIR": ""}, "sh", "-c", sweepAgentEnvScript); err == nil {
		t.Error("the sweep ran without XDG_RUNTIME_DIR")
	}
	fr := proc.NewFakeRunner()
	fr.Script("timeout", proc.Result{})
	if err := SweepAgentEnv(ctx, fr); err != nil {
		t.Fatal(err)
	}
	if got := guestArgs(t, fr.Calls[0]); got[2] != sweepAgentEnvScript {
		t.Fatalf("argv = %q", got)
	}
}

func TestRemoveAgentEnvArgv(t *testing.T) {
	fr := proc.NewFakeRunner()
	fr.Script("timeout", proc.Result{})
	if err := RemoveAgentEnv(context.Background(), fr, "worker"); err != nil {
		t.Fatal(err)
	}
	if got := guestArgs(t, fr.Calls[0]); got[2] != removeAgentEnvScript || got[4] != "worker" {
		t.Fatalf("argv = %q", got)
	}
	if err := RemoveAgentEnv(context.Background(), fr, "a/b"); err == nil || len(fr.Calls) != 1 {
		t.Fatal("a bad name must be refused before the guest")
	}
}

func TestAgentPaths(t *testing.T) {
	if got := AgentStartFile("501", "w"); got != "/run/user/501/lever/tickets/w/start.json" {
		t.Error(got)
	}
	if got := AgentEnvFile("501", "w"); got != "/run/user/501/lever/env/w.env" {
		t.Error(got)
	}
}
