package broker

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/jail"
	"github.com/stevegeek/lever/v2/internal/rooms"
	"github.com/stevegeek/lever/v2/internal/sentledger"
	"github.com/stevegeek/lever/v2/internal/wire"
)

// An agent whose claude waits for an answer in its terminal (a startup
// question, a menu somebody opened) takes no message: the paste and its
// Enter would answer it. The runtime looks at the screen just before each
// paste and refuses (agentrt.ErrQuestion). The agent then counts as not
// running for messages, so they wait in the queue, until a pass of the queue
// loop finds the question gone. claude also reports when it may be asking
// (its Notification hook, and PreToolUse for the tools that ask), and a look
// at the screen then says whether it is: the report alone counts for nothing.

// phaseQuestion is not a record phase, as phaseRunningContainerDown is not:
// it fails every comparison with agentrt.PhaseRunning.
const phaseQuestion = "running, a question waits in its terminal"

// PhaseQuestionToken is PhaseHeader's spelling of phaseQuestion.
const PhaseQuestionToken = wire.PhaseQuestion

// questionState is what holds an agent's messages.
type questionState int

const (
	questionNone questionState = iota
	// questionPast: the question is gone and messages it held still wait.
	// Later ones queue behind them, so none overtakes another.
	questionPast
	questionOpen
)

// agentQuestions is the agents last seen with a question. In memory only: a
// broker that starts again looks (findQuestions).
type agentQuestions struct {
	mu   sync.Mutex
	open map[string]questionState
	// looking holds the agents lookForQuestion looks at now; true: a report
	// came meanwhile, so it starts over.
	looking map[string]bool
	waits   []time.Duration // tests; nil: questionLooks
}

// startLook reports whether the caller is to look at slug's screen: no when
// a look is under way, which then starts over.
func (q *agentQuestions) startLook(slug string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if _, on := q.looking[slug]; on {
		q.looking[slug] = true
		return false
	}
	if q.looking == nil {
		q.looking = map[string]bool{}
	}
	q.looking[slug] = false
	return true
}

// lookAgain ends slug's look, unless a report came during it.
func (q *agentQuestions) lookAgain(slug string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.looking[slug] {
		q.looking[slug] = false
		return true
	}
	delete(q.looking, slug)
	return false
}

func (q *agentQuestions) state(slug string) questionState {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.open[slug]
}

// set returns the state before.
func (q *agentQuestions) set(slug string, st questionState) questionState {
	q.mu.Lock()
	defer q.mu.Unlock()
	was := q.open[slug]
	if st == questionNone {
		delete(q.open, slug)
		return was
	}
	if q.open == nil {
		q.open = map[string]questionState{}
	}
	q.open[slug] = st
	return was
}

func (q *agentQuestions) list() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]string, 0, len(q.open))
	for slug := range q.open {
		out = append(out, slug)
	}
	return out
}

// pasteAnswered keeps what a paste into slug's pane said about a question.
// With no queue nothing is kept: no pass would end it.
func (b *Broker) pasteAnswered(slug string, err error) {
	switch {
	case b.queue == nil:
	case errors.Is(err, agentrt.ErrQuestion):
		b.setQuestion(slug, questionOpen)
	case err == nil && b.questions.state(slug) == questionOpen:
		b.setQuestion(slug, questionPast)
	}
}

func (b *Broker) setQuestion(slug string, st questionState) {
	if was := b.questions.set(slug, st); (was == questionOpen) == (st == questionOpen) {
		return
	}
	what := "a question waits in its terminal; messages to it are queued"
	if st != questionOpen {
		what = "the question in its terminal is gone"
	}
	b.audit("msg", "lever", "allow", "agent:"+slug+": "+what)
	b.agentReported(slug)
}

// questionBudget bounds one look at a screen.
const questionBudget = 10 * time.Second

// questionLooks are the waits before each look after a report: claude reports
// before it draws, and a slow host draws late.
var questionLooks = []time.Duration{time.Second, 3 * time.Second, 6 * time.Second}

