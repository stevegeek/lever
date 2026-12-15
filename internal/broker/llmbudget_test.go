package broker

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// budgetAgent makes name a spawned agent with a budget, as a spawn would.
func budgetAgent(b *Broker, name string, budget int64) {
	b.workers.mu.Lock()
	defer b.workers.mu.Unlock()
	b.workers.records[name] = &AgentRecord{Name: name, State: AgentActive, Budget: budget, CreatedAt: time.Now().Add(-time.Hour)}
}

// Each call is counted from the upstream's own usage block; the call that
// crosses the line finishes, and the next is refused before it reaches the
// upstream.
func TestLLMBudgetRefusesOnceSpent(t *testing.T) {
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"model":"m","usage":{"input_tokens":5,"output_tokens":4,"cache_read_input_tokens":3,"cache_creation_input_tokens":2}}`)
	}))
	defer up.Close()
	b, caller, _ := usageBroker(t, up.URL)
	budgetAgent(b, caller, 20) // 14 tokens a call
	for i := 0; i < 2; i++ {
		if rec := callLLM(t, b, caller, "/v1/messages", `{}`); rec.Code != http.StatusOK {
			t.Fatalf("call %d: %d %s", i, rec.Code, rec.Body)
		}
	}
	rec := callLLM(t, b, caller, "/v1/messages", `{}`)
	if rec.Code != http.StatusForbidden || rec.Header().Get(ReasonHeader) != ReasonBudgetSpent || !strings.Contains(rec.Body.String(), "permission_error") || hits.Load() != 2 {
		t.Fatalf("over the budget: %d %q reason %q, upstream hits %d", rec.Code, rec.Body, rec.Header().Get(ReasonHeader), hits.Load())
	}
	// Calls that use no tokens stay allowed: count_tokens is not metered.
	if rec := callLLM(t, b, caller, "/v1/messages/count_tokens", `{}`); rec.Code == http.StatusForbidden {
		t.Fatalf("an unmetered path was refused: %d", rec.Code)
	}
	// The count survives a broker restart: it is seeded from the ledger.
	b.usage.budgets = budgetTracker{}
	if rec := callLLM(t, b, caller, "/v1/messages", `{}`); rec.Code != http.StatusForbidden {
		t.Fatalf("after a restart: %d", rec.Code)
	}
}

// An agent without a budget, and a worker that is no spawned agent, are
// never refused; what an agent without a budget used is not counted.
func TestLLMBudgetOnlyBoundsBudgetedAgents(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"model":"m","usage":{"input_tokens":1000,"output_tokens":1000}}`)
	}))
	defer up.Close()
	b, caller, _ := usageBroker(t, up.URL)
	for i := 0; i < 3; i++ {
		if rec := callLLM(t, b, caller, "/v1/messages", `{}`); rec.Code != http.StatusOK {
			t.Fatalf("a worker: %d", rec.Code)
		}
	}
	budgetAgent(b, caller, 0)
	if rec := callLLM(t, b, caller, "/v1/messages", `{}`); rec.Code != http.StatusOK {
		t.Fatalf("budget 0: %d", rec.Code)
	}
	if len(b.usage.budgets.used) != 0 {
		t.Fatalf("counted %v", b.usage.budgets.used)
	}
}

func budgetSpawnEnv(t *testing.T, max int64) *spawnEnv {
	return newSpawnEnv(t, AgentsState{}, func(t *TemplateSpec) { t.MaxRunning = 3; t.MaxBudget = max })
}

// A spawn takes the template's maximum, or a lower budget; both are fixed in
// the record, and list shows them.
func TestSpawnBudget(t *testing.T) {
	e := budgetSpawnEnv(t, 5_000_000)
	e.b.usage = &usageMeter{}
	def := e.spawn(t, `{"template":"session"}`)
	low := e.spawn(t, `{"template":"session","budget":2000000}`)
	for name, want := range map[string]int64{def.Name: 5_000_000, low.Name: 2_000_000} {
		if rec, _ := e.b.workers.record(name); rec.Budget != want {
			t.Fatalf("%s budget %d, want %d", name, rec.Budget, want)
		}
	}
	rec := callOperator(t, e.b, http.MethodGet, PathOperatorAgentList, "")
	if !strings.Contains(rec.Body.String(), `"budget":2000000`) || !strings.Contains(rec.Body.String(), `"max_budget":5000000`) {
		t.Fatalf("list: %s", rec.Body)
	}
	for _, body := range []string{
		`{"template":"session","budget":5000001}`,
		`{"template":"session","budget":999}`,
		`{"template":"session","budget":-5}`,
	} {
		rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentSpawn, body)
		if rec.Code != http.StatusBadRequest || rec.Header().Get(ReasonHeader) != ReasonBadBudget {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
}

func TestSpawnBudgetRefusals(t *testing.T) {
	// A template with no budget takes none.
	e := budgetSpawnEnv(t, 0)
	rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentSpawn, `{"template":"session","budget":5000}`)
	if rec.Code != http.StatusBadRequest || rec.Header().Get(ReasonHeader) != ReasonBadBudget {
		t.Fatalf("no max_budget: %d %s", rec.Code, rec.Body)
	}
	if r := e.spawn(t, `{"template":"session"}`); r.Name == "" {
		t.Fatal("a template with no budget refused a plain spawn")
	}
	// An instance that records no usage cannot enforce one, so it starts no
	// budgeted agent.
	e = budgetSpawnEnv(t, 5_000_000)
	e.b.usage = nil
	rec = callOperator(t, e.b, http.MethodPost, PathOperatorAgentSpawn, `{"template":"session"}`)
	if rec.Code != http.StatusBadRequest || rec.Header().Get(ReasonHeader) != ReasonBadBudget || len(e.state().Agents) != 0 {
		t.Fatalf("no usage meter: %d %s", rec.Code, fmt.Sprint(e.state().Agents))
	}
}

// A stream that ends before its last event has no final usage: the call is
// charged for the bytes the agent received, so cutting it short is not free.
func TestLLMBudgetChargesAnIncompleteStream(t *testing.T) {
	delta := "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"" + strings.Repeat("x", 400) + "\"}}\n\n"
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"m\",\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\n")
		io.WriteString(w, delta+delta)
	}))
	defer up.Close()
	b, caller, dir := usageBroker(t, up.URL)
	callLLM(t, b, caller, "/v1/messages", `{}`)
	rs := usageRecords(t, dir)
	if len(rs) != 1 || rs[0].Complete || rs[0].Output < 100 {
		t.Fatalf("records %+v", rs)
	}
}

// A budgeted agent on an instance that no longer meters usage is refused,
// not let through.
func TestLLMBudgetFailsClosedWithoutAMeter(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{}`)
	}))
	defer up.Close()
	b, caller, _ := usageBroker(t, up.URL)
	budgetAgent(b, caller, 1000)
	b.usage = nil
	if rec := callLLM(t, b, caller, "/v1/messages", `{}`); rec.Code != http.StatusForbidden || rec.Header().Get(ReasonHeader) != ReasonBudgetSpent {
		t.Fatalf("%d %q", rec.Code, rec.Header().Get(ReasonHeader))
	}
}
