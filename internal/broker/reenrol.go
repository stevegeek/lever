package broker

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/cap/ca"
)

// Natural-lapse auto-re-enrol: the jail server reports a client that proved
// in the handshake it holds the key of a cert that is our CA's and otherwise
// valid but expired (ca.LapseFunc, from ca.LapseGate; the check is
// cryptographic, so a forged or foreign cert, or a copy without its key,
// never counts as a lapse). The
// healer re-stages a fresh one-use ticket and bounces the agent so its boot
// re-enrols. Every heal is still gated: the CN must be configured, not
// revoked, and allowed by auto_reenrol, and a per-CN cooldown and attempt cap
// prevent a heal storm.
const (
	// autoReenrol* mirror config.AutoReenrolAll/Manager/Off by hand (the
	// broker must not import config). Keep the two sets in step.
	autoReenrolAll     = "all"
	autoReenrolManager = "manager"
	autoReenrolOff     = "off"

	reenrolCooldown    = 10 * time.Minute
	reenrolMaxAttempts = 3 // per CN within a burst; resets on success or after reenrolResetAfter of quiet
	reenrolResetAfter  = time.Hour
	reenrolQueueDepth  = 16
)

// lapseFunc returns nil when the healer is disabled. The hook runs on
// request goroutines, so it only enqueues; a full queue drops the event and
// the next refused request re-emits it.
func (b *Broker) lapseFunc() ca.LapseFunc {
	if b.autoReenrol == autoReenrolOff || b.runtime == nil {
		return nil
	}
	return func(cn string) {
		select {
		case b.reenrolEvents <- cn:
		default:
		}
	}
}

const reenrolLockWaitDefault = 2 * time.Second

func (b *Broker) runHealer(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case cn := <-b.reenrolEvents:
			b.healLapse(ctx, cn)
		}
	}
}

// reenrolHealTimeout bounds a whole heal. The manager's bounce is a suspend
// and a resume, then its liveness gate (up to 2 minutes for claude's pane
// and 2 for its session start); the bound leaves ample room for those and
// the steps around them. A heal cut short after the suspend would leave the
// manager down until `lever start`.
const reenrolHealTimeout = 13 * time.Minute

// errHealRevoked: a revoke landed before the heal held its lock.
var errHealRevoked = errors.New("revoked")

func (b *Broker) healLapse(ctx context.Context, cn string) {
	stage, slug, ok := b.healTarget(cn)
	if !ok {
		return
	}
	if !b.admitReenrol(cn) {
		return
	}
	// `lever revoke` wins over the healer, so expiry stays a kill-switch.
	if b.isRevoked(cn) {
		b.audit("reenrol", cn, "deny", "revoked identity presented an expired leaf — not healing")
		return
	}
	if cn == b.manager {
		b.healLapsedManager(ctx, cn, slug, stage)
		return
	}
	// A spawned agent stops being a worker when its destroy begins, before
	// its name is revoked: it is never healed, and never read as the manager.
	if _, isWorker := b.workerSpec(cn); !isWorker {
		b.audit("reenrol", cn, "deny", "natural lapse: no longer a worker — not healing")
		return
	}
	// Before a ticket is staged: a refused heal must not leave a fresh
	// ticket behind. bounceForReenrol checks again before the resume.
	spec, _ := b.workerSpec(cn)
	if err := b.verifyStrictWorkspace(spec); err != nil {
		b.audit("reenrol", cn, "deny", "natural lapse: refusing to bounce "+spec.Name+": workspace dir: "+err.Error())
		return
	}
	if err := b.checkSharedAccess(ctx, spec, true); err != nil {
		b.audit("reenrol", cn, "deny", "natural lapse: refusing to bounce "+spec.Name+": "+err.Error())
		return
	}
	// A worker's heal holds its lifecycle lock from the stage to the end of
	// the bounce, so it cannot undo a stop or race a wake. The wait is
	// bounded since this goroutine heals every agent; a busy lock skips the
	// heal without counting it, and the next lapse retries.
	lctx, cancel := context.WithTimeout(ctx, cmp.Or(b.reenrolLockWait, reenrolLockWaitDefault))
	unlock, err := b.lockWorker(lctx, cn)
	cancel()
	if err != nil {
		b.uncountReenrol(cn)
		b.audit("reenrol", cn, "error", "natural lapse: worker busy (another start, resume, wake, stop or suspend of it is under way); heal skipped, the next lapse retries")
		return
	}
	defer unlock()
	// A revoke that landed during the lock wait must still win.
	if b.isRevoked(cn) {
		b.audit("reenrol", cn, "deny", "revoked identity presented an expired leaf — not healing")
		return
	}
	// Bounded: a hung podman would otherwise hold the worker's lifecycle
	// lock for good.
	hctx, hcancel := context.WithTimeout(ctx, reenrolHealTimeout)
	defer hcancel()
	if err := stage(hctx); err != nil {
		b.audit("reenrol", cn, "error", err.Error())
		return
	}
	verb, ok := b.bounceForReenrol(hctx, cn, slug)
	if !ok {
		return
	}
	// The cap only bounds consecutive failures.
	b.resetReenrolTries(cn)
	b.audit("reenrol", cn, "allow", "natural lapse: ticket re-staged, healed via "+verb)
}

