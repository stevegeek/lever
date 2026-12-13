package agentrt

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/wait"
)

// ContainerLive reports whether a scion containerStatus value describes a live
// container. For a running container scion passes through the podman status
// text ("Up 6 seconds"), not a canonical token; non-live values include
// "stopped" and "Exited (1) 4 minutes ago".
func ContainerLive(status string) bool {
	return status == "running" || strings.HasPrefix(status, "Up")
}

// RunningContainerDown reports a record the hub still calls running while
// its container is not live: until the hub's own sweep marks it error, a
// message to it reaches nothing. A blank status ("cannot tell") and
// "created", which scion reports briefly for a running record, are not down.
func RunningContainerDown(phase, containerStatus string) bool {
	return phase == PhaseRunning && containerStatus != "" && !ContainerLive(containerStatus) &&
		!strings.EqualFold(containerStatus, "created")
}

// LiveBudget bounds WaitAgentLive. Attempts × Interval is how long a record may
// take to become live at all; Settle is how long it must then stay live (0
// returns on the first live observation).
type LiveBudget struct {
	Attempts int
	Interval time.Duration
	Settle   time.Duration
	// Runtime names what started the agent, for the error's wording:
	// RuntimePodman for lever's own podman runtime, "" for scion.
	Runtime string
}

// RuntimePodman is LiveBudget.Runtime for an agent lever started on its own
// podman runtime, whose container's first process is lever-agent init.
const RuntimePodman = "podman"

// WaitAgentLive polls list until the agent named slug shows both
// Phase=="running" and a live container, or attempts run out; then, when the
// budget has a Settle window, requires that pair to hold for the whole
// window. It backstops scion's false successes (a 409 "already exists", a
// "resumed" whose harness dies moments later): only the observed record is
// trusted, never CLI exit codes or wording.
//
// The settle window exists because both signals appear before the harness has
// run a line, so a harness that dies seconds in would pass a first-observation
// gate. It is still probabilistic: a death just after Settle passes.
//
// A mid-poll list error is consumed within the same budget and polling
// continues; it is surfaced only if the budget exhausts. In the settle window
// errors are skipped too, but a window with no successful observation is
// reported (ErrAgentUnverified), not passed. ErrAgentListTooLarge, which a
// retry reads again, is returned at once from either.
//
// On exhaustion it returns an ErrAgentNotLive error with no subject prefix
// (the caller adds one). A record that stops being live during the window
// returns ErrAgentDied. Context cancellation returns ctx.Err() unwrapped.
// Attempts <= 0 is an exhausted budget, not "poll forever".
func WaitAgentLive(ctx context.Context, list func(context.Context) ([]Agent, error), slug string, b LiveBudget) error {
	return waitAgentLive(ctx, list, slug, b, wallClock)
}

// waitAgentLive is WaitAgentLive with the settle window's clock injected.
func waitAgentLive(ctx context.Context, list func(context.Context) ([]Agent, error), slug string, b LiveBudget, clk settleClock) error {
	if err := waitLiveOnce(ctx, list, slug, b.Attempts, b.Interval, b.Runtime); err != nil {
		return err
	}
	if b.Settle <= 0 {
		return nil
	}
	return holdLive(ctx, list, slug, b.Interval, b.Settle, clk, b.Runtime)
}

// settleClock lets tests substitute a clock on which every wait returns at
// once and advances by exactly the interval, so an outcome never depends on
// scheduler latency.
type settleClock struct {
	now   func() time.Time
	after func(time.Duration) <-chan time.Time
}

var wallClock = settleClock{now: time.Now, after: time.After}

// HoldAgentLive is WaitAgentLive's settle phase on its own, for a caller that
// puts its own check between becoming live and the hold (WaitAgentLive with a
// zero Settle, its check, then this). settle <= 0 returns nil at once.
func HoldAgentLive(ctx context.Context, list func(context.Context) ([]Agent, error), slug string, interval, settle time.Duration) error {
	if settle <= 0 {
		return nil
	}
	return holdLive(ctx, list, slug, interval, settle, wallClock, "")
}

