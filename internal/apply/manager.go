package apply

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/imageref"
	"github.com/stevegeek/lever/v2/internal/podmanrt"
	"github.com/stevegeek/lever/v2/internal/termsafe"
	"github.com/stevegeek/lever/v2/internal/wait"
)

// ManagerIntent is what a caller wants of the manager. EnsureManager reads
// the manager once, decides from the intent and that reading alone
// (planManager), and runs the actions.
type ManagerIntent int

const (
	// ManagerKeep brings the manager up on its conversation: an absent record
	// is created, a running one kept, and a suspended, stopped or error one
	// reshaped from the config and resumed.
	ManagerKeep ManagerIntent = iota + 1
	// ManagerFresh discards the record and the home, after the conversation
	// backup, and creates the manager anew.
	ManagerFresh
	// ManagerRestore suspends a running manager, runs the caller's swap of
	// its conversation (ManagerRequest.WhileSuspended) and resumes it on
	// what its home now holds.
	ManagerRestore
	// ManagerNewSession ends the manager's session and starts it again in a
	// new one on the same record: suspend, the caller's backup
	// (WhileSuspended), stop (the next start is fresh), and a resume with the
	// boot task.
	ManagerNewSession
	// ManagerPark halts the manager for a power-off: a suspend, or a stop
	// when its next start is fresh (so it stays fresh). A stopped manager, or
	// none, is left as it is. The verb's own error is returned as the
	// runtime gave it.
	ManagerPark
	// ManagerReenrol bounces the manager so its boot re-enrols with a fresh
	// ticket (ManagerRequest.StageTicket): the record is halted (podman
	// confirms its container gone), the ticket staged, and the record
	// resumed. Only a record meant to run (phase running or error) is
	// bounced; a suspended or stopped one is refused. The broker's
	// certificate heal; it never creates, deletes or reshapes.
	ManagerReenrol
)

// ErrManagerRefused marks a change a check refused before or after it acted:
// the manager's tree mounts, on the host before the start or in the guest
// after it (podmanrt.ErrMountMismatch, which removed the container).
var ErrManagerRefused = errors.New("the manager's checks refused the change")

func refused(err error) error { return markedError{err, ErrManagerRefused} }

// The refusals of ManagerNewSession a caller tells apart. Nothing was
// changed.
var (
	// ErrManagerBusy: the manager reports a turn in progress.
	ErrManagerBusy = errors.New("the manager is in the middle of a turn")
	// ErrManagerNotRunning: RunningOnly found the manager not running.
	ErrManagerNotRunning = errors.New("the manager is not running")
)

// ErrSessionEnded marks a ManagerNewSession failure after the stop: the old
// session can no longer be continued, and nothing resumes the manager.
var ErrSessionEnded = errors.New("the manager's old session has ended")

// markedError is an error that Is its mark, with its own message.
type markedError struct {
	err, mark error
}

func (e markedError) Error() string        { return e.err.Error() }
func (e markedError) Unwrap() error        { return e.err }
func (e markedError) Is(target error) bool { return target == e.mark }

// ManagerBusy reads the manager's activity for a turn in progress. The
// activity is the agent's own report: an agent can hold off a new session
// this way, never bring one about.
func ManagerBusy(activity string) bool {
	return activity == agentrt.ActivityWorking
}

func (i ManagerIntent) String() string {
	switch i {
	case ManagerKeep:
		return "keep"
	case ManagerFresh:
		return "fresh"
	case ManagerRestore:
		return "restore"
	case ManagerNewSession:
		return "new-session"
	case ManagerPark:
		return "park"
	case ManagerReenrol:
		return "reenrol"
	}
	return fmt.Sprintf("intent(%d)", int(i))
}

// ManagerRequest is one call of EnsureManager.
type ManagerRequest struct {
	Intent ManagerIntent
	// Subject prefixes the messages ("start-manager", "start").
	Subject string
	// What names the caller to a command the lifecycle lock turns away.
	What string

	// Attach: the gate for a manager this call creates ends once claude's
	// pane is alive (PlanOpts.Attach).
	Attach bool
	// TicketStaged: a fresh enrolment ticket was staged for this run, so no
	// re-arm is needed before a create or resume.
	TicketStaged bool
	// TicketDeferred: the mint step left the ticket to the create, which mints
	// it once the discarded manager is deleted. ManagerFresh always defers,
	// and ignores TicketStaged: a ticket staged before the delete could be
	// read by the old container, and the delete removes it.
	TicketDeferred bool

	// Task (NewSession) is the boot prompt the new session runs; "" starts
	// claude with no task.
	Task string
	// Force (NewSession) interrupts a turn the manager is in the middle of.
	Force bool
	// RunningOnly (NewSession) leaves a manager that is not running alone.
	RunningOnly bool
	// BeginSession (NewSession) runs once the old session has ended and
	// returns the commit that records the new one once it started.
	BeginSession func() (commit func() error, err error)

	// UnderLock runs once the lifecycle lock is held, before anything is
	// read; its error is returned as it is and nothing is changed.
	UnderLock func() error
	// StageTicket (Reenrol) stages a fresh enrolment ticket, once the
	// previous container is gone (after the suspend of a running manager).
	StageTicket func(ctx context.Context) error

	// WhileSuspended (Restore, NewSession) runs once the manager reads
	// suspended, with no container, so no agent process runs while its files
	// change. An error resumes a manager this call suspended, on its own
	// conversation; after it returns nil nothing resumes it but the plan.
	WhileSuspended func(ctx context.Context) error
	// ResumeHow names the conversation a resume after a failure continues
	// ("on its own conversation"); nil leaves it out.
	ResumeHow func() string
}