// healLapsedManager bounces the manager through its lifecycle
// (DispatchConfig.EnsureManager), which takes lever's lifecycle lock: the
// heal would otherwise resume a record a new conversation or a restore has
// suspended or stopped on purpose. Busy skips the heal without counting it.
func (b *Broker) healLapsedManager(ctx context.Context, cn, slug string, stage func(context.Context) error) {
	if b.ensureManager == nil {
		b.audit("reenrol", cn, "deny", "natural lapse: refusing to bounce "+slug+": no lifecycle of the manager is wired; run `lever start`")
		return
	}
	hctx, cancel := context.WithTimeout(ctx, reenrolHealTimeout)
	defer cancel()
	out, err := b.ensureManager(hctx, ManagerChange{
		Kind: ManagerReenrol, What: "the broker's certificate heal of the manager",
		// A revoke that landed before the lock was held must still win.
		UnderLock: func() error {
			if b.isRevoked(cn) {
				return errHealRevoked
			}
			return nil
		},
		StageTicket: stage,
	})
	switch {
	case errors.Is(err, ErrManagerBusy):
		b.uncountReenrol(cn)
		b.audit("reenrol", cn, "error", "natural lapse: lever is changing the manager (a new conversation, a restore, start, apply, stop or reload); heal skipped, the next lapse retries")
		return
	case errors.Is(err, errHealRevoked):
		b.audit("reenrol", cn, "deny", "revoked identity presented an expired leaf — not healing")
		return
	case errors.Is(err, ErrManagerRefused):
		b.audit("reenrol", cn, "deny", "natural lapse: refusing to bounce "+slug+": "+err.Error())
		return
	case err != nil:
		b.audit("reenrol", cn, "error", "natural lapse: the manager's bounce failed: "+err.Error())
		return
	}
	b.resetReenrolTries(cn)
	b.audit("reenrol", cn, "allow", "natural lapse: ticket re-staged, healed via "+out.Verb)
}

// uncountReenrol takes back a heal attempt that was skipped for a busy lock.
// Not below zero: a resume that held the lock may have reset the count.
func (b *Broker) uncountReenrol(cn string) {
	b.reenrolMu.Lock()
	b.reenrolTries[cn] = max(0, b.reenrolTries[cn]-1)
	b.reenrolMu.Unlock()
}

// resetReenrolTries is also called by any start or resume that saw the worker
// live, so earlier failed heals do not use up the next lapse's cap.
func (b *Broker) resetReenrolTries(cn string) {
	b.reenrolMu.Lock()
	b.reenrolTries[cn] = 0
	b.reenrolMu.Unlock()
}

// healTarget applies the policy gates (mode, configured identity) and returns
// the re-stage step and slug to bounce. Every ticket, the manager's
// included, goes to the agent's own start directory in the guest, never the
// tree.
func (b *Broker) healTarget(cn string) (stage func(context.Context) error, slug string, ok bool) {
	switch b.autoReenrol {
	case autoReenrolOff:
		return nil, "", false
	case autoReenrolManager:
		if cn != b.manager {
			return nil, "", false
		}
	}
	spec, isWorker := b.workerSpec(cn)
	if cn != b.manager && !isWorker {
		return nil, "", false
	}
	if isWorker {
		return func(ctx context.Context) error { return b.stageWorkerTicket(ctx, spec) }, spec.Name, true
	}
	return func(ctx context.Context) error { return b.stageManagerTicket(ctx, cn) }, b.managerSlug, true
}

