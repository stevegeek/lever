package host

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/cli"
	"github.com/stevegeek/lever/internal/cmdrun"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/convbackup"
	"github.com/stevegeek/lever/internal/termsafe"
)

// newAgentCmd is `lever agent`: agents spawned from the templates in
// lever.yaml. Every verb goes through the broker's operator socket.
func newAgentCmd(bf BackendFactory) *cobra.Command {
	cmd := &cobra.Command{Use: "agent", Short: "Spawn and destroy agents from templates"}
	cmd.AddCommand(newAgentSpawnCmd(), newAgentDestroyCmd(), newAgentListCmd(), newAgentFetchCmd(), newAgentTailCmd(), newAgentUpdateCmd(), newAgentGCCmd(), newAgentRebindCmd(), newAgentRemoteVerbCmd(bf),
		newAgentArchivesCmd(), newAgentRestoreCmd(), newAgentArchiveDeleteCmd())
	return cmd
}

// agentResult is the --json line of spawn and destroy.
type agentResult struct {
	Name string `json:"name,omitempty"`
	// ImageID and ImageChanged are update's: the image the agent is on now.
	ImageID      string `json:"image_id,omitempty"`
	ImageChanged bool   `json:"image_changed,omitempty"`
	Template     string `json:"template,omitempty"`
	Label        string `json:"label,omitempty"`
	Memory       string `json:"memory,omitempty"`
	Input        string `json:"input,omitempty"`
	// Egress is the new agent's posture (spawn).
	Egress     string   `json:"egress,omitempty"`
	OK         bool     `json:"ok"`
	Phase      string   `json:"phase,omitempty"`
	Was        string   `json:"was,omitempty"`
	Transcript string   `json:"transcript,omitempty"`
	Workspace  string   `json:"workspace,omitempty"`
	Warnings   []string `json:"warnings,omitempty"`
	// RestoredFrom (restore) names the archive; Freed (archive-delete) is
	// the bytes deleted.
	RestoredFrom string `json:"restored_from,omitempty"`
	Freed        int64  `json:"freed_bytes,omitempty"`
	Reason       string `json:"reason,omitempty"`
	Error        string `json:"error,omitempty"`
	Exit         int    `json:"exit"`
}

// agentExit maps a broker refusal to an exit code: the worker verbs' codes,
// plus spawn's and destroy's own refusals.
func agentExit(reason string) int {
	switch reason {
	case broker.ReasonTemplateFull, broker.ReasonTemplateBusy, broker.ReasonMemoryBusy:
		return exitWorkerBusy
	case broker.ReasonRunning, broker.ReasonNotSuspended:
		return exitWorkerNotStopped
	case broker.ReasonNoTemplate, broker.ReasonBadLabel, broker.ReasonBadMemory, broker.ReasonBadBudget, broker.ReasonBadObtain, broker.ReasonBadInput, broker.ReasonNotSpawned, broker.ReasonNotYours, broker.ReasonBadRequest,
		broker.ReasonImageNotLoaded, broker.ReasonNoArchive, broker.ReasonArchiveRefused, broker.ReasonNoResults, broker.ReasonResultsTooLarge:
		return exitWorkerRefused
	case broker.ReasonBackupFailed:
		return exitWorkerResumeFailed
	}
	return workerVerbExit(reason)
}

// agentRun posts one agent verb and fills res; it prints res as JSON on
// failure when asJSON.
func agentRun(cmd *cobra.Command, verb, path string, body, out any, res *agentResult, asJSON bool) (*config.App, error) {
	fail := func(err error, reason string, code int) error {
		if asJSON {
			res.Reason, res.Error, res.Exit = reason, err.Error(), code
			printJSONLine(cmd, res)
		}
		return cli.WithExitCode(fmt.Errorf("agent %s: %w", verb, err), code)
	}
	app, st, err := loadAppAndState(nil)
	if err != nil {
		return nil, fail(err, "", 1)
	}
	sock, err := operatorSocket(app, st)
	if err != nil {
		return nil, fail(err, reasonNoOperatorSocket, exitOperatorSocketMissing)
	}
	err = operatorPost(cmd.Context(), sock, path, body, out)
	if ref, ok := operatorFailure(err, path); ok {
		res.Phase = ref.Phase
		return nil, fail(ref, ref.Reason, agentExit(ref.Reason))
	} else if err != nil {
		return nil, fail(err, "", 1)
	}
	return app, nil
}

