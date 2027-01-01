package podmanrt

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/jail"
)

// maxMessageBody is a last bound on one body. The message store refuses a
// larger message first (stage 1); this only keeps a caller that skipped it
// from streaming without end into a pane. A message is refused whole, never
// cut.
const maxMessageBody = 1 << 20

// MinDeliverWait is the least deadline a caller must give a delivery to a
// running agent: the runtime reserves part of it for the paste and waits for
// claude's readiness in the rest. A shorter one fails the delivery as
// agentrt.ErrNotReady before the runtime asks (T2067: the shared-room feed
// gave 8 s).
const MinDeliverWait = 20 * time.Second

// Timings of the wait for claude's readiness before a paste. Variables so
// tests can shorten them.
var (
	// readyWindowMax is one in-container wait. AwaitClaudeReady's exec has
	// 8 s in the guest, and each poll forks a few programs, so one window
	// stays well under that.
	readyWindowMax = 4 * time.Second
	// readyReserve is what the wait leaves of the caller's deadline for
	// the paste itself.
	readyReserve = 15 * time.Second
	// readyPace is the least time between two waits, so a wait that comes
	// back at once (a gone pane, a failed exec) is no busy loop.
	readyPace = time.Second
	// defaultMessageTimeout is the whole send's deadline when the caller
	// set none.
	defaultMessageTimeout = time.Minute
)

// Message pastes o.Body into the agent's claude pane (see jail.DeliverPane
// and NOTICE).
//
// One delivery at a time runs per agent (paneLock): two pastes that land
// before either Enter would merge into one turn. Under that lock it finds
// the running container, waits for claude's readiness until the caller's
// deadline less readyReserve, and pastes in one exec.
//
// Errors: agentrt.ErrNotRunning, ErrNotReady (ErrQuestion included) and
// ErrNotDelivered mean nothing was pasted. agentrt.ErrDeliveryUnknown means the text may be in
// the prompt; it must never be retried. o.Project is the caller's project
// key and is not used: the runtime serves Config.Project.
func (r *Runtime) Message(ctx context.Context, o agentrt.MsgOpts) error {
	name, err := messageTarget(o.To)
	if err != nil {
		return err
	}
	switch {
	case o.Body == "":
		return fmt.Errorf("podmanrt: message to %s: an empty body: %w", name, agentrt.ErrNotDelivered)
	case len(o.Body) > maxMessageBody:
		return fmt.Errorf("podmanrt: message to %s: the body is over %d bytes: %w", name, maxMessageBody, agentrt.ErrNotDelivered)
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultMessageTimeout)
		defer cancel()
	}

	// The record first: an agent that should not run gets no exec at all.
	rec, ok, err := r.c.Store.Get(name)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("podmanrt: message to %s: no such agent: %w", name, agentrt.ErrNotRunning)
	}
	if rec.Desired != DesiredRunning {
		return fmt.Errorf("podmanrt: message to %s: the agent is %s: %w", name, rec.Desired, agentrt.ErrNotRunning)
	}

	cname := ContainerName(r.c.Project, name)
	unlock, err := paneLock(ctx, cname)
	if err != nil {
		return fmt.Errorf("podmanrt: message to %s: waiting for an earlier delivery: %w", name, agentrt.ErrNotDelivered)
	}
	defer unlock()

	id, err := r.runningContainer(ctx, rec, cname)
	if err != nil {
		return fmt.Errorf("podmanrt: message to %s: %w", name, err)
	}
	probe := jail.AgentProbe{R: r.c.Runner}
	if err := awaitReady(ctx, probe, id); err != nil {
		if errors.Is(err, agentrt.ErrNotReady) {
			// A question before claude's start hook has run: say so.
			if asks, aerr := probe.AsksQuestion(ctx, id); aerr == nil && asks {
				err = agentrt.ErrQuestion
			}
		}
		return fmt.Errorf("podmanrt: message to %s: %w", name, err)
	}
	res, err := probe.DeliverPane(ctx, id, nextBufferName(), strings.NewReader(o.Body), o.Interrupt)
	switch res {
	case jail.Delivered:
		if err == nil {
			return nil
		}
	case jail.NotDeliveredQuestion:
		return fmt.Errorf("podmanrt: message to %s: %w", name, agentrt.ErrQuestion)
	case jail.NotDelivered:
		return fmt.Errorf("podmanrt: message to %s: %w (%s)", name, agentrt.ErrNotDelivered, jail.ProbeErrorClass(err))
	}
	return fmt.Errorf("podmanrt: message to %s: %w (%s)", name, agentrt.ErrDeliveryUnknown, jail.ProbeErrorClass(err))
}

// messageTarget is the agent name in "agent:<name>" or a bare name. A
// user-addressed message has no pane here.
func messageTarget(to string) (string, error) {
	if strings.HasPrefix(to, "user:") {
		return "", fmt.Errorf("podmanrt: message to %q: the podman runtime delivers only to agents: %w", to, agentrt.ErrNotDelivered)
	}
	name := strings.TrimPrefix(to, "agent:")
	if err := CheckName(name); err != nil {
		return "", fmt.Errorf("podmanrt: message to %q: %w: %w", to, err, agentrt.ErrNotDelivered)
	}
	return name, nil
}

