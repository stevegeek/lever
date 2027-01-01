package host

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/cli"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/workersession"
)

// `lever worker session`: a worker's named Claude sessions, kept on the host
// (package workersession). switch and delete run in the broker under the
// worker's lock; list and export read the host store.

func newWorkerSessionCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "session",
		Short: "Switch a worker between named Claude sessions kept on the host",
		Long: "A worker runs one Claude session at a time. `switch` saves the one it is on to the host and puts it on another,\n" +
			"with that session's whole history (tool calls and results included), or on a new one. Only the active session is\n" +
			"in the worker's home; the rest are kept in .lever-state/worker-sessions/, which no agent can reach.",
	}
	c.AddCommand(newWorkerSessionSwitchCmd(), newWorkerSessionListCmd(), newWorkerSessionExportCmd(), newWorkerSessionDeleteCmd())
	return c
}

func sessionBody(session string, taskFile *string, withQueued bool) func(*config.App, string) (any, error) {
	return func(app *config.App, worker string) (any, error) {
		if !workersession.ValidName(session) {
			return nil, &reasonError{broker.ReasonBadSession, fmt.Errorf("session name %q: use 1 to 64 lower-case letters, digits, '.', '_' or '-', starting with a letter or digit", session)}
		}
		req := broker.WorkerSessionRequest{Worker: worker, Session: session, WithQueued: withQueued}
		if taskFile != nil && *taskFile != "" {
			task, err := readTaskFile(app, *taskFile)
			if err != nil {
				return nil, err
			}
			req.Task = task
		}
		return req, nil
	}
}

func newWorkerSessionSwitchCmd() *cobra.Command {
	var asJSON, withQueued bool
	var taskFile string
	c := &cobra.Command{
		Use:   "switch NAME SESSION",
		Args:  cobra.ExactArgs(2),
		Short: "Save the worker's session and put it on SESSION (stored, or new)",
		Long: "Suspend the worker, save the session it is on to the host (the first time, as \"default\"), and put it on SESSION:\n" +
			"a stored session is installed alone in its home and continued; a new one starts from an empty home with --task-file's\n" +
			"task, else the worker's task_file, as `lever worker new-session` does. Every check runs before the suspend; a failure\n" +
			"leaves the worker suspended on the session it was on (fail closed). A stopped worker can only switch to a new\n" +
			"session. Messages still queued for the worker refuse the switch, unless --with-queued. Exit codes and --json reasons: see the CLI reference.",
		RunE: func(cmd *cobra.Command, args []string) error {
			session := args[1]
			return runWorkerVerb(cmd, workerVerb{name: "session switch", path: broker.PathOperatorWorkerSessionSwitch,
				body: sessionBody(session, &taskFile, withQueued),
				say: func(worker, phase string) string {
					return fmt.Sprintf("worker %s is %s on session %s.", worker, cmp.Or(phase, "in an unknown phase"), session)
				}}, args[0], asJSON)
		},
	}
	c.Flags().StringVar(&taskFile, "task-file", "", "a new session's task (default: the worker's task_file); ignored for a stored session")
	c.Flags().BoolVar(&withQueued, "with-queued", false, "switch although messages wait for the worker: SESSION gets them")
	c.Flags().BoolVar(&asJSON, "json", false, jsonFlagUsage)
	return c
}

func newWorkerSessionDeleteCmd() *cobra.Command {
	var asJSON bool
	c := &cobra.Command{
		Use:   "delete NAME SESSION",
		Args:  cobra.ExactArgs(2),
		Short: "Delete a stored session of the worker (not the one it is on)",
		RunE: func(cmd *cobra.Command, args []string) error {
			session := args[1]
			return runWorkerVerb(cmd, workerVerb{name: "session delete", path: broker.PathOperatorWorkerSessionDelete,
				body: sessionBody(session, nil, false),
				say:  func(worker, _ string) string { return fmt.Sprintf("deleted session %s of worker %s.", session, worker) }}, args[0], asJSON)
		},
	}
	c.Flags().BoolVar(&asJSON, "json", false, jsonFlagUsage)
	return c
}

