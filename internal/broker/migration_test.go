package broker

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/agentrt"
)

func pendingGate(string) (bool, error) { return false, nil }

// assertMigrationRefusal checks the 503 every lifecycle verb answers while
// the upgrade from 1.x has still to move the agent.
func assertMigrationRefusal(t *testing.T, what string, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get(ReasonHeader) != ReasonBusy || !strings.Contains(rec.Body.String(), "lever-upgrade-1x import") {
		t.Fatalf("%s: %d %q %s; want 503 busy naming `lever-upgrade-1x import`", what, rec.Code, rec.Header().Get(ReasonHeader), rec.Body)
	}
}

// While the migration is pending every worker and spawned agent lifecycle
// verb answers 503 and changes nothing: no ticket, no start, no resume, no
// stop, no purge.
func TestMigrationPendingRefusesEveryWorkerVerb(t *testing.T) {
	for _, tc := range []struct {
		name  string
		phase string
		call  func(t *testing.T, b *Broker) *httptest.ResponseRecorder
	}{
		{"manager start (fresh)", "", func(t *testing.T, b *Broker) *httptest.ResponseRecorder {
			return callWorker(t, b, "/worker/start", `{"worker":"worker","task":"do it"}`, "test-manager")
		}},
		{"manager resume", "suspended", func(t *testing.T, b *Broker) *httptest.ResponseRecorder {
			return callWorker(t, b, "/worker/resume", `{"worker":"worker"}`, "test-manager")
		}},
		{"manager stop", "running", func(t *testing.T, b *Broker) *httptest.ResponseRecorder {
			return callWorker(t, b, "/worker/stop", `{"worker":"worker"}`, "test-manager")
		}},
		{"manager suspend", "running", func(t *testing.T, b *Broker) *httptest.ResponseRecorder {
			return callWorker(t, b, "/worker/suspend", `{"worker":"worker"}`, "test-manager")
		}},
		{"operator resume", "stopped", func(t *testing.T, b *Broker) *httptest.ResponseRecorder {
			return callOperator(t, b, http.MethodPost, PathOperatorWorkerResume, `{"worker":"worker"}`)
		}},
		{"operator start", "", func(t *testing.T, b *Broker) *httptest.ResponseRecorder {
			return callOperator(t, b, http.MethodPost, PathOperatorWorkerStart, `{"worker":"worker"}`)
		}},
		{"operator stop", "running", func(t *testing.T, b *Broker) *httptest.ResponseRecorder {
			return callOperator(t, b, http.MethodPost, PathOperatorWorkerStop, `{"worker":"worker"}`)
		}},
		{"operator suspend", "running", func(t *testing.T, b *Broker) *httptest.ResponseRecorder {
			return callOperator(t, b, http.MethodPost, PathOperatorWorkerSuspend, `{"worker":"worker"}`)
		}},
		{"operator recycle", "suspended", func(t *testing.T, b *Broker) *httptest.ResponseRecorder {
			return callOperator(t, b, http.MethodPost, PathOperatorWorkerRecycle, `{"worker":"worker"}`)
		}},
		{"operator purge", "suspended", func(t *testing.T, b *Broker) *httptest.ResponseRecorder {
			return callOperator(t, b, http.MethodPost, PathOperatorWorkerPurge, `{"worker":"worker"}`)
		}},
		{"chat wake", "suspended", func(t *testing.T, b *Broker) *httptest.ResponseRecorder {
			return postWake(t, b, `{"worker":"worker","login":"op@x"}`)
		}},
	} {
		b, rt, _, _ := recycleBroker(t, tc.phase, true)
		b.agentMigrated = pendingGate
		assertMigrationRefusal(t, tc.name, tc.call(t, b))
		if len(rt.started)+len(rt.resumed)+len(rt.stopped)+len(rt.suspend)+len(rt.purged)+len(rt.staged) != 0 {
			t.Fatalf("%s: a refusal changed something: started=%d resumed=%d stopped=%d suspended=%d purged=%d staged=%d", tc.name,
				len(rt.started), len(rt.resumed), len(rt.stopped), len(rt.suspend), len(rt.purged), len(rt.staged))
		}
	}
}

// Spawn and destroy wait for the migration too; once it is done they run.
func TestMigrationPendingRefusesSpawnAndDestroy(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{})
	got := e.spawn(t, `{"template":"session","task":"review"}`)
	e.b.agentMigrated = pendingGate
	assertMigrationRefusal(t, "spawn", callOperator(t, e.b, http.MethodPost, PathOperatorAgentSpawn, `{"template":"session","task":"review"}`))
	assertMigrationRefusal(t, "destroy", callOperator(t, e.b, http.MethodPost, PathOperatorAgentDestroy, `{"name":"`+got.Name+`","stop":true}`))
	if len(e.rt.started) != 1 || len(e.rt.purged) != 0 {
		t.Fatalf("started=%d purged=%v", len(e.rt.started), e.rt.purged)
	}
	e.b.agentMigrated = func(string) (bool, error) { return true, nil }
	if rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentDestroy, `{"name":"`+got.Name+`","stop":true}`); rec.Code != http.StatusOK {
		t.Fatalf("destroy after the migration: %d %s", rec.Code, rec.Body)
	}
}

