package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestHarnessArgv(t *testing.T) {
	base := []string{"/usr/local/share/npm-global/bin/claude", "--no-chrome", "--dangerously-skip-permissions"}
	task := "fix the \"bug\" in it's\nsecond line; rm -rf / $(x)"
	for _, tc := range []struct {
		name string
		sf   StartFile
		have bool
		want []string
	}{
		{"fresh", StartFile{Mode: StartFresh}, true, base},
		{"continue with a transcript", StartFile{Mode: StartContinue}, true, append(slices.Clone(base), "--continue")},
		{"continue without one", StartFile{Mode: StartContinue}, false, base},
		{"task stays one element", StartFile{Mode: StartFresh, Task: task}, false, append(slices.Clone(base), task)},
		{"continue with a task", StartFile{Mode: StartContinue, Task: "go on"}, true, append(slices.Clone(base), "--continue", "go on")},
		{"model", StartFile{Mode: StartFresh, Model: "opus"}, false, append(slices.Clone(base), "--model", "opus")},
	} {
		if got := HarnessArgv(tc.sf, tc.have); !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestHasTranscript(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, transcriptDirRel)
	if hasTranscript(home) {
		t.Fatal("no directory: want false")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.jsonl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if hasTranscript(home) {
		t.Fatal("only an empty transcript: want false")
	}
	outside := filepath.Join(t.TempDir(), "x.jsonl")
	if err := os.WriteFile(outside, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "b.jsonl")); err != nil {
		t.Fatal(err)
	}
	if hasTranscript(home) {
		t.Fatal("a linked transcript: want false")
	}
	// Non-empty files claude --continue cannot load (it exits 1 with "No
	// conversation found to continue"): a marker, an object, a line of
	// another kind, a message with no uuid or no message object.
	for i, body := range []string{
		"marker\n",
		"{}\n",
		`{"type":"user","marker":"m"}` + "\n",
		`{"type":"summary","summary":"s","leafUuid":"u"}` + "\n",
		`{"type":"file-history-snapshot","messageId":"u","snapshot":{}}` + "\n",
		`{"type":"user","message":{"role":"user","content":"hi"}}` + "\n",
		`{"type":"user","uuid":"u","message":"hi"}` + "\n",
		`{"type":"user","uuid":"u","message":{"role":"user","content":"hi"}` + "\n", // cut short
	} {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("junk%d.jsonl", i)), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if hasTranscript(home) {
			t.Fatalf("only files with no conversation line (last %q): want false", body)
		}
	}
	// A conversation line after other kinds, and after a line over the cap.
	conv := strings.Repeat("x", maxTranscriptLine+10) + "\n" +
		`{"type":"summary","summary":"s"}` + "\n" +
		`{"parentUuid":null,"sessionId":"s","type":"user","message":{"role":"user","content":"hi"},"uuid":"u1"}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "c.jsonl"), []byte(conv), 0o600); err != nil {
		t.Fatal(err)
	}
	if !hasTranscript(home) {
		t.Fatal("a transcript: want true")
	}
	// An assistant line counts too, with no trailing newline.
	home3 := t.TempDir()
	dir3 := filepath.Join(home3, transcriptDirRel)
	if err := os.MkdirAll(dir3, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir3, "a.jsonl"), []byte(`{"type":"assistant","uuid":"u2","message":{"role":"assistant","content":[]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if !hasTranscript(home3) {
		t.Fatal("an assistant line with no newline: want true")
	}
	// A FIFO named like a transcript neither counts nor hangs.
	if err := syscall.Mkfifo(filepath.Join(dir3, "f.jsonl"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir3, "a.jsonl")); err != nil {
		t.Fatal(err)
	}
	if hasTranscript(home3) {
		t.Fatal("a FIFO: want false")
	}

	// A linked projects directory does not count.
	home2 := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home2, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, ".claude", "projects"), filepath.Join(home2, ".claude", "projects")); err != nil {
		t.Fatal(err)
	}
	if hasTranscript(home2) {
		t.Fatal("a linked projects directory: want false")
	}
}

// fakeClaude makes the harness run a stand-in claude that records its argv
// and exits with code.
func fakeClaude(t *testing.T, code string) string {
	t.Helper()
	bin := t.TempDir()
	log := filepath.Join(bin, "argv")
	script := "#!/bin/sh\nfor a; do printf '%s\\0' \"$a\"; done > " + log + "\nexit " + code + "\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	old := claudePath
	claudePath = filepath.Join(bin, "claude")
	t.Cleanup(func() { claudePath = old })
	return log
}