func waitLiveOnce(ctx context.Context, list func(context.Context) ([]Agent, error), slug string, attempts int, interval time.Duration, runtime string) error {
	var lastPhase, lastContainer string
	var lastErr error
	if attempts <= 0 {
		return notLiveErr(lastPhase, lastContainer, runtime)
	}
	err := wait.For(ctx, wait.Attempts(wait.ManagerRunning.Name, attempts, interval), func(ctx context.Context) wait.Result {
		agents, err := list(ctx)
		if errors.Is(err, ErrAgentListTooLarge) {
			return wait.Fatal(err)
		}
		if err != nil {
			lastErr = err
			return wait.NotYetErr(err)
		}
		lastErr = nil
		// Reset first so a record that vanished mid-poll reports "", not a
		// stale earlier phase.
		lastPhase, lastContainer = "", ""
		if a := FindAgent(agents, slug); a != nil {
			lastPhase, lastContainer = a.Phase, a.ContainerStatus
		}
		if lastPhase == "running" && ContainerLive(lastContainer) {
			return wait.Ready()
		}
		return wait.NotYet(PhaseLabel(lastPhase) + "/" + ContainerLabel(lastContainer))
	})
	if !errors.Is(err, wait.ErrTimeout) {
		return err
	}
	if lastErr != nil {
		// %v, not %w: a list error may carry an inner context deadline while
		// our ctx stayed live, and wrapping it would make exhaustion read as
		// cancellation.
		return fmt.Errorf("%w (last error observing agents: %v)", ErrAgentNotLive, lastErr)
	}
	return notLiveErr(lastPhase, lastContainer, runtime)
}

// holdLive observes every interval until settle has elapsed since the record
// was first seen live.
//
// Two strikes, not one: the hub's container column is refreshed by the
// runtime broker's heartbeat, so a single reading can be stale. A non-live
// observation counts only when the next successful one agrees; a real death
// is stable across it. A pending strike keeps the window open for a bounded
// few polls past its deadline; if no observation succeeds (a dying VM), the
// window ends as unverified. A list error between two non-live readings does
// not break the chain; ErrAgentListTooLarge ends the hold.
func holdLive(ctx context.Context, list func(context.Context) ([]Agent, error), slug string, interval, settle time.Duration, clk settleClock, runtime string) error {
	if interval <= 0 {
		// Never spin on a zero interval.
		interval = time.Second
	}
	// strikeGrace bounds how many polls past the deadline a pending strike may
	// wait for a deciding observation.
	const strikeGrace = 3
	start := clk.now()
	var lastErr error
	var lastPhase, lastContainer string
	observed := false
	strikes, graceLeft := 0, strikeGrace
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-clk.after(interval):
		}
		agents, err := list(ctx)
		if errors.Is(err, ErrAgentListTooLarge) {
			return err
		}
		if err != nil {
			lastErr = err
		} else {
			lastErr, observed = nil, true
			lastPhase, lastContainer = "", ""
			if a := FindAgent(agents, slug); a != nil {
				lastPhase, lastContainer = a.Phase, a.ContainerStatus
			}
			switch {
			case lastPhase == "running" && ContainerLive(lastContainer):
				strikes = 0
			case lastPhase == "running" && lastContainer == "":
				// A blank container column is "cannot tell": strikes stay as
				// they are, like a list error.
			default:
				if strikes++; strikes >= 2 {
					return fmt.Errorf("%w after %s (%s) — %s",
						ErrAgentDied, clk.now().Sub(start).Round(100*time.Millisecond), describeReading(lastPhase, lastContainer), diedHow(runtime))
				}
			}
		}
		if clk.now().Sub(start) >= settle {
			if strikes == 0 {
				break
			}
			if graceLeft--; graceLeft <= 0 {
				return fmt.Errorf("%w during the %s settle window (a non-live reading — %s — was never confirmed or refuted; last error observing agents: %v); run `lever doctor` for the manager row",
					ErrAgentUnverified, settle, describeReading(lastPhase, lastContainer), lastErr)
			}
		}
	}
	if !observed {
		return fmt.Errorf("%w during the %s settle window (no observation succeeded; last error observing agents: %v); run `lever doctor` for the manager row", ErrAgentUnverified, settle, lastErr)
	}
	return nil
}

