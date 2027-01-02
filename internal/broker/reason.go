package broker

import "net/http"

// PathOperatorWorkerResume is `lever worker resume`'s route on the 0600
// operator socket. It lives here, not in internal/wire: wire is in the jail's
// import graph, and this route is host-only.
const PathOperatorWorkerResume = "/operator/worker/resume"

// The other host-only worker routes of the operator socket, for `lever worker
// list|start|recycle|suspend|stop`.
const (
	PathOperatorWorkerList    = "/operator/worker/list"
	PathOperatorWorkerStart   = "/operator/worker/start"
	PathOperatorWorkerRecycle = "/operator/worker/recycle"
	PathOperatorWorkerSuspend = "/operator/worker/suspend"
	PathOperatorWorkerStop    = "/operator/worker/stop"
	// PathOperatorWorkerNewSession is `lever worker new-session`.
	PathOperatorWorkerNewSession = "/operator/worker/new-session"
)

// ReasonHeader carries a machine-readable reason on a worker refusal, so a
// host program can branch on it without reading the text (which can name a
// phase or a path). The body keeps its human text unchanged. PhaseHeader names
// the worker's phase when the refusal depends on it.
const (
	ReasonHeader = "X-Lever-Reason"
	PhaseHeader  = "X-Lever-Phase"
	// ChangedHeader is "true" on an answer to a call that changed the agent
	// before it was refused: a suspend was issued, or its home was replaced.
	// A caller that counts calls against a limit gives a slot back only for
	// a refusal without it (markChanged).
	ChangedHeader = "X-Lever-Changed"
)