// admitReenrol is the per-CN cooldown and attempt cap. It runs BEFORE the
// revoked check so a revoked cert hammering handshakes cannot write one audit
// line per attempt.
func (b *Broker) admitReenrol(cn string) bool {
	now := b.reenrolNow()
	b.reenrolMu.Lock()
	defer b.reenrolMu.Unlock()
	if last, ok := b.reenrolLast[cn]; ok {
		if now.Sub(last) < reenrolCooldown {
			return false
		}
		// A long-quiet CN starts a fresh burst, or the cap would last until
		// restart.
		if now.Sub(last) >= reenrolResetAfter {
			b.reenrolTries[cn] = 0
		}
	}
	if b.reenrolTries[cn] >= reenrolMaxAttempts {
		return false
	}
	b.reenrolLast[cn] = now
	b.reenrolTries[cn]++
	return true
}

// bounceForReenrol restarts the worker slug by its observed phase so boot
// re-enrols with the staged ticket. It audits every failure itself.
func (b *Broker) bounceForReenrol(ctx context.Context, cn, slug string) (verb string, ok bool) {
	agents, err := b.runtime.List(ctx, b.instanceProject)
	if err != nil {
		b.audit("reenrol", cn, "error", "list: "+err.Error())
		return "", false
	}
	phase := ""
	rec := agentrt.FindAgent(agents, slug)
	if rec != nil {
		phase = agentrt.PhaseLabel(rec.Phase)
	}
	// A resume re-resolves the workspace bind source (as in resumeRecord).
	// The manager never comes here: its heal goes through EnsureManager.
	spec, isWorker := b.workerSpec(slug)
	if !isWorker {
		b.audit("reenrol", cn, "deny", "natural lapse: refusing to bounce "+slug+": no longer a worker")
		return "", false
	}
	if err = b.verifyStrictWorkspace(spec); err != nil {
		b.audit("reenrol", cn, "deny", "natural lapse: refusing to bounce "+slug+": workspace dir: "+err.Error())
		return "", false
	}
	if err = b.checkSharedAccess(ctx, spec, true); err != nil {
		b.audit("reenrol", cn, "deny", "natural lapse: refusing to bounce "+slug+": "+err.Error())
		return "", false
	}
	// Resuming a non-running worker takes a slot; a running one holds its
	// own.
	resumes := phase == agentrt.PhaseSuspended || phase == agentrt.PhaseStopped || phase == agentrt.PhaseError
	if resumes {
		release, err := b.admitWorker(ctx, slug)
		if err != nil {
			outcome := "error"
			if errors.Is(err, ErrWorkerCap) || errors.Is(err, ErrMemoryBusy) || errors.Is(err, ErrTemplateCap) || errors.Is(err, ErrPastDeadline) {
				outcome = "deny"
			}
			b.audit("reenrol", cn, outcome, "natural lapse: not resuming "+slug+": "+err.Error())
			return "", false
		}
		defer release()
	}
	// An agent on an image built for another lever moves, as at a resume. One
	// that runs and cannot move stays on its own image.
	moveTo := ""
	if rec != nil && (resumes || phase == agentrt.PhaseRunning) {
		to, no := b.imageMove(ctx, spec, rec.Image)
		if no != nil {
			b.audit("reenrol", cn, "deny", "natural lapse: "+slug+": "+no.why)
			if resumes {
				return "", false
			}
		}
		moveTo = to
	}
	resume := func() error {
		if moveTo != "" {
			if err := b.reimage(ctx, spec, cn, rec.Image, moveTo); err != nil {
				return err
			}
		}
		return b.resumeAgent(ctx, slug, "")
	}
	// A resume of any stopped shape is one form: podman starts a record in
	// phase error again on a plain resume, and podmanrt's agent lock keeps
	// another host process out meanwhile.
	switch {
	case phase == agentrt.PhaseRunning:
		verb = "suspend+resume"
		if err = b.runtime.Suspend(ctx, slug, b.instanceProject); err == nil {
			err = resume()
		}
	case resumes:
		verb = "resume"
		err = resume()
	default:
		b.audit("reenrol", cn, "error", "natural lapse detected but agent "+slug+" is in phase "+phase+" — not bounceable, run `lever start`")
		return "", false
	}
	if err != nil {
		b.audit("reenrol", cn, "error", "natural lapse: "+verb+" failed: "+err.Error())
		return "", false
	}
	return verb, true
}