// diedHow says what a death in the settle window means on runtime.
func diedHow(runtime string) string {
	if runtime == RuntimePodman {
		return "lever started its container and it was live, then lever-agent init exited (Claude ended, or a step of init failed); " +
			"init's last output is in the container's log in the guest (podman logs, or journalctl --user CONTAINER_NAME=<container> once lever has removed it)"
	}
	return "scion reported success and the record was live, then the harness died; its container log in the guest holds the last output"
}

func describeReading(phase, container string) string {
	if phase == "" && container == "" {
		return "record gone from the listing"
	}
	return fmt.Sprintf("phase %q, container %q", PhaseLabel(phase), ContainerLabel(container))
}

// ErrAgentNotLive is wrapped by WaitAgentLive when its budget exhausts without
// observing a live record; the message carries the last observation.
var ErrAgentNotLive = errors.New("did not come up")

// ErrAgentDied is wrapped by WaitAgentLive when a record that was live stops
// being so inside the settle window. Distinct from ErrAgentNotLive: this case
// has a container log worth reading.
var ErrAgentDied = errors.New("came up, then died")

// ErrAgentUnverified is wrapped by WaitAgentLive when the record was seen
// live once but no observation succeeded for the rest of the settle window:
// nothing contradicted it, and nothing confirmed it either. Not a pass.
var ErrAgentUnverified = errors.New("could not be verified live")

// NotLiveError is WaitAgentLive's exhaustion error when the record was
// observed but never live, carrying the last observation. errors.Is(err,
// ErrAgentNotLive) holds for it.
type NotLiveError struct {
	Phase, Container string
	Runtime          string // LiveBudget.Runtime
}

func (e *NotLiveError) Error() string {
	// Labels, not the raw strings: this error reaches the manager, and both
	// fields are text an agent can set for itself on the hub.
	how := "scion reported success but the harness is not live"
	if e.Runtime == RuntimePodman {
		how = "lever started its container but it is not live; init's last output is in the container's log in the guest (podman logs, or journalctl --user CONTAINER_NAME=<container> once lever has removed it)"
	}
	return fmt.Sprintf("%v (last phase %q, container %q) — %s", ErrAgentNotLive, PhaseLabel(e.Phase), ContainerLabel(e.Container), how)
}

func (e *NotLiveError) Is(target error) bool { return target == ErrAgentNotLive }

func notLiveErr(lastPhase, lastContainer, runtime string) error {
	return &NotLiveError{Phase: lastPhase, Container: lastContainer, Runtime: runtime}
}

// ObserveAgent returns the record for slug as scion lists it now, retrying a
// failed list up to attempts times (never ErrAgentListTooLarge). Absent is
// (nil, nil). It judges nothing.
// Exhaustion reports the last list error unwrapped (see waitLiveOnce); ctx
// errors pass through.
func ObserveAgent(ctx context.Context, list func(context.Context) ([]Agent, error), slug string, attempts int, interval time.Duration) (*Agent, error) {
	if attempts <= 0 {
		attempts = 1
	}
	var lastErr error
	var found *Agent
	err := wait.For(ctx, wait.Attempts("the agent listing", attempts, interval), func(ctx context.Context) wait.Result {
		agents, err := list(ctx)
		if errors.Is(err, ErrAgentListTooLarge) {
			return wait.Fatal(err)
		}
		if err != nil {
			lastErr = err
			return wait.NotYetErr(err)
		}
		if a := FindAgent(agents, slug); a != nil {
			copied := *a
			found = &copied
		}
		return wait.Ready()
	})
	if errors.Is(err, wait.ErrTimeout) {
		return nil, fmt.Errorf("observing agents: %v", lastErr)
	}
	if err != nil {
		return nil, err
	}
	return found, nil
}

// FindAgent returns a pointer to the first agent whose Slug matches, or nil.
// The pointer aliases the slice element.
func FindAgent(agents []Agent, slug string) *Agent {
	for i := range agents {
		if agents[i].Slug == slug {
			return &agents[i]
		}
	}
	return nil
}

