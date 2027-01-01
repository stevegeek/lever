package agent

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/stevegeek/lever/v2/internal/termsafe"
	"github.com/stevegeek/lever/v2/internal/wire"
)

// RateLimitsPath: see wire.
const RateLimitsPath = wire.RateLimitsPath

// Bounds of the status line. Every string it prints comes from Claude Code's
// stdin, the agent's .git/HEAD or the agent's rate-limits file: all text the
// agent controls, shown in a terminal the operator may attach to.
const (
	statusMaxStdin   = 1 << 20 // Claude Code's JSON is a few KiB
	statusMaxFile    = 4 << 10 // HEAD, a .git file, the rate-limits file
	statusMaxDepth   = 64      // directories walked up to find .git
	statusMaxModel   = 40      // columns
	statusMaxBranch  = 40      // columns
	statusDefaultCap = 200     // the line, when COLUMNS is unset
	statusSep        = " · "
)

// StatusLineEnv is what the status line reads besides stdin.
type StatusLineEnv struct {
	Now            time.Time
	Columns        int    // the terminal width ($COLUMNS); 0 means unknown
	RateLimitsPath string // "" means no fallback file
}

// StatusLine renders lever's status line from Claude Code's statusLine JSON:
// `<model> · <branch> · ctx N% · 5h N% · 7d N%`, each segment present only
// when its value is known. It returns "" when stdin is not a JSON object.
// Each field is read on its own, so one of the wrong type drops only its
// segment.
func StatusLine(stdin []byte, env StatusLineEnv) string {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(stdin, &top); err != nil || top == nil {
		return ""
	}
	var segs []string
	if m := statusModel(top); m != "" {
		segs = append(segs, m)
	}
	dir := jsonString(field(top, "workspace", "current_dir"))
	if dir == "" {
		dir = jsonString(field(top, "cwd"))
	}
	if b := gitBranch(dir); b != "" {
		segs = append(segs, b)
	}
	if p, ok := jsonNumber(field(top, "context_window", "used_percentage")); ok {
		segs = append(segs, "ctx "+percent(p))
	}
	five, seven := stdinRateLimits(top, env.Now)
	// The file only when Claude Code sends no rate_limits (absent or null).
	if raw := bytes.TrimSpace(top["rate_limits"]); (raw == nil || string(raw) == "null") && env.RateLimitsPath != "" {
		five, seven = fileRateLimits(env.RateLimitsPath, env.Now)
	}
	if five != "" {
		segs = append(segs, "5h "+five)
	}
	if seven != "" {
		segs = append(segs, "7d "+seven)
	}
	limit := statusDefaultCap
	if env.Columns > 0 {
		limit = max(env.Columns-4, 1)
	}
	return capRunes(strings.Join(segs, statusSep), limit)
}

// field walks top down path; nil when any step is missing or not an object.
func field(top map[string]json.RawMessage, path ...string) json.RawMessage {
	cur := top
	for i, k := range path {
		v, ok := cur[k]
		if !ok {
			return nil
		}
		if i == len(path)-1 {
			return v
		}
		cur = nil
		if json.Unmarshal(v, &cur) != nil || cur == nil {
			return nil
		}
	}
	return nil
}

func jsonString(raw json.RawMessage) string {
	var s string
	if raw == nil || json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

// jsonNumber is a finite number; null, absent or any other type is !ok.
func jsonNumber(raw json.RawMessage) (float64, bool) {
	var f *float64
	if raw == nil || json.Unmarshal(raw, &f) != nil || f == nil || math.IsNaN(*f) || math.IsInf(*f, 0) {
		return 0, false
	}
	return *f, true
}

// percent rounds p and clamps it to 0..100.
func percent(p float64) string {
	return strconv.Itoa(int(math.Round(min(max(p, 0), 100)))) + "%"
}

var (
	modelDate    = regexp.MustCompile(`-\d{8}$`)
	modelBracket = regexp.MustCompile(`\[[^\]]*\]$`)
	modelVersion = regexp.MustCompile(`-(\d{1,2})-(\d{1,2})$`)
)

// statusModel shortens model.id (claude-opus-5-5 gives opus-5.5, and
// claude-opus-5-6[1m] gives opus-5.6[1m]: the 1M-context marker stays, any
// other bracket goes), else uses model.display_name.
func statusModel(top map[string]json.RawMessage) string {
	m := jsonString(field(top, "model", "id"))
	if m != "" {
		oneM := strings.HasSuffix(m, "[1m]")
		m = strings.TrimPrefix(m, "claude-")
		m = modelBracket.ReplaceAllString(m, "")
		m = modelDate.ReplaceAllString(m, "")
		m = modelVersion.ReplaceAllString(m, "-$1.$2")
		if oneM && strings.TrimSpace(m) != "" {
			m += "[1m]"
		}
	}
	if strings.TrimSpace(m) == "" {
		m = jsonString(field(top, "model", "display_name"))
	}
	return clean(m, statusMaxModel)
}

// clean makes agent-chosen text one safe, bounded run of printable text.
func clean(s string, n int) string {
	return capRunes(strings.TrimSpace(termsafe.Sanitize(s)), n)
}

// capRunes cuts s to n runes, the last an ellipsis when cut. Columns are
// counted as runes: a wide character may make the line a little wider.
func capRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	if n <= 1 {
		return "…"
	}
	i, count := 0, 0
	for i = range s {
		if count == n-1 {
			break
		}
		count++
	}
	return s[:i] + "…"
}

