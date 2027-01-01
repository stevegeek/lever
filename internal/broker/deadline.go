package broker

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/cmdrun"
)

// A template's max_runtime: each agent spawned from it gets a deadline, its
// spawn time plus max_runtime, fixed in its record (AgentRecord.Deadline).
// Past it:
//
//   - every start, resume and wake through the broker is refused
//     (admitWorker, ReasonPastDeadline), so only a destroy is left;
//   - the agents loop stops a running agent (on_deadline: stop), again on
//     every pass, so a wake that reached the hub some other way lasts at
//     most a pass; or destroys it as a destroy with stop does, conversation
//     backup and on_destroy included (on_deadline: destroy).
//
// The deadline is the broker's own clock and record, never anything the
// agent reports.

// ErrPastDeadline refuses a start, resume or wake of an agent past its
// deadline.
var ErrPastDeadline = errors.New("past its template's max_runtime")

// brokerActor names the broker itself in the audit log, for what its own
// loops do (idle suspend, the deadline).
const brokerActor = "broker"

// pastDeadline is ErrPastDeadline, with the agent and its deadline, when name
// is a spawned agent past its deadline.
func (b *Broker) pastDeadline(name string) error {
	rec, ok := b.workers.record(name)
	if !ok || rec.Deadline.IsZero() || b.now().Before(rec.Deadline) {
		return nil
	}
	return fmt.Errorf("%s is %w (its deadline was %s); it may only be destroyed", name, ErrPastDeadline, rec.Deadline.UTC().Format(time.RFC3339))
}

// deadlineAction is what the agents loop does with an active agent at now:
// "" (nothing), OnDeadlineStop or OnDeadlineDestroy. live is whether the hub
// shows it running or coming up.
func deadlineAction(rec AgentRecord, now time.Time, live bool) string {
	if rec.Deadline.IsZero() || now.Before(rec.Deadline) || rec.Run != nil {
		return ""
	}
	if rec.OnDeadline == OnDeadlineDestroy {
		return OnDeadlineDestroy
	}
	if live {
		return OnDeadlineStop
	}
	return ""
}

// on_deadline values, as config.OnDeadlineStop and config.OnDeadlineDestroy.
const (
	OnDeadlineStop    = "stop"
	OnDeadlineDestroy = "destroy"
)

// deadlineStop stops name if, under its lock, it is still an active agent
// past its deadline. A busy lock skips it until the next pass.
func (b *Broker) deadlineStop(ctx context.Context, name string) {
	unlock, ok := b.tryLockWorker(name)
	if !ok {
		return
	}
	defer unlock()
	rec, ok := b.workers.record(name)
	if !ok || rec.State != AgentActive || b.pastDeadline(name) == nil {
		return
	}
	sctx, cancel := context.WithTimeout(ctx, agentLoopListTimeout)
	var err error
	if rec.IsCommand() {
		err = b.endRun(sctx, name, cmdrun.EndedDeadline)
	} else {
		err = b.stopAndConfirm(sctx, name)
	}
	cancel()
	if err != nil {
		// The runtime's text can echo the container env: it stays in the
		// audit log, which is the operator's.
		b.audit("agent", brokerActor, "error", "deadline stop "+name+": "+err.Error())
		return
	}
	b.agentWatch.mu.Lock()
	delete(b.agentWatch.waitingSince, name)
	b.agentWatch.mu.Unlock()
	b.audit("agent", brokerActor, "allow", "deadline stop "+name+": past its template's max_runtime ("+rec.Deadline.UTC().Format(time.RFC3339)+")")
}

// deadlineRetry is how long a deadline destroy that did not finish waits
// before the next try: a backup that keeps failing is not retried, and
// audited, every minute.
const deadlineRetry = 10 * time.Minute

// startDeadlineDestroy runs deadlineDestroy for name in its own goroutine,
// unless one is under way or a failed one is waiting out deadlineRetry.
func (b *Broker) startDeadlineDestroy(ctx context.Context, name string, now time.Time) {
	w := &b.agentWatch
	w.mu.Lock()
	if w.destroying == nil {
		w.destroying, w.retryAt = map[string]bool{}, map[string]time.Time{}
	}
	if w.destroying[name] || now.Before(w.retryAt[name]) {
		w.mu.Unlock()
		return
	}
	w.destroying[name] = true
	w.mu.Unlock()
	b.deadlineJobs.Add(1)
	go func() {
		defer b.deadlineJobs.Done()
		ok := b.deadlineDestroy(ctx, name)
		w.mu.Lock()
		defer w.mu.Unlock()
		delete(w.destroying, name)
		if ok {
			delete(w.retryAt, name)
		} else {
			w.retryAt[name] = now.Add(deadlineRetry)
		}
	}()
}

// deadlineDestroy destroys name as a destroy with stop does, and reports
// whether it is gone. Its answer goes to the audit log only: destroyAgent
// audits every outcome itself.
func (b *Broker) deadlineDestroy(ctx context.Context, name string) bool {
	if b.pastDeadline(name) == nil {
		return true
	}
	cw := newCaptureWriter()
	b.destroyAgent(ctx, cw, DestroyRequest{Name: name, Stop: true}, brokerActor)
	if cw.code != 0 && cw.code != 200 {
		// Busy, the hub could not be read, or the backup failed.
		return false
	}
	b.audit("agent", brokerActor, "allow", "deadline destroy "+name+": past its template's max_runtime")
	return true
}

// liveForDeadline is whether phase counts as running for on_deadline: stop.
func liveForDeadline(phase string, a agentrt.Agent) bool {
	return phase == agentrt.PhaseRunning || comingUp(phase) || agentrt.ContainerLive(a.ContainerStatus)
}