func newAgentSpawnCmd() *cobra.Command {
	var taskFile, label, memory, input string
	var obtain []string
	var asJSON bool
	var budget int64
	c := &cobra.Command{
		Use:   "spawn TEMPLATE",
		Args:  cobra.ExactArgs(1),
		Short: "Spawn a new agent from a template and start it",
		Long: "Spawn a new agent from TEMPLATE (under `templates:` in lever.yaml) and start it fresh with the task\n" +
			"in --task-file. The broker picks its name (<prefix>-<6 characters>, never used before), creates its\n" +
			"workspace under the template's dir_root and grants it the template's capabilities. The label is shown\n" +
			"in lists only. --memory picks one of the template's memory_sizes (default: its resources.memory); the\n" +
			"spawn is refused when the memory budget has too little free. --input names a directory directly under the\n" +
			"template's input_root: the agent gets a copy, read-only, at /workspace/input.\n" +
			"A template of kind: command starts a command run instead: its command from lever.yaml, run once, with no\n" +
			"task and no --obtain; list shows how it ended and fetch returns its output.\nExit codes and --json reasons: see the CLI reference.",
		RunE: func(cmd *cobra.Command, args []string) error {
			res := agentResult{Template: args[0], Label: label, Memory: memory, Input: input}
			req := broker.SpawnRequest{Template: args[0], Label: label, Memory: memory, Budget: budget, Obtain: obtain, Input: input}
			if cmd.Flags().Changed("input") && !broker.ValidInputName(input) {
				err := errors.New("--input is not the plain name of a directory under the template's input_root")
				if asJSON {
					res.Reason, res.Error, res.Exit = broker.ReasonBadInput, err.Error(), exitWorkerRefused
					printJSONLine(cmd, res)
				}
				return cli.WithExitCode(fmt.Errorf("agent spawn: %w", err), exitWorkerRefused)
			}
			if taskFile != "" {
				app, _, err := loadAppAndState(nil)
				if err != nil {
					return cli.WithExitCode(fmt.Errorf("agent spawn: %w", err), 1)
				}
				task, err := readSpawnTaskFile(app, taskFile)
				if err != nil {
					if asJSON {
						res.Reason, res.Error, res.Exit = reasonOf(err), err.Error(), exitWorkerRefused
						printJSONLine(cmd, res)
					}
					return cli.WithExitCode(fmt.Errorf("agent spawn: %w", err), exitWorkerRefused)
				}
				req.Task = task
			}
			var resp broker.SpawnResponse
			if _, err := agentRun(cmd, "spawn", broker.PathOperatorAgentSpawn, req, &resp, &res, asJSON); err != nil {
				return err
			}
			res.OK, res.Name, res.Phase = true, safeToken(resp.Name), safeToken(resp.Phase)
			res.Egress = knownEgress(resp.Egress)
			if resp.Memory != "" {
				res.Memory = memoryToken(resp.Memory)
			}
			if asJSON {
				printJSONLine(cmd, res)
				return nil
			}
			mem := ""
			if res.Memory != "" {
				mem = " with " + res.Memory + " of memory"
			}
			cmd.Printf("agent %s spawned from template %s%s; it is %s.\n", res.Name, args[0], mem, cmp.Or(res.Phase, "in an unknown phase"))
			return nil
		},
	}
	c.Flags().StringVar(&taskFile, "task-file", "", "a file holding the new agent's task")
	c.Flags().StringVar(&label, "label", "", fmt.Sprintf("a title shown in lists (at most %d characters)", broker.MaxAgentLabel))
	c.Flags().StringVar(&memory, "memory", "", "the new agent's memory limit, one of the template's memory_sizes such as 8GiB (default: its resources.memory)")
	c.Flags().Int64Var(&budget, "budget", 0, "the most tokens the new agent's calls may use, within the template's max_budget (default: that maximum)")
	c.Flags().StringVar(&input, "input", "", "a directory directly under the template's input_root, copied into the new agent's workspace as input/, read-only to it")
	c.Flags().StringSliceVar(&obtain, "obtain", nil, "grant only these of the template's obtain, as TOOL.OP (comma-separated), or none for no grant of it (default: all of them)")
	c.Flags().BoolVar(&asJSON, "json", false, "print one JSON object on stdout: name, template, memory, ok, phase, reason, error, exit")
	return c
}