func TestHarnessRunsClaudeAndWritesItsStatus(t *testing.T) {
	log := fakeClaude(t, "7")
	start := writeStart(t, `{"v":1,"mode":"continue","task":"a task\nwith lines"}`)
	exitPath := filepath.Join(t.TempDir(), "exit")
	if code := Harness(context.Background(), start, t.TempDir(), exitPath); code != 7 {
		t.Fatalf("code = %d, want 7", code)
	}
	if got := readExitStatus(exitPath); got != 7 {
		t.Fatalf("exit file = %d, want 7", got)
	}
	argv := strings.Split(strings.TrimSuffix(string(mustRead(t, log)), "\x00"), "\x00")
	want := []string{"--no-chrome", "--dangerously-skip-permissions", "a task\nwith lines"}
	if !slices.Equal(argv, want) {
		t.Fatalf("claude argv = %q, want %q (no --continue without a transcript)", argv, want)
	}
}

// A home moved from scion holds a transcript file claude cannot load: a
// continued start runs claude fresh instead of with --continue, which would
// exit 1 at once and take the container with it.
func TestHarnessContinuesOnlyALoadableConversation(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       []string
	}{
		{"marker only", `{"type":"user","marker":"m"}` + "\n", []string{"--no-chrome", "--dangerously-skip-permissions"}},
		{"a conversation", `{"type":"user","uuid":"u","sessionId":"s","message":{"role":"user","content":"hi"}}` + "\n",
			[]string{"--no-chrome", "--dangerously-skip-permissions", "--continue"}},
	} {
		log := fakeClaude(t, "0")
		home := t.TempDir()
		dir := filepath.Join(home, transcriptDirRel)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "s.jsonl"), []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		start := writeStart(t, `{"v":1,"mode":"continue"}`)
		if code := Harness(context.Background(), start, home, filepath.Join(t.TempDir(), "exit")); code != 0 {
			t.Fatalf("%s: code = %d, want 0", tc.name, code)
		}
		argv := strings.Split(strings.TrimSuffix(string(mustRead(t, log)), "\x00"), "\x00")
		if !slices.Equal(argv, tc.want) {
			t.Fatalf("%s: claude argv = %q, want %q", tc.name, argv, tc.want)
		}
	}
}

func TestHarnessPassesSignalsToClaude(t *testing.T) {
	bin := t.TempDir()
	started, got := filepath.Join(bin, "started"), filepath.Join(bin, "got")
	script := "#!/bin/sh\ntrap 'echo HUP > " + got + "; exit 0' HUP\necho > " + started + "\nwhile :; do sleep 0.05; done\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	old := claudePath
	claudePath = filepath.Join(bin, "claude")
	t.Cleanup(func() { claudePath = old })
	start := writeStart(t, `{"v":1,"mode":"fresh"}`)
	done := make(chan int, 1)
	go func() { done <- Harness(context.Background(), start, t.TempDir(), filepath.Join(bin, "exit")) }()
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(started); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	// The harness's Notify is in place before claude starts, so this
	// SIGHUP reaches the harness, which passes it on.
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("code = %d, want 0", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("claude never got the signal")
	}
	if strings.TrimSpace(string(mustRead(t, got))) != "HUP" {
		t.Fatal("no HUP marker")
	}
}

func TestHarnessBadStartFile(t *testing.T) {
	fakeClaude(t, "0")
	exitPath := filepath.Join(t.TempDir(), "exit")
	if code := Harness(context.Background(), startDir(t), t.TempDir(), exitPath); code != ExitBadStart {
		t.Fatalf("code = %d, want %d", code, ExitBadStart)
	}
	if got := readExitStatus(exitPath); got != ExitBadStart {
		t.Fatalf("exit file = %d", got)
	}
}

func TestExitStatusFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "exit")
	if got := readExitStatus(p); got != ExitNoStatus {
		t.Fatalf("missing: %d", got)
	}
	for body, want := range map[string]int{"0\n": 0, "255": 255, "256": ExitNoStatus, "-1": ExitNoStatus, "abc": ExitNoStatus, "": ExitNoStatus} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := readExitStatus(p); got != want {
			t.Errorf("%q: got %d, want %d", body, got, want)
		}
	}
	// A planted link is replaced, never written through.
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	os.Remove(p)
	if err := os.Symlink(target, p); err != nil {
		t.Fatal(err)
	}
	if got := readExitStatus(p); got != ExitNoStatus {
		t.Errorf("link read as %d", got)
	}
	if err := writeExitStatus(p, 3); err != nil {
		t.Fatal(err)
	}
	if string(mustRead(t, target)) != "keep" {
		t.Fatal("written through a link")
	}
	if got := readExitStatus(p); got != 3 {
		t.Fatalf("got %d, want 3", got)
	}
	if err := removeExitStatus(p); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(p); !os.IsNotExist(err) {
		t.Fatal("not removed")
	}
}
