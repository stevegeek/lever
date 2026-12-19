package usageledger

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Group keys a Summary row by.
const (
	ByAgent = "agent"
	ByModel = "model"
	ByDay   = "day"
)

// ParseBy reads a comma-separated list of group keys ("agent,model").
func ParseBy(s string) ([]string, error) {
	var out []string
	for _, k := range strings.Split(s, ",") {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		switch k {
		case ByAgent, ByModel, ByDay:
		default:
			return nil, fmt.Errorf("unknown group %q: use agent, model or day", k)
		}
		if !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out, nil
}

// Totals are summed over a set of records.
type Totals struct {
	Calls int64 `json:"calls"`
	// ErrorCalls were not answered 2xx; Incomplete were, but their usage
	// was not final (see Record.Complete).
	ErrorCalls   int64 `json:"error_calls"`
	Incomplete   int64 `json:"incomplete_calls"`
	Input        int64 `json:"input"`
	Output       int64 `json:"output"`
	CacheRead    int64 `json:"cache_read"`
	CacheWrite   int64 `json:"cache_write"`
	CacheWrite1h int64 `json:"cache_write_1h"`
	WebSearches  int64 `json:"web_searches"`
}

// Add counts r.
func (t *Totals) Add(r Record) {
	t.Calls += 1 + r.Suppressed
	if r.Status < 200 || r.Status > 299 {
		t.ErrorCalls += 1 + r.Suppressed
	} else if !r.Complete {
		t.Incomplete++
	}
	t.Input += r.Input
	t.Output += r.Output
	t.CacheRead += r.CacheRead
	t.CacheWrite += r.CacheWrite
	t.CacheWrite1h += r.CacheWrite1h
	t.WebSearches += r.WebSearches
}

// Tokens is every token the calls read or wrote: input, output, and the
// cache reads and writes.
func (t Totals) Tokens() int64 { return t.Input + t.Output + t.CacheRead + t.CacheWrite }

// Row is one group of a Summary. A key the summary does not group by is
// empty.
type Row struct {
	Agent string `json:"agent,omitempty"`
	Model string `json:"model,omitempty"`
	Day   string `json:"day,omitempty"`
	Totals
}

// Summary is the usage of a window, in total and by the chosen groups.
type Summary struct {
	Since time.Time `json:"since"`
	Until time.Time `json:"until"`
	By    []string  `json:"by"`
	Total Totals    `json:"total"`
	Rows  []Row     `json:"rows"`
}

// Summarize reads dir's records in [since, until) and groups them by by
// (no groups: the total only). Days are UTC days.
func Summarize(dir string, since, until time.Time, by []string) (Summary, error) {
	s := Summary{Since: since, Until: until, By: by, Rows: []Row{}}
	rows := map[Row]*Totals{}
	err := Read(dir, since, until, func(r Record) {
		s.Total.Add(r)
		if len(by) == 0 {
			return
		}
		var k Row
		for _, b := range by {
			switch b {
			case ByAgent:
				k.Agent = r.Agent
			case ByModel:
				k.Model = cmp.Or(r.Model, "-")
			case ByDay:
				k.Day = r.At.UTC().Format(time.DateOnly)
			}
		}
		t, ok := rows[k]
		if !ok {
			t = &Totals{}
			rows[k] = t
		}
		t.Add(r)
	})
	if err != nil {
		return s, err
	}
	for k, t := range rows {
		k.Totals = *t
		s.Rows = append(s.Rows, k)
	}
	// Days in order, then the largest first.
	slices.SortFunc(s.Rows, func(a, b Row) int {
		return cmp.Or(cmp.Compare(a.Day, b.Day), cmp.Compare(b.Tokens(), a.Tokens()),
			cmp.Compare(a.Agent, b.Agent), cmp.Compare(a.Model, b.Model))
	})
	return s, nil
}