func newAgentDestroyCmd() *cobra.Command {
	var stop, noBackup, force, asJSON bool
	c := &cobra.Command{
		Use:   "destroy NAME",
		Args:  cobra.ExactArgs(1),
		Short: "Destroy a spawned agent: back up its conversation, revoke it, handle its workspace, delete it",
		Long: "Destroy the spawned agent NAME. Its conversation is backed up to the state directory first (a failed\n" +
			"backup stops the destroy unless --no-backup). Then its name is revoked for good, its workspace is\n" +
			"archived, removed or kept as its template's on_destroy says, and its agent record is deleted. A running\n" +
			"agent is refused unless --stop. Destructive, so it requires --force.\n" +
			"Exit codes and --json reasons: see the CLI reference.",
		RunE: func(cmd *cobra.Command, args []string) error {
			res := agentResult{Name: args[0]}
			if !force {
				err := fmt.Errorf("this destroys agent %s for good; re-run with --force to proceed", args[0])
				if asJSON {
					res.Reason, res.Error, res.Exit = reasonNoForce, err.Error(), exitWorkerRefused
					printJSONLine(cmd, res)
				}
				return cli.WithExitCode(fmt.Errorf("agent destroy: %w", err), exitWorkerRefused)
			}
			var resp broker.DestroyResponse
			if _, err := agentRun(cmd, "destroy", broker.PathOperatorAgentDestroy, broker.DestroyRequest{Name: args[0], Stop: stop, NoBackup: noBackup}, &resp, &res, asJSON); err != nil {
				return err
			}
			res.OK, res.Was = true, cmp.Or(safeToken(resp.Was), "in an unknown phase")
			if convbackup.ValidID(resp.Transcript) {
				res.Transcript = resp.Transcript
			}
			res.Workspace = termsafe.Sanitize(resp.Workspace)
			for _, w := range resp.Warnings {
				res.Warnings = append(res.Warnings, termsafe.Sanitize(w))
			}
			if asJSON {
				printJSONLine(cmd, res)
				return nil
			}
			for _, w := range res.Warnings {
				cmd.PrintErrf("lever: warning: %s\n", w)
			}
			backup := "no conversation backup"
			if res.Transcript != "" {
				backup = "conversation backed up as " + res.Transcript
			}
			cmd.Printf("agent %s destroyed (it was %s): %s; workspace %s; its name is revoked for good.\n", res.Name, res.Was, backup, res.Workspace)
			return nil
		},
	}
	c.Flags().BoolVar(&force, "force", false, "confirm the destroy (required)")
	c.Flags().BoolVar(&stop, "stop", false, "stop the agent first if it is running")
	c.Flags().BoolVar(&noBackup, "no-backup", false, "destroy without backing up its conversation")
	c.Flags().BoolVar(&asJSON, "json", false, "print one JSON object on stdout: name, ok, was, transcript, workspace, warnings, reason, error, exit")
	return c
}