func (q ManagerRequest) subject() string {
	if q.Subject != "" {
		return q.Subject
	}
	return "start-manager"
}

// ManagerResult says what EnsureManager did.
type ManagerResult struct {
	// Verb names the change made to the record ("" when none).
	Verb string
	// Created: this call created the record.
	Created bool
}

// ManagerLock takes the lifecycle lock for what, without waiting, and
// returns its release. An error means another lever command holds it.
type ManagerLock func(what string) (release func(), err error)

// HeldManagerLock is the ManagerLock of a command that took the lifecycle
// lock before it built its Deps and holds it until it returns.
func HeldManagerLock(string) (func(), error) { return func() {}, nil }

// ManagerSpec is the manager's container shape, built from the config
// (managerSpec).
type ManagerSpec = podmanrt.ManagerOpts

// ManagerRuntime is the verbs on the manager's record. *podmanrt.Runtime is
// the production one. Every verb returns once podman confirms what it did:
// a start once the container runs with the planned mounts, a suspend, stop
// or delete once the container is gone.
type ManagerRuntime interface {
	List(ctx context.Context, project string) ([]agentrt.Agent, error)
	StartManager(ctx context.Context, o ManagerSpec, task string) error
	Reshape(ctx context.Context, o ManagerSpec) error
	Resume(ctx context.Context, agent, project string) error
	ResumeTask(ctx context.Context, agent, project, task string) error
	Stop(ctx context.Context, agent, project string) error
	Suspend(ctx context.Context, agent, project string) error
	Delete(ctx context.Context, agent, project string) error
	LastExit(ctx context.Context, agent string) (code int, exited bool, err error)
}

var _ ManagerRuntime = (*podmanrt.Runtime)(nil)

// EnsureManager is the one lifecycle of the manager: every caller that
// creates, resumes, suspends or recreates it goes through here. It takes the
// lifecycle lock (Deps.ManagerLock) and refuses without one.
func EnsureManager(ctx context.Context, app *config.App, d Deps, q ManagerRequest) (ManagerResult, error) {
	subject := q.subject()
	notWired := fmt.Errorf("%s: internal error: the manager's lifecycle is not wired", subject)
	if d.ManagerLock == nil {
		return ManagerResult{}, fmt.Errorf("%s: internal error: no lifecycle lock is wired, so lever does not change the manager", subject)
	}
	if d.ManagerVerbs == nil || d.Log == nil {
		return ManagerResult{}, notWired
	}
	switch q.Intent {
	case ManagerKeep, ManagerFresh:
		if d.ManagerRecord == nil || d.StageManagerTicket == nil || d.MintManagerBootstrap == nil || d.RearmBootstrap == nil {
			return ManagerResult{}, notWired
		}
	case ManagerRestore:
		if q.WhileSuspended == nil {
			return ManagerResult{}, notWired
		}
	case ManagerNewSession:
		if q.WhileSuspended == nil || q.BeginSession == nil {
			return ManagerResult{}, notWired
		}
	case ManagerReenrol:
		if q.StageTicket == nil || d.ManagerRecord == nil {
			return ManagerResult{}, notWired
		}
	case ManagerPark:
	default:
		return ManagerResult{}, fmt.Errorf("%s: internal error: unknown manager intent %s", subject, q.Intent)
	}
	unlock, err := d.ManagerLock(cmp.Or(q.What, subject))
	if err != nil {
		return ManagerResult{}, err
	}
	release := sync.OnceFunc(unlock)
	defer release()
	if q.UnderLock != nil {
		if err := q.UnderLock(); err != nil {
			return ManagerResult{}, err
		}
	}
	r := &run{app: app, d: d,
		managerLive:  d.ManagerLiveRetry.or(defaultManagerLiveRetry),
		startingWait: d.StartingWait.or(defaultStartingWait),
		fresh:        q.Intent == ManagerFresh,
		attach:       q.Attach,
		minted:       q.TicketStaged && q.Intent != ManagerFresh,
		deferMint:    q.TicketDeferred || q.Intent == ManagerFresh,
		subject:      subject,
	}
	jp := JailPath(app.Tree, app.Tree, d.JailMount)
	switch q.Intent {
	case ManagerKeep, ManagerFresh:
		return r.ensureUp(ctx, jp, q)
	case ManagerRestore:
		return r.swapConversation(ctx, jp, q)
	case ManagerNewSession:
		return r.newSession(ctx, jp, q)
	case ManagerPark:
		return r.park(ctx, jp)
	}
	return r.reenrol(ctx, jp, q, release)
}

// managerObservation is the one reading of the manager a plan is made from.
type managerObservation struct {
	present         bool
	phase, activity string
	// nextFresh: the record's next start is a fresh session (after a stop),
	// so a resume hands it the boot prompt.
	nextFresh bool
}

