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

	if _, err := r.RunStdin(ctx, strings.NewReader("{}"), map[string]string{"XDG_RUNTIME_DIR": ""}, "sh", "-c", stageAgentStartScript, "_", "w"); err == nil {
		t.Error("the script ran without XDG_RUNTIME_DIR")
	}
}

// The sweep at broker start removes every env file an earlier lever left, and an
// absent directory is fine.
func TestSweepAgentEnvScript(t *testing.T) {
	r := proc.RealRunner{}
	ctx := context.Background()
	dir := t.TempDir()
	env := map[string]string{"XDG_RUNTIME_DIR": dir}
	envs := filepath.Join(dir, "lever", "env")
	if err := os.MkdirAll(envs, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a.env", "b.env"} {
		if err := os.WriteFile(filepath.Join(envs, n), []byte("A=b\n"), 0o600); err != nil {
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

func TestAgentPaths(t *testing.T) {
	if got := AgentStartFile("501", "w"); got != "/run/user/501/lever/tickets/w/start.json" {
		t.Error(got)
	}
}
