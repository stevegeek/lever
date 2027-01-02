package host

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/cli"
	"github.com/stevegeek/lever/v2/internal/cmdrun"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/convbackup"
	"github.com/stevegeek/lever/v2/internal/hostledger"
	"github.com/stevegeek/lever/v2/internal/usageledger"
	"github.com/stevegeek/lever/v2/internal/wire"
)

// `lever agent remote-verb` is the forced command of an ssh key in the host
// user's authorized_keys, for a caller on another machine (a scheduler)
// that spawns and destroys agents:
//
//	restrict,command="lever agent remote-verb --config /srv/lever/lever.yaml --templates session --as scheduler" ssh-ed25519 AAAA... scheduler
//
// sshd runs it whatever the caller asked for, and puts what the caller
// asked for in SSH_ORIGINAL_COMMAND. That text is parsed here against a
// fixed grammar; it never reaches a shell, a flag parser or a path. The
// caller may spawn from the --templates listed only, and may see, suspend,
// resume and destroy only the agents it spawned. It is recorded as their
// creator, "ssh:<--as>", and the broker rate-limits its spawns as it does
// the manager's.

// remoteCommandEnv is where sshd puts the caller's command.
const remoteCommandEnv = "SSH_ORIGINAL_COMMAND"

// maxRemoteCommand bounds the caller's command line, in bytes.
const maxRemoteCommand = 1024

// remoteBriefTimeout bounds the wait for a spawn's brief on stdin: a caller
// that never closes it is refused, not waited on.
var remoteBriefTimeout = 60 * time.Second

// remoteDeadline bounds one run: a stalled broker never holds a
// caller's process for good (sshd keeps no time limit, and with restrict a
// caller that hangs up does not stop it).
var remoteDeadline = 10 * time.Minute

// remoteFetchMax bounds a fetch's tar: the broker's results limit (64 MiB),
// a command run's output (about 2 MiB) and, for each of up to 10,000
// entries, a header, its padding and a PAX record for a long name (about
// 5.5 KiB at worst).
const remoteFetchMax = 128 << 20

// remoteSlots bounds the runs of one key at once: each holds a slot, a
// flock on <state>/remote-verb/<as>.<n>.lock.
const remoteSlots = 4

