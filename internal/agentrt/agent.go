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

// ContainerLive reports whether a containerStatus value describes a live
// container. For a running container it is podman's status text ("Up 6
// seconds"), not a canonical token; non-live values include "stopped" and
// "Exited (1) 4 minutes ago".
func ContainerLive(status string) bool {
	return status == "running" || strings.HasPrefix(status, "Up")
}

// RunningContainerDown reports a record still in phase running while its
// container is not live: a message to it reaches nothing. A blank status
// ("cannot tell") and "created", which a container shows briefly as it
// starts, are not down.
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
	// RuntimePodman for lever's own podman runtime, "" for a caller that
	// does not say.
	Runtime string
}

// RuntimePodman is LiveBudget.Runtime for an agent lever started on its own
// podman runtime, whose container's first process is lever-agent init.
const RuntimePodman = "podman"

// WaitAgentLive polls list until the agent named slug shows both
// Phase=="running" and a live container, or attempts run out; then, when the
// budget has a Settle window, requires that pair to hold for the whole
// window. It backstops a start that reports success but whose harness dies
// moments later: only the observed record is trusted, never exit codes or
// wording.
//
// The settle window exists because both signals appear before the harness has
// run a line, so a harness that dies seconds in would pass a first-observation
// gate. It is still probabilistic: a death just after Settle passes.
//
// A mid-poll list error is consumed within the same budget and polling
// continues; it is surfaced only if the budget exhausts. In the settle window
// errors are skipped too, but a window with no successful observation is
// reported (ErrAgentUnverified), not passed.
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
// Two strikes, not one: a single reading of the container can be caught
// mid-transition. A non-live
// observation counts only when the next successful one agrees; a real death
// is stable across it. A pending strike keeps the window open for a bounded
// few polls past its deadline; if no observation succeeds (a dying VM), the
// window ends as unverified. A list error between two non-live readings does
// not break the chain.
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
	return "the record was live, then the harness died; its container log in the guest holds the last output"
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
	// fields are text an agent can report about itself.
	how := "the start reported success but the harness is not live"
	if e.Runtime == RuntimePodman {
		how = "lever started its container but it is not live; init's last output is in the container's log in the guest (podman logs, or journalctl --user CONTAINER_NAME=<container> once lever has removed it)"
	}
	return fmt.Sprintf("%v (last phase %q, container %q) — %s", ErrAgentNotLive, PhaseLabel(e.Phase), ContainerLabel(e.Container), how)
}

func (e *NotLiveError) Is(target error) bool { return target == ErrAgentNotLive }

func notLiveErr(lastPhase, lastContainer, runtime string) error {
	return &NotLiveError{Phase: lastPhase, Container: lastContainer, Runtime: runtime}
}

// ObserveAgent returns the record for slug as the runtime lists it now,
// retrying a failed list up to attempts times. Absent is (nil, nil). It judges nothing.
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
	// ContainerStatus backstops liveness checks: a record's phase can say
	// running before the container is, so Phase alone is not trusted.
	ContainerStatus string `json:"containerStatus"`
	// Image is the container image the record was created with; a resume
	// redispatches it unchanged, so it can drift from the config.
	Image string `json:"image"`
	// ContainerID is "" when no container is running.
	ContainerID string `json:"containerId"`
	// LastActivityEvent is when Activity last changed (zero when none was
	// reported).
	LastActivityEvent time.Time `json:"lastActivityEvent,omitempty"`
	// StartedAt is when Lever's runtime last started the agent's container
	// (zero when it is not started): a new value is a new run.
	StartedAt time.Time `json:"startedAt,omitzero"`
}

