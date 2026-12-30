package broker

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/jail"
	"github.com/stevegeek/lever/internal/rooms"
	"github.com/stevegeek/lever/internal/sentledger"
	"github.com/stevegeek/lever/internal/wire"
)

// An agent whose claude waits for an answer in its terminal (a startup
// question, a menu somebody opened) takes no message: the paste and its
// Enter would answer it. The runtime looks at the screen just before each
// paste and refuses (agentrt.ErrQuestion). The agent then counts as not
// running for messages, so they wait in the queue, until a pass of the queue
// loop finds the question gone.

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
// broker that starts again learns it at the next message.
type agentQuestions struct {
	mu   sync.Mutex
	open map[string]questionState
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

// checkQuestions looks again at each agent last seen with a question. One
// whose screen cannot be read keeps it, unless its container is gone. The
// hold ends with the last message in the agent's queue.
func (b *Broker) checkQuestions(ctx context.Context) {
	for _, slug := range b.questions.list() {
		if b.questions.state(slug) == questionOpen && b.asksQuestion != nil {
			qctx, cancel := context.WithTimeout(ctx, questionBudget)
			asks, err := b.asksQuestion(qctx, slug)
			cancel()
			if asks || err != nil && !errors.Is(err, jail.ErrNotRunning) {
				continue
			}
		}
		b.setQuestion(slug, questionPast)
		if b.queue.count(slug) == 0 {
			b.setQuestion(slug, questionNone)
		}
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