// managerVerb is the one change a plan makes to the record.
type managerVerb int

const (
	verbNone managerVerb = iota
	verbCreate
	verbResume
	// verbResumeTask resumes a record whose next start is fresh, handing the
	// new session its task.
	verbResumeTask
	verbDeleteCreate
	verbSuspend
)

func (v managerVerb) String() string {
	switch v {
	case verbCreate:
		return "create"
	case verbResume:
		return "resume"
	case verbResumeTask:
		return "resume (new session)"
	case verbDeleteCreate:
		return "delete+create"
	case verbSuspend:
		return "suspend"
	}
	return ""
}

// managerPlan is planManager's answer.
type managerPlan struct {
	// waitStarting: the record reads starting (a start a killed lever left
	// behind); wait until podman settles it, read again and plan again.
	waitStarting bool
	// suspend: suspend the running record first.
	suspend bool
	// stop: stop the suspended record, so its next start is fresh.
	stop bool
	// reshape: write the config's shape into the record before the resume.
	reshape bool
	verb    managerVerb
}

// resumeVerbFor is the resume of a record whose next start is fresh or not.
func resumeVerbFor(nextFresh bool) managerVerb {
	if nextFresh {
		return verbResumeTask
	}
	return verbResume
}

// planManager decides what to do with the manager from the intent and one
// observation, and nothing else. Every refusal leaves the record as it is.
func planManager(q ManagerRequest, name string, o managerObservation) (managerPlan, error) {
	unknown := func(what string) error {
		return fmt.Errorf("manager %q is in phase %s; %s", name, agentrt.BoundedQuote(o.phase), what)
	}
	switch q.Intent {
	case ManagerFresh:
		if !o.present {
			return managerPlan{verb: verbCreate}, nil
		}
		return managerPlan{verb: verbDeleteCreate}, nil
	case ManagerKeep:
		switch {
		case !o.present:
			return managerPlan{verb: verbCreate}, nil
		case o.phase == agentrt.PhaseRunning:
			return managerPlan{verb: verbNone}, nil
		case o.phase == podmanPhaseStarting:
			return managerPlan{waitStarting: true}, nil
		case o.phase == agentrt.PhaseSuspended, o.phase == agentrt.PhaseStopped, o.phase == agentrt.PhaseError:
			return managerPlan{reshape: true, verb: resumeVerbFor(o.nextFresh)}, nil
		}
		return managerPlan{}, fmt.Errorf("%s: %w", q.subject(), unknown("lever does not recognise it, and changed nothing. Run `lever doctor`"))
	case ManagerRestore:
		switch {
		case !o.present:
			return managerPlan{}, errors.New("there is no manager record to restore into; run `lever start --no-attach` first")
		case o.phase == agentrt.PhaseRunning:
			return managerPlan{suspend: true, verb: verbResume}, nil
		case o.phase == agentrt.PhaseSuspended:
			return managerPlan{verb: verbResume}, nil
		}
		return managerPlan{}, unknown("a restore needs it running or suspended (`lever start --no-attach` first)")
	case ManagerNewSession:
		switch {
		case !o.present:
			return managerPlan{}, errors.New("there is no manager record; run `lever start` first")
		case o.phase == agentrt.PhaseRunning:
			if !q.Force && ManagerBusy(o.activity) {
				return managerPlan{}, ErrManagerBusy
			}
			return managerPlan{suspend: true, stop: true, verb: verbResumeTask}, nil
		case q.RunningOnly:
			return managerPlan{}, ErrManagerNotRunning
		case o.phase == agentrt.PhaseSuspended:
			return managerPlan{stop: true, verb: verbResumeTask}, nil
		}
		return managerPlan{}, unknown("a new conversation needs it running or suspended (`lever start` first)")
	case ManagerPark:
		// A stopped record runs nothing, and a suspend would turn its fresh
		// next start into a continued one. Anything else is suspended
		// whatever the reading: a power-off follows, and the runtime's answer
		// is what the caller reports.
		if !o.present || o.phase == agentrt.PhaseStopped {
			return managerPlan{verb: verbNone}, nil
		}
		return managerPlan{verb: verbSuspend}, nil
	case ManagerReenrol:
		switch {
		case !o.present:
			return managerPlan{}, errors.New("there is no manager record to bounce; run `lever start`")
		case o.phase == agentrt.PhaseRunning, o.phase == agentrt.PhaseError:
			// Only a record meant to run (error: meant to run, its container
			// not running) is bounced. Every one is halted first, so podman
			// confirms no container of it is left before the ticket is staged.
			return managerPlan{suspend: true, verb: resumeVerbFor(o.nextFresh)}, nil
		case o.phase == agentrt.PhaseSuspended, o.phase == agentrt.PhaseStopped:
			// Suspended or stopped on purpose (a stop, a new conversation, a
			// restore): the heal never starts it.
			return managerPlan{}, refused(fmt.Errorf("manager %q is %s, so the broker does not bounce it; `lever start` starts it", name, o.phase))
		}
		return managerPlan{}, unknown("the broker does not bounce it; run `lever start`")
	}
	return managerPlan{}, fmt.Errorf("%s: internal error: unknown manager intent %s", q.subject(), q.Intent)
}