// runningContainer is the full id of rec's running container: the row with
// the agent's container name, this instance's and this record's labels, and
// state running. Anything else is agentrt.ErrNotRunning.
// LiveContainer is the id of agent's running container: the one podman ps
// lists with this instance's label and its record's id label, as Message
// finds it. A container that only carries the agent's name is not its own.
// No record, or no such running container, is agentrt.ErrNotRunning (and
// jail.ErrNotRunning, for the probes' callers).
func (r *Runtime) LiveContainer(ctx context.Context, agent string) (string, error) {
	if err := CheckName(agent); err != nil {
		return "", err
	}
	rec, ok, err := r.c.Store.Get(agent)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("podmanrt: %s has no record: %w: %w", agent, agentrt.ErrNotRunning, jail.ErrNotRunning)
	}
	id, err := r.runningContainer(ctx, rec, ContainerName(r.c.Project, agent))
	if errors.Is(err, agentrt.ErrNotRunning) {
		return "", fmt.Errorf("podmanrt: %s: %w: %w", agent, err, jail.ErrNotRunning)
	}
	return id, err
}

func (r *Runtime) runningContainer(ctx context.Context, rec Record, cname string) (string, error) {
	rows, err := r.ps(ctx)
	if err != nil {
		return "", fmt.Errorf("%w: %w", agentrt.ErrNotDelivered, err)
	}
	row := rowFor(rows, cname)
	if row == nil || row.Labels[LabelRecord] != rec.ID || row.State != "running" {
		return "", agentrt.ErrNotRunning
	}
	return row.ID, nil
}

// ErrNoAnswer is an agentrt.ErrNotReady: the agent's container did not answer
// in time, which says nothing of claude.
var ErrNoAnswer error = noAnswer{}

type noAnswer struct{}

func (noAnswer) Error() string {
	return "the agent's container did not answer in time; nothing was delivered"
}
func (noAnswer) Unwrap() error { return agentrt.ErrNotReady }

// awaitReady waits, in windows of at most readyWindowMax, until claude in
// container id reports ready, or until ctx's deadline less readyReserve. A
// container podman no longer knows is ErrNotRunning; no readiness in time,
// or a claude with no readiness hook, is ErrNotReady (ErrNoAnswer when the
// last wait got no answer from the container). Every answer is the
// agent's word, and claims nothing beyond that claude started.
func awaitReady(ctx context.Context, p jail.AgentProbe, id string) error {
	dl, _ := ctx.Deadline()
	end := dl.Add(-readyReserve)
	notReady := ErrNoAnswer
	for {
		window := min(readyWindowMax, time.Until(end))
		if window < 200*time.Millisecond {
			return notReady
		}
		call := time.Now()
		st, err := p.AwaitClaudeReady(ctx, id, window)
		if cerr := ctx.Err(); cerr != nil {
			return fmt.Errorf("%w (%w)", agentrt.ErrNotReady, cerr)
		}
		switch {
		case errors.Is(err, jail.ErrNoContainer):
			return agentrt.ErrNotRunning
		case err != nil:
			notReady = fmt.Errorf("%w (%s)", agentrt.ErrNotReady, jail.ProbeErrorClass(err))
			if errors.Is(err, jail.ErrProbeTimedOut) {
				notReady = ErrNoAnswer
			}
		case st == jail.ClaudeReadyYes:
			return nil
		case st == jail.ClaudeReadyNoHook:
			// No marker will come: the agent's managed settings lost
			// the claude-ready hook.
			return fmt.Errorf("%w (no claude-ready hook)", agentrt.ErrNotReady)
		case st == jail.ClaudeReadyPaneGone:
			notReady = fmt.Errorf("%w (no live claude pane)", agentrt.ErrNotReady)
		default:
			notReady = fmt.Errorf("%w (claude has not reported ready)", agentrt.ErrNotReady)
		}
		if wait := readyPace - time.Since(call); wait > 0 {
			t := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				t.Stop()
				return fmt.Errorf("%w (%w)", agentrt.ErrNotReady, ctx.Err())
			case <-t.C:
			}
		}
	}
}

// paneLocks holds one lock per container name, so two deliveries to one
// agent never interleave. It is package-wide rather than per Runtime, since
// the pane is the container's, whichever Runtime value delivers. Entries are
// never removed: one small channel per agent name.
var paneLocks = struct {
	sync.Mutex
	m map[string]chan struct{}
}{m: map[string]chan struct{}{}}

// paneLock takes cname's lock, or gives up when ctx ends.
func paneLock(ctx context.Context, cname string) (func(), error) {
	paneLocks.Lock()
	ch := paneLocks.m[cname]
	if ch == nil {
		ch = make(chan struct{}, 1)
		paneLocks.m[cname] = ch
	}
	paneLocks.Unlock()
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Buffer names, derived from nextMsgBufferName in pkg/agent/manager.go of
// an Apache License 2.0 project, Copyright Google LLC (named in NOTICE): a
// random nonce per process and a counter, so no two deliveries
// share a tmux buffer, even from two processes.
var (
	bufferSeq   atomic.Uint64
	bufferNonce = sync.OnceValue(func() string {
		var b [8]byte
		rand.Read(b[:]) // never fails (crypto/rand, Go 1.24 on)
		return hex.EncodeToString(b[:])
	})
)

// nextBufferName is a fresh tmux buffer name, lever-msg-<16 hex>-<counter>.
func nextBufferName() string {
	return "lever-msg-" + bufferNonce() + "-" + strconv.FormatUint(bufferSeq.Add(1), 10)
}