func newAgentListCmd() *cobra.Command {
	var all, asJSON bool
	c := &cobra.Command{
		Use:   "list",
		Args:  cobra.NoArgs,
		Short: "List the templates and the agents spawned from them",
		RunE: func(cmd *cobra.Command, _ []string) error {
			fail := func(err error, reason string, code int) error {
				if asJSON {
					printJSONLine(cmd, agentResult{Reason: reason, Error: err.Error(), Exit: code})
				}
				return cli.WithExitCode(fmt.Errorf("agent list: %w", err), code)
			}
			app, st, err := loadAppAndState(nil)
			if err != nil {
				return fail(err, "", 1)
			}
			sock, err := operatorSocket(app, st)
			if err != nil {
				return fail(err, reasonNoOperatorSocket, exitOperatorSocketMissing)
			}
			path := broker.PathOperatorAgentList
			if all {
				path += "?all=1"
			}
			var resp broker.AgentListResponse
			err = operatorGet(cmd.Context(), sock, path, &resp)
			if ref, ok := operatorFailure(err, broker.PathOperatorAgentList); ok {
				return fail(ref, ref.Reason, agentExit(ref.Reason))
			} else if err != nil {
				return fail(err, "", 1)
			}
			if asJSON {
				printJSONLine(cmd, resp)
				return nil
			}
			printAgentList(cmd, resp)
			return nil
		},
	}
	c.Flags().BoolVar(&all, "all", false, "include destroyed agents")
	c.Flags().BoolVar(&asJSON, "json", false, "print the list as one JSON object")
	return c
}

// runPhase is a finished command run's phase column: "finished", its
// result and, unless it passed, how it ended ("finished: failed, exit 2");
// "" for anything else.
func runPhase(a broker.AgentRecord) string {
	r := a.Run
	if !a.IsCommand() || r == nil || r.Check() != nil {
		return ""
	}
	s := broker.PhaseFinished + ": " + r.Result
	if r.Result == cmdrun.Passed {
		return s
	}
	s += ", " + r.EndedBy
	if r.ExitCode != nil {
		s += fmt.Sprintf(" %d", *r.ExitCode)
	}
	if r.EndedBy == cmdrun.EndedOOM && r.LimitBytes > 0 {
		s += " (limit " + fmtBytes(r.LimitBytes) + ")"
	}
	return s
}

func printAgentList(cmd *cobra.Command, resp broker.AgentListResponse) {
	if len(resp.Templates) == 0 && len(resp.Agents) == 0 {
		cmd.Println("no templates and no spawned agents.")
		return
	}
	tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "TEMPLATE\tPREFIX\tAGENTS\tRUNNING\tMEMORY\tEGRESS\tSPAWNERS")
	for _, t := range resp.Templates {
		spawners := "operator"
		if t.ManagerMay {
			spawners += ", manager"
		}
		var sizes []string
		for _, sz := range t.MemorySizes {
			n := memoryToken(sz.Name)
			if sz.Name == t.MemoryDefault {
				n += "*"
			}
			sizes = append(sizes, n)
		}
		fmt.Fprintf(tw, "%s\t%s\t%d/%d\t%d/%d\t%s\t%s\t%s\n", safeToken(t.Name), safeToken(t.Prefix), t.Instances, t.MaxInstances, t.Running, t.MaxRunning,
			cmp.Or(strings.Join(sizes, " "), "-"), egressToken(t.Egress), spawners)
	}
	tw.Flush()
	if m := resp.Memory; m != nil {
		cmd.Printf("memory budget: %s used of %s, %s free (running and starting agents' limits; * is a template's default size)\n",
			fmtBytes(m.UsedBytes), fmtBytes(m.BudgetBytes), fmtBytes(m.FreeBytes))
	}
	if len(resp.Agents) == 0 {
		return
	}
	cmd.Println()
	tw = tabwriter.NewWriter(cmd.OutOrStdout(), 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "AGENT\tTEMPLATE\tSTATE\tPHASE\tMEMORY\tEGRESS\tBY\tCREATED\tLABEL")
	for _, a := range resp.Agents {
		state := safeToken(a.State)
		if a.Orphaned {
			state += " (template gone or moved)"
		}
		phase := cmp.Or(runPhase(a.AgentRecord), safeToken(a.Phase), "-")
		if a.EndState == "oom" {
			phase += ", out of memory"
			if a.LimitBytes > 0 {
				phase += " (limit " + fmtBytes(a.LimitBytes) + ")"
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", safeToken(a.Name), safeToken(a.Template), state, phase,
			cmp.Or(memoryToken(a.Memory), "-"), egressToken(a.Egress), creatorOf(a.CreatedBy), a.CreatedAt.Format("2006-01-02 15:04"), strings.ReplaceAll(termsafe.Sanitize(a.Label), "\t", " "))
	}
	tw.Flush()
	var queued []string
	for _, a := range resp.Agents {
		if a.QueuedMessages > 0 {
			queued = append(queued, fmt.Sprintf("%s %d", safeToken(a.Name), a.QueuedMessages))
		}
	}
	printQueuedLine(cmd.OutOrStdout(), queued)
	var budgets []string
	for _, a := range resp.Agents {
		if a.Budget > 0 {
			budgets = append(budgets, fmt.Sprintf("%s %d/%d", safeToken(a.Name), a.BudgetUsed, a.Budget))
		}
	}
	if len(budgets) > 0 {
		cmd.Printf("token budgets (used/budget): %s\n", strings.Join(budgets, ", "))
	}
}

