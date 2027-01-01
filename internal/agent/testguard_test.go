package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/wire"
)

// mustPanicExec runs f and wants the test-exec guard's panic naming path.
func mustPanicExec(t *testing.T, path string, f func()) {
	t.Helper()
	defer func() {
		t.Helper()
		r := recover()
		msg, _ := r.(string)
		if !strings.Contains(msg, "a test tried to exec "+path) {
			t.Fatalf("recovered %v; want the guard's panic for %s", r, path)
		}
	}()
	f()
}

// A test binary never runs the image's claude or tmux, nor any program
// outside the temporary directory: the harness and init panic first.
func TestGuardRefusesRealProgramsInTests(t *testing.T) {
	if !testing.Testing() {
		t.Fatal("testing.Testing() is false in a test")
	}
	tmp := t.TempDir()
	fake := filepath.Join(tmp, "claude")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(tmp, "claude-link")
	if err := os.Symlink("/bin/sh", link); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path string
		ok   bool
	}{
		{wire.AgentClaudePath, false},
		{wire.AgentTmuxPath, false},
		{"claude", false},
		{"/bin/sh", false},
		{filepath.Join(os.TempDir(), "..", "bin", "sh"), false},
		{link, false},
		{fake, true},
	} {
		if why := testExecRefusal(tc.path); (why == "") != tc.ok {
			t.Errorf("%s: refusal %q, want allowed=%v", tc.path, why, tc.ok)
		}
	}

	// The harness with its default claude path panics before claude runs.
	old := claudePath
	claudePath = wire.AgentClaudePath
	t.Cleanup(func() { claudePath = old })
	start := writeStart(t, `{"v":1,"mode":"fresh","task":"hi"}`)
	mustPanicExec(t, wire.AgentClaudePath, func() {
		runHarness(context.Background(), start, t.TempDir(), os.Stderr)
	})

	// init's claude --version by the image path panics too.
	mustPanicExec(t, wire.AgentClaudePath, func() { _, _ = claudeVersion() })

	// A stand-in under the temporary directory runs.
	claudePath = fake
	if code := runHarness(context.Background(), start, t.TempDir(), os.Stderr); code != 0 {
		t.Fatalf("stand-in: code %d", code)
	}
}