type Agent struct {
	Slug     string `json:"slug"`
	Phase    string `json:"phase"`
	Activity string `json:"activity"`
	// ContainerStatus backstops liveness checks: scion's "resumed" or exit 0
	// can lie, so Phase alone is not trusted.
	ContainerStatus string `json:"containerStatus"`
	// Image is the container image the record was created with; a resume
	// redispatches it unchanged, so it can drift from the config.
	Image string `json:"image"`
	// ContainerID is "" when no container is running.
	ContainerID string `json:"containerId"`
	// LastActivityEvent is when Activity last changed (zero when the hub has
	// not reported one).
	LastActivityEvent time.Time `json:"lastActivityEvent,omitempty"`
	// StartedAt is when Lever's runtime last started the agent's container
	// (zero when it is not started): a new value is a new run.
	StartedAt time.Time `json:"startedAt,omitzero"`
}

// Activity values for Agent.Activity, the harness-level state scion's Claude
// Code hooks report to the hub (pkg/agent/state/state.go). The hub's sweeper
// sets stalled when no activity event arrives within its stalled_threshold.
// It leaves completed, blocked, waiting_for_input, idle, harness_error,
// quota_exhausted and degenerate_output alone, so stalled is a harness that cannot reach the model or a prompt
// that reported none of those; stalled alone does not tell the two apart.
const (
	ActivityInitializing    = "initializing"
	ActivityWorking         = "working"
	ActivityWaitingForInput = "waiting_for_input"
	ActivityCompleted       = "completed"
	ActivityStalled         = "stalled"
	ActivityOffline         = "offline"
	ActivityCrashed         = "crashed"
	// ActivityIdle (scion d34ffbc1 on) is agent-reported: nothing to do
	// until new work arrives. A claude started or resumed with no task
	// reports it once ready.
	ActivityIdle = "idle"
	// ActivityHarnessError (scion d34ffbc1 on): the harness is alive at its
	// prompt, but a model, API or auth error ended its turn. It stays until
	// the next turn; a new message makes the harness try again.
	ActivityHarnessError = "harness_error"
	// ActivityQuotaExhausted (scion 493f962f on) is harness_error for an HTTP
	// 429 or quota error, which lever's LLM proxy passes back from the
	// upstream: alive at its prompt, the next message retries.
	ActivityQuotaExhausted = "quota_exhausted"
	// ActivityDegenerateOutput (scion 493f962f on): the harness is alive but
	// its model emitted a repeated-token loop. Sticky until the next turn.
	ActivityDegenerateOutput = "degenerate_output"
	// ActivityBlocked is a podman agent's reported "waiting on a specific
	// event" (lever's report_status blocked).
	ActivityBlocked = "blocked"
)

// ActivityTurnFailed reports an activity for a harness alive at its prompt
// whose last turn ended on an error; the next message retries the turn.
func ActivityTurnFailed(activity string) bool {
	switch activity {
	case ActivityHarnessError, ActivityQuotaExhausted, ActivityDegenerateOutput:
		return true
	}
	return false
}

// ActivityDead reports an activity the hub uses for a harness that has
// stopped turning: stalled, crashed or offline.
func ActivityDead(activity string) bool {
	switch activity {
	case ActivityStalled, ActivityCrashed, ActivityOffline:
		return true
	}
	return false
}

// LabelUnrecognised stands in for a phase or an activity lever does not know.
const LabelUnrecognised = "unrecognised"

// PhaseLabel is phase when it is one of scion's phases (or the CLI's interim
// "resumed"), "" when empty, else LabelUnrecognised. An agent can post any
// text as its own phase, so everything that prints a phase to another agent
// or acts on it by name must go through here; what no label matches is never
// echoed.
func PhaseLabel(phase string) string {
	switch phase {
	case "", "created", "provisioning", "cloning", "starting", PhaseRunning,
		PhaseSuspended, "stopping", PhaseStopped, PhaseError, PhaseHalted, "resumed":
		return phase
	}
	return LabelUnrecognised
}

// containerAge and containerStatusRE match only the container status texts
// podman and scion produce. The age is a number and a unit, never free words:
// an agent can post this field about itself, so no slot may hold a sentence.
const containerAge = `(\d{1,4} (second|minute|hour|day|week|month|year)s?|About an? (minute|hour)|Less than a second)`

var containerStatusRE = regexp.MustCompile(`^(running|stopped|created|Created|paused|Paused|Up ` + containerAge + `|Exited \(\d{1,3}\) ` + containerAge + ` ago)$`)