// egressToken is an egress posture for the terminal, "-" when unknown.
func egressToken(s string) string { return cmp.Or(knownEgress(s), "-") }

// knownEgress is s when it is one of the broker's postures, else "".
func knownEgress(s string) string {
	switch s {
	case broker.EgressClosed, broker.EgressOpen, broker.EgressUnproven:
		return s
	}
	return ""
}

// creatorOf is a record's creator for the terminal: an agent or manager
// name, "operator", or a remote caller ("ssh:<name>").
func creatorOf(s string) string {
	if broker.ValidRemoteCaller(s) {
		return s
	}
	return safeToken(s)
}

func newAgentGCCmd() *cobra.Command {
	var older string
	var force, dryRun, asJSON bool
	c := &cobra.Command{
		Use:   "gc",
		Args:  cobra.NoArgs,
		Short: "Delete the archives and conversation backups of agents destroyed long ago",
		Long: "For every agent destroyed at least --older ago (default 30d), delete its archive (workspace and\n" +
			"conversation, or the older separate workspace archive and conversation backups) from the state\n" +
			"directory, and drop its record, keeping only its name so it is never used again. A workspace kept in\n" +
			"the tree (on_destroy: keep) is not touched. Destructive, so it requires --force; --dry-run lists what\n" +
			"would go. `lever agent archive-delete NAME` deletes one archive now.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			fail := func(err error, reason string, code int) error {
				if asJSON {
					printJSONLine(cmd, agentResult{Reason: reason, Error: err.Error(), Exit: code})
				}
				return cli.WithExitCode(fmt.Errorf("agent gc: %w", err), code)
			}
			age, err := config.ParseDays(older)
			if err != nil || age < 0 {
				return fail(fmt.Errorf("--older: %v", err), broker.ReasonBadRequest, exitWorkerRefused)
			}
			if !force && !dryRun {
				return fail(errors.New("this deletes archives and conversation backups for good; re-run with --force, or with --dry-run to see what would go"), reasonNoForce, exitWorkerRefused)
			}
			app, st, err := loadAppAndState(nil)
			if err != nil {
				return fail(err, "", 1)
			}
			sock, err := operatorSocket(app, st)
			if err != nil {
				return fail(err, reasonNoOperatorSocket, exitOperatorSocketMissing)
			}
			var resp broker.GCResponse
			err = operatorPost(cmd.Context(), sock, broker.PathOperatorAgentGC, broker.GCRequest{OlderThan: int64(age / time.Second), DryRun: dryRun}, &resp)
			if ref, ok := operatorFailure(err, broker.PathOperatorAgentGC); ok {
				return fail(ref, ref.Reason, agentExit(ref.Reason))
			} else if err != nil {
				return fail(err, "", 1)
			}
			names := make([]string, 0, len(resp.Agents))
			for _, n := range resp.Agents {
				names = append(names, safeToken(n))
			}
			warnings := make([]string, 0, len(resp.Warnings))
			for _, w := range resp.Warnings {
				warnings = append(warnings, termsafe.Sanitize(w))
			}
			if asJSON {
				printJSONLine(cmd, broker.GCResponse{Agents: names, Freed: resp.Freed, DryRun: resp.DryRun, Warnings: warnings})
				return nil
			}
			for _, w := range warnings {
				cmd.PrintErrf("lever: warning: %s\n", w)
			}
			verb := "collected"
			if dryRun {
				verb = "would collect"
			}
			cmd.Printf("%s %d destroyed agent(s), %.1f MiB: %s\n", verb, len(names), float64(resp.Freed)/(1<<20), cmp.Or(strings.Join(names, ", "), "none"))
			return nil
		},
	}
	c.Flags().StringVar(&older, "older", "30d", "only agents destroyed at least this long ago (e.g. 90d, 12h, 0)")
	c.Flags().BoolVar(&force, "force", false, "confirm the deletion (required unless --dry-run)")
	c.Flags().BoolVar(&dryRun, "dry-run", false, "list what would be deleted, and delete nothing")
	c.Flags().BoolVar(&asJSON, "json", false, "print one JSON object: agents, freed_bytes, dry_run, warnings")
	return c
}