// podmanPhaseStarting is podmanrt's phase for a record whose container is
// not running yet, within its starting window of the last start.
const podmanPhaseStarting = "starting"

// defaultStartingWait bounds the wait for a record in phase starting:
// podmanrt reads such a record as starting for two minutes after its start,
// then as error; the 30 s beyond that leave room for a slow podman.
var defaultStartingWait = RetryBudget{Attempts: 150, Interval: time.Second}

// observe reads the manager: its record and phase from one List, and from
// the record whether its next start is fresh.
func (r *run) observe(ctx context.Context, jp string) (managerObservation, error) {
	agents, err := r.d.ManagerVerbs.List(ctx, jp)
	if err != nil {
		return managerObservation{}, fmt.Errorf("%s: reading the manager's record: %s", r.subjectName(), termsafe.Sanitize(err.Error()))
	}
	o := managerObservation{}
	if a := agentrt.FindAgent(agents, r.app.Name); a != nil {
		o = managerObservation{present: true, phase: a.Phase, activity: a.Activity}
	}
	if r.d.ManagerRecord == nil {
		return o, nil
	}
	exists, fresh, err := r.d.ManagerRecord()
	if err != nil {
		return managerObservation{}, fmt.Errorf("%s: reading the manager's record: %s", r.subjectName(), termsafe.Sanitize(err.Error()))
	}
	if exists != o.present {
		return managerObservation{}, fmt.Errorf("%s: the manager's record changed while lever read it; nothing was changed. Run the command again", r.subjectName())
	}
	o.nextFresh = fresh
	return o, nil
}

// planObserved observes and plans, waiting out a record in phase starting
// once.
func (r *run) planObserved(ctx context.Context, jp string, q ManagerRequest) (managerObservation, managerPlan, error) {
	o, err := r.observe(ctx, jp)
	if err != nil {
		return o, managerPlan{}, err
	}
	p, err := planManager(q, r.app.Name, o)
	if err != nil || !p.waitStarting {
		return o, p, err
	}
	b := r.startingWait
	r.d.Log("%s: manager %q reads starting (a start that did not finish); waiting up to %s for podman to settle it", r.subjectName(), r.app.Name, time.Duration(b.Attempts)*b.Interval)
	werr := wait.For(ctx, b.spec("the manager's start to settle"), func(ctx context.Context) wait.Result {
		o, err = r.observe(ctx, jp)
		switch {
		case err != nil:
			return wait.NotYetErr(err)
		case o.phase == podmanPhaseStarting:
			return wait.NotYet(o.phase)
		}
		return wait.Ready()
	})
	if werr != nil {
		return o, managerPlan{}, fmt.Errorf("%s: manager %q stayed in phase starting; nothing was changed. Run `lever doctor`, then `lever start` again: %w", r.subjectName(), r.app.Name, werr)
	}
	p, err = planManager(q, r.app.Name, o)
	if err == nil && p.waitStarting {
		return o, managerPlan{}, fmt.Errorf("%s: manager %q reads starting again; nothing was changed", r.subjectName(), r.app.Name)
	}
	return o, p, err
}

// ensureUp brings the manager up for ManagerKeep and ManagerFresh. Only
// ManagerFresh deletes a record.
func (r *run) ensureUp(ctx context.Context, jp string, q ManagerRequest) (ManagerResult, error) {
	// Config errors fail fast, before anything is read or changed.
	task, err := ManagerTask(r.app)
	if err != nil {
		return ManagerResult{}, err
	}
	instructions, err := r.managerInstructions()
	if err != nil {
		return ManagerResult{}, err
	}
	// The read_only paths must be real directories reached through no symlink
	// before anything is acted on: under --fresh the delete runs before the
	// create, and refusing only at the create would discard the old session
	// and start none. The create checks again once the old manager is gone.
	if err := checkBeforeResume(r.app, r.subjectName()); err != nil {
		return ManagerResult{}, err
	}
	spec := managerSpec(r.app, jp, instructions)
	if spec.Image == "" {
		return ManagerResult{}, fmt.Errorf("%s: manager.image is not set in %s; nothing was changed. Set it (e.g. %s/lever-claude)",
			r.subjectName(), config.CanonicalName, imageref.Registry)
	}
	o, p, err := r.planObserved(ctx, jp, q)
	if err != nil {
		return ManagerResult{}, err
	}
	res := ManagerResult{Verb: p.verb.String()}
	if p.reshape {
		res.Verb = "reshape+" + res.Verb
	}
	r.progress = StartProgress(ctx, r.d, r.subjectName(), r.app.Name, "starting the manager's container")
	err = r.actUp(ctx, jp, o, p, spec, task)
	acted := p.verb != verbNone
	if err == nil {
		err = r.waitManagerLive(ctx, jp, acted)
	}
	r.progress.Stop()
	r.progress = nil
	res.Created = r.managerCreated
	if err != nil {
		return res, err
	}
	if !acted {
		r.warnKeptManager(ctx, jp)
	}
	return res, nil
}