// ContainerLabel is status when it has one of the shapes a runtime reports,
// "" when empty, else LabelUnrecognised (or "up" for a text that only starts
// like a live status). An agent can post its own containerStatus, so the text
// is shown only when it is plainly a status. For display only: ContainerLive
// decides liveness from the raw text.
func ContainerLabel(status string) string {
	switch {
	case status == "", containerStatusRE.MatchString(status):
		return status
	case ContainerLive(status):
		return "up"
	}
	return LabelUnrecognised
}

// BoundedQuote renders a hub-reported string for the OPERATOR: quoted, and cut
// at 48 bytes. The operator may see an odd value (it helps a diagnosis), but
// never a wall of agent-chosen text inside a lever message.
func BoundedQuote(s string) string {
	const limit = 48
	if len(s) > limit {
		s = strings.ToValidUTF8(s[:limit], "") + "…"
	}
	return strconv.Quote(s)
}

// ActivityLabel is the same for an activity (also agent-reported).
func ActivityLabel(activity string) string {
	switch activity {
	case "", ActivityInitializing, ActivityWorking, "thinking", "executing", ActivityWaitingForInput, "blocked",
		ActivityCompleted, "limits_exceeded", ActivityStalled, ActivityOffline, ActivityCrashed,
		ActivityIdle, ActivityHarnessError, ActivityQuotaExhausted, ActivityDegenerateOutput:
		return activity
	}
	return LabelUnrecognised
}

// Phase values for Agent.Phase, mirroring scion's agent-state vocabulary
// (pkg/agent/state/state.go). Only the phases lever compares against are
// listed.
const (
	PhaseRunning   = "running"
	PhaseSuspended = "suspended"
	PhaseStopped   = "stopped"
	PhaseError     = "error"
	// PhaseHalted (scion e8160a10 on, 35189dd77): the platform ended a run
	// that should still be running (OOM kill, eviction, a container that went
	// missing). scion wrote "error" for these before. A plain resume restarts
	// it, like a stopped record, in a new harness session: the hub does not
	// pass --continue for it, and --force recovers only "error".
	PhaseHalted = "halted"
)

// MessageModeOwner is scion's message mode with no agent-to-agent edge: only
// the agent's creator (lever's own hub identity) and project owners may
// deliver to it, and it may deliver to no agent (scion's EvaluateSameProjectModes).
const MessageModeOwner = "owner"

type StartOpts struct {
	Worker  string
	Task    string
	Harness string // default "claude"
	Project string
	Image   string // optional
	// Model is the LLM the agent runs on (scion start --model): a scion alias
	// or an explicit model ID. Empty emits no flag, so scion resolves it.
	//
	// Create-time only: scion resume has no --model, so a changed model
	// reaches an agent only on a fresh create.
	Model string
	// Instructions is the agent's standing instructions text, sent as scion
	// inline config agent_instructions on stdin, never on argv, and bound by
	// MaxInstructionsBytes. The harness projects it into the agent's
	// user-level ~/.claude/CLAUDE.md on every container start. Empty sends no
	// config at all.
	//
	// Create-time only: scion does not re-stage on resume, but it does
	// re-project the staged copy, so an agent that rewrites its own managed
	// block gets the staged text back at its next start.
	Instructions string
	// Volumes are extra bind mounts for the agent container, sent as inline
	// config. The broker mounts the worker's enrolment-ticket directory
	// read-only at /run/lever, so the ticket is visible to that container
	// alone, never to the manager's whole-tree mount. Create-time only.
	Volumes []VolumeMount
	// Env is extra container environment, sent as inline config.
	// Create-time only.
	Env map[string]string
	// Resources caps the agent container's memory and CPU, sent as inline
	// config resources.limits. The zero value sends nothing. Create-time
	// only.
	Resources Resources
	// Workspace is the path mounted as /workspace (--workspace). For a
	// directory project it must be set to the in-jail project tree to get a
	// live bind mount; scion's default mounts a managed copy instead. Empty
	// leaves scion to resolve it.
	Workspace string
	// WorkspaceSubdir, when set, is a path relative to the project's
	// workspace_path, passed as a relative --workspace. scion resolves it
	// against the project root with a containment guard against .. and
	// symlink escape, confining a worker to its own subdir. Mutually exclusive
	// with Workspace. Requires scion >= b4c9911d.
	WorkspaceSubdir string
	// APIKey selects --harness-auth api-key, satisfied by a placeholder
	// ANTHROPIC_API_KEY Hub secret. The placeholder is not a credential: it
	// exists only because scion's start-time auth gate requires one. The real
	// credential is the broker /llm capability token, which the broker
	// verifies before overwriting x-api-key with the real key host-side.
	APIKey bool
	// MessageMode is scion's per-agent message mode (start --message-mode);
	// empty emits no flag, so the hub's default applies. Create-time only:
	// scion stores it in the agent record and a resume keeps it. A scion
	// without the flag refuses the start rather than leave the agent open.
	MessageMode string
}