// fmtBytes spells n bytes as GiB when whole, else MiB.
func fmtBytes(n int64) string {
	if n%(1<<30) == 0 {
		return fmt.Sprintf("%dGiB", n>>30)
	}
	return fmt.Sprintf("%dMiB", n>>20)
}

// memoryToken is s when it is a memory size in the fixed format ("8GiB"),
// else "": safeToken would drop it for its capitals.
func memoryToken(s string) string {
	if _, ok := broker.ParseMemorySize(s); ok {
		return s
	}
	return ""
}

func newAgentFetchCmd() *cobra.Command {
	var output string
	c := &cobra.Command{
		Use:   "fetch NAME",
		Args:  cobra.ExactArgs(1),
		Short: "Write a tar of a spawned agent's results/ directory",
		Long: "Write a tar of the results/ directory of spawned agent NAME, live or destroyed (from its workspace\n" +
			"archive), to --output or stdout. Directories and regular files only, never a link; at most 64 MiB,\n" +
			"10,000 entries and 16 levels.",
		RunE: func(cmd *cobra.Command, args []string) error {
			app, st, err := loadAppAndState(nil)
			if err != nil {
				return cli.WithExitCode(fmt.Errorf("agent fetch: %w", err), 1)
			}
			sock, err := operatorSocket(app, st)
			if err != nil {
				return cli.WithExitCode(fmt.Errorf("agent fetch: %w", err), exitOperatorSocketMissing)
			}
			dst := cmd.OutOrStdout()
			if output != "" {
				// The tar is the agent's: never write it through a link (an
				// agent can plant one in the tree), and make the file only
				// once the broker answers with it.
				if err := noLinkInPath(output); err != nil {
					return cli.WithExitCode(fmt.Errorf("agent fetch: --output: %w", err), exitWorkerRefused)
				}
				lw := &lazyFile{path: output}
				defer lw.Close()
				dst = lw
			}
			if _, err := operatorPostStream(cmd.Context(), sock, broker.PathOperatorAgentFetch, broker.FetchRequest{Name: args[0]}, dst, remoteFetchMax); err != nil {
				var ref *operatorRefusal
				if errors.As(err, &ref) {
					return cli.WithExitCode(fmt.Errorf("agent fetch: %w", err), agentExit(ref.Reason))
				}
				return cli.WithExitCode(fmt.Errorf("agent fetch %s: %w", args[0], err), 1)
			}
			return nil
		},
	}
	c.Flags().StringVarP(&output, "output", "o", "", "write the tar to this new file (0600) instead of stdout")
	return c
}

// noLinkInPath refuses p when any existing component of its absolute path is
// a symbolic link, and when p itself exists.
func noLinkInPath(p string) error {
	abs, err := filepath.Abs(p)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(abs); err == nil {
		return fmt.Errorf("%s already exists", p)
	}
	dir := filepath.Dir(abs)
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	if real != dir {
		return fmt.Errorf("%s is reached through a symbolic link", filepath.Dir(p))
	}
	return nil
}

