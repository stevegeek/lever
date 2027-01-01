package agent

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/convbackup"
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
		// A record created before the host named a default model keeps an
		// empty one: its start gets no --model, so Claude Code's own default.
		{"old record with no model", StartFile{Mode: StartContinue, Model: ""}, true, append(slices.Clone(base), "--continue")},
	} {
		if got := HarnessArgv(tc.sf, tc.have); !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Session ids for transcript names, as claude names its transcripts.
const (
	sid1 = "0f8e2c1a-3b4d-4e5f-8a9b-0c1d2e3f4a5b"
	sid2 = "1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"
)

// userLine is a user message as claude writes it (and as the live e2e
// tests plant one).
const userLine = `{"parentUuid":null,"isSidechain":false,"userType":"external","cwd":"/workspace","sessionId":"` + sid1 + `","version":"2.1.354","type":"user","message":{"role":"user","content":"hi"},"uuid":"9d1c6f0e-2a3b-4c5d-8e9f-0a1b2c3d4e5f","timestamp":"2026-01-01T00:00:00.000Z"}`

func TestHasTranscript(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, transcriptDirRel)
	if hasTranscript(home) {
		t.Fatal("no directory: want false")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, sid2+".jsonl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if hasTranscript(home) {
		t.Fatal("only an empty transcript: want false")
	}
	outside := filepath.Join(t.TempDir(), "x.jsonl")
	if err := os.WriteFile(outside, []byte(userLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, sid1+".jsonl")); err != nil {
		t.Fatal(err)
	}
	if hasTranscript(home) {
		t.Fatal("a linked transcript: want false")
	}
	if err := os.Remove(filepath.Join(dir, sid1+".jsonl")); err != nil {
		t.Fatal(err)
	}
	// A conversation in a file not named by a session id does not count.
	for _, name := range []string{"a.jsonl", strings.ToUpper(sid1) + ".jsonl", sid1 + ".json", sid1 + "x.jsonl", "x" + sid1[1:] + ".jsonl", sid1[:8] + "_" + sid1[9:] + ".jsonl"} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(userLine+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if hasTranscript(home) {
			t.Fatalf("a conversation in %q: want false", name)
		}
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	// A conversation line after other kinds, and after a line over the cap.
	conv := strings.Repeat("x", maxTranscriptLine+10) + "\n" +
		`{"type":"summary","summary":"s"}` + "\n" + userLine + "\n"
	if err := os.WriteFile(filepath.Join(dir, sid1+".jsonl"), []byte(conv), 0o600); err != nil {
		t.Fatal(err)
	}
	if !hasTranscript(home) {
		t.Fatal("a transcript: want true")
	}

	// A FIFO named like a transcript neither counts nor hangs.
	home3 := t.TempDir()
	dir3 := filepath.Join(home3, transcriptDirRel)
	if err := os.MkdirAll(dir3, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir3, sid1+".jsonl"), 0o600); err != nil {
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

// Up to maxTranscriptFiles transcripts are read, in any order: a
// conversation among that many is found.
func TestHasTranscriptReadsUpToTheCap(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, transcriptDirRel)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < maxTranscriptFiles-1; i++ {
		name := fmt.Sprintf("%08x%s.jsonl", i, sid1[8:])
		if err := os.WriteFile(filepath.Join(dir, name), []byte(`{"type":"summary"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if hasTranscript(home) {
		t.Fatal("no conversation: want false")
	}
	if err := os.WriteFile(filepath.Join(dir, sid2+".jsonl"), []byte(userLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !hasTranscript(home) {
		t.Fatalf("a conversation among %d transcripts: want true", maxTranscriptFiles)
	}
}

func TestConversationLine(t *testing.T) {
	for _, tc := range []struct {
		line string
		want bool
	}{
		{userLine, true},
		// The live e2e tests' marker, as python's json.dumps writes it.
		{`{"parentUuid": null, "isSidechain": false, "userType": "external", "cwd": "/workspace", "sessionId": "0f8e2c1a-3b4d-4e5f-8a9b-0c1d2e3f4a5b", "version": "2.1.354", "type": "user", "message": {"role": "user", "content": "stack-e2e-legacy-1234"}, "uuid": "6404c148-3ef9-47f1-b5fa-6863ba508f00", "timestamp": "2026-01-01T00:00:00.000Z"}`, true},
		{`{"type":"assistant","uuid":"u","message":{"role":"assistant","content":[]}}`, true},
		{`{"type":"user","uuid":"u","message":{"content":"hi"}}`, true},
		{`{"type":"user","uuid":"u","message":{"role":"user"}}`, true},
		{`{"type":"user","uuid":"u","isSidechain":false,"message":{"role":"user"}}`, true},
		{"marker", false},
		{"{}", false},
		{`{"type":"user","marker":"m"}`, false},
		{`{"type":"summary","summary":"s","leafUuid":"u"}`, false},
		{`{"type":"file-history-snapshot","messageId":"u","snapshot":{}}`, false},
		{`{"type":"system","uuid":"u","message":{"role":"user","content":"hi"}}`, false},
		{`{"type":"User","uuid":"u","message":{"role":"user","content":"hi"}}`, false},
		{`{"Type":"user","uuid":"u","message":{"role":"user","content":"hi"}}`, false},
		{`{"type":"user","UUID":"u","message":{"role":"user","content":"hi"}}`, false},
		{`{"type":"user","uuid":"u","Message":{"role":"user","content":"hi"}}`, false},
		{`{"type":"user","uuid":"u","message":{"Role":"user","Content":"hi"}}`, false},
		{`{"type":"user","message":{"role":"user","content":"hi"}}`, false},
		{`{"type":"user","uuid":"","message":{"role":"user","content":"hi"}}`, false},
		{`{"type":"user","uuid":1,"message":{"role":"user","content":"hi"}}`, false},
		{`{"type":["user"],"uuid":"u","message":{"role":"user","content":"hi"}}`, false},
		{`{"type":"user","uuid":"u","message":"hi"}`, false},
		{`{"type":"user","uuid":"u","message":null}`, false},
		{`{"type":"user","uuid":"u","message":{}}`, false},
		{`{"type":"user","uuid":"u","message":{"text":"hi"}}`, false},
		{`{"type":"user","uuid":"u","isSidechain":true,"message":{"role":"user","content":"hi"}}`, false},
		{`{"type":"user","uuid":"u","isSidechain":"no","message":{"role":"user","content":"hi"}}`, false},
		{`{"type":"user","uuid":"u","message":{"role":"user","content":"hi"}`, false}, // cut short
		{`[{"type":"user","uuid":"u","message":{"role":"user"}}]`, false},
	} {
		if got := conversationLine([]byte(tc.line)); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.line, got, tc.want)
		}
		// The host's copy, which a restore asks before it continues one.
		if got := convbackup.HasConversation(strings.NewReader(tc.line)); got != tc.want {
			t.Errorf("%s: convbackup says %v, want %v", tc.line, got, tc.want)
		}
	}
}

func TestHostTranscriptNamesAgree(t *testing.T) {
	for _, name := range []string{sid1 + ".jsonl", sid2 + ".jsonl", strings.ToUpper(sid1) + ".jsonl", sid1, sid1 + ".jsonl\n", "x" + sid1 + ".jsonl",
		"agent-1.jsonl", strings.ReplaceAll(sid1, "-", "0") + ".jsonl", ".jsonl", ""} {
		if a, b := transcriptName(name), convbackup.IsTranscriptName(name); a != b {
			t.Errorf("%q: init says %v, convbackup %v", name, a, b)
		}
	}
}

func TestHasConversationLine(t *testing.T) {
	hasConversationLine := func(r io.Reader) bool {
		raw, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		got := hasConversationLine(bytes.NewReader(raw))
		if host := convbackup.HasConversation(bytes.NewReader(raw)); host != got {
			t.Errorf("init says %v, convbackup %v", got, host)
		}
		return got
	}
	// An assistant line with no trailing newline counts at the end of the
	// file.
	if !hasConversationLine(strings.NewReader(`{"type":"summary"}` + "\n" + `{"type":"assistant","uuid":"u","message":{"role":"assistant"}}`)) {
		t.Fatal("a last line with no newline: want true")
	}
	// A line the scan cap cuts is never read as whole, even when the part
	// read parses; the same line inside the cap counts.
	line := `{"type":"user","uuid":"u","message":{"role":"user"}}`
	filler := func(n int) string { return strings.Repeat("x", n-1) + "\n" }
	if hasConversationLine(strings.NewReader(filler(maxTranscriptScan-len(line)) + line + ` junk` + "\n")) {
		t.Fatal("a line cut by the cap: want false")
	}
	if !hasConversationLine(strings.NewReader(filler(maxTranscriptScan-len(line)-1) + line + "\n" + "more\n")) {
		t.Fatal("a whole line inside the cap: want true")
	}
	// Past the cap, nothing counts.
	if hasConversationLine(strings.NewReader(filler(maxTranscriptScan) + line + "\n")) {
		t.Fatal("a line past the cap: want false")
	}
}

// A FIFO swapped in for a transcript after the listing: the open does not
// block and the Stat turns it down.
func TestTranscriptFileFIFO(t *testing.T) {
	home := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(home, "f.jsonl"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := os.OpenRoot(home)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	done := make(chan bool, 1)
	go func() { done <- transcriptFileHasConversation(r, "f.jsonl") }()
	select {
	case got := <-done:
		if got {
			t.Fatal("a FIFO: want false")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the open of a FIFO blocked")
	}
	// A regular file through a link inside the home is read; a link out
	// of it is not followed.
	if err := os.WriteFile(filepath.Join(home, "real"), []byte(userLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(home, "in.jsonl")); err != nil {
		t.Fatal(err)
	}
	if !transcriptFileHasConversation(r, "in.jsonl") {
		t.Fatal("a link inside the home: want true")
	}
	outside := filepath.Join(t.TempDir(), "x")
	if err := os.WriteFile(outside, []byte(userLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(home, "out.jsonl")); err != nil {
		t.Fatal(err)
	}
	if transcriptFileHasConversation(r, "out.jsonl") {
		t.Fatal("a link out of the home: want false")
	}
}

// A signal while the harness scans for a transcript is caught: claude does
// not run and the exit status is written.
func TestHarnessSignalDuringScan(t *testing.T) {
	log := fakeClaude(t, "0")
	old := transcriptCheck
	transcriptCheck = func(home string) bool {
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			t.Error(err)
		}
		time.Sleep(300 * time.Millisecond)
		return old(home)
	}
	t.Cleanup(func() { transcriptCheck = old })
	start := writeStart(t, `{"v":1,"mode":"continue"}`)
	exitPath := filepath.Join(t.TempDir(), "exit")
	if code := Harness(context.Background(), start, t.TempDir(), exitPath); code != 128+int(syscall.SIGTERM) {
		t.Fatalf("code = %d, want %d", code, 128+int(syscall.SIGTERM))
	}
	if got := readExitStatus(exitPath); got != 128+int(syscall.SIGTERM) {
		t.Fatalf("exit file = %d", got)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatal("claude ran after the signal")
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

// A home carried over from Lever 1.x can hold a transcript file claude cannot load: a
// continued start runs claude fresh instead of with --continue, which would
// exit 1 at once and take the container with it.
func TestHarnessContinuesOnlyALoadableConversation(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       []string
	}{
		{"marker only", `{"type":"user","marker":"m"}` + "\n", []string{"--no-chrome", "--dangerously-skip-permissions"}},
		{"a conversation", userLine + "\n",
			[]string{"--no-chrome", "--dangerously-skip-permissions", "--continue"}},
	} {
		log := fakeClaude(t, "0")
		home := t.TempDir()
		dir := filepath.Join(home, transcriptDirRel)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, sid1+".jsonl"), []byte(tc.body), 0o600); err != nil {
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