// The gate is per agent: an agent the migration has still to move is
// refused by name, with what to do; every other agent works.
func TestMigrationGateIsPerAgent(t *testing.T) {
	b, rt, _, _ := recycleBroker(t, "suspended", true)
	b.workers.put(WorkerSpec{Name: "other", WorkspaceSubdir: "workers/other", Image: fakeRecordImage})
	rt.agents[testInstanceProject] = append(rt.agents[testInstanceProject], agentrt.Agent{Slug: "other", Phase: agentrt.PhaseRunning, ContainerStatus: "Up 1 minute"})
	var asked []string
	b.agentMigrated = func(agent string) (bool, error) {
		asked = append(asked, agent)
		return agent != "worker", nil
	}
	rec := callOperator(t, b, http.MethodPost, PathOperatorWorkerResume, `{"worker":"worker"}`)
	assertMigrationRefusal(t, "resume worker", rec)
	for _, want := range []string{"agent worker ", "remove worker from the config"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("refusal %q does not say %q", rec.Body, want)
		}
	}
	if len(rt.resumed)+len(rt.started)+len(rt.suspend) != 0 {
		t.Fatalf("a refused resume ran: resumed=%v started=%v", rt.resumed, rt.started)
	}
	if rec := callOperator(t, b, http.MethodPost, PathOperatorWorkerSuspend, `{"worker":"other"}`); rec.Code != http.StatusOK || len(rt.suspend) != 1 {
		t.Fatalf("suspend other while worker waits: %d %s", rec.Code, rec.Body)
	}
	if !slices.Contains(asked, "other") {
		t.Fatalf("the gate was not asked about other: %v", asked)
	}
}

// A spawn asks the gate about a new agent (""): it waits only until a
// migration has read the hub.
func TestMigrationGateNewAgent(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{})
	var asked []string
	e.b.agentMigrated = func(agent string) (bool, error) {
		asked = append(asked, agent)
		return agent != "", nil
	}
	rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentSpawn, `{"template":"session","task":"review"}`)
	assertMigrationRefusal(t, "spawn", rec)
	if len(asked) != 1 || asked[0] != "" || len(e.rt.started) != 0 {
		t.Fatalf("asked %q, started %v", asked, e.rt.started)
	}
	e.b.agentMigrated = func(string) (bool, error) { return true, nil }
	e.spawn(t, `{"template":"session","task":"review"}`)
}

// spawnedStarter is a runtime that tells a spawned agent's start apart.
type spawnedStarter struct {
	*fakeRuntime
	spawned []string
}

func (s *spawnedStarter) StartSpawned(ctx context.Context, o agentrt.StartOpts) error {
	s.spawned = append(s.spawned, o.Worker)
	return s.fakeRuntime.Start(ctx, o)
}

// A spawn creates its record as a spawned agent; a config worker's start
// does not.
func TestSpawnStartsThroughStartSpawned(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{})
	ss := &spawnedStarter{fakeRuntime: e.rt}
	e.b.runtime = ss
	got := e.spawn(t, `{"template":"session","task":"review"}`)
	if len(ss.spawned) != 1 || ss.spawned[0] != got.Name {
		t.Fatalf("spawned starts %v, want [%s]", ss.spawned, got.Name)
	}

	b, rt, _, _ := recycleBroker(t, "", true)
	ss = &spawnedStarter{fakeRuntime: rt}
	b.runtime = ss
	if rec := callWorker(t, b, "/worker/start", `{"worker":"worker","task":"do it"}`, "test-manager"); rec.Code != http.StatusOK {
		t.Fatalf("worker start: %d %s", rec.Code, rec.Body)
	}
	if len(ss.spawned) != 0 || len(rt.started) != 1 {
		t.Fatalf("a config worker went through StartSpawned: %v", ss.spawned)
	}
}

// A runtime that refuses for the migration itself (another process saw the
// gate first) gets the same 503, not a generic runtime error.
func TestStartRefusedByTheRuntimeGate(t *testing.T) {
	b, rt, _, _ := recycleBroker(t, "", true)
	rt.startErr = errors.Join(errors.New("podmanrt"), agentrt.ErrMigrationPending)
	assertMigrationRefusal(t, "start", callWorker(t, b, "/worker/start", `{"worker":"worker","task":"do it"}`, "test-manager"))
}
