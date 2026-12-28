package host

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/cli"
	"github.com/stevegeek/lever/internal/termsafe"
)

// workerListResult is `lever worker list --json`'s one line on stdout.
type workerListResult struct {
	OK      bool                     `json:"ok"`
	Workers []broker.WorkerListEntry `json:"workers,omitempty"`
	// Orphans: see broker.WorkerListResponse.
	Orphans        []broker.OrphanEntry `json:"orphans,omitempty"`
	UnnamedOrphans int                  `json:"unnamed_orphans,omitempty"`
	Reason         string               `json:"reason,omitempty"`
	Error          string               `json:"error,omitempty"`
	Exit           int                  `json:"exit"`
}

// maxListLabel bounds each string of a list entry. The broker sends known
// labels only; this holds the CLI to that even against a broker that does
// not.
const maxListLabel = 48

func boundedLabel(s string) string {
	s = termsafe.Sanitize(s)
	if len(s) > maxListLabel {
		s = strings.ToValidUTF8(s[:maxListLabel], "") + "…"
	}
	return strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' || r == '\r' {
			return ' '
		}
		return r
	}, s)
}

func sanitizeListEntry(e broker.WorkerListEntry) broker.WorkerListEntry {
	e.Name = boundedLabel(e.Name)
	e.Phase = boundedLabel(e.Phase)
	e.Activity = boundedLabel(e.Activity)
	e.ActivitySource = boundedLabel(e.ActivitySource)
	e.Container = boundedLabel(e.Container)
	e.Egress = boundedLabel(e.Egress)
	e.QueuedMessages = max(e.QueuedMessages, 0)
	return e
}

// newWorkerListCmd is `lever worker list`: each declared worker's record as
// the broker sees it. Read-only.
func newWorkerListCmd() *cobra.Command {
	var asJSON bool
	c := &cobra.Command{
		Use:   "list",
		Args:  cobra.NoArgs,
		Short: "List the declared workers: phase, activity (worker-reported), container, idle at prompt",
		Long: "List each declared worker as the broker sees it in the agent records. The worker can write every field but its\n" +
			"name (its hooks report the activity, which idle_at_prompt derives from): treat them as the worker's word.\n" +
			"--json prints one JSON object on stdout: ok, workers, reason, error, exit.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			fail := func(err error, reason string, code int) error {
				if asJSON {
					printJSONLine(cmd, workerListResult{Reason: reason, Error: err.Error(), Exit: code})
				}
				return cli.WithExitCode(fmt.Errorf("worker list: %w", err), code)
			}
			app, st, err := loadAppAndState(nil)
			if err != nil {
				return fail(err, "", 1)
			}
			sock, err := operatorSocket(app, st)
			if err != nil {
				return fail(err, reasonNoOperatorSocket, exitOperatorSocketMissing)
			}
			var resp broker.WorkerListResponse
			err = operatorGet(cmd.Context(), sock, broker.PathOperatorWorkerList, &resp)
			if ref, ok := operatorFailure(err, broker.PathOperatorWorkerList); ok {
				code := 1
				if ref.Reason == reasonNoOperatorSocket || ref.Reason == broker.ReasonRuntimeUnavailable {
					code = exitOperatorSocketMissing
				}
				return fail(ref, ref.Reason, code)
			} else if err != nil {
				return fail(err, "", 1)
			}
			workers := make([]broker.WorkerListEntry, 0, len(resp.Workers))
			for _, e := range resp.Workers {
				workers = append(workers, sanitizeListEntry(e))
			}
			var orphans []broker.OrphanEntry
			for _, o := range resp.Orphans {
				orphans = append(orphans, broker.OrphanEntry{Name: boundedLabel(o.Name), Phase: boundedLabel(o.Phase)})
			}
			if asJSON {
				printJSONLine(cmd, workerListResult{OK: true, Workers: workers, Orphans: orphans, UnnamedOrphans: resp.UnnamedOrphans})
				return nil
			}
			printWorkerTable(cmd, workers, time.Now())
			printOrphans(cmd, orphans, resp.UnnamedOrphans)
			return nil
		},
	}
	c.Flags().BoolVar(&asJSON, "json", false, "print one JSON object on stdout: ok, workers, reason, error, exit")
	return c
}

func printWorkerTable(cmd *cobra.Command, workers []broker.WorkerListEntry, now time.Time) {
	out := cmd.OutOrStdout()
	if len(workers) == 0 {
		fmt.Fprintln(out, "no workers are declared.")
		return
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tPHASE*\tACTIVITY*\tLAST ACTIVITY*\tCONTAINER*\tIDLE AT PROMPT*\tEGRESS")
	for _, e := range workers {
		last := "-"
		if e.LastActivity != nil {
			if d := now.Sub(*e.LastActivity); d >= 0 {
				last = ago(d) + " ago"
			}
		}
		idle := "unknown"
		if e.IdleAtPrompt != nil {
			idle = map[bool]string{true: "yes", false: "no"}[*e.IdleAtPrompt]
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", e.Name, e.Phase, dash(e.Activity), last, dash(e.Container), idle, dash(e.Egress))
	}
	_ = tw.Flush()
	fmt.Fprintln(out, "* record fields the worker can write itself: the worker's word, not lever's.")
	var queued []string
	for _, e := range workers {
		if e.QueuedMessages > 0 {
			queued = append(queued, fmt.Sprintf("%s %d", e.Name, e.QueuedMessages))
		}
	}
	printQueuedLine(out, queued)
}

// printQueuedLine names the agents the broker holds messages for.
func printQueuedLine(out io.Writer, queued []string) {
	if len(queued) > 0 {
		fmt.Fprintf(out, "queued messages, delivered when the agent next runs (`lever msg list`): %s\n", strings.Join(queued, ", "))
	}
}

// printOrphans names the agent records that are neither the manager nor a
// declared worker, and how to remove them.
func printOrphans(cmd *cobra.Command, orphans []broker.OrphanEntry, unnamed int) {
	if len(orphans) == 0 && unnamed == 0 {
		return
	}
	out := cmd.OutOrStdout()
	fmt.Fprintln(out, "\norphan records (neither the manager nor a declared worker; a running one counts against broker.max_running_workers):")
	for _, o := range orphans {
		fmt.Fprintf(out, "  %s (%s): `lever worker purge %s --orphan --force` deletes it\n", o.Name, o.Phase, o.Name)
	}
	if unnamed > 0 {
		fmt.Fprintf(out, "  and %d whose name is not an agent name: remove them with podman in the jail\n", unnamed)
	}
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
