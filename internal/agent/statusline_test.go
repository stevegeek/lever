package agent

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
)

var statusNow = time.Unix(1_800_000_000, 0)

// statusRepo makes dir/repo with a .git directory whose HEAD is head, and
// returns the repository's path.
func statusRepo(t testing.TB, head string) string {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".git", "HEAD"), []byte(head), 0o644); err != nil {
		t.Fatal(err)
	}
	return repo
}

func writeRateFile(t *testing.T, f rateLimitsFile) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "rl.json")
	b, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// statusJSON is Claude Code's statusLine stdin with dir as the workspace and
// rest spliced in after the model.
func statusJSON(dir, rest string) string {
	d, _ := json.Marshal(dir)
	if rest != "" {
		rest = "," + rest
	}
	return `{"model":{"id":"claude-opus-5-5","display_name":"Opus"},"workspace":{"current_dir":` + string(d) + `}` + rest + `}`
}

const (
	ctxFull    = `"context_window":{"used_percentage":42.4,"context_window_size":200000}`
	ratesStdin = `"rate_limits":{"five_hour":{"used_percentage":18.2,"resets_at":1800003600},"seven_day":{"used_percentage":63,"resets_at":1800500000}}`
)

func TestStatusLineGolden(t *testing.T) {
	repo := statusRepo(t, "ref: refs/heads/agent/chat-hub\n")
	sub := filepath.Join(repo, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	detached := statusRepo(t, "0123456789abcdef0123456789abcdef01234567\n")
	noRepo := t.TempDir()

	// A linked worktree: .git is a file naming its git dir.
	wt := filepath.Join(t.TempDir(), "wt")
	gd := filepath.Join(t.TempDir(), "gitdir")
	for _, d := range []string{wt, gd} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(gd, "HEAD"), []byte("ref: refs/heads/feature\n"), 0o644)
	os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: "+gd+"\n"), 0o644)

	hostile := statusRepo(t, "ref: refs/heads/x\x1b]0;owned\x07y\u202e\x1b[2Jz\n")
	long := statusRepo(t, "ref: refs/heads/"+strings.Repeat("b", 100)+"\n")
	garbageHead := statusRepo(t, "not a ref\n")

	fileOK := writeRateFile(t, rateLimitsFile{At: statusNow.Unix() - 60,
		FiveHour: rateWindow{Utilization: "0.18", Reset: "1800003600"},
		SevenDay: rateWindow{Utilization: "0.634", Reset: "1800500000"}})
	fileExpired := writeRateFile(t, rateLimitsFile{At: statusNow.Unix() - 60,
		FiveHour: rateWindow{Utilization: "0.18", Reset: "1799999999"},
		SevenDay: rateWindow{Utilization: "0.5", Reset: "1800500000"}})
	fileNoReset := writeRateFile(t, rateLimitsFile{At: statusNow.Unix() - 6*3600,
		FiveHour: rateWindow{Utilization: "0.18"}, SevenDay: rateWindow{Utilization: "0.5"}})
	fileOver := writeRateFile(t, rateLimitsFile{At: statusNow.Unix(),
		FiveHour: rateWindow{Utilization: "7", Reset: "2027-06-01T00:00:00Z"}, SevenDay: rateWindow{Utilization: "-1"}})
	fileBad := filepath.Join(t.TempDir(), "bad.json")
	os.WriteFile(fileBad, []byte("{not json"), 0o600)
	fileUnreadable := filepath.Join(t.TempDir(), "unreadable.json")
	os.WriteFile(fileUnreadable, []byte(`{"at":1800000000,"five_hour":{"utilization":"0.5"}}`), 0o000)
	fileMissing := filepath.Join(t.TempDir(), "missing.json")

	cases := []struct {
		label, stdin, file string
		cols               int
		want               string
	}{
		{"full", statusJSON(repo, ctxFull+","+ratesStdin), "", 0, "opus-5.5 · agent/chat-hub · ctx 42% · 5h 18% · 7d 63%"},
		{"stdin wins over the file", statusJSON(repo, ctxFull+","+ratesStdin), fileOK, 0, "opus-5.5 · agent/chat-hub · ctx 42% · 5h 18% · 7d 63%"},
		{"null context", statusJSON(repo, `"context_window":{"used_percentage":null}`), "", 0, "opus-5.5 · agent/chat-hub"},
		{"no context", statusJSON(repo, ""), "", 0, "opus-5.5 · agent/chat-hub"},
		{"context of the wrong type", statusJSON(repo, `"context_window":{"used_percentage":"42"}`), "", 0, "opus-5.5 · agent/chat-hub"},
		{"no rate_limits, no file", statusJSON(repo, ctxFull), "", 0, "opus-5.5 · agent/chat-hub · ctx 42%"},
		{"no rate_limits, file", statusJSON(repo, ctxFull), fileOK, 0, "opus-5.5 · agent/chat-hub · ctx 42% · 5h 18% · 7d 63%"},
		{"no rate_limits, missing file", statusJSON(repo, ctxFull), fileMissing, 0, "opus-5.5 · agent/chat-hub · ctx 42%"},
		{"no rate_limits, malformed file", statusJSON(repo, ctxFull), fileBad, 0, "opus-5.5 · agent/chat-hub · ctx 42%"},
		{"file window past its reset", statusJSON(repo, ""), fileExpired, 0, "opus-5.5 · agent/chat-hub · 7d 50%"},
		{"file without resets, 6h old", statusJSON(repo, ""), fileNoReset, 0, "opus-5.5 · agent/chat-hub · 7d 50%"},
		{"file values clamped, RFC 3339 reset", statusJSON(repo, ""), fileOver, 0, "opus-5.5 · agent/chat-hub · 5h 100% · 7d 0%"},
		{"stdin window past its reset", statusJSON(repo, `"rate_limits":{"five_hour":{"used_percentage":18,"resets_at":1700000000},"seven_day":{"used_percentage":63}}`), "", 0, "opus-5.5 · agent/chat-hub · 7d 63%"},
		{"null rate_limits, file", statusJSON(repo, `"rate_limits":null`), fileOK, 0, "opus-5.5 · agent/chat-hub · 5h 18% · 7d 63%"},
		{"empty rate_limits skips the file", statusJSON(repo, `"rate_limits":{}`), fileOK, 0, "opus-5.5 · agent/chat-hub"},
		{"stdin percentage clamped", statusJSON(repo, `"rate_limits":{"five_hour":{"used_percentage":250}}`), "", 0, "opus-5.5 · agent/chat-hub · 5h 100%"},
		{"subdirectory", statusJSON(sub, ""), "", 0, "opus-5.5 · agent/chat-hub"},
		{"detached HEAD", statusJSON(detached, ""), "", 0, "opus-5.5 · 0123456"},
		{"linked worktree", statusJSON(wt, ""), "", 0, "opus-5.5 · feature"},
		{"no repository", statusJSON(noRepo, ctxFull), "", 0, "opus-5.5 · ctx 42%"},
		{"relative dir", statusJSON("repo", ""), "", 0, "opus-5.5"},
		{"HEAD not a ref", statusJSON(garbageHead, ""), "", 0, "opus-5.5"},
		{"cwd fallback", `{"model":{"id":"claude-opus-5-5"},"cwd":` + mustJSON(repo) + `}`, "", 0, "opus-5.5 · agent/chat-hub"},
		{"hostile branch", statusJSON(hostile, ""), "", 0, "opus-5.5 · xy\ufffdz"},
		{"long branch", statusJSON(long, ""), "", 0, "opus-5.5 · " + strings.Repeat("b", 39) + "…"},
		{"columns cap", statusJSON(repo, ctxFull+","+ratesStdin), "", 24, "opus-5.5 · agent/ch…"},
		{"model with date", `{"model":{"id":"claude-sonnet-4-5-20250929"}}`, "", 0, "sonnet-4.5"},
		{"model with 1M marker", `{"model":{"id":"claude-opus-4-6[1m]"}}`, "", 0, "opus-4.6[1m]"},
		{"model with other bracket", `{"model":{"id":"claude-opus-4-6[x]"}}`, "", 0, "opus-4.6"},
		{"model only a 1M marker", `{"model":{"id":"[1m]","display_name":"Opus"}}`, "", 0, "Opus"},
		{"model display name", `{"model":{"display_name":"Opus"}}`, "", 0, "Opus"},
		{"model id of the wrong type", `{"model":{"id":7,"display_name":"Opus"}}`, "", 0, "Opus"},
		{"hostile model", `{"model":{"id":"claude-\u001b[31mred\u202e"}}`, "", 0, "red\ufffd"},
		{"long model", `{"model":{"id":"` + strings.Repeat("m", 100) + `"}}`, "", 0, strings.Repeat("m", 39) + "…"},
		{"no model", `{"context_window":{"used_percentage":7}}`, "", 0, "ctx 7%"},
		{"empty object", `{}`, "", 0, ""},
		{"empty stdin", ``, "", 0, ""},
		{"null", `null`, "", 0, ""},
		{"array", `[1,2]`, "", 0, ""},
		{"garbage", `not json`, "", 0, ""},
	}
	for _, c := range cases {
		t.Run(c.label, func(t *testing.T) {
			got := StatusLine([]byte(c.stdin), StatusLineEnv{Now: statusNow, Columns: c.cols, RateLimitsPath: c.file})
			if got != c.want {
				t.Fatalf("StatusLine =\n%q\nwant\n%q", got, c.want)
			}
		})
	}

	// Root reads any file: the unreadable case applies to the agent user only.
	if os.Geteuid() != 0 {
		got := StatusLine([]byte(statusJSON(noRepo, "")), StatusLineEnv{Now: statusNow, RateLimitsPath: fileUnreadable})
		if got != "opus-5.5" {
			t.Fatalf("unreadable file: StatusLine = %q, want %q", got, "opus-5.5")
		}
	}
}

func mustJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// A FIFO in place of HEAD is refused without waiting for a writer.
func TestStatusLineFIFOHead(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(repo, ".git", "HEAD"), 0o644); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	done := make(chan string, 1)
	go func() { done <- StatusLine([]byte(statusJSON(repo, "")), StatusLineEnv{Now: statusNow}) }()
	select {
	case got := <-done:
		if got != "opus-5.5" {
			t.Fatalf("StatusLine = %q, want %q", got, "opus-5.5")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("StatusLine blocked on a FIFO HEAD")
	}
}

// A HEAD that is a link to a device, or a directory, is refused before it is
// opened.
func TestStatusLineSpecialHead(t *testing.T) {
	for label, plant := range map[string]func(string) error{
		"device link": func(p string) error { return os.Symlink("/dev/zero", p) },
		"directory":   func(p string) error { return os.Mkdir(p, 0o755) },
	} {
		t.Run(label, func(t *testing.T) {
			repo := filepath.Join(t.TempDir(), "repo")
			if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
				t.Fatal(err)
			}
			head := filepath.Join(repo, ".git", "HEAD")
			if err := plant(head); err != nil {
				t.Fatal(err)
			}
			if b, ok := readSmall(head); ok || b != nil {
				t.Fatalf("readSmall = %q, %v; want refused", b, ok)
			}
			if got := StatusLine([]byte(statusJSON(repo, "")), StatusLineEnv{Now: statusNow}); got != "opus-5.5" {
				t.Fatalf("StatusLine = %q, want %q", got, "opus-5.5")
			}
		})
	}
}

