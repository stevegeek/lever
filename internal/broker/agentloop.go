package broker

import (
	"context"
	"regexp"
	"sync"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
)

// The agents loop. Once a minute it reads the hub's records of the spawned
// agents and, for each active one:
//
//  1. notes when it began waiting at its prompt (WaitingSince in the agent
//     list, which the remote proxy turns into a content-free "waiting for
//     you" push to operator logins);
//  2. suspends it once it has waited longer than its template's
//     idle_suspend;
//  3. once an hour asks DailyBackup to back up its conversation if it ran
//     since its last backup (DailyBackup takes one when the newest is a day
//     old);
//  4. past its deadline (its template's max_runtime, deadline.go), stops it
//     or destroys it as on_deadline says.
//
// Waiting is what the agent reports to the hub, so it is only ever a hint:
// its one action is suspend, which keeps the conversation and which any
// resume or wake undoes. The deadline is the broker's own record and clock,
// so it alone may stop or destroy. The loop never starts an agent.

// agentLoopListTimeout bounds the hub read of one pass.
const agentLoopListTimeout = 30 * time.Second

// dailyBackupEvery is how often the loop offers DailyBackup the agents that
// ran; DailyBackup itself decides whether a backup is due.
const dailyBackupEvery = time.Hour

// maxWaitingAge bounds how far back a hub's last-activity time is believed
// for WaitingSince: an older one (a clock fault, or a record an agent wrote)
// is read as "since this pass".
const maxWaitingAge = 7 * 24 * time.Hour

type agentWatch struct {
	mu           sync.Mutex
	waitingSince map[string]time.Time
	// ran: agents seen running since their last daily backup.
	ran        map[string]bool
	lastBackup time.Time
	// destroying: deadline destroys under way, each in its own goroutine
	// (deadlineJobs), so a slow backup or archive never holds up the pass;
	// retryAt: when a deadline destroy that did not finish may run again.
	destroying map[string]bool
	retryAt    map[string]time.Time
	// phases is the phase and start time of each agent at the last pass,
	// for the event log's ERROR (logCrashes); nil before the first pass.
	phases map[string]agentPass
}

// agentPass is what logCrashes remembers of an agent from one pass.
type agentPass struct {
	phase   string
	started time.Time
}

func (w *agentWatch) waiting(name string) *time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	t, ok := w.waitingSince[name]
	if !ok {
		return nil
	}
	return &t
}

// agentLoopEnabled: with templates, or with an agent that has a deadline (its
// template may have been removed since; the deadline still holds).
func (b *Broker) agentLoopEnabled() bool {
	if b.runtime == nil {
		return false
	}
	if b.activity != nil && b.events != nil {
		return true // the event log's ERROR (logCrashes)
	}
	if len(b.workers.templateList()) > 0 {
		return true
	}
	for _, rec := range b.workers.recordList() {
		if rec.State == AgentActive && !rec.Deadline.IsZero() {
			return true
		}
	}
	return false
}

func (b *Broker) runAgentLoop(ctx context.Context) {
	t := time.NewTicker(b.agentLoopEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			b.agentsPass(ctx)
		}
	}
}