// Activity values for Agent.Activity, the harness-level state an agent
// reports (lever's report_status and Claude Code's hooks). stalled is a
// harness that cannot reach the model or a prompt that reported none of the
// others; stalled alone does not tell the two apart.
const (
	ActivityInitializing    = "initializing"
	ActivityWorking         = "working"
	ActivityWaitingForInput = "waiting_for_input"
	ActivityCompleted       = "completed"
	ActivityStalled         = "stalled"
	ActivityOffline         = "offline"
	ActivityCrashed         = "crashed"
	// ActivityIdle is agent-reported: nothing to do
	// until new work arrives. A claude started or resumed with no task
	// reports it once ready.
	ActivityIdle = "idle"
	// ActivityHarnessError: the harness is alive at its
	// prompt, but a model, API or auth error ended its turn. It stays until
	// the next turn; a new message makes the harness try again.
	ActivityHarnessError = "harness_error"
	// ActivityQuotaExhausted is harness_error for an HTTP
	// 429 or quota error, which lever's LLM proxy passes back from the
	// upstream: alive at its prompt, the next message retries.
	ActivityQuotaExhausted = "quota_exhausted"
	// ActivityDegenerateOutput: the harness is alive but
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

// ActivityDead reports an activity for a harness that has stopped turning: stalled, crashed or offline.
func ActivityDead(activity string) bool {
	switch activity {
	case ActivityStalled, ActivityCrashed, ActivityOffline:
		return true
	}
	return false
}

// LabelUnrecognised stands in for a phase or an activity lever does not know.
const LabelUnrecognised = "unrecognised"

// PhaseLabel is phase when it is one of the known phases (and the interim
// "resumed"), "" when empty, else LabelUnrecognised. An agent can post any
// text as its own phase, so everything that prints a phase to another agent
// or acts on it by name must go through here; what no label matches is never
// echoed.
func PhaseLabel(phase string) string {
	switch phase {
	case "", "created", "provisioning", "cloning", "starting", PhaseRunning,
		PhaseSuspended, "stopping", PhaseStopped, PhaseError, "halted", "resumed":
		return phase
	}
	return LabelUnrecognised
}

// containerAge and containerStatusRE match only the container status texts
// podman produces. The age is a number and a unit, never free words:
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

// BoundedQuote renders an agent-reported string for the OPERATOR: quoted, and cut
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

// Phase values for Agent.Phase. Only the phases lever compares against are
// listed.
const (
	PhaseRunning   = "running"
	PhaseSuspended = "suspended"
	PhaseStopped   = "stopped"
	PhaseError     = "error"
)

// MessageModeOwner is the message mode with no agent-to-agent edge: no agent
// may deliver to it, and it may deliver to no agent.
const MessageModeOwner = "owner"

type StartOpts struct {
	Worker  string
	Task    string
	Harness string // default "claude"
	Project string
	Image   string // optional
	// Model is the LLM the agent runs on (claude --model): an alias or an
	// explicit model ID. Empty passes none, so Claude Code chooses.
	//
	// Create-time only: a resume keeps the record's model, so a changed
	// model reaches an agent only on a fresh create.
	Model string
	// Instructions is the agent's standing instructions text, staged in the
	// agent's start file, never on argv, and bound by MaxInstructionsBytes.
	// lever-agent init projects it into the agent's user-level
	// ~/.claude/CLAUDE.md on every container start. Empty stages none.
	//
	// Create-time only: a resume re-projects the staged copy, so an agent
	// that rewrites its own managed block gets the staged text back at its
	// next start.
	Instructions string
	// Volumes are extra bind mounts for the agent container. The broker mounts the worker's enrolment-ticket directory
	// read-only at /run/lever, so the ticket is visible to that container
	// alone, never to the manager's whole-tree mount. Create-time only.
	Volumes []VolumeMount
	// Env is extra container environment. Create-time only.
	Env map[string]string
	// Resources caps the agent container's memory and CPU. The zero value
	// sets none. Create-time only.
	Resources Resources
	// Workspace is the in-jail path mounted as /workspace: the project tree
	// for the manager. Empty leaves the runtime to choose.
	Workspace string
	// WorkspaceSubdir, when set, is a path relative to the project tree,
	// mounted as /workspace: the runtime resolves it with a containment
	// guard against .. and symlink escape, confining a worker to its own
	// subdir. Mutually exclusive with Workspace.
	WorkspaceSubdir string
	// APIKey selects api-key auth: the agent's credential is the broker /llm
	// capability token, which the broker verifies before overwriting
	// x-api-key with the real key host-side.
	APIKey bool
	// MessageMode is the agent's message mode (MessageModeOwner, or empty for
	// the default). Create-time only: the record stores it and a resume
	// keeps it.
	MessageMode string
}

// ErrMigrationPending is wrapped by every agent lifecycle verb while the
// upgrade from Lever 1.x (lever-upgrade-1x import) has not finished moving
// the agents: a start then would make an empty home beside the one still to
// be moved. Running the import again finishes it.
var ErrMigrationPending = errors.New("the upgrade from Lever 1.x has not finished moving the agents; run `lever-upgrade-1x import` again to finish it")

// ErrAgentBusy is wrapped by a lifecycle verb that found another host
// process holding the agent's lifecycle lock. Nothing was changed.
var ErrAgentBusy = errors.New("another lifecycle operation holds the agent")

// ErrDeleteUnconfirmed is wrapped by Delete when the delete ran but lever
// could not confirm that the agent's container and record are gone: they
// may still be there, or still be deleting.
var ErrDeleteUnconfirmed = errors.New("the delete ran but lever could not confirm the agent is gone")

// Resources is an agent's container limits: Memory a Kubernetes-style
// quantity ("1536Mi", "2Gi"), CPU in cores ("1.5") or millicores ("500m").
// Config validation bounds them. CPU "0" is no limit: podman reads --cpus 0
// as unlimited.
type Resources struct {
	Memory string
	CPU    string
}

// SkipPermissionsEnv is Claude Code's switch that drops the confirmation it
// still asks under --dangerously-skip-permissions before rm or rmdir of a
// critical path (~, /workspace, a mount). Claude Code reads it only from the
// process env, never settings.json.
const SkipPermissionsEnv = "CLAUDE_CODE_EVEN_MORE_DANGEROUSLY_SKIP_PERMISSIONS"

// SkipPermissions is the env that sets SkipPermissionsEnv either way: "0",
// not empty, so the off state is explicit.
func SkipPermissions(on bool) map[string]string {
	v := "0"
	if on {
		v = "1"
	}
	return map[string]string{SkipPermissionsEnv: v}
}

// ContainerWorkspace is where an agent's workspace is mounted inside its
// container, and the container's CWD.
const ContainerWorkspace = "/workspace"

// VolumeMount is one container bind mount: source is a guest path, target
// the path inside the container.
type VolumeMount struct {
	Source   string `json:"source"`
	Target   string `json:"target"`
	ReadOnly bool   `json:"read_only,omitempty"`
}

// ErrTaskNotApplied is a resume with a task that found the record already
// running: the task is not applied.
var ErrTaskNotApplied = errors.New("the agent was already running, so the task was not applied")