// actUp makes the plan's change to the record. The gate after it confirms
// the container is up, so a kept running record over a dead container fails
// loudly there.
func (r *run) actUp(ctx context.Context, jp string, o managerObservation, p managerPlan, spec ManagerSpec, task string) error {
	sc := r.d.ManagerVerbs
	switch p.verb {
	case verbCreate:
		return r.create(ctx, spec, task)
	case verbDeleteCreate:
		if err := r.backupBeforeDelete(ctx, jp, o); err != nil {
			return fmt.Errorf("%s: --fresh: backing up manager %q's conversation failed, so the manager was NOT deleted (its record and conversation are kept): %w. Fix the cause and run `lever start --fresh` again, or run `lever start --fresh --no-backup` to discard the conversation without a backup", r.subjectName(), r.app.Name, err)
		}
		r.d.Log("%s: --fresh — deleting manager %q (phase %s) and its home, and starting FRESH (previous session discarded)", r.subjectName(), r.app.Name, agentrt.BoundedQuote(o.phase))
		if err := sc.Delete(ctx, r.app.Name, jp); err != nil {
			return fmt.Errorf("%s: --fresh: deleting manager %q failed, so nothing was created and no enrolment ticket was staged: %s. Run `lever start --fresh` again", r.subjectName(), r.app.Name, termsafe.Sanitize(err.Error()))
		}
		// What decides is the record, never the verb's answer: --fresh evicts a
		// session the operator no longer trusts, so "discarded" must be true
		// before a create follows.
		exists, _, err := r.d.ManagerRecord()
		if err != nil || exists {
			return fmt.Errorf("%s: --fresh: the delete of manager %q reported no error, but lever could not confirm its record is gone; nothing was created. Run `lever start --fresh` again", r.subjectName(), r.app.Name)
		}
		return r.create(ctx, spec, task)
	case verbResume, verbResumeTask:
		if o.phase == agentrt.PhaseError {
			noteExitBeforeResume(ctx, r.d, r.subjectName(), r.app.Name, p.verb == verbResumeTask)
		}
		if p.reshape {
			err := sc.Reshape(ctx, spec)
			if errors.Is(err, podmanrt.ErrManagerRunning) && o.phase == agentrt.PhaseError {
				// A container that did not run to the end of its start (a
				// killed lever, a killed podman) is left over the record:
				// the suspend removes it, and keeps the conversation.
				r.d.Log("%s: manager %q reads error over a container that did not finish starting; suspending it to clear the container (the conversation is kept)", r.subjectName(), r.app.Name)
				if err = sc.Suspend(ctx, r.app.Name, jp); err == nil {
					err = sc.Reshape(ctx, spec)
					// A ticket staged while that container was there is
					// not trusted: stage another.
					r.minted = false
				}
			}
			if err != nil {
				return fmt.Errorf("%s: writing the config into manager %q's record failed, so it was not resumed: %s", r.subjectName(), r.app.Name, termsafe.Sanitize(err.Error()))
			}
		}
		if err := r.ensureFreshBootstrap(ctx); err != nil {
			return err
		}
		if p.verb == verbResumeTask {
			r.d.Log("%s: manager %q was stopped, so it starts in a new claude session; the old conversation stays in its home (`lever attach`, then /resume)", r.subjectName(), r.app.Name)
		}
		if err := checkBeforeResume(r.app, r.subjectName()); err != nil {
			return refused(err)
		}
		if err := r.fenceFresh(p.verb); err != nil {
			return err
		}
		return resumeError(r.subjectName(), p.verb.String(), r.resume(ctx, jp, p.verb, task))
	}
	return nil
}

// fenceFresh runs Deps.FenceUnattendedSession before a resume whose next
// start is fresh; the caller has made sure no container of the manager is
// left. Any other resume continues the session it had, and needs nothing.
func (r *run) fenceFresh(v managerVerb) error {
	if v != verbResumeTask {
		return nil
	}
	if r.d.FenceUnattendedSession == nil {
		return fmt.Errorf("%s: internal error: no session fence is wired, so lever does not start the manager in a new session on its own", r.subjectName())
	}
	if err := r.d.FenceUnattendedSession(r.app.Name); err != nil {
		return fmt.Errorf("%s: recording the manager's new session for the contact gate failed, so it was not started: %w", r.subjectName(), err)
	}
	return nil
}

// resume runs the plan's resume: with the task for a record whose next
// start is fresh (none when task is empty), plain otherwise.
func (r *run) resume(ctx context.Context, jp string, v managerVerb, task string) error {
	if v == verbResumeTask && task != "" {
		return r.d.ManagerVerbs.ResumeTask(ctx, r.app.Name, jp, task)
	}
	// An empty-task verbResumeTask is still a fresh start (the record's next
	// start says so), and fenceFresh fenced it like any other.
	return r.d.ManagerVerbs.Resume(ctx, r.app.Name, jp)
}