// lookForQuestion looks at slug's screen in the background, until it shows a
// question or questionLooks end. One look at a time for each agent.
func (b *Broker) lookForQuestion(slug string) {
	if b.queue == nil || b.asksQuestion == nil || !b.questions.startLook(slug) {
		return
	}
	b.queueJobs.Add(1)
	go func() {
		defer b.queueJobs.Done()
		for {
			b.lookOnce(b.background(), slug)
			if !b.questions.lookAgain(slug) {
				return
			}
		}
	}()
}

// lookOnce is one run of questionLooks. It ends at a question on the screen.
// One that was open and is gone may be followed by the next, not drawn yet,
// so the looks go on.
func (b *Broker) lookOnce(ctx context.Context, slug string) {
	waits := b.questions.waits
	if waits == nil {
		waits = questionLooks
	}
	for _, wait := range waits {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if b.questions.state(slug) == questionOpen {
			b.checkQuestion(ctx, slug)
			if b.questions.state(slug) == questionPast {
				b.afterResume(slug) // what waited goes out now
			}
			if b.questions.state(slug) == questionOpen {
				return
			}
			continue
		}
		if asks, err := b.seesQuestion(ctx, slug); err == nil && asks {
			b.setQuestion(slug, questionOpen)
			return
		}
	}
}

// findQuestions looks once at each running agent, for the questions that were
// open before the broker started: claude does not report them again.
func (b *Broker) findQuestions(ctx context.Context) {
	if b.asksQuestion == nil {
		return
	}
	lctx, cancel := context.WithTimeout(ctx, agentLoopListTimeout)
	agents, err := b.runtime.List(lctx, b.instanceProject)
	cancel()
	if err != nil {
		b.audit("msg", "lever", "error", "the agents could not be listed to look for open questions: "+err.Error())
		return
	}
	for _, a := range agents {
		if agentrt.PhaseLabel(a.Phase) != agentrt.PhaseRunning || agentrt.RunningContainerDown(agentrt.PhaseRunning, a.ContainerStatus) {
			continue
		}
		if asks, err := b.seesQuestion(ctx, a.Slug); err == nil && asks {
			b.setQuestion(a.Slug, questionOpen)
		}
	}
}

func (b *Broker) seesQuestion(ctx context.Context, slug string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, questionBudget)
	defer cancel()
	return b.asksQuestion(ctx, slug)
}

// checkQuestions looks again at each agent last seen with a question.
func (b *Broker) checkQuestions(ctx context.Context) {
	for _, slug := range b.questions.list() {
		b.checkQuestion(ctx, slug)
	}
}

// checkQuestion looks again at slug. An agent whose screen cannot be read
// keeps its question, unless its container is gone. The hold ends with the
// last message in the agent's queue.
func (b *Broker) checkQuestion(ctx context.Context, slug string) {
	if b.questions.state(slug) == questionOpen && b.asksQuestion != nil {
		asks, err := b.seesQuestion(ctx, slug)
		if asks || err != nil && !errors.Is(err, jail.ErrNotRunning) {
			return
		}
	}
	b.setQuestion(slug, questionPast)
	if b.queue.count(slug) == 0 {
		b.setQuestion(slug, questionNone)
	}
}

// questionHolds reports whether a message of tier to slug goes to the queue
// for a question. A contact's never waits, so only an open question stops it.
func (b *Broker) questionHolds(slug, tier string) bool {
	st := b.questions.state(slug)
	return st == questionOpen || st == questionPast && tier != rooms.TierContact
}

// heldSend ends the record of a send that a question holds, not made.
func (b *Broker) heldSend(e sentledger.Sent) error {
	if led, err := b.sent.get(time.Now()); err == nil {
		if err := led.Done(e, time.Now(), false); err != nil {
			b.audit("msg", e.Recipient, "error", "send "+e.Kind+" "+e.ID+": recording the end: "+err.Error())
		}
	}
	return agentrt.ErrQuestion
}

// messagePhase is phase as a message to slug takes it: phaseQuestion for a
// running agent whose messages wait for a question in its terminal.
func (b *Broker) messagePhase(slug, phase string) string {
	if phase == agentrt.PhaseRunning && b.questions.state(slug) != questionNone {
		return phaseQuestion
	}
	return phase
}