// lazyFile creates path (0600, exclusive, no link at the leaf) at its first
// write.
type lazyFile struct {
	path string
	f    *os.File
}

func (l *lazyFile) Write(b []byte) (int, error) {
	if l.f == nil {
		f, err := os.OpenFile(l.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			return 0, err
		}
		l.f = f
	}
	return l.f.Write(b)
}

func (l *lazyFile) Close() error {
	if l.f == nil {
		return nil
	}
	return l.f.Close()
}

func newAgentUpdateCmd() *cobra.Command {
	var asJSON bool
	c := &cobra.Command{
		Use:   "update NAME",
		Args:  cobra.ExactArgs(1),
		Short: "Put a suspended spawned agent on its template's current image",
		Long: "Change the image a suspended (or stopped) spawned agent will run to the one its template names now,\n" +
			"keeping its name, home, workspace and conversation: the agent is moved at its next resume, as the\n" +
			"manager is moved at its next start. Use it after a template's image changes (a new Lever release, a\n" +
			"toolchain update) for each long-lived agent: `lever worker suspend NAME`, then this, then\n" +
			"`lever worker resume NAME`. Refused for a running agent (`not-suspended`) and when\n" +
			"the image is not loaded in the VM (`image-not-loaded`: run `lever up`).",
		RunE: func(cmd *cobra.Command, args []string) error {
			res := agentResult{Name: args[0]}
			var resp broker.UpdateResponse
			if _, err := agentRun(cmd, "update", broker.PathOperatorAgentUpdate, broker.UpdateRequest{Name: args[0]}, &resp, &res, asJSON); err != nil {
				return err
			}
			res.OK = true
			if asJSON {
				printJSONLine(cmd, res)
				return nil
			}
			if resp.Changed {
				cmd.Printf("%s is on %s (%s); it runs there from its next resume.\n", safeToken(resp.Name), safeToken(resp.Image), safeToken(resp.ImageID))
			} else {
				cmd.Printf("%s was already on %s (%s).\n", safeToken(resp.Name), safeToken(resp.Image), safeToken(resp.ImageID))
			}
			return nil
		},
	}
	c.Flags().BoolVar(&asJSON, "json", false, "print one JSON object on stdout: name, ok, reason, error, exit")
	return c
}

func newAgentTailCmd() *cobra.Command {
	var lines int
	c := &cobra.Command{
		Use:   "tail NAME",
		Args:  cobra.ExactArgs(1),
		Short: "Print the last rows of an agent's screen",
		Long: "Print the last rows (default 40, at most 200) of the screen of agent NAME, as plain text: a read-only\n" +
			"view for a running agent. The text is the agent's own, so it is cleaned (no escape or control\n" +
			"characters) and bounded (32 KiB) before it is shown.",
		RunE: func(cmd *cobra.Command, args []string) error {
			app, st, err := loadAppAndState(nil)
			if err != nil {
				return cli.WithExitCode(fmt.Errorf("agent tail: %w", err), 1)
			}
			sock, err := operatorSocket(app, st)
			if err != nil {
				return cli.WithExitCode(fmt.Errorf("agent tail: %w", err), exitOperatorSocketMissing)
			}
			var resp broker.TailResponse
			if err := operatorPost(cmd.Context(), sock, broker.PathOperatorAgentTail, broker.TailRequest{Name: args[0], Lines: lines}, &resp); err != nil {
				var ref *operatorRefusal
				if errors.As(err, &ref) {
					return cli.WithExitCode(fmt.Errorf("agent tail: %w", err), agentExit(ref.Reason))
				}
				return cli.WithExitCode(fmt.Errorf("agent tail %s: %w", args[0], err), 1)
			}
			if resp.Text != "" {
				fmt.Fprintln(cmd.OutOrStdout(), resp.Text)
			}
			return nil
		},
	}
	c.Flags().IntVar(&lines, "lines", 0, "how many rows (default 40, at most 200)")
	return c
}