// remoteNameRE is a template or agent name (config's nameRE).
var remoteNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// remoteGrantRE is one --obtain entry: a tool name, a dot, an operation.
var remoteGrantRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}\.[A-Za-z0-9_*:/-]{1,64}$`)

// remoteSinceRE is usage's --since: a duration, a UTC day or today.
var remoteSinceRE = regexp.MustCompile(`^([0-9]{1,4}[dh]|[0-9]{4}-[0-9]{2}-[0-9]{2}|today)$`)

// remoteGrammar is the whole grammar, for refusals.
const remoteGrammar = "spawn TEMPLATE [--memory SIZE] [--budget TOKENS] [--obtain TOOL.OP[,TOOL.OP...]] [--input NAME] [LABEL...] (brief on stdin) | destroy NAME [--stop] | suspend NAME | resume NAME | list [--json] | " +
	"archives [--json] | restore NAME [--memory SIZE] [LABEL...] | archive-delete NAME | fetch NAME (a tar of its results/ on stdout) | tail NAME [--lines N] (its last screen rows as text) | update NAME (a suspended agent onto its template's current image) | attach NAME [--detach-others] (a terminal into it: ssh -t; only a key allowed to) | health (the broker's view: is the manager up, how many agents run) | usage [--since WHEN]"

// remoteRefusal is what the caller is told for a broker refusal: a fixed
// text per reason, since the broker's own text is written for the operator
// and can name other agents, host paths and commands.
func remoteRefusal(reason string) string {
	switch reason {
	case broker.ReasonNoTemplate:
		return "no template that this key may spawn from"
	case broker.ReasonNotSpawned, broker.ReasonNotYours, broker.ReasonNotAWorker:
		return "no agent of yours by that name"
	case broker.ReasonTemplateFull:
		return "the template has as many agents as it may: destroy one first"
	case broker.ReasonMemoryBusy:
		return "busy: the memory budget has too little free for that size; suspend one of your agents or pick a smaller size"
	case broker.ReasonBadBudget:
		return "the template has no such token budget: list --json shows its max_budget"
	case broker.ReasonNotSuspended:
		return "the agent is running: suspend it first"
	case broker.ReasonImageNotLoaded:
		return "the template's image is not loaded yet: the operator must run lever start"
	case broker.ReasonImageOutdated:
		return "the agent's image was built for another version of lever: the operator must load a new one"
	case broker.ReasonJailRules:
		return "the jail VM restarted and its network rules are not back: the operator must run lever start"
	case broker.ReasonBadMemory:
		return "the template has no such memory size: list --json shows its memory_sizes"
	case broker.ReasonTemplateBusy, broker.ReasonWorkerCap, broker.ReasonBusy:
		return "busy: too many agents are running, or another verb is acting on this one; try again later"
	case broker.ReasonRateLimited:
		return "rate limited: at most 4 spawns a minute and 200 a day; try again later"
	case broker.ReasonBadLabel:
		return "the label is not allowed: at most 60 printable characters"
	case broker.ReasonRunning:
		return "the agent is running: destroy it with --stop"
	case broker.ReasonTaskTooLong:
		return "the brief is past 96 KiB: put standing instructions in the template's instructions_file"
	case broker.ReasonBadTask:
		return "the brief starts like a command-line flag: start it with a word"
	case broker.ReasonNoResults:
		return "the agent left no results/ directory"
	case broker.ReasonResultsTooLarge:
		return "the results are past the fetch limits (64 MiB, 10,000 entries, 16 levels)"
	case broker.ReasonBadObtain:
		return "an --obtain entry is not one of the template's grants"
	case broker.ReasonBadInput:
		return "the --input is missing, unsafe or too large, or the template takes none; nothing was spawned"
	case broker.ReasonPastDeadline:
		return "the agent is past its template's max_runtime: destroy it"
	case broker.ReasonCommandRun:
		return "that is a command run: it takes no brief (send nothing on stdin) and no --obtain, and is never suspended, resumed or restored; list, fetch and destroy it"
	case broker.ReasonNoArchive:
		return "that agent left nothing to restore"
	case broker.ReasonArchiveRefused:
		return "the archive cannot be restored (unreadable, unsafe, past the limits, or too large for the free space)"
	case broker.ReasonNotRunning:
		return "the agent is not running: resume it first"
	case broker.ReasonBadRequest:
		return "bad request"
	case reasonNoOperatorSocket, "":
		return "lever did not answer; try again later"
	}
	return "refused (" + cmp.Or(safeToken(reason), "unknown") + "); the operator can see why in the broker's audit log"
}

// remoteVerb is one parsed caller command.
type remoteVerb struct {
	verb     string   // spawn, destroy, suspend, resume, list, archives, restore, archive-delete
	template string   // spawn
	label    string   // spawn, restore
	memory   string   // spawn, restore; "" for the default
	obtain   []string // spawn; nil for the template's whole obtain
	input    string   // spawn; "" for none
	name     string   // destroy, suspend, resume, restore, archive-delete
	stop     bool     // destroy
	since    string   // usage; "" for the last 7 days
	lines    int      // tail; 0 for the default
	budget   int64    // spawn; 0 for the template's maximum
	detach   bool     // attach: first detach the other terminals
}

// parseRemoteVerb parses the caller's command line. Words are separated by
// ASCII spaces; any other whitespace or control or formatting character
// refuses the line, so nothing the caller sends can split, hide or
// re-order a word.
func parseRemoteVerb(line string) (remoteVerb, error) {
	if len(line) > maxRemoteCommand {
		return remoteVerb{}, fmt.Errorf("the command is longer than %d bytes", maxRemoteCommand)
	}
	if !utf8.ValidString(line) {
		return remoteVerb{}, errors.New("the command is not valid UTF-8")
	}
	for _, r := range line {
		if r != ' ' && (!unicode.IsPrint(r) || unicode.Is(unicode.Cf, r)) {
			return remoteVerb{}, errors.New("the command has a control, formatting or non-space whitespace character")
		}
	}
	w := strings.Fields(line)
	if len(w) == 0 {
		return remoteVerb{}, errors.New("no command")
	}
	name := func(kind, s string) error {
		if !remoteNameRE.MatchString(s) {
			return fmt.Errorf("%s %q is not a name", kind, s)
		}
		return nil
	}
	v := remoteVerb{verb: w[0]}
	// sizeAndLabel reads spawn's and restore's [--memory SIZE] [LABEL...].
	sizeAndLabel := func(rest []string) error {
		if len(rest) > 0 && rest[0] == "--memory" {
			if len(rest) < 2 {
				return errors.New("--memory needs a size, such as 8GiB")
			}
			if _, ok := broker.ParseMemorySize(rest[1]); !ok {
				return fmt.Errorf("memory size %q is not a number and MiB or GiB, such as 8GiB", rest[1])
			}
			v.memory, rest = rest[1], rest[2:]
		} else if len(rest) > 0 && strings.HasPrefix(rest[0], "--memory") {
			// "--memory=8GiB" would otherwise become a label and the spawn
			// silently get the default size.
			return errors.New("write --memory SIZE, with a space, right after the name")
		}
		v.label = strings.Join(rest, " ")
		if utf8.RuneCountInString(v.label) > broker.MaxAgentLabel {
			return fmt.Errorf("the label is longer than %d characters", broker.MaxAgentLabel)
		}
		return nil
	}
	switch {
	case v.verb == "spawn" && len(w) >= 2:
		if err := name("template", w[1]); err != nil {
			return remoteVerb{}, err
		}
		rest := w[2:]
		// --obtain comes after --memory, if any, and before the label.
		at := 0
		if len(rest) >= 2 && rest[0] == "--memory" {
			at = 2
		}
		// --budget comes after --memory, before --obtain.
		if len(rest) > at && rest[at] == "--budget" {
			if len(rest) < at+2 {
				return remoteVerb{}, errors.New("--budget needs a number of tokens, such as 2000000")
			}
			n, err := strconv.ParseInt(rest[at+1], 10, 64)
			if err != nil || n < config.MinBudgetTokens || n > config.MaxBudgetTokens || rest[at+1] != strconv.FormatInt(n, 10) {
				return remoteVerb{}, fmt.Errorf("--budget %q is not a number of tokens from %d to %d", rest[at+1], config.MinBudgetTokens, config.MaxBudgetTokens)
			}
			v.budget = n
			rest = append(append([]string{}, rest[:at]...), rest[at+2:]...)
		} else if len(rest) > at && strings.HasPrefix(rest[at], "--budget") {
			return remoteVerb{}, errors.New("write --budget N, with a space, after the template and any --memory SIZE")
		}
		if len(rest) > at && rest[at] == "--obtain" {
			if len(rest) < at+2 {
				return remoteVerb{}, errors.New("--obtain needs a list, such as github.read,web.search, or none for no grant")
			}
			for _, g := range strings.Split(rest[at+1], ",") {
				if g == broker.ObtainNone && rest[at+1] == broker.ObtainNone {
					v.obtain = append(v.obtain, g)
					continue
				}
				if !remoteGrantRE.MatchString(g) {
					return remoteVerb{}, fmt.Errorf("--obtain entry %q is not TOOL.OP", g)
				}
				v.obtain = append(v.obtain, g)
			}
			rest = append(append([]string{}, rest[:at]...), rest[at+2:]...)
		} else if len(rest) > at && strings.HasPrefix(rest[at], "--obtain") {
			return remoteVerb{}, errors.New("write --obtain LIST, with a space, after the template and any --memory SIZE")
		}
		// --input comes last before the label. A spawn must never lose one it
		// was given, so a word that looks like it anywhere else is refused,
		// and so is a flag after it that would end in the label.
		if at = 0; len(rest) >= 2 && rest[0] == "--memory" {
			at = 2
		}
		flags := []string{"--input"}
		if len(rest) > at && rest[at] == "--input" {
			if len(rest) < at+2 || !broker.ValidInputName(rest[at+1]) {
				return remoteVerb{}, errors.New("--input needs the name of a directory under the template's input_root")
			}
			v.input = rest[at+1]
			rest = append(append([]string{}, rest[:at]...), rest[at+2:]...)
			flags = append(flags, "--memory", "--budget", "--obtain")
		}
		for _, word := range rest[min(at, len(rest)):] {
			for _, f := range flags {
				if strings.HasPrefix(word, f) {
					return remoteVerb{}, fmt.Errorf("%s is out of place: write spawn TEMPLATE [--memory SIZE] [--budget N] [--obtain LIST] [--input NAME] [LABEL...]", f)
				}
			}
		}
		if err := sizeAndLabel(rest); err != nil {
			return remoteVerb{}, err
		}
		v.template = w[1]
	case v.verb == "restore" && len(w) >= 2:
		if err := name("agent", w[1]); err != nil {
			return remoteVerb{}, err
		}
		if err := sizeAndLabel(w[2:]); err != nil {
			return remoteVerb{}, err
		}
		v.name = w[1]
	case v.verb == "usage" && (len(w) == 1 || len(w) == 3 && w[1] == "--since"):
		if len(w) == 3 {
			if !remoteSinceRE.MatchString(w[2]) {
				return remoteVerb{}, fmt.Errorf("--since %q is not a duration (7d, 24h), a date (2026-12-01) or today", w[2])
			}
			v.since = w[2]
		}
	case v.verb == "health" && len(w) == 1:
	case v.verb == "attach" && (len(w) == 2 || len(w) == 3 && w[2] == "--detach-others"):
		if err := name("agent", w[1]); err != nil {
			return remoteVerb{}, err
		}
		v.name, v.detach = w[1], len(w) == 3
	case v.verb == "update" && len(w) == 2:
		if err := name("agent", w[1]); err != nil {
			return remoteVerb{}, err
		}
		v.name = w[1]
	case v.verb == "tail" && (len(w) == 2 || len(w) == 4 && w[2] == "--lines"):
		if err := name("agent", w[1]); err != nil {
			return remoteVerb{}, err
		}
		v.name = w[1]
		if len(w) == 4 {
			n, err := strconv.Atoi(w[3])
			if err != nil || n < 1 || n > broker.TailMaxLines || w[3] != strconv.Itoa(n) {
				return remoteVerb{}, fmt.Errorf("--lines %q is not a number from 1 to %d", w[3], broker.TailMaxLines)
			}
			v.lines = n
		}
	case v.verb == "fetch" && len(w) == 2:
		if err := name("agent", w[1]); err != nil {
			return remoteVerb{}, err
		}
		v.name = w[1]
	case v.verb == "archive-delete" && len(w) == 2:
		if err := name("agent", w[1]); err != nil {
			return remoteVerb{}, err
		}
		v.name = w[1]
	case v.verb == "archives" && (len(w) == 1 || len(w) == 2 && w[1] == "--json"):
	case v.verb == "destroy" && (len(w) == 2 || len(w) == 3 && w[2] == "--stop"):
		v.stop = len(w) == 3
		fallthrough
	case (v.verb == "suspend" || v.verb == "resume") && len(w) == 2:
		if err := name("agent", w[1]); err != nil {
			return remoteVerb{}, err
		}
		v.name = w[1]
	case v.verb == "list" && (len(w) == 1 || len(w) == 2 && w[1] == "--json"):
	default:
		return remoteVerb{}, errors.New("not a command this key may run")
	}
	return v, nil
}

// readBrief reads a spawn's brief from r: at most broker.MaxTaskFileBytes,
// within remoteBriefTimeout.
func readBrief(r io.Reader) (string, error) {
	type result struct {
		b   []byte
		err error
	}
	done := make(chan result, 1)
	go func() {
		b, err := io.ReadAll(io.LimitReader(r, broker.MaxTaskFileBytes+1))
		done <- result{b, err}
	}()
	select {
	case res := <-done:
		if res.err != nil {
			return "", fmt.Errorf("reading the brief: %w", res.err)
		}
		if len(res.b) > broker.MaxTaskFileBytes {
			return "", fmt.Errorf("the brief is longer than %d bytes", broker.MaxTaskFileBytes)
		}
		if !utf8.Valid(res.b) {
			return "", errors.New("the brief is not valid UTF-8")
		}
		return strings.TrimSpace(string(res.b)), nil
	case <-time.After(remoteBriefTimeout):
		return "", fmt.Errorf("no brief within %s: send it on stdin and close stdin (or redirect from /dev/null for none)", remoteBriefTimeout)
	}
}

// remoteList is `list`: the caller's templates, and its own agents.
type remoteList struct {
	OK        bool             `json:"ok"`
	Templates []remoteTemplate `json:"templates"`
	Agents    []remoteAgent    `json:"agents"`
	// Memory is the instance's memory budget for running agents and its
	// use by every agent, the caller's or not: what a spawn or resume is
	// checked against. Absent with no budget.
	Memory *wire.MemoryTotals `json:"memory,omitempty"`
}

// remoteTemplate's counts are of every agent of the template, the caller's
// or not: they are what a spawn is checked against.
type remoteTemplate struct {
	Name string `json:"name"`
	// Kind is "command" for a template of command runs, absent for agents.
	Kind         string `json:"kind,omitempty"`
	MaxInstances int    `json:"max_instances"`
	MaxRunning   int    `json:"max_running"`
	Instances    int    `json:"instances"`
	Running      int    `json:"running"`
	// MemorySizes are the sizes spawn --memory may name, smallest first;
	// MemoryDefault is used without --memory.
	MemorySizes   []string `json:"memory_sizes,omitempty"`
	MemoryDefault string   `json:"memory_default,omitempty"`
	// MaxBudget is the most tokens spawn --budget may name; absent when
	// the template has no budget.
	MaxBudget int64 `json:"max_budget,omitempty"`
	// Egress is "closed" when its agents reach nothing but the broker, else
	// "open".
	Egress string `json:"egress,omitempty"`
	// TakesInput: a spawn from it may name an --input.
	TakesInput bool `json:"takes_input,omitempty"`
}

// remoteUsage is `usage`: the caller's own agents' token use, by agent.
type remoteUsage struct {
	OK     bool               `json:"ok"`
	Since  time.Time          `json:"since"`
	Until  time.Time          `json:"until"`
	Total  usageledger.Totals `json:"total"`
	Agents []usageledger.Row  `json:"agents"`
}

// remoteArchives is `archives`: the caller's own destroyed agents that left
// an archive, of the templates it may still use.
type remoteArchives struct {
	OK       bool            `json:"ok"`
	Archives []remoteArchive `json:"archives"`
}

type remoteArchive struct {
	Name            string    `json:"name"`
	Template        string    `json:"template"`
	Label           string    `json:"label,omitempty"`
	DestroyedAt     time.Time `json:"destroyed_at,omitzero"`
	WorkspaceBytes  int64     `json:"workspace_bytes"`
	TranscriptBytes int64     `json:"transcript_bytes"`
	Restorable      bool      `json:"restorable"`
}

type remoteAgent struct {
	Name      string    `json:"name"`
	Template  string    `json:"template"`
	Label     string    `json:"label,omitempty"`
	State     string    `json:"state"`
	Phase     string    `json:"phase,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	// Memory is its memory limit ("8GiB"), and MemoryBytes the same in
	// bytes.
	Memory      string `json:"memory,omitempty"`
	MemoryBytes int64  `json:"memory_bytes,omitempty"`
	// Budget is the tokens its calls may use and BudgetUsed what they have
	// used, the broker's own count; absent without a budget.
	Budget     int64 `json:"budget,omitempty"`
	BudgetUsed int64 `json:"budget_used,omitempty"`
	// Egress is the agent's own posture, "closed", "open" or "unproven" (to be
	// closed, but not proven to be in the container it runs in); absent when its
	// record was not read.
	Egress string `json:"egress,omitempty"`
	// Input is the --input it was spawned with.
	Input string `json:"input,omitempty"`
	// QueuedMessages counts the messages the broker holds for it until it
	// runs again.
	QueuedMessages int `json:"queued_messages"`
	// WaitingSince is when the broker last saw it begin waiting at its
	// prompt, while it still waits (the agent reports its activity, so this
	// is a hint, not proof of completion).
	WaitingSince *time.Time `json:"waiting_since,omitempty"`
	// Deadline is its spawn time plus its template's max_runtime, and
	// OnDeadline what the broker does past it ("stop" or "destroy"); both
	// the broker's own record. Absent without max_runtime.
	Deadline   time.Time `json:"deadline,omitzero"`
	OnDeadline string    `json:"on_deadline,omitempty"`
	// Report: its workspace holds results/report.json (the agent's claim
	// that it is done; fetch reads it).
	Report bool `json:"report,omitempty"`
	// Kind is "command" for a command run, absent for an agent; Run is how
	// the run ended, once it has (its phase is then "finished").
	Kind string         `json:"kind,omitempty"`
	Run  *cmdrun.Result `json:"run,omitempty"`
}

