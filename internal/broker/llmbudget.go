package broker

import (
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/usageledger"
)

// A spawned agent's token budget. The template's max_budget bounds it and a
// spawn may set a lower one; the choice is fixed in the agent's record. The
// count is the broker's own, from the usage the Anthropic API reported for
// the agent's calls through /llm (never a figure the agent gives), and the
// check is made before each call: once the count has reached the budget the
// call is refused with budget-spent. A call already under way finishes, so
// the overrun is at most the calls in flight.

// MaxBudgetTokens bounds a budget: a typo cannot become unlimited by
// overflow, and it is far past what one agent uses.
const MaxBudgetTokens = config.MaxBudgetTokens

// MinBudgetTokens keeps a budget from being spent by one call.
const MinBudgetTokens = config.MinBudgetTokens

// tokensOf is what a record counts against a budget: every token the call
// used, as the API reported it.
func tokensOf(r usageledger.Record) int64 {
	return r.Input + r.Output + r.CacheRead + r.CacheWrite
}

// budgetTracker holds the running count of each agent with a budget. The
// zero value is ready to use.
type budgetTracker struct {
	mu   sync.Mutex
	used map[string]int64
}

// add counts r for its agent, when the agent is tracked.
func (t *budgetTracker) add(r usageledger.Record) {
	if t == nil {
		return
	}
	n := tokensOf(r)
	if n <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.used[r.Agent]; ok {
		t.used[r.Agent] += n
	}
}

// usedBy is agent's count. The first look seeds it from the ledger (the
// records since the agent was created), so a broker restart keeps the count.
// A ledger that cannot be read is an error and nothing is kept: the caller
// refuses rather than count from zero.
func (t *budgetTracker) usedBy(agent string, since time.Time, ledgerDir string) (int64, error) {
	t.mu.Lock()
	if n, ok := t.used[agent]; ok {
		t.mu.Unlock()
		return n, nil
	}
	t.mu.Unlock()
	var seed int64
	if ledgerDir != "" {
		err := usageledger.Read(ledgerDir, since, time.Now().Add(time.Hour), func(r usageledger.Record) {
			if r.Agent == agent {
				seed += tokensOf(r)
			}
		})
		if err != nil {
			return 0, err
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if n, ok := t.used[agent]; ok {
		return n, nil // another call seeded it meanwhile
	}
	if t.used == nil {
		t.used = map[string]int64{}
	}
	t.used[agent] = seed
	return seed, nil
}

// budgetUsed is what list shows: the agent's tokens used, for an agent with
// a budget on an instance that meters usage; zero otherwise or when the
// ledger cannot be read.
func (b *Broker) budgetUsed(rec AgentRecord) int64 {
	n, _ := b.budgetCount(rec)
	return n
}

func (b *Broker) budgetCount(rec AgentRecord) (int64, error) {
	if rec.Budget <= 0 || b.usage == nil || rec.State == AgentDestroyed {
		return 0, nil
	}
	dir := ""
	if b.usage.ledger != nil {
		dir = b.usage.ledger.Dir()
	}
	return b.usage.budgets.usedBy(rec.Name, rec.CreatedAt, dir)
}

// budgetSpent reports whether caller is a spawned agent whose budget is used
// up. It fails closed: a budgeted agent on an instance that no longer meters
// usage, or whose count cannot be read, is refused.
func (b *Broker) budgetSpent(caller string) bool {
	rec, ok := b.workers.record(caller)
	if !ok || rec.Budget <= 0 {
		return false
	}
	if b.usage == nil {
		return true
	}
	n, err := b.budgetCount(rec)
	return err != nil || n >= rec.Budget
}

// refuseBudgetSpent answers a /llm call past the budget. 403 and a
// permission error, so the client does not retry; the reason is in the
// header as for every lever refusal.
func refuseBudgetSpent(w http.ResponseWriter) {
	w.Header().Set(ReasonHeader, ReasonBudgetSpent)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	fmt.Fprint(w, `{"type":"error","error":{"type":"permission_error","message":"lever: this agent's token budget is spent (budget-spent); the operator can see its use in the agent list"}}`)
}

// spawnBudget is the budget a spawn gets: asked, which the template's
// max_budget bounds, or the template's own with none asked. An instance that
// records no token usage cannot enforce one, so it refuses a budgeted
// spawn rather than start an agent that looks bounded and is not.
func (b *Broker) spawnBudget(w http.ResponseWriter, actor, verb string, t TemplateSpec, asked int64) (int64, bool) {
	deny := func(why string) (int64, bool) {
		b.audit("agent", actor, "deny", verb+": budget: "+why)
		refuse(w, ReasonBadBudget, why, http.StatusBadRequest)
		return 0, false
	}
	switch {
	case asked < 0:
		return deny("the budget must be a positive number of tokens")
	case asked > 0 && t.MaxBudget == 0:
		return deny("template " + t.Name + " has no token budget (max_budget)")
	case asked > 0 && (asked < MinBudgetTokens || asked > t.MaxBudget):
		return deny(fmt.Sprintf("template %s allows a budget of %d to %d tokens", t.Name, MinBudgetTokens, t.MaxBudget))
	}
	budget := asked
	if budget == 0 {
		budget = t.MaxBudget
	}
	if budget > 0 && b.usage == nil {
		return deny("this instance records no token usage (its state directory is inside the tree), so a budget cannot be enforced")
	}
	return budget, true
}