// create makes the manager's record and starts it in a fresh session with
// task, once the enrolment ticket is staged. The fresh session is recorded
// (Deps.BeginSession) only when the record was created.
func (r *run) create(ctx context.Context, spec ManagerSpec, task string) error {
	// The second read_only host check: after a --fresh delete the manager that
	// might have held the tree writable is gone, so this is the look the
	// create can rely on.
	if err := r.app.PrepareManagerReadOnlyHost(); err != nil {
		return fmt.Errorf("%s: %w", r.subjectName(), err)
	}
	// shared_folders: hard links out of a folder are checked when the
	// manager's protection begins.
	if err := r.app.CheckSharedFolderLinks(); err != nil {
		return fmt.Errorf("%s: %w", r.subjectName(), err)
	}
	// So are a template cache's: the walk reads every file, so say so first.
	if dirs := r.app.TemplateCacheDirs(); len(dirs) > 0 {
		r.d.Log("%s: checking template cache(s) %s for hard links that leave them (slow on a large cache)", r.subjectName(), strings.Join(dirs, ", "))
	}
	if err := r.app.CheckTemplateCacheLinks(); err != nil {
		return fmt.Errorf("%s: %w", r.subjectName(), err)
	}
	if err := r.ensureFreshBootstrap(ctx); err != nil {
		return err
	}
	var commit func() error
	if r.d.BeginSession != nil {
		commit = r.d.BeginSession(r.app.Name)
	}
	if err := r.d.ManagerVerbs.StartManager(ctx, spec, task); err != nil {
		if errors.Is(err, podmanrt.ErrMountMismatch) {
			return refused(fmt.Errorf("%s: %w", r.subjectName(), err))
		}
		return fmt.Errorf("%s: creating manager %q failed: %s", r.subjectName(), r.app.Name, termsafe.Sanitize(err.Error()))
	}
	r.managerCreated = true
	if commit != nil {
		if err := commit(); err != nil {
			r.d.Log("%s: could not record the manager's fresh session (%v); contacts cannot post to it until the next fresh start", r.subjectName(), err)
		}
	}
	return nil
}

// backupSuspendTimeout bounds the suspend before a backup: a hung one costs
// only a copy taken while the manager runs.
const backupSuspendTimeout = 60 * time.Second

// backupBeforeDelete runs Deps.BackupManagerConversation before a delete. A
// running record is suspended first, so the copy is the conversation as it
// ends; a failed backup resumes a record it suspended, which is then kept.
func (r *run) backupBeforeDelete(ctx context.Context, jp string, o managerObservation) error {
	if r.d.BackupManagerConversation == nil {
		return nil
	}
	suspended := false
	if o.phase == agentrt.PhaseRunning {
		sctx, cancel := context.WithTimeout(ctx, backupSuspendTimeout)
		if err := r.d.ManagerVerbs.Suspend(sctx, r.app.Name, jp); err != nil {
			r.d.Log("conversation: could not suspend manager %q before the backup (%s); copying it while it runs", r.app.Name, termsafe.Sanitize(err.Error()))
		} else {
			suspended = true
		}
		cancel()
	}
	err := r.d.BackupManagerConversation(ctx, &agentrt.Agent{Slug: r.app.Name, Phase: o.phase, Activity: o.activity})
	if err != nil && suspended {
		err = r.resumeAfterFailure(ctx, jp, err, "")
	}
	return err
}

// readPhase is one reading of the manager's phase; "" when it has no
// record.
func (r *run) readPhase(ctx context.Context, jp string) (string, error) {
	agents, err := r.d.ManagerVerbs.List(ctx, jp)
	if err != nil {
		return "", err
	}
	if a := agentrt.FindAgent(agents, r.app.Name); a != nil {
		return a.Phase, nil
	}
	return "", nil
}

// suspendForSwap suspends the running manager and confirms it reads
// suspended: podman's suspend returns once the container is gone.
func (r *run) suspendForSwap(ctx context.Context, jp, why string) error {
	r.d.Log("conversation: suspending manager %q to %s", r.app.Name, why)
	if err := r.d.ManagerVerbs.Suspend(ctx, r.app.Name, jp); err != nil {
		return fmt.Errorf("suspending the manager failed, nothing was changed: %s", termsafe.Sanitize(err.Error()))
	}
	return nil
}

// confirmSuspended fails unless the manager reads suspended.
func (r *run) confirmSuspended(ctx context.Context, jp string) error {
	phase, err := r.readPhase(ctx, jp)
	if err != nil {
		return fmt.Errorf("could not read whether the manager suspended; nothing was changed: %s", termsafe.Sanitize(err.Error()))
	}
	if phase != agentrt.PhaseSuspended {
		return fmt.Errorf("the manager reads %s, not suspended; nothing was changed", agentrt.BoundedQuote(phase))
	}
	return nil
}