// agentsPass is one pass of the loop.
func (b *Broker) agentsPass(ctx context.Context) {
	lctx, cancel := context.WithTimeout(ctx, agentLoopListTimeout)
	agents, err := b.runtime.List(lctx, b.instanceProject)
	cancel()
	if err != nil {
		return // the next pass reads again; nothing acts on a failed read
	}
	b.settleRuns(ctx, agents)
	b.logCrashes(agents)
	b.checkUnanswered(agents)
	bySlug := make(map[string]agentrt.Agent, len(agents))
	for _, a := range agents {
		bySlug[a.Slug] = a
	}
	now := b.now()
	var suspend, stop, destroy []string
	w := &b.agentWatch
	w.mu.Lock()
	if w.waitingSince == nil {
		w.waitingSince, w.ran = map[string]time.Time{}, map[string]bool{}
	}
	active := map[string]bool{}
	for _, rec := range b.workers.recordList() {
		if rec.State != AgentActive {
			continue
		}
		active[rec.Name] = true
		a, found := bySlug[rec.Name]
		phase := agentrt.PhaseLabel(a.Phase)
		switch deadlineAction(rec, now, found && liveForDeadline(phase, a)) {
		case OnDeadlineDestroy:
			destroy = append(destroy, rec.Name)
			delete(w.waitingSince, rec.Name)
			continue
		case OnDeadlineStop:
			stop = append(stop, rec.Name)
			delete(w.waitingSince, rec.Name)
			continue
		}
		if rec.IsCommand() {
			// No prompt to wait at, and no conversation to back up.
			continue
		}
		if !found || agentrt.RunningContainerDown(phase, a.ContainerStatus) {
			delete(w.waitingSince, rec.Name)
			continue
		}
		if phase == agentrt.PhaseRunning {
			w.ran[rec.Name] = true
		}
		idle := idleAtPrompt(phase, agentrt.ActivityLabel(a.Activity))
		if phase != agentrt.PhaseRunning || idle == nil || !*idle {
			delete(w.waitingSince, rec.Name)
			continue
		}
		since, had := w.waitingSince[rec.Name]
		if !had {
			since = now
			if lae := a.LastActivityEvent; !lae.IsZero() && !lae.After(now) && now.Sub(lae) < maxWaitingAge {
				since = lae.UTC()
			}
			w.waitingSince[rec.Name] = since
		}
		if t, ok := b.workers.templateOfRecord(rec.Name); ok && t.IdleSuspend > 0 && now.Sub(since) >= t.IdleSuspend {
			suspend = append(suspend, rec.Name)
		}
	}
	// Forget agents that are no longer active (destroyed, or a new jail).
	for name := range w.waitingSince {
		if !active[name] {
			delete(w.waitingSince, name)
		}
	}
	for name := range w.ran {
		if !active[name] {
			delete(w.ran, name)
		}
	}
	var backup []string
	if b.dailyBackup != nil && now.Sub(w.lastBackup) >= dailyBackupEvery {
		w.lastBackup = now
		for name := range w.ran {
			backup = append(backup, name)
		}
	}
	w.mu.Unlock()

	for _, name := range suspend {
		b.idleSuspend(ctx, name)
	}
	for _, name := range stop {
		b.deadlineStop(ctx, name)
	}
	for _, name := range destroy {
		b.startDeadlineDestroy(ctx, name, now)
	}
	for _, name := range backup {
		b.dailyBackupOf(ctx, name)
	}
}

// logCrashes logs an ERROR event for each podman agent whose phase became
// error since the last pass, or that reads error over a newer start than at
// the last pass: an agent resumed and dead again between two passes is a
// second crash. The first pass after a broker start logs one
// for an agent already in error unless its record's newest event is an
// ERROR logged since the agent's last start: that crash is logged already.
// A crash after a resume that the broker missed while it restarted (a
// lever start restarts it) is still logged. The phase and the container
// status come from the record and podman, which no agent sets.
func (b *Broker) logCrashes(agents []agentrt.Agent) {
	if b.activity == nil || b.events == nil {
		return
	}
	w := &b.agentWatch
	w.mu.Lock()
	first, prev := w.phases == nil, w.phases
	w.phases = make(map[string]agentPass, len(agents))
	type crash struct {
		name, status string
		started      time.Time
	}
	var crashed []crash
	for _, a := range agents {
		if !b.eventLogWired() {
			continue
		}
		phase := agentrt.PhaseLabel(a.Phase)
		w.phases[a.Slug] = agentPass{phase, a.StartedAt}
		was := prev[a.Slug]
		if phase == agentrt.PhaseError && (first || was.phase != agentrt.PhaseError || !was.started.Equal(a.StartedAt)) {
			crashed = append(crashed, crash{a.Slug, a.ContainerStatus, a.StartedAt})
		}
	}
	w.mu.Unlock()
	for _, c := range crashed {
		id, _, ok := b.activity.Record(c.name)
		if !ok || id == "" {
			continue
		}
		if first {
			last, err := b.events.ForLimit(id, "", false, 1)
			if err != nil {
				continue
			}
			if len(last) == 1 && last[0]["status"] == EventError {
				if at, ok := eventTime(last[0]); !ok || !at.Before(c.started) {
					continue
				}
			}
		}
		b.logAgentEvent(AgentEvent{AgentID: id, Agent: c.name, Status: EventError,
			Message: crashMessage(c.status), Source: EventSourceLever})
	}
}

