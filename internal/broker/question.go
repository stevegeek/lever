package broker

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/jail"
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
const PhaseQuestionToken = "running-question"

// agentQuestions is the agents last seen with a question. In memory only: a
// broker that starts again learns it at the next message.
type agentQuestions struct {
	mu   sync.Mutex
	open map[string]bool
}

func (q *agentQuestions) has(slug string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.open[slug]
}

// set reports whether it changed anything.
func (q *agentQuestions) set(slug string, asks bool) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.open[slug] == asks {
		return false
	}
	if !asks {
		delete(q.open, slug)
		return true
	}
	if q.open == nil {
		q.open = map[string]bool{}
	}
	q.open[slug] = true
	return true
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
		b.setQuestion(slug, true)
	case err == nil:
		b.setQuestion(slug, false)
	}
}

func (b *Broker) setQuestion(slug string, asks bool) {
	if !b.questions.set(slug, asks) {
		return
	}
	what := "a question waits in its terminal; messages to it are queued"
	if !asks {
		what = "the question in its terminal is gone"
	}
	b.audit("msg", "lever", "allow", "agent:"+slug+": "+what)
	b.agentReported(slug)
}

// questionBudget bounds one look at a screen.
const questionBudget = 10 * time.Second

// checkQuestions looks again at each agent last seen with a question. One
// whose screen cannot be read keeps it, unless its container is gone.
func (b *Broker) checkQuestions(ctx context.Context) {
	for _, slug := range b.questions.list() {
		if b.asksQuestion != nil {
			qctx, cancel := context.WithTimeout(ctx, questionBudget)
			asks, err := b.asksQuestion(qctx, slug)
			cancel()
			if asks || err != nil && !errors.Is(err, jail.ErrNotRunning) {
				continue
			}
		}
		b.setQuestion(slug, false)
	}
}

// messagePhase is phase as a message to slug takes it: phaseQuestion for a
// running agent with a question in its terminal.
func (b *Broker) messagePhase(slug, phase string) string {
	if phase == agentrt.PhaseRunning && b.questions.has(slug) {
		return phaseQuestion
	}
	return phase
}