// swapConversation is ManagerRestore: the record is suspended if it runs,
// the caller's swap runs with no agent process, and the manager is resumed
// and gated. Up to the end of the swap a failure resumes a manager this call
// suspended; after it the manager is resumed only by the plan, and a failure
// leaves it suspended.
func (r *run) swapConversation(ctx context.Context, jp string, q ManagerRequest) (res ManagerResult, err error) {
	o, err := r.observe(ctx, jp)
	if err != nil {
		return res, fmt.Errorf("%w; bring the instance up first (`lever start --no-attach`)", err)
	}
	p, err := planManager(q, r.app.Name, o)
	if err != nil {
		return res, err
	}
	suspended, swapped := false, false
	if p.suspend {
		if err := r.suspendForSwap(ctx, jp, "swap its transcripts"); err != nil {
			return res, err
		}
		suspended = true
	}
	defer func() {
		if err != nil && suspended && !swapped {
			how := ""
			if q.ResumeHow != nil {
				how = q.ResumeHow()
			}
			err = r.resumeAfterFailure(ctx, jp, err, how)
		}
	}()
	if err := r.confirmSuspended(ctx, jp); err != nil {
		return res, err
	}
	if err := q.WhileSuspended(ctx); err != nil {
		return res, err
	}
	swapped = true
	if err := checkBeforeResume(r.app, r.subjectName()); err != nil {
		return res, refused(fmt.Errorf("%w; the conversation is restored, but the manager stays suspended: fix that, then run `lever start`", err))
	}
	res.Verb = p.verb.String()
	if err := r.d.ManagerVerbs.Resume(ctx, r.app.Name, jp); err != nil {
		return res, resumeError(r.subjectName(), "resume", err)
	}
	return res, r.gateResumed(ctx, jp)
}

// resumeAfterFailureTimeout bounds resumeAfterFailure, which runs on its own
// context: the caller's may be what was cancelled.
const resumeAfterFailureTimeout = 90 * time.Second

// resumeAfterFailure resumes a manager this call suspended, after cause,
// through the host check. how names the conversation it continues ("" leaves
// it out). No liveness gate follows: podman's start already confirmed the
// container runs with the planned mounts.
func (r *run) resumeAfterFailure(ctx context.Context, jp string, cause error, how string) error {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), resumeAfterFailureTimeout)
	defer cancel()
	if gerr := checkBeforeResume(r.app, r.subjectName()); gerr != nil {
		return fmt.Errorf("%w; the manager stays suspended: %w", cause, gerr)
	}
	if rerr := r.d.ManagerVerbs.Resume(rctx, r.app.Name, jp); rerr != nil {
		if errors.Is(rerr, podmanrt.ErrMountMismatch) {
			return fmt.Errorf("%w; resuming the manager after that failed its mount check, and it stays suspended: %w", cause, refused(rerr))
		}
		return fmt.Errorf("%w; the manager is suspended and resuming it failed (%s): run `lever start`", cause, termsafe.Sanitize(rerr.Error()))
	}
	if how != "" {
		how = " " + how
	}
	return fmt.Errorf("%w; the manager was resumed%s", cause, how)
}

// newSession is ManagerNewSession. Up to the stop every failure resumes the
// manager, when this call suspended it, on its own conversation. After the
// stop no resume can continue the old session, so a failure leaves the
// manager stopped, marked ErrSessionEnded.
func (r *run) newSession(ctx context.Context, jp string, q ManagerRequest) (res ManagerResult, err error) {
	o, err := r.observe(ctx, jp)
	if err != nil {
		return res, fmt.Errorf("%w; nothing was changed", err)
	}
	p, err := planManager(q, r.app.Name, o)
	if err != nil {
		return res, err
	}
	suspended, stopped := false, false
	if p.suspend {
		if err := r.suspendForSwap(ctx, jp, "back up its conversation"); err != nil {
			return res, err
		}
		suspended = true
	}
	defer func() {
		if err != nil && suspended && !stopped {
			err = r.resumeAfterFailure(ctx, jp, err, "on its own conversation")
		}
	}()
	if err := r.confirmSuspended(ctx, jp); err != nil {
		return res, err
	}
	if err := q.WhileSuspended(ctx); err != nil {
		return res, err
	}
	ended := func(err error) error { return markedError{err, ErrSessionEnded} }
	r.d.Log("conversation: stopping manager %q to end its session", r.app.Name)
	if serr := r.d.ManagerVerbs.Stop(ctx, r.app.Name, jp); serr != nil {
		// A stop is a record write once the container is gone: read which
		// side of it the record is on.
		switch phase, rerr := r.readPhase(ctx, jp); {
		case rerr == nil && phase == agentrt.PhaseSuspended:
			return res, fmt.Errorf("stopping the manager failed, so its session was not ended: %s", termsafe.Sanitize(serr.Error()))
		case rerr == nil && phase == agentrt.PhaseStopped:
			// It landed.
		default:
			stopped = true
			return res, ended(fmt.Errorf("stopping the manager failed (%s), and lever cannot tell whether its session ended; it started nothing. Run `lever start`", termsafe.Sanitize(serr.Error())))
		}
	}
	stopped = true
	commit, err := q.BeginSession()
	if err != nil {
		return res, ended(fmt.Errorf("recording the new session failed: %w", err))
	}
	if err := checkBeforeResume(r.app, r.subjectName()); err != nil {
		return res, ended(refused(err))
	}
	r.d.Log("conversation: starting manager %q in a new session", r.app.Name)
	res.Verb = p.verb.String()
	if err := r.resume(ctx, jp, verbResumeTask, q.Task); err != nil {
		// Not ResumeFailed: its exit code and its "conversation kept" are not
		// true once the old session has ended.
		if errors.Is(err, podmanrt.ErrMountMismatch) {
			return res, ended(refused(err))
		}
		return res, ended(fmt.Errorf("starting the manager failed: %s", termsafe.Sanitize(err.Error())))
	}
	if err := commit(); err != nil {
		r.d.Log("conversation: warning: the new session was not recorded on a skill (%v); contacts cannot post to the manager until it next starts fresh", err)
	}
	if err := r.gateResumed(ctx, jp); err != nil {
		return res, ended(err)
	}
	return res, nil
}