// exitedRE reads the exit status from podman's container status text
// ("Exited (0) 5 seconds ago").
var exitedRE = regexp.MustCompile(`^Exited \(([0-9]{1,3})\)`)

// crashMessage is the ERROR event's text for an agent that stopped while it
// should run: Claude's exit status when podman's status names one. A
// Claude that exited 0 ended its session, which is not an error of its own,
// but the agent is still down when it should run.
func crashMessage(containerStatus string) string {
	m := exitedRE.FindStringSubmatch(containerStatus)
	switch {
	case m == nil:
		return "the agent's container stopped while it should be running"
	case m[1] == "0":
		return "the agent's container stopped while it should be running: Claude exited (status 0)"
	}
	return "the agent's container stopped with an error (exit status " + m[1] + ")"
}

// idleSuspend suspends name if, under its lock and on a fresh read, it is
// still an active spawned agent running and waiting at its prompt. A busy
// lock (a verb under way) skips it until the next pass.
func (b *Broker) idleSuspend(ctx context.Context, name string) {
	unlock, ok := b.tryLockWorker(name)
	if !ok {
		return
	}
	defer unlock()
	if rec, ok := b.workers.record(name); !ok || rec.State != AgentActive {
		return
	}
	lctx, cancel := context.WithTimeout(ctx, agentLoopListTimeout)
	agents, err := b.runtime.List(lctx, b.instanceProject)
	cancel()
	if err != nil {
		return
	}
	for _, a := range agents {
		if a.Slug != name {
			continue
		}
		phase := agentrt.PhaseLabel(a.Phase)
		idle := idleAtPrompt(phase, agentrt.ActivityLabel(a.Activity))
		if phase != agentrt.PhaseRunning || agentrt.RunningContainerDown(phase, a.ContainerStatus) || idle == nil || !*idle {
			return
		}
		sctx, cancel := context.WithTimeout(ctx, agentLoopListTimeout)
		err := b.runtime.Suspend(sctx, name, b.instanceProject)
		cancel()
		if err != nil {
			// The runtime's text can echo the container env: it stays in
			// the audit log, which is the operator's.
			b.audit("agent", "broker", "error", "idle suspend "+name+": "+err.Error())
			return
		}
		b.agentWatch.mu.Lock()
		delete(b.agentWatch.waitingSince, name)
		b.agentWatch.mu.Unlock()
		b.audit("agent", "broker", "allow", "idle suspend "+name+": waited at its prompt past its template's idle_suspend")
		return
	}
}

// dailyBackupOf asks DailyBackup for name under its lock, so no destroy or
// other verb runs during the capture; a busy lock skips it until the next
// round.
func (b *Broker) dailyBackupOf(ctx context.Context, name string) {
	unlock, ok := b.tryLockWorker(name)
	if !ok {
		return
	}
	defer unlock()
	if rec, ok := b.workers.record(name); !ok || rec.State != AgentActive {
		return
	}
	// A capture under way (a destroy's, or another's) skips this one until
	// the next round: the daily backup never queues.
	if b.captureSem != nil {
		select {
		case b.captureSem <- struct{}{}:
		default:
			return
		}
		defer func() { <-b.captureSem }()
	}
	id, err := b.dailyBackup(ctx, name)
	if err != nil {
		b.audit("agent", "broker", "error", "daily backup of "+name+": "+err.Error())
		return
	}
	if id == "" {
		return // not due yet: it stays marked as having run
	}
	b.agentWatch.mu.Lock()
	delete(b.agentWatch.ran, name)
	b.agentWatch.mu.Unlock()
	b.audit("agent", "broker", "allow", "daily backup of "+name+": "+id)
}

// capture runs one conversation capture when no other runs, waiting for its
// turn as long as ctx allows.
func (b *Broker) capture(ctx context.Context, do func() (string, error)) (string, error) {
	if b.captureSem == nil {
		return do()
	}
	select {
	case b.captureSem <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	defer func() { <-b.captureSem }()
	return do()
}
