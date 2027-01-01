package host

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/usageledger"
)

func TestParseUsageTime(t *testing.T) {
	now := time.Date(2026, 11, 30, 15, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		in   string
		end  bool
		want time.Time
	}{
		{"7d", false, now.Add(-7 * 24 * time.Hour)},
		{"24h", false, now.Add(-24 * time.Hour)},
		{"today", false, time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)},
		{"today", true, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)},
		{"2026-11-29", false, time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)},
		{"2026-11-29", true, time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)},
		{"2026-11-29T10:00:00Z", true, time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)},
	} {
		got, err := parseUsageTime(tc.in, now, tc.end)
		if err != nil || !got.Equal(tc.want) {
			t.Errorf("%q end=%v: %v %v, want %v", tc.in, tc.end, got, err, tc.want)
		}
	}
	for _, bad := range []string{"", "yesterday", "-3d", "7x"} {
		if _, err := parseUsageTime(bad, now, false); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestTokensFormat(t *testing.T) {
	for n, want := range map[int64]string{0: "0", 999: "999", 12_345: "12.3k", 4_560_000: "4.56M", 1_200_000_000: "1.20B"} {
		if got := tokens(n); got != want {
			t.Errorf("tokens(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestCheckUsageLedger(t *testing.T) {
	app, st := sentFixture(t)
	now := time.Now()
	if r := checkUsageLedger(app, st, now); !r.ok || !strings.Contains(r.detail, "no Claude API calls") {
		t.Fatalf("absent: %+v", r)
	}
	l, err := usageledger.Open(st.UsageLedger())
	if err != nil {
		t.Fatal(err)
	}
	l.Append(usageledger.Record{At: now.Add(-time.Hour), Agent: "manager", Status: 200, Complete: true, Input: 1500, Output: 20})
	l.Append(usageledger.Record{At: now.Add(-time.Minute), Agent: "alpha", Status: 529})
	l.Append(usageledger.Record{At: now.Add(-48 * time.Hour), Agent: "old", Status: 200, Input: 9})
	r := checkUsageLedger(app, st, now)
	if !r.ok || !strings.Contains(r.detail, "2 calls by 2 agents, 1.5k tokens") || !strings.Contains(r.detail, "1 calls refused or failed") {
		t.Fatalf("rows: %+v", r)
	}
	if err := os.Chmod(st.UsageLedger(), 0o770); err != nil {
		t.Fatal(err)
	}
	if r := checkUsageLedger(app, st, now); r.ok || !strings.Contains(r.fix, "chmod 700") {
		t.Fatalf("group-writable: %+v", r)
	}
	inTree := &config.App{Tree: filepath.Dir(st.Dir)}
	if r := checkUsageLedger(inTree, st, now); !r.ok || !strings.HasPrefix(r.detail, "off:") {
		t.Fatalf("inside the tree: %+v", r)
	}
}

func TestPrintUsage(t *testing.T) {
	s := usageledger.Summary{Since: time.Now().Add(-time.Hour), Until: time.Now(), By: []string{"agent", "model"},
		Total: usageledger.Totals{Calls: 3, ErrorCalls: 1, Input: 10, Output: 2_500}}
	s.Rows = []usageledger.Row{{Agent: "manager\x1b[31m", Model: "opus", Totals: usageledger.Totals{Calls: 2, Input: 10, Output: 2_500}}}
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	printUsage(cmd, s)
	got := out.String()
	if strings.Contains(got, "\x1b") || !strings.Contains(got, "AGENT") || !strings.Contains(got, "2.5k") ||
		!strings.Contains(got, "total") || !strings.Contains(got, "1 calls were refused or failed") {
		t.Fatalf("output:\n%s", got)
	}
}