func newAgentRemoteVerbCmd(bf BackendFactory) *cobra.Command {
	var templates []string
	var as, configPath string
	var allowAttach bool
	c := &cobra.Command{
		Use:   "remote-verb",
		Args:  cobra.NoArgs,
		Short: "The forced command of an ssh key that may spawn and destroy agents",
		Long: "The command an authorized_keys entry forces, for a caller on another machine:\n\n" +
			"  restrict,command=\"lever agent remote-verb --config /path/lever.yaml --templates session --as scheduler\" ssh-ed25519 AAAA... scheduler\n\n" +
			"It reads the caller's command from " + remoteCommandEnv + ", which must be one of:\n  " + remoteGrammar + "\n" +
			"and prints one JSON line. The caller may spawn from the --templates listed only, and may list, suspend,\n" +
			"resume and destroy only the agents it spawned, which are recorded as created by ssh:<--as>; and list,\n" +
			"restore and delete only the archives those agents left. A restore is a spawn: the same caps and limits.\n" +
			"A destroy always backs up the conversation. See Spawning over ssh in the operations guide.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runRemoteVerb(cmd, bf, templates, as, configPath, allowAttach)
		},
	}
	c.Flags().StringSliceVar(&templates, "templates", nil, "the templates the caller may spawn from (required)")
	c.Flags().StringVar(&as, "as", "", "the caller's name, recorded as ssh:<name> (required)")
	c.Flags().StringVar(&configPath, "config", "", "the instance's lever.yaml (default: the one in the current directory)")
	c.Flags().BoolVar(&allowAttach, "allow-attach", false, "let this key attach a terminal to the agents it spawned (the entry also needs the pty option)")
	return c
}

