// Package usageledger is the broker's record of the tokens each agent's
// Claude API calls used, as the API itself reported them.
//
// Every agent's Messages API call passes through the broker's /llm proxy,
// which swaps the agent's capability for the real key (broker/llmproxy.go).
// The proxy reads the usage block of the upstream's answer (a JSON body, or
// the message_start and message_delta events of a stream) and appends one
// Record here per call. The counts come from the API, not from the agent,
// so an agent cannot inflate or hide them; what an agent can do is make
// calls, and each one is counted.
//
// Records are JSON lines in one file per UTC day (YYYY-MM-DD.jsonl), kept
// with package hostledger's protections: a directory and files only the host
// user can write. Prune deletes the days past the retention.
package usageledger

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/stevegeek/lever/v2/internal/hostledger"
)

// DefaultRetention is how long day files are kept.
const DefaultRetention = 400 * 24 * time.Hour

// dayCap is the size past which a day file rotates to .1 (hostledger). A
// record is about 300 bytes, so this is over 200,000 calls in a day.
const dayCap = 64 << 20

const label = "usage ledger"

// Record is one Messages API call.
type Record struct {
	At    time.Time `json:"at"`
	Agent string    `json:"agent"`
	Model string    `json:"model,omitempty"`
	// Status is the upstream HTTP status. A call that was not answered 2xx
	// carries no token counts.
	Status int  `json:"status"`
	Stream bool `json:"stream,omitempty"`
	// Complete is false when the answer ended before its usage was final: a
	// stream cut short, an error event in it, or a body too large to read.
	// Its counts are then what had been reported so far.
	Complete bool `json:"complete"`

	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	CacheRead  int64 `json:"cache_read"`
	CacheWrite int64 `json:"cache_write"`
	// CacheWrite1h is the part of CacheWrite written for one hour (priced
	// higher than the 5-minute writes), when the API breaks it out.
	CacheWrite1h int64 `json:"cache_write_1h,omitempty"`
	// WebSearches is the server-side web search requests the call made.
	WebSearches int64 `json:"web_searches,omitempty"`

	RequestID string `json:"request_id,omitempty"`

	// Suppressed is how many more calls like this one (the same agent, not
	// answered 2xx, in the same minute) this record stands for, besides itself: the
	// broker writes only a few failed calls an agent makes in a minute, so an
	// agent that sends free malformed requests cannot flood the record. A
	// summary counts each as a call.
	Suppressed int64 `json:"suppressed,omitempty"`
}

// Ledger appends records. Safe for concurrent use.
type Ledger struct {
	dir string

	mu    sync.Mutex
	files map[string]*hostledger.File
}

// Open prepares dir (created 0700 when absent) and checks that only this
// user can write it.
func Open(dir string) (*Ledger, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	if err := hostledger.CheckDir(dir, label); err != nil {
		return nil, err
	}
	return &Ledger{dir: dir, files: map[string]*hostledger.File{}}, nil
}

func (l *Ledger) lock() (func(), error) {
	return hostledger.LockFile(filepath.Join(l.dir, ".lock"))
}

// Dir is the ledger directory.
func (l *Ledger) Dir() string { return l.dir }

// DayFile is the file name of t's UTC day.
func DayFile(t time.Time) string { return t.UTC().Format(time.DateOnly) + ".jsonl" }

// Append records r in the file of its day.
func (l *Ledger) Append(r Record) error {
	name := DayFile(r.At)
	l.mu.Lock()
	f, ok := l.files[name]
	if !ok {
		// Only today's and yesterday's files are ever appended to.
		for n := range l.files {
			if n < DayFile(r.At.Add(-24*time.Hour)) {
				delete(l.files, n)
			}
		}
		// The lock keeps two brokers (a restart handoff) from both rotating
		// a full day file, which would drop the lines the first kept.
		f = &hostledger.File{Path: filepath.Join(l.dir, name), Label: label, Cap: dayCap, Lock: l.lock}
		l.files[name] = f
	}
	l.mu.Unlock()
	return f.Append(r)
}

// days lists the day files in dir whose day is in [since, until], oldest
// first, by their main name. A day whose only file is its .1 (a crash between
// the rotate and the next append) is listed too. A missing dir has none.
func days(dir string, since, until time.Time) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	lo, hi := DayFile(since), DayFile(until)
	var out []string
	seen := map[string]bool{}
	for _, e := range ents {
		n := strings.TrimSuffix(e.Name(), ".1")
		if !validDayFile(n) || seen[n] {
			continue
		}
		seen[n] = true
		if !since.IsZero() && n < lo || !until.IsZero() && n > hi {
			continue
		}
		out = append(out, n)
	}
	slices.Sort(out)
	return out, nil
}

func validDayFile(n string) bool {
	d, ok := strings.CutSuffix(n, ".jsonl")
	if !ok {
		return false
	}
	_, err := time.Parse(time.DateOnly, d)
	return err == nil
}

// Read calls each for every record with since <= At < until (a zero bound is
// open), reading only the day files that can hold one. It checks the
// directory first and refuses one another user can write: its lines would
// prove nothing. A line that does not parse is skipped.
func Read(dir string, since, until time.Time, each func(Record)) error {
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err := hostledger.CheckDir(dir, label); err != nil {
		return err
	}
	names, err := days(dir, since, until)
	if err != nil {
		return err
	}
	for _, n := range names {
		p := filepath.Join(dir, n)
		for _, f := range []string{p + ".1", p} {
			err := hostledger.ReadFile(f, label, func(line []byte) {
				var r Record
				if json.Unmarshal(line, &r) != nil || r.At.IsZero() {
					return
				}
				if !since.IsZero() && r.At.Before(since) || !until.IsZero() && !r.At.Before(until) {
					return
				}
				each(r)
			})
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

// Prune deletes the day files (and their .1) older than keep before now. It
// returns how many days it deleted.
func Prune(dir string, now time.Time, keep time.Duration) (int, error) {
	if keep <= 0 {
		return 0, nil
	}
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err := hostledger.CheckDir(dir, label); err != nil {
		return 0, err
	}
	cut := DayFile(now.Add(-keep))
	names, err := days(dir, time.Time{}, time.Time{})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, name := range names {
		if name >= cut {
			break
		}
		p := filepath.Join(dir, name)
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return n, fmt.Errorf("%s: prune: %w", label, err)
		}
		if err := os.Remove(p + ".1"); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return n, fmt.Errorf("%s: prune: %w", label, err)
		}
		n++
	}
	return n, nil
}