// gitBranch is the branch checked out in the repository holding dir, from its
// HEAD file: a detached HEAD gives the commit's first 7 hex digits. It runs
// no git, takes no lock and returns "" for anything it cannot read.
func gitBranch(dir string) string {
	if !filepath.IsAbs(dir) {
		return ""
	}
	dir = filepath.Clean(dir)
	for range statusMaxDepth {
		dotgit := filepath.Join(dir, ".git")
		if fi, err := os.Lstat(dotgit); err == nil {
			if fi.IsDir() {
				return headBranch(filepath.Join(dotgit, "HEAD"))
			}
			// A linked worktree or a submodule: "gitdir: <path>".
			b, ok := readSmall(dotgit)
			if !ok {
				return ""
			}
			line, _, _ := strings.Cut(string(b), "\n")
			gd, found := strings.CutPrefix(strings.TrimSpace(line), "gitdir:")
			gd = strings.TrimSpace(gd)
			if !found || gd == "" {
				return ""
			}
			if !filepath.IsAbs(gd) {
				gd = filepath.Join(dir, gd)
			}
			return headBranch(filepath.Join(gd, "HEAD"))
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
	return ""
}

func headBranch(path string) string {
	b, ok := readSmall(path)
	if !ok {
		return ""
	}
	line, _, _ := strings.Cut(string(b), "\n")
	line = strings.TrimSpace(line)
	if ref, ok := strings.CutPrefix(line, "ref:"); ok {
		ref = strings.TrimSpace(ref)
		if br, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
			ref = br
		}
		return clean(ref, statusMaxBranch)
	}
	if len(line) >= 40 && isHex(line) {
		return line[:7]
	}
	return ""
}

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}

// readSmall reads at most statusMaxFile bytes of a regular file. Stat first:
// a path that is not a regular file (a device, or a link to one) is never
// opened. O_NONBLOCK: a FIFO swapped in after the Stat opens without waiting
// for a writer, and is then refused as not regular.
func readSmall(path string) ([]byte, bool) {
	if fi, err := os.Stat(path); err != nil || !fi.Mode().IsRegular() {
		return nil, false
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return nil, false
	}
	b, err := io.ReadAll(io.LimitReader(f, statusMaxFile))
	if err != nil {
		return nil, false
	}
	return b, true
}

// stdinRateLimits reads rate_limits.{five_hour,seven_day}: used_percentage
// (0 to 100), dropped once its resets_at (epoch seconds) has passed.
func stdinRateLimits(top map[string]json.RawMessage, now time.Time) (five, seven string) {
	win := func(name string) string {
		p, ok := jsonNumber(field(top, "rate_limits", name, "used_percentage"))
		if !ok {
			return ""
		}
		if r, ok := jsonNumber(field(top, "rate_limits", name, "resets_at")); ok && r < float64(now.Unix()) {
			return ""
		}
		return percent(p)
	}
	return win("five_hour"), win("seven_day")
}

// rateLimitsFile is the gateway's record of the unified rate-limit headers of
// the last /llm response: the header values as received (each bounded) and
// when they were received.
type rateLimitsFile struct {
	At       int64      `json:"at"`
	FiveHour rateWindow `json:"five_hour"`
	SevenDay rateWindow `json:"seven_day"`
}

type rateWindow struct {
	Utilization string `json:"utilization,omitempty"`
	Reset       string `json:"reset,omitempty"`
}

// fileRateLimits reads the gateway's file. A window is shown only when its
// reset is still ahead, or, with no reset, when it was recorded within one
// window length. A missing or malformed file shows nothing.
func fileRateLimits(path string, now time.Time) (five, seven string) {
	b, ok := readSmall(path)
	if !ok {
		return "", ""
	}
	var f rateLimitsFile
	if json.Unmarshal(b, &f) != nil || f.At <= 0 {
		return "", ""
	}
	at := time.Unix(f.At, 0)
	return f.FiveHour.render(at, now, 5*time.Hour), f.SevenDay.render(at, now, 7*24*time.Hour)
}

func (w rateWindow) render(at, now time.Time, length time.Duration) string {
	u, err := strconv.ParseFloat(strings.TrimSpace(w.Utilization), 64)
	if err != nil || math.IsNaN(u) || math.IsInf(u, 0) {
		return ""
	}
	if reset, ok := parseReset(w.Reset); ok {
		if !reset.After(now) {
			return ""
		}
	} else if now.Sub(at) > length {
		return ""
	}
	return percent(u * 100) // the header is a fraction, 0 to 1
}

// parseReset reads a reset header: epoch seconds, or an RFC 3339 time.
func parseReset(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
		return time.Unix(n, 0), true
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true
	}
	return time.Time{}, false
}

// RunStatusLine is `lever-agent statusline`: it reads stdin, renders, and
// writes the line with no newline handling beyond one. It never fails: past
// deadline, or on any error, it prints nothing.
func RunStatusLine(stdin io.Reader, out io.Writer, env StatusLineEnv, deadline time.Duration) {
	done := make(chan string, 1)
	go func() {
		b, err := io.ReadAll(io.LimitReader(stdin, statusMaxStdin+1))
		if err != nil || len(b) > statusMaxStdin {
			done <- ""
			return
		}
		done <- StatusLine(bytes.TrimSpace(b), env)
	}()
	var line string
	select {
	case line = <-done:
	case <-time.After(deadline):
	}
	if line != "" {
		_, _ = io.WriteString(out, line+"\n")
	}
}