// ErrAgentListTooLarge is wrapped by scion's Client.List when scion's agent list passed
// lever's output cap. Every agent can write its own record's status and
// activity, so a hostile one can grow the list past the cap; a retry reads the
// same list, so the error is final. scion delete and suspend name one agent and
// never list, which is what both recoveries rely on.
var ErrAgentListTooLarge = errors.New("the hub's agent list is too large for lever to read: an agent's record most likely carries an oversized status or activity. " +
	"Run lever up --fresh --keep-conversation for the manager's record, or lever worker purge NAME --force for a worker's; " +
	"see the troubleshooting quick table in the operations guide")

// ErrMigrationPending is wrapped by every worker and spawned agent
// lifecycle verb while the one-time move of their homes off scion has not
// finished: a start then would make an empty home beside the one still to
// be moved. `lever up` finishes it.
var ErrMigrationPending = errors.New("the agents' move off scion has not finished; run `lever up` to finish the upgrade")

// ErrAgentBusy is wrapped by a lifecycle verb that found another host
// process holding the agent's lifecycle lock. Nothing was changed.
var ErrAgentBusy = errors.New("another lifecycle operation holds the agent")

// ErrDeleteUnconfirmed is wrapped by Delete when scion exits 0 for a delete the
// hub accepted (202) but whose completion scion's own wait (about three
// minutes) never saw: the record may still be there, or still be deleting.
var ErrDeleteUnconfirmed = errors.New("the hub accepted the delete but scion could not confirm the record is gone")

// Resources is an agent's container limits in scion's own notation: Memory a
// Kubernetes quantity ("1536Mi", "2Gi"), CPU in cores ("1.5") or millicores
// ("500m"). Config validation bounds them. CPU "0" is no limit: scion keeps
// it instead of its default and podman reads --cpus 0 as unlimited.
type Resources struct {
	Memory string
	CPU    string
}

// SkipPermissionsEnv is Claude Code's switch that drops the confirmation it
// still asks under --dangerously-skip-permissions before rm or rmdir of a
// critical path (~, /workspace, a mount). scion's Claude harness sets it to 1
// unless the container env already has it, and Claude Code reads it only from
// the process env, never settings.json.
const SkipPermissionsEnv = "CLAUDE_CODE_EVEN_MORE_DANGEROUSLY_SKIP_PERMISSIONS"

// SkipPermissions is the inline env that sets SkipPermissionsEnv either way.
// "0", not empty: scion reads an empty value as a host-env passthrough and
// leaves its default of 1 in place.
func SkipPermissions(on bool) map[string]string {
	v := "0"
	if on {
		v = "1"
	}
	return map[string]string{SkipPermissionsEnv: v}
}

// ContainerWorkspace is where scion mounts an agent's workspace (the
// --workspace path) inside its container, and the container's CWD.
const ContainerWorkspace = "/workspace"

// VolumeMount is one container bind mount in scion's inline-config shape:
// source is a guest path, target the path inside the container.
type VolumeMount struct {
	Source   string `json:"source"`
	Target   string `json:"target"`
	ReadOnly bool   `json:"read_only,omitempty"`
}

// ErrTaskNotApplied is a resume with a task that found the record already
// running: the hub answers success and drops the task (scion a13b247a and
// later).
var ErrTaskNotApplied = errors.New("the agent was already running, so the hub did not apply the task")