// Reasons. They are a documented interface (docs-site CLI reference): add new
// ones, never rename one.
const (
	ReasonBadRequest         = "bad-request"         // 400: the body did not decode
	ReasonNotAWorker         = "not-a-worker"        // 403: not a declared worker (the manager included)
	ReasonRevoked            = "revoked"             // 403: the worker's identity is revoked
	ReasonRuntimeUnavailable = "runtime-unavailable" // 502: the broker has no agent runtime
	ReasonBusy               = "busy"                // 503: another start, resume, stop, remote wake or heal of the worker is under way
	ReasonWorkerCap          = "worker-cap"          // 409: too many workers are running
	ReasonNoRecord           = "no-record"           // 404 (resume) or 409 (note, a resume for a chat login): the hub has no record of the worker
	ReasonNotRunning         = "not-running"         // 409 (note): the worker is not running; PhaseHeader names its phase
	ReasonNotAsleep          = "not-asleep"          // 409 (a resume for a chat login): the worker is neither suspended nor stopped
	ReasonStoppedByOperator  = "stopped-by-operator" // 409 (a resume for a chat login): a contact may not undo the operator's stop
	ReasonWorkspaceUnsafe    = "workspace-unsafe"    // 403: the workspace or a shared folder is reached through a link or overlaps a protected dir
	ReasonWorkspaceMissing   = "workspace-missing"   // 409: the worker's workspace directory no longer exists
	ReasonSharedAccess       = "shared-access"       // 403: the record holds shared-folder access the config has withdrawn
	ReasonHubRefused         = "hub-refused"         // 409: the hub refused the resume; the record is kept
	ReasonNotLive            = "not-live"            // 502: resumed, but the worker did not come live
	ReasonRuntimeError       = "runtime-error"       // 502 or 500: a runtime or staging error; the record is kept
	ReasonBadTask            = "bad-task"            // 400: the task is flag-shaped
	ReasonTaskTooLong        = "task-too-long"       // 413: the task is over the start's command-line budget
	ReasonTaskFixed          = "task-fixed"          // 409 (start): a task was given, but the record exists and its task is fixed
	ReasonConfigFile         = "config-file"         // 500: the worker's instructions_file or task_file cannot be read or is invalid
	ReasonNotRecyclable      = "not-recyclable"      // 403 (the manager's /worker/recycle): the worker does not set recyclable
	ReasonNotStopped         = "not-stopped"         // 409 (recycle): the record is not suspended, stopped or error, or its container is live
	ReasonRateLimited        = "rate-limited"        // 429 (recycle): the worker was recycled less than a minute ago
	ReasonImageUnqualified   = "image-unqualified"   // 409: the worker's record runs an image name the hub rewrites to its image registry (unqualified, or none)
	ReasonNotYours           = "not-yours"           // 403: the manager did not spawn this agent
	ReasonNoTemplate         = "no-template"         // 404 (spawn): no such template, or the caller may not spawn from it
	ReasonTemplateFull       = "template-full"       // 409 (spawn): the template is at max_instances
	ReasonTemplateBusy       = "template-busy"       // 409 (spawn, start, resume): the template is at max_running
	ReasonMemoryBusy         = "memory-busy"         // 409 (spawn, start, resume): the memory budget has too little free
	ReasonNotSuspended       = "not-suspended"       // 409 (update): the agent has a container; suspend it first
	ReasonImageNotLoaded     = "image-not-loaded"    // 409 (update): the guest does not hold the template's image
	ReasonImageOutdated      = "image-outdated"      // 409 (start, resume): the agent's image was built for another Lever, and so is the one config names
	ReasonJailRules          = "jail-rules-missing"  // 503 (spawn, start, resume): the jail VM restarted and its network rules are not back; lever start
	ReasonBadMemory          = "bad-memory"          // 400 (spawn): a memory size the template does not offer
	ReasonBadBudget          = "bad-budget"          // 400 (spawn): a token budget the template does not allow, or an instance that records no usage
	ReasonBudgetSpent        = "budget-spent"        // 403 (/llm): the agent has used its token budget
	ReasonBadLabel           = "bad-label"           // 400 (spawn): the label is too long or has control or formatting characters
	ReasonNotSpawned         = "not-spawned"         // 403/404 (destroy): the name is no spawned agent, or one already destroyed
	ReasonRunning            = "running"             // 409 (destroy): the agent is running and stop was not asked
	ReasonBackupFailed       = "backup-failed"       // 502 (destroy): the conversation backup failed; nothing was destroyed
	ReasonNoArchive          = "no-archive"          // 404 (restore): the destroyed agent left nothing to restore, or no conversation to continue
	ReasonArchiveRefused     = "archive-refused"     // 409/422/507 (restore): the archive is unreadable, unsafe, past the limits or does not fit
	ReasonSpawned            = "spawned"             // 403 (purge, recycle): a spawned agent is destroyed, never purged or recycled
	ReasonQueueFull          = "queue-full"          // 409 (note, msg send): the recipient is not running and its message queue has no room; nothing was queued
	ReasonPastDeadline       = "past-deadline"       // 409 (start, resume, wake): the spawned agent is past its template's max_runtime
	ReasonBadObtain          = "bad-obtain"          // 400 (spawn): an --obtain entry is not one of the template's grants
	ReasonBadInput           = "bad-input"           // 400 (spawn): the --input is absent, not a plain directory name, unsafe or past the limits, or the template takes none; nothing was created
	ReasonNoResults          = "no-results"          // 404 (fetch): the agent's workspace or archive holds no results/ directory
	ReasonResultsTooLarge    = "results-too-large"   // 413 (fetch): results/ is past the fetch limits
	ReasonCommandRun         = "command-run"         // 409/400: a command run is no agent: the verb, a task, --obtain or a restore makes no sense for it
	ReasonPhaseChanged       = "phase-changed"       // 409 (the page's start): the agent's phase changed between the page's read and the verb; nothing was changed
	ReasonAlreadyRunning     = "already-running"     // 409 (the page's start): the agent is already running; nothing was changed
	ReasonAlreadyHalted      = "already-halted"      // 409 (the page's suspend and stop): the agent already is what the verb would make it; nothing was changed
)

// markChanged marks w's answer as one that comes after a change to the
// agent (ChangedHeader). Called before the change is issued, so a refusal
// written after it carries the mark; a 200 carries it harmlessly.
func markChanged(w http.ResponseWriter) {
	w.Header().Set(ChangedHeader, "true")
}

// refuse writes an error answer with its machine-readable reason. The text is
// for people; the reason is for programs.
func refuse(w http.ResponseWriter, reason, msg string, code int) {
	w.Header().Set(ReasonHeader, reason)
	http.Error(w, msg, code)
}

// refusePhase is refuse with the worker's phase named in PhaseHeader. phase
// must be a known label (phaseOf's), never hub text. A label that is not a
// single token goes out as one.
func refusePhase(w http.ResponseWriter, reason, phase, msg string, code int) {
	if phase = phaseToken(phase); phase != "" {
		w.Header().Set(PhaseHeader, phase)
	}
	refuse(w, reason, msg, code)
}

// PhaseRunningContainerDownToken is PhaseHeader's spelling of a record the
// hub reports running while its container is down.
const PhaseRunningContainerDownToken = "running-container-down"
