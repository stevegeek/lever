package host

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"github.com/stevegeek/lever/v2/internal/cli"
	"github.com/stevegeek/lever/v2/internal/termsafe"
	"github.com/stevegeek/lever/v2/internal/usageledger"
)

// `lever usage`: the tokens the agents' Claude API calls used, from the
// broker's usage ledger (package usageledger). It reads the ledger files
// directly, so it works with the broker down.

func newUsageCmd() *cobra.Command {
	var since, until, by string
	var asJSON bool
	c := &cobra.Command{
		Use:   "usage [config]",
		Args:  cobra.MaximumNArgs(1),
		Short: "Show the tokens the agents' Claude API calls used",
		Long: "Show the tokens the agents' Claude API calls used, as the API reported them to the broker.\n\n" +
			"Every agent's Messages API call goes through the broker, which records the usage the API answers with:\n" +
			"input, output, cache reads and cache writes, by agent and model. An agent cannot change these counts.\n\n" +
			"--since and --until take a duration back from now (7d, 24h), a date (2026-11-30, a UTC day), an RFC 3339\n" +
			"time, or today. --by groups the rows by agent, model and day (comma-separated); --by none prints the total only.",
		RunE: func(cmd *cobra.Command, args []string) error {
			app, st, err := loadAppAndState(args)
			if err != nil {
				return cli.WithExitCode(fmt.Errorf("usage: %w", err), 1)
			}
			if inside, what, _ := stateInTree(app, st); inside {
				return cli.WithExitCode(fmt.Errorf("usage: %s, so the broker records no token usage", what), 1)
			}
			now := time.Now()
			lo, err := parseUsageTime(since, now, false)
			if err != nil {
				return cli.WithExitCode(fmt.Errorf("usage: --since: %w", err), 2)
			}
			hi := now
			if until != "" {
				if hi, err = parseUsageTime(until, now, true); err != nil {
					return cli.WithExitCode(fmt.Errorf("usage: --until: %w", err), 2)
				}
			}
			if !hi.After(lo) {
				return cli.WithExitCode(fmt.Errorf("usage: --until must be after --since"), 2)
			}
			groups := []string{}
			if by != "none" {
				if groups, err = usageledger.ParseBy(by); err != nil {
					return cli.WithExitCode(fmt.Errorf("usage: --by: %w", err), 2)
				}
			}
			s, err := usageledger.Summarize(st.UsageLedger(), lo, hi, groups)
			if err != nil {
				return cli.WithExitCode(fmt.Errorf("usage: %w", err), 1)
			}
			if asJSON {
				printJSONLine(cmd, s)
				return nil
			}
			printUsage(cmd, s)
			return nil
		},
	}
	c.Flags().StringVar(&since, "since", "7d", "start of the window")
	c.Flags().StringVar(&until, "until", "", "end of the window (default now)")
	c.Flags().StringVar(&by, "by", "agent", "group by agent, model, day (comma-separated), or none")
	c.Flags().BoolVar(&asJSON, "json", false, "print the summary as one JSON object")
	return c
}

// parseUsageTime reads a window bound. A date is the start of that UTC day,
// or with end the start of the next, so --until 2026-11-30 includes the day.
func parseUsageTime(s string, now time.Time, end bool) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "today" {
		d := now.UTC().Truncate(24 * time.Hour)
		if end {
			d = d.Add(24 * time.Hour)
		}
		return d, nil
	}
	if n, ok := strings.CutSuffix(s, "d"); ok {
		if days, err := strconv.Atoi(n); err == nil && days >= 0 && days <= 100*366 {
			return now.Add(-time.Duration(days) * 24 * time.Hour), nil
		}
	}
	if d, err := time.ParseDuration(s); err == nil && d >= 0 {
		return now.Add(-d), nil
	}
	if t, err := time.Parse(time.DateOnly, s); err == nil {
		if end {
			t = t.Add(24 * time.Hour)
		}
		return t, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("%q is not a duration (7d, 24h), a date (2006-01-02), an RFC 3339 time or today", s)
}

func printUsage(cmd *cobra.Command, s usageledger.Summary) {
	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "token usage %s to %s (local time)\n", s.Since.Local().Format("2006-01-02 15:04"), s.Until.Local().Format("2006-01-02 15:04"))
	if s.Total.Calls == 0 {
		fmt.Fprintln(out, "no Claude API calls recorded in this window.")
		return
	}
	tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', tabwriter.AlignRight)
	var head []string
	for _, b := range s.By {
		head = append(head, strings.ToUpper(b))
	}
	head = append(head, "CALLS", "INPUT", "OUTPUT", "CACHE READ", "CACHE WRITE", "TOTAL", "")
	fmt.Fprintln(tw, strings.Join(head, "\t"))
	row := func(keys []string, t usageledger.Totals) {
		cells := append(keys, strconv.FormatInt(t.Calls, 10), tokens(t.Input), tokens(t.Output),
			tokens(t.CacheRead), tokens(t.CacheWrite), tokens(t.Tokens()), "")
		fmt.Fprintln(tw, strings.Join(cells, "\t"))
	}
	for _, r := range s.Rows {
		var keys []string
		for _, b := range s.By {
			switch b {
			case usageledger.ByAgent:
				keys = append(keys, cmp.Or(termsafe.Sanitize(r.Agent), "-"))
			case usageledger.ByModel:
				keys = append(keys, termsafe.Sanitize(r.Model))
			case usageledger.ByDay:
				keys = append(keys, r.Day)
			}
		}
		row(keys, r.Totals)
	}
	if len(s.By) > 0 {
		keys := make([]string, len(s.By))
		keys[0] = "total"
		row(keys, s.Total)
	} else {
		row(nil, s.Total)
	}
	tw.Flush()
	if s.Total.ErrorCalls > 0 || s.Total.Incomplete > 0 {
		fmt.Fprintf(out, "%d calls were refused or failed (no tokens counted); %d ended before their usage was final (counted as reported so far).\n",
			s.Total.ErrorCalls, s.Total.Incomplete)
	}
}

// tokens prints a count briefly: 950, 12.3k, 4.56M, 1.2B.
func tokens(n int64) string {
	f := float64(n)
	switch {
	case n < 1000:
		return strconv.FormatInt(n, 10)
	case n < 1_000_000:
		return strconv.FormatFloat(f/1e3, 'f', 1, 64) + "k"
	case n < 1_000_000_000:
		return strconv.FormatFloat(f/1e6, 'f', 2, 64) + "M"
	}
	return strconv.FormatFloat(f/1e9, 'f', 2, 64) + "B"
}
