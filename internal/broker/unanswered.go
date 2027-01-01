package broker

import (
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
)

// A delivery is a paste into the agent's terminal and an Enter: the runtime
// knows that tmux took both, not that claude did. The sign that it did is
// the agent's next hook report. An agent that waits at its prompt and
// reported nothing for unansweredAfter since a paste may have the message
// sitting unsent in its input box. A paste during a turn is not told apart:
// the turn's own next report counts, since claude may take a message inside a
// turn with no report of it. The watch is in memory: a new broker starts
// with none. That is only said, in the audit log and
// by doctor: sending the text again could make it arrive twice.

// unansweredAfter is how long after a paste an agent at its prompt may be
// silent.
const unansweredAfter = 3 * time.Minute

// UnansweredDelivery is an agent that shows no reaction to a delivery.
type UnansweredDelivery struct {
	Agent string    `json:"agent"`
	Since time.Time `json:"since"` // the first paste it did not react to
}

type pasteWatch struct {
	mu sync.Mutex
	// first is the first paste since each agent's last report, by slug, and
	// said whether the audit log has it.
	first map[string]time.Time
	said  map[string]bool
	// now is what the last pass found.
	now []UnansweredDelivery
}

// pasted records a delivery into slug's pane at at, and says whether it is
// the first since the agent reported. It is
// called before the paste, since the agent may report before that returns.
func (p *pasteWatch) pasted(slug string, at time.Time) (began bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.first == nil {
		p.first, p.said = map[string]time.Time{}, map[string]bool{}
	}
	if _, ok := p.first[slug]; ok {
		return false
	}
	p.first[slug] = at
	return true
}

// answered forgets slug's deliveries: it reported, or it no longer runs.
func (p *pasteWatch) answered(slug string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.forget(slug)
}

func (p *pasteWatch) forget(slug string) {
	delete(p.first, slug)
	delete(p.said, slug)
	p.now = slices.DeleteFunc(p.now, func(u UnansweredDelivery) bool { return u.Agent == slug })
}

func (p *pasteWatch) list() []UnansweredDelivery {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.now)
}

// checkUnanswered is one pass over agents, the runtime's list.
func (b *Broker) checkUnanswered(agents []agentrt.Agent) {
	now := b.now()
	p := &b.pastes
	var say []string
	p.mu.Lock()
	p.now = nil
	for slug, at := range p.first {
		a := agentrt.FindAgent(agents, slug)
		if a == nil {
			p.forget(slug)
			continue
		}
		phase := agentrt.PhaseLabel(a.Phase)
		if phase != agentrt.PhaseRunning || agentrt.RunningContainerDown(phase, a.ContainerStatus) || a.StartedAt.After(at) {
			p.forget(slug)
			continue
		}
		// blocked is the agent's own word at the end of a turn, and holds
		// while it waits for the answer.
		activity := agentrt.ActivityLabel(a.Activity)
		idle := idleAtPrompt(phase, activity)
		if waits := activity == agentrt.ActivityBlocked || idle != nil && *idle; !waits || now.Sub(at) < unansweredAfter {
			continue
		}
		p.now = append(p.now, UnansweredDelivery{Agent: slug, Since: at})
		if !p.said[slug] {
			p.said[slug] = true
			say = append(say, slug)
		}
	}
	slices.SortFunc(p.now, func(a, b UnansweredDelivery) int { return strings.Compare(a.Agent, b.Agent) })
	p.mu.Unlock()
	for _, slug := range say {
		b.audit("msg", slug, "error", "a message was pasted into the agent's terminal and it has shown no reaction for "+unansweredAfter.String()+": it may sit unsent in the input box")
	}
}