// sessionStore is the host store, refused while the state directory is
// inside the tree (lever keeps no sessions there).
func sessionStore(worker string) (workersession.Store, error) {
	app, st, err := loadAppAndState(nil)
	if err != nil {
		return workersession.Store{}, err
	}
	if _, spawned := app.TemplateOf(worker); !spawned && !declaredWorker(app.Workers, worker) {
		return workersession.Store{}, fmt.Errorf("unknown worker %q (declared: %s)", worker, strings.Join(workerNamesOf(app), ", "))
	}
	if inside, what, _ := stateInTree(app, st); inside {
		return workersession.Store{}, fmt.Errorf("%s, so lever keeps no worker sessions", what)
	}
	return workersession.Store{Dir: st.WorkerSessions()}, nil
}

func newWorkerSessionListCmd() *cobra.Command {
	var asJSON bool
	c := &cobra.Command{
		Use:   "list NAME",
		Args:  cobra.ExactArgs(1),
		Short: "List the worker's sessions, the one it is on marked",
		RunE: func(cmd *cobra.Command, args []string) error {
			store, err := sessionStore(args[0])
			if err != nil {
				return cli.WithExitCode(fmt.Errorf("worker session list: %w", err), exitWorkerRefused)
			}
			list, err := store.List(args[0])
			if err != nil {
				return cli.WithExitCode(fmt.Errorf("worker session list: %w", err), 1)
			}
			if asJSON {
				printJSONLine(cmd, struct {
					Worker   string               `json:"worker"`
					Sessions []workersession.Info `json:"sessions"`
				}{args[0], list})
				return nil
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "SESSION\tACTIVE\tSAVED\tFILES\tSIZE")
			for _, i := range list {
				active, saved, files, size := "", "-", "-", "-"
				if i.Active {
					active = "yes"
				}
				if !i.Saved.IsZero() {
					saved = i.Saved.Local().Format("2006-01-02 15:04")
					files, size = fmt.Sprint(i.Files), archiveSize(i.Bytes)
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", i.Name, active, saved, files, size)
			}
			tw.Flush()
			return nil
		},
	}
	c.Flags().BoolVar(&asJSON, "json", false, "print the list as one JSON object")
	return c
}

func newWorkerSessionExportCmd() *cobra.Command {
	var archive bool
	c := &cobra.Command{
		Use:   "export NAME SESSION",
		Args:  cobra.ExactArgs(2),
		Short: "Write a stored session's transcript (JSONL) to stdout",
		Long: "Write the newest saved copy of the worker's session to stdout: its Claude transcript JSONL (each of the\n" +
			"session's top-level transcripts, oldest first), or with --archive the stored gzip tar of its whole projects\n" +
			"directory. The session the worker is on is as of its last switch away; it changes in the worker's home.",
		RunE: func(cmd *cobra.Command, args []string) error {
			worker, session := args[0], args[1]
			// The transcript is bytes the agent wrote, escape sequences and
			// all: never straight onto a terminal.
			if f, ok := cmd.OutOrStdout().(*os.File); ok {
				if fi, err := f.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
					return cli.WithExitCode(errors.New("worker session export: stdout is a terminal; redirect it to a file or a program (the transcript is the agent's bytes)"), exitWorkerRefused)
				}
			}
			if !workersession.ValidName(session) {
				return cli.WithExitCode(fmt.Errorf("worker session export: bad session name %q", session), exitWorkerRefused)
			}
			store, err := sessionStore(worker)
			if err != nil {
				return cli.WithExitCode(fmt.Errorf("worker session export: %w", err), exitWorkerRefused)
			}
			out := bufio.NewWriterSize(cmd.OutOrStdout(), 1<<20)
			defer out.Flush()
			// One save, however many times it is opened: a switch that saves
			// meanwhile does not mix two.
			open, err := store.Opener(worker, session)
			if err != nil {
				return exportErr(err)
			}
			if archive {
				rc, err := open()
				if err == nil {
					defer rc.Close()
					_, err = io.Copy(out, rc)
				}
				return exportErr(err)
			}
			_, err = workersession.Export(cmd.Context(), out, open)
			return exportErr(err)
		},
	}
	c.Flags().BoolVar(&archive, "archive", false, "write the stored gzip tar instead of the transcript")
	return c
}

func exportErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, workersession.ErrNotFound):
		return cli.WithExitCode(fmt.Errorf("worker session export: %w", err), exitWorkerRefused)
	}
	return cli.WithExitCode(fmt.Errorf("worker session export: %w", err), 1)
}