// parkSuspendTimeout bounds ManagerPark: a hung podman must not keep the
// operator from powering off.
const parkSuspendTimeout = 60 * time.Second

// park is ManagerPark: one halt, unless the manager reads stopped or has no
// record. A reading podman cannot give counts as a record in an unknown
// phase (the record file alone says whether its next start is fresh): the
// halt still goes out.
func (r *run) park(ctx context.Context, jp string) (ManagerResult, error) {
	sctx, cancel := context.WithTimeout(ctx, parkSuspendTimeout)
	defer cancel()
	o, err := r.observe(sctx, jp)
	if err != nil {
		o = managerObservation{present: true}
		if r.d.ManagerRecord != nil {
			if exists, fresh, rerr := r.d.ManagerRecord(); rerr == nil {
				o.present, o.nextFresh = exists, fresh
			}
		}
	}
	p, err := planManager(ManagerRequest{Intent: ManagerPark}, r.app.Name, o)
	if err != nil || p.verb == verbNone {
		return ManagerResult{}, err
	}
	verb, err := r.halt(sctx, jp, o.nextFresh)
	return ManagerResult{Verb: verb}, err
}

// halt removes the manager's container, confirmed by podman: a stop when
// its next start is fresh, so it stays fresh, else a suspend. It names the
// verb it used.
func (r *run) halt(ctx context.Context, jp string, nextFresh bool) (string, error) {
	if nextFresh {
		return "stop", r.d.ManagerVerbs.Stop(ctx, r.app.Name, jp)
	}
	return "suspend", r.d.ManagerVerbs.Suspend(ctx, r.app.Name, jp)
}

// reenrol is ManagerReenrol: the halt of the record, then the ticket, then
// the host check and the resume. The ticket is staged only once podman
// confirmed the previous container gone, so only the container this resume
// starts can redeem it.
//
// The lock is released once the resume returned, before the liveness gate,
// which can wait minutes on claude: the broker's heal must not keep the
// operator's commands out that long. podman's start already checked the
// container's mounts, and what runs after the release only reads.
func (r *run) reenrol(ctx context.Context, jp string, q ManagerRequest, release func()) (res ManagerResult, err error) {
	o, err := r.observe(ctx, jp)
	if err != nil {
		return res, err
	}
	p, err := planManager(q, r.app.Name, o)
	if err != nil {
		return res, err
	}
	task := ""
	if p.verb == verbResumeTask {
		if task, err = ManagerTask(r.app); err != nil {
			return res, err
		}
	}
	// A fail-fast look before anything changes; the check that counts runs
	// again once the old container is gone.
	if err := checkBeforeResume(r.app, r.subjectName()); err != nil {
		return res, refused(err)
	}
	halted, err := r.halt(ctx, jp, o.nextFresh)
	res.Verb = halted + "+" + p.verb.String()
	if err != nil {
		return res, fmt.Errorf("%s: %s of manager %q failed, so no ticket was staged: %s", r.subjectName(), halted, r.app.Name, termsafe.Sanitize(err.Error()))
	}
	again := func(cause error) error {
		if o.phase == agentrt.PhaseRunning {
			return r.resumeAfterFailure(ctx, jp, cause, "on its own conversation")
		}
		return cause
	}
	if err := q.StageTicket(ctx); err != nil {
		return res, again(err)
	}
	if err := checkBeforeResume(r.app, r.subjectName()); err != nil {
		return res, refused(fmt.Errorf("%w; the manager stays halted: fix that, then run `lever start`", err))
	}
	// The halt confirmed the old container gone.
	if err := r.fenceFresh(p.verb); err != nil {
		return res, err
	}
	if err := r.resume(ctx, jp, p.verb, task); err != nil {
		if errors.Is(err, podmanrt.ErrMountMismatch) {
			return res, refused(fmt.Errorf("%s: %s failed: %w", r.subjectName(), res.Verb, err))
		}
		return res, fmt.Errorf("%s: %s failed: %s", r.subjectName(), res.Verb, termsafe.Sanitize(err.Error()))
	}
	release()
	return res, r.gateResumed(ctx, jp)
}

// gateResumed is the full liveness gate for a manager this call resumed: a
// resume's claude is waited on to its session start.
func (r *run) gateResumed(ctx context.Context, jp string) error {
	err := gateManagerLive(ctx, r.d, r.managerLive, r.app.Name, jp, r.subjectName(), nil, gateOpts{})
	return withExitHint(ctx, r.d, err, r.app.Name)
}

// resumeError maps a failed manager resume to the error its caller reports:
// a post-start mount mismatch is a refusal (the container was removed and
// the record is as it was); anything else is ResumeFailed. nil stays nil.
func resumeError(subject, verb string, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, podmanrt.ErrMountMismatch):
		return refused(fmt.Errorf("%s: %s of the manager: %w", subject, verb, err))
	}
	return ResumeFailed(verb, err)
}