func TestRunStatusLine(t *testing.T) {
	var out bytes.Buffer
	RunStatusLine(strings.NewReader(`{"model":{"id":"claude-opus-5-5"}}`+"\n"), &out, StatusLineEnv{Now: statusNow}, time.Second)
	if out.String() != "opus-5.5\n" {
		t.Fatalf("output = %q, want %q", out.String(), "opus-5.5\n")
	}
	out.Reset()
	RunStatusLine(strings.NewReader("garbage"), &out, StatusLineEnv{Now: statusNow}, time.Second)
	if out.Len() != 0 {
		t.Fatalf("garbage printed %q, want nothing", out.String())
	}
	out.Reset()
	big := `{"model":{"id":"claude-opus-5-5"},"x":"` + strings.Repeat("a", statusMaxStdin) + `"}`
	RunStatusLine(strings.NewReader(big), &out, StatusLineEnv{Now: statusNow}, time.Second)
	if out.Len() != 0 {
		t.Fatalf("oversized stdin printed %q, want nothing", out.String())
	}
	// A stdin that never ends: the deadline prints nothing and returns.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	defer r.Close()
	out.Reset()
	start := time.Now()
	RunStatusLine(r, &out, StatusLineEnv{Now: statusNow}, 50*time.Millisecond)
	if out.Len() != 0 || time.Since(start) > 2*time.Second {
		t.Fatalf("hung stdin: printed %q after %v", out.String(), time.Since(start))
	}
}

// FuzzStatusLine: any stdin gives one line of printable text within the cap.
func FuzzStatusLine(f *testing.F) {
	repo := statusRepo(f, "ref: refs/heads/main\n")
	f.Add([]byte(statusJSON(repo, ctxFull+","+ratesStdin)), 0)
	f.Add([]byte(`{"model":{"id":"claude-\u001b]0;x\u0007"},"context_window":{"used_percentage":1e308}}`), 10)
	f.Add([]byte(`{"rate_limits":{"five_hour":{"used_percentage":-1e9,"resets_at":"x"}}}`), 3)
	f.Add([]byte(`{"workspace":{"current_dir":"/"}}`), 1)
	f.Fuzz(func(t *testing.T, stdin []byte, cols int) {
		cols %= 1000
		got := StatusLine(stdin, StatusLineEnv{Now: statusNow, Columns: cols})
		if !utf8.ValidString(got) {
			t.Fatalf("invalid UTF-8: %q", got)
		}
		limit := statusDefaultCap
		if cols > 0 {
			limit = max(cols-4, 1)
		}
		if n := utf8.RuneCountInString(got); n > limit {
			t.Fatalf("%d runes, cap %d: %q", n, limit, got)
		}
		for _, r := range got {
			if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
				t.Fatalf("control or format character %U in %q", r, got)
			}
		}
	})
}