func runRemoteVerb(cmd *cobra.Command, bf BackendFactory, templates []string, as, configPath string, allowAttach bool) error {
	res := agentResult{}
	fail := func(err error, reason string, code int) error {
		res.OK, res.Reason, res.Error, res.Exit = false, reason, err.Error(), code
		printJSONLine(cmd, res)
		return cli.WithExitCode(fmt.Errorf("agent remote-verb: %w", err), code)
	}
	by := "ssh:" + as
	if !broker.ValidRemoteCaller(by) {
		return fail(errors.New("--as must be a name of at most 32 lowercase letters, digits and dashes (the authorized_keys entry is wrong)"), "", 1)
	}
	if len(templates) == 0 {
		return fail(errors.New("--templates is required (the authorized_keys entry is wrong)"), "", 1)
	}
	for _, t := range templates {
		if !remoteNameRE.MatchString(t) {
			return fail(fmt.Errorf("--templates: %q is not a name (the authorized_keys entry is wrong)", t), "", 1)
		}
	}
	line, ok := os.LookupEnv(remoteCommandEnv)
	if !ok {
		return fail(errors.New(remoteCommandEnv+" is not set: this runs as an ssh forced command, not by hand"), broker.ReasonBadRequest, exitWorkerRefused)
	}
	v, err := parseRemoteVerb(line)
	if err != nil {
		return fail(fmt.Errorf("%v; the commands are: %s", err, remoteGrammar), broker.ReasonBadRequest, exitWorkerRefused)
	}
	var args []string
	if configPath != "" {
		args = []string{configPath}
	}
	// Host paths stay on the host: the caller is told only that lever is
	// not available, and the operator runs the command by hand to see why.
	app, st, err := loadAppAndState(args)
	if err != nil {
		return fail(errors.New("lever is not available on this host (its config does not load)"), "", 1)
	}
	sock, err := operatorSocket(app, st)
	if err != nil {
		return fail(errors.New("lever is not running on this host"), reasonNoOperatorSocket, exitOperatorSocketMissing)
	}
	release, err := takeRemoteSlot(st.Dir, as)
	if err != nil {
		return fail(err, broker.ReasonBusy, exitWorkerBusy)
	}
	defer release()
	ctx, cancel := context.WithTimeout(cmd.Context(), remoteDeadline)
	defer cancel()
	brokerFail := func(err error, path string) error {
		if ref, ok := operatorFailure(err); ok {
			res.Phase = safeToken(ref.Phase)
			reason := safeToken(ref.Reason)
			return fail(errors.New(remoteRefusal(reason)), reason, agentExit(reason))
		}
		return fail(errors.New("lever did not answer; try again later"), "", 1)
	}
	post := func(path string, body, out any) error {
		if err := operatorPost(ctx, sock, path, body, out); err != nil {
			return brokerFail(err, path)
		}
		return nil
	}
	// registry is the broker's list; with live, phases are read from the
	// agent records.
	registry := func(live bool) (broker.AgentListResponse, error) {
		path := broker.PathOperatorAgentList
		if !live {
			path += "?registry=1"
		}
		var resp broker.AgentListResponse
		if err := operatorGet(ctx, sock, path, &resp); err != nil {
			return resp, brokerFail(err, broker.PathOperatorAgentList)
		}
		return resp, nil
	}
	// own finds v.name among the caller's live agents: one it spawned, from a
	// template it may still use. Anything else is refused alike, so the
	// caller learns nothing of other agents.
	own := func() error {
		res.Name = v.name
		list, err := registry(false)
		if err != nil {
			return err
		}
		for _, a := range list.Agents {
			if a.Name == v.name && a.CreatedBy == by && a.State != broker.AgentDestroyed && slices.Contains(templates, a.Template) {
				return nil
			}
		}
		return fail(errors.New(remoteRefusal(broker.ReasonNotSpawned)), broker.ReasonNotSpawned, exitWorkerRefused)
	}
	// archives are the caller's own destroyed agents' archives, of the
	// templates it may still use.
	archives := func() ([]broker.ArchiveEntry, error) {
		var resp broker.ArchiveListResponse
		if err := operatorGet(ctx, sock, broker.PathOperatorAgentArchives, &resp); err != nil {
			return nil, brokerFail(err, broker.PathOperatorAgentArchives)
		}
		var out []broker.ArchiveEntry
		for _, a := range resp.Archives {
			if a.CreatedBy == by && slices.Contains(templates, a.Template) {
				out = append(out, a)
			}
		}
		return out, nil
	}
	// ownArchive finds v.name among them; anything else is refused alike.
	ownArchive := func() error {
		res.Name = v.name
		list, err := archives()
		if err != nil {
			return err
		}
		for _, a := range list {
			if a.Name == v.name {
				return nil
			}
		}
		return fail(errors.New(remoteRefusal(broker.ReasonNotSpawned)), broker.ReasonNotSpawned, exitWorkerRefused)
	}

	switch v.verb {
	case "spawn":
		res.Template, res.Label = v.template, v.label
		if !slices.Contains(templates, v.template) {
			return fail(errors.New(remoteRefusal(broker.ReasonNoTemplate)), broker.ReasonNoTemplate, exitWorkerRefused)
		}
		brief, err := readBrief(cmd.InOrStdin())
		if err != nil {
			return fail(err, broker.ReasonBadRequest, exitWorkerRefused)
		}
		var resp broker.SpawnResponse
		if err := post(broker.PathOperatorAgentSpawn, broker.SpawnRequest{Template: v.template, Task: brief, Label: v.label, Memory: v.memory, Budget: v.budget, Obtain: v.obtain, Input: v.input, By: by}, &resp); err != nil {
			return err
		}
		res.OK, res.Name, res.Phase = true, safeToken(resp.Name), safeToken(resp.Phase)
		if _, ok := broker.ParseMemorySize(resp.Memory); ok {
			res.Memory = resp.Memory
		}
		res.Input, res.Egress = v.input, knownEgress(resp.Egress)
	case "destroy":
		if err := own(); err != nil {
			return err
		}
		var resp broker.DestroyResponse
		if err := post(broker.PathOperatorAgentDestroy, broker.DestroyRequest{Name: v.name, Stop: v.stop, By: by}, &resp); err != nil {
			return err
		}
		res.OK, res.Was = true, cmp.Or(safeToken(resp.Was), "unknown")
		if convbackup.ValidID(resp.Transcript) {
			res.Transcript = resp.Transcript
		}
		// The workspace line and warnings name host paths: the caller is
		// told that something needs the operator, not what.
		if len(resp.Warnings) > 0 {
			res.Warnings = []string{"destroyed, with warnings the operator can see in the broker's audit log"}
		}
	case "suspend", "resume":
		if err := own(); err != nil {
			return err
		}
		// The broker checks again that the agent is the caller's, and
		// audits the verb as the caller's.
		path := broker.PathOperatorAgentSuspend
		if v.verb == "resume" {
			path = broker.PathOperatorAgentResume
		}
		var resp wire.WorkerResponse
		if err := post(path, broker.AgentVerbRequest{Name: v.name, By: by}, &resp); err != nil {
			return err
		}
		res.OK, res.Phase = true, safeToken(resp.Phase)
	case "archives":
		list, err := archives()
		if err != nil {
			return err
		}
		out := remoteArchives{OK: true, Archives: []remoteArchive{}}
		for _, a := range list {
			out.Archives = append(out.Archives, remoteArchive{Name: a.Name, Template: a.Template, Label: a.Label, DestroyedAt: a.DestroyedAt,
				WorkspaceBytes: a.WorkspaceBytes, TranscriptBytes: a.TranscriptBytes, Restorable: a.Restorable})
		}
		printJSONLine(cmd, out)
		return nil
	case "restore":
		if err := ownArchive(); err != nil {
			return err
		}
		res.RestoredFrom = v.name
		// The broker checks again that the archive is the caller's, and
		// restores it into its own template.
		var resp broker.SpawnResponse
		if err := post(broker.PathOperatorAgentRestore, broker.RestoreRequest{Archive: v.name, Label: v.label, Memory: v.memory, By: by}, &resp); err != nil {
			return err
		}
		res.OK, res.Name, res.Phase, res.Template = true, safeToken(resp.Name), safeToken(resp.Phase), safeToken(resp.Template)
		if _, ok := broker.ParseMemorySize(resp.Memory); ok {
			res.Memory = resp.Memory
		}
	case "archive-delete":
		if err := ownArchive(); err != nil {
			return err
		}
		var resp broker.ArchiveDeleteResponse
		if err := post(broker.PathOperatorAgentArchiveDelete, broker.ArchiveDeleteRequest{Name: v.name, By: by}, &resp); err != nil {
			return err
		}
		res.OK, res.Freed = true, resp.Freed
	case "usage":
		// The tokens the caller's own agents used, live or destroyed, by
		// agent, from the broker's usage ledger (calls through /llm).
		if inside, _, _ := stateInTree(app, st); inside {
			return fail(errors.New("lever records no token usage on this instance"), "", 1)
		}
		var all broker.AgentListResponse
		if err := operatorGet(ctx, sock, broker.PathOperatorAgentList+"?all=1&registry=1", &all); err != nil {
			return brokerFail(err, broker.PathOperatorAgentList)
		}
		mine := map[string]bool{}
		for _, a := range all.Agents {
			if a.CreatedBy == by && slices.Contains(templates, a.Template) {
				mine[a.Name] = true
			}
		}
		now := time.Now()
		lo, err := parseUsageTime(cmp.Or(v.since, "7d"), now, false)
		if err != nil {
			return fail(fmt.Errorf("--since: %w", err), broker.ReasonBadRequest, exitWorkerRefused)
		}
		s, err := usageledger.Summarize(st.UsageLedger(), lo, now, []string{"agent"})
		if err != nil {
			return fail(errors.New("the usage ledger could not be read"), "", 1)
		}
		out := remoteUsage{OK: true, Since: s.Since, Until: s.Until, Agents: []usageledger.Row{}}
		for _, r := range s.Rows {
			if !mine[r.Agent] {
				continue
			}
			out.Agents = append(out.Agents, r)
			t := &out.Total
			t.Calls += r.Calls
			t.ErrorCalls += r.ErrorCalls
			t.Incomplete += r.Incomplete
			t.Input += r.Input
			t.Output += r.Output
			t.CacheRead += r.CacheRead
			t.CacheWrite += r.CacheWrite
			t.CacheWrite1h += r.CacheWrite1h
			t.WebSearches += r.WebSearches
		}
		printJSONLine(cmd, out)
		return nil
	case "fetch":
		// Live or destroyed, an agent the caller spawned from a template it
		// may still use; the broker checks the spawner again.
		res.Name = v.name
		var all broker.AgentListResponse
		if err := operatorGet(ctx, sock, broker.PathOperatorAgentList+"?all=1&registry=1", &all); err != nil {
			return brokerFail(err, broker.PathOperatorAgentList)
		}
		mine := false
		for _, a := range all.Agents {
			mine = mine || a.Name == v.name && a.CreatedBy == by && slices.Contains(templates, a.Template)
		}
		if !mine {
			return fail(errors.New(remoteRefusal(broker.ReasonNotSpawned)), broker.ReasonNotSpawned, exitWorkerRefused)
		}
		// The answer is the tar itself; a refusal before it is one JSON
		// line as for every verb. A stream cut short exits non-zero after
		// the bytes already sent.
		if _, err := operatorPostStream(ctx, sock, broker.PathOperatorAgentFetch, broker.FetchRequest{Name: v.name, By: by}, cmd.OutOrStdout(), remoteFetchMax); err != nil {
			var ref *operatorRefusal
			if errors.As(err, &ref) {
				return brokerFail(err, broker.PathOperatorAgentFetch)
			}
			return cli.WithExitCode(fmt.Errorf("agent remote-verb: fetch %s: the stream was cut short", v.name), 1)
		}
		return nil
	case "tail":
		if err := own(); err != nil {
			return err
		}
		// The broker checks again that the agent is the caller's, and
		// answers the rows cleaned and bounded: plain text on stdout, a
		// refusal as one JSON line as for every verb.
		var resp broker.TailResponse
		if err := post(broker.PathOperatorAgentTail, broker.TailRequest{Name: v.name, Lines: v.lines, By: by}, &resp); err != nil {
			return err
		}
		if resp.Text != "" {
			fmt.Fprintln(cmd.OutOrStdout(), resp.Text)
		}
		return nil
	case "attach":
		// A terminal into an agent the key spawned: the tmux `lever attach`
		// joins, on the ssh terminal. It needs the key's --allow-attach and a
		// pty, and a running agent: attach never resumes. The broker audits
		// its opening and its end.
		if !allowAttach {
			return fail(errors.New("this key may not attach terminals (its authorized_keys entry has no --allow-attach)"), reasonAttachNotAllowed, exitWorkerRefused)
		}
		if !isTerminal(os.Stdin) || !isTerminal(os.Stdout) {
			return fail(errors.New("attach needs a terminal: run it as ssh -t HOST attach NAME (and the key's entry needs the pty option)"), broker.ReasonBadRequest, exitWorkerRefused)
		}
		if err := own(); err != nil {
			return err
		}
		b, err := bf(app.Backend, machineName(app.Name))
		if err != nil {
			return fail(errors.New("lever cannot reach its machine"), "", 1)
		}
		if err := b.ResolveRunUser(ctx); err != nil {
			return fail(errors.New("lever's machine is not up"), broker.ReasonNotRunning, exitWorkerNotStopped)
		}
		if err := post(broker.PathOperatorAgentAttach, broker.AttachRequest{Name: v.name, By: by, Event: broker.AttachOpen, DetachOthers: v.detach}, &struct{}{}); err != nil {
			return err
		}
		closeAttach := func() {
			cctx, ccancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer ccancel()
			_ = operatorPost(cctx, sock, broker.PathOperatorAgentAttach, broker.AttachRequest{Name: v.name, By: by, Event: broker.AttachClose}, &struct{}{})
		}
		defer closeAttach()
		unlock, err := lockLifecycle(ctx, app, st, "lever attach (ssh)", attachLockWait, lockNotice(cmd))
		if err != nil {
			return fail(errors.New("another lever command holds the instance: try again shortly"), broker.ReasonBusy, exitWorkerBusy)
		}
		argv, err := prepareAttach(ctx, cmd.ErrOrStderr(), b, v.name, v.detach, attachResolver(b, app, st))
		unlock()
		if err != nil {
			return fail(errors.New("the agent has no running container: resume it first"), broker.ReasonNotRunning, exitWorkerNotStopped)
		}
		// The ssh terminal now belongs to the attach, for as long as it lasts.
		cancel()
		return withAttachExitCode(attachChild(argv, os.Stdin, os.Stdout, os.Stderr))
	case "health":
		// What the broker sees, with no agent named in it. The exit status
		// says whether the manager runs and the model API takes the
		// instance's credential.
		var h broker.HealthResponse
		if err := operatorGet(ctx, sock, broker.PathOperatorHealth, &h); err != nil {
			return brokerFail(err, broker.PathOperatorHealth)
		}
		h.Manager = cmp.Or(safeToken(h.Manager), "unknown")
		printJSONLine(cmd, h)
		if !h.OK {
			why := "the manager is not running"
			if h.ModelRefused != nil {
				why = "the model API refuses the instance's credential"
			}
			return cli.WithExitCode(errors.New("agent remote-verb: health: "+why), 1)
		}
		return nil
	case "update":
		if err := own(); err != nil {
			return err
		}
		// The broker checks again that the agent is the caller's, takes the
		// image from the template, and refuses a running agent.
		var resp broker.UpdateResponse
		if err := post(broker.PathOperatorAgentUpdate, broker.UpdateRequest{Name: v.name, By: by}, &resp); err != nil {
			return err
		}
		res.OK, res.Name = true, v.name
		res.ImageChanged, res.ImageID = resp.Changed, safeToken(resp.ImageID)
	case "list":
		list, err := registry(true)
		if err != nil {
			return err
		}
		out := remoteList{OK: true, Templates: []remoteTemplate{}, Agents: []remoteAgent{}}
		if m := list.Memory; m != nil {
			out.Memory = &wire.MemoryTotals{BudgetBytes: m.BudgetBytes, UsedBytes: m.UsedBytes, FreeBytes: m.FreeBytes}
		}
		for _, t := range list.Templates {
			if slices.Contains(templates, t.Name) {
				rt := remoteTemplate{Name: t.Name, MaxInstances: t.MaxInstances, MaxRunning: t.MaxRunning, Instances: t.Instances, Running: t.Running}
				for _, sz := range t.MemorySizes {
					if _, ok := broker.ParseMemorySize(sz.Name); ok {
						rt.MemorySizes = append(rt.MemorySizes, sz.Name)
					}
				}
				if _, ok := broker.ParseMemorySize(t.MemoryDefault); ok {
					rt.MemoryDefault = t.MemoryDefault
				}
				rt.MaxBudget = max(t.MaxBudget, 0)
				rt.Egress, rt.TakesInput = knownEgress(t.Egress), t.TakesInput
				if t.Kind == broker.KindCommand {
					rt.Kind = broker.KindCommand
				}
				out.Templates = append(out.Templates, rt)
			}
		}
		for _, a := range list.Agents {
			if a.CreatedBy == by && a.State != broker.AgentDestroyed && slices.Contains(templates, a.Template) {
				ra := remoteAgent{Name: a.Name, Template: a.Template, Label: a.Label, State: a.State, Phase: safeToken(a.Phase), CreatedAt: a.CreatedAt,
					QueuedMessages: max(a.QueuedMessages, 0)}
				if _, ok := broker.ParseMemorySize(a.Memory); ok {
					ra.Memory, ra.MemoryBytes = a.Memory, a.MemoryBytes
				}
				ra.Egress = knownEgress(a.Egress)
				if broker.ValidInputName(a.Input) {
					ra.Input = a.Input
				}
				ra.WaitingSince, ra.Report = a.WaitingSince, a.Report
				ra.Budget, ra.BudgetUsed = max(a.Budget, 0), max(a.BudgetUsed, 0)
				if a.OnDeadline == broker.OnDeadlineStop || a.OnDeadline == broker.OnDeadlineDestroy {
					ra.Deadline, ra.OnDeadline = a.Deadline, a.OnDeadline
				}
				if a.IsCommand() {
					ra.Kind = broker.KindCommand
					if a.Run != nil && a.Run.Check() == nil {
						ra.Run = a.Run
					}
				}
				out.Agents = append(out.Agents, ra)
			}
		}
		printJSONLine(cmd, out)
		return nil
	}
	printJSONLine(cmd, res)
	return nil
}

// takeRemoteSlot takes one of the key's remoteSlots, or refuses: a key
// cannot hold more than that many processes on the host at once.
func takeRemoteSlot(stateDir, as string) (func(), error) {
	dir := filepath.Join(stateDir, "remote-verb")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, errors.New("lever is not available on this host")
	}
	for n := range remoteSlots {
		release, err := hostledger.TryLockFile(filepath.Join(dir, fmt.Sprintf("%s.%d.lock", as, n)))
		if err == nil {
			return release, nil
		}
		if !errors.Is(err, hostledger.ErrLocked) {
			return nil, errors.New("lever is not available on this host")
		}
	}
	return nil, fmt.Errorf("busy: this key already runs %d commands; try again when one ends", remoteSlots)
}
