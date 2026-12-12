package broker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/rooms"
)

// A sealed template's agent is spawned in scion message mode owner, carries
// the seal in its record, may message no one, and no one may message it:
// not the manager that spawned it, not a peer in a room its template names
// (config refuses that; the broker holds anyway). The refusal to it is the
// unknown-recipient one: a sealed agent is in no room.
func TestSealedAgentMessagesNoOne(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{}, func(t *TemplateSpec) {
		t.Sealed = true
		t.ManagerMay = true
		t.MaxRunning = 3
		t.Rooms = []string{"pool"}
	})
	setRooms(t, e.b, rooms.Named{Name: "pool", Members: []string{"worker"}})
	rec := callWorker(t, e.b, "/agent/spawn", `{"template":"session"}`, "test-manager")
	var sealed SpawnResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &sealed) != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	peer := callWorker(t, e.b, "/agent/spawn", `{"template":"session"}`, "test-manager")
	var other SpawnResponse
	if peer.Code != http.StatusOK || json.Unmarshal(peer.Body.Bytes(), &other) != nil {
		t.Fatalf("%d %s", peer.Code, peer.Body)
	}
	if got := e.rt.started[0]; got.Worker != sealed.Name || got.MessageMode != agentrt.MessageModeOwner {
		t.Fatalf("started %+v", got)
	}
	if r, _ := e.b.workers.record(sealed.Name); !r.Sealed {
		t.Fatal("the record does not carry the seal")
	}
	for _, to := range []string{"user:manager", "agent:test-manager", "agent:" + other.Name, "agent:" + sealed.Name} {
		if _, err := e.b.resolveMsgTarget(sealed.Name, to); err == nil || !strings.Contains(err.Error(), "messaging is off") {
			t.Fatalf("sealed -> %s: %v", to, err)
		}
	}
	for _, from := range []string{"test-manager", "worker"} {
		if _, err := e.b.resolveMsgTarget(from, "agent:"+sealed.Name); !errors.Is(err, errUnknownRecipient) {
			t.Fatalf("%s -> sealed: %v", from, err)
		}
	}
	if _, err := e.b.resolveMsgTarget(other.Name, "agent:"+sealed.Name); err == nil {
		t.Fatal("a peer reached a sealed agent")
	}
	if got := e.b.msgRecipients(sealed.Name); len(got) != 0 {
		t.Fatalf("a sealed agent lists recipients %v", got)
	}
	for _, who := range []string{"test-manager", "worker", other.Name} {
		for _, r := range e.b.msgRecipients(who) {
			if r == "agent:"+sealed.Name {
				t.Fatalf("%s lists the sealed agent", who)
			}
		}
	}
}

// An unsealed template sets no message mode: the hub's default applies, as
// before.
func TestUnsealedAgentKeepsTheHubDefault(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{})
	e.spawn(t, `{"template":"session"}`)
	if got := e.rt.started[0].MessageMode; got != "" {
		t.Fatalf("message mode %q", got)
	}
}

func newDeadlineEnv(t *testing.T, onDeadline string) *loopEnv {
	t.Helper()
	e := &loopEnv{spawnEnv: newSpawnEnv(t, AgentsState{}, func(t *TemplateSpec) {
		t.MaxRuntime, t.OnDeadline, t.MaxRunning = 30*time.Minute, onDeadline, 3
	})}
	e.a = e.spawn(t, `{"template":"session"}`).Name
	e.b = e.spawn(t, `{"template":"session"}`).Name
	ra, _ := e.b0().workers.record(e.a)
	e.now = ra.CreatedAt
	e.b0().clock = func() time.Time { return e.now }
	e.rt.mu.Lock()
	e.rt.staticPhases = true
	e.rt.mu.Unlock()
	e.records(agentrt.ActivityWorking, time.Time{})
	return e
}

// A spawn records its deadline: its spawn time plus max_runtime, with what
// to do past it.
func TestSpawnRecordsTheDeadline(t *testing.T) {
	e := newDeadlineEnv(t, OnDeadlineDestroy)
	r, _ := e.b0().workers.record(e.a)
	if !r.Deadline.Equal(r.CreatedAt.Add(30*time.Minute)) || r.OnDeadline != OnDeadlineDestroy {
		t.Fatalf("%+v", r)
	}
	plain := newSpawnEnv(t, AgentsState{})
	p, _ := plain.b.workers.record(plain.spawn(t, `{"template":"session"}`).Name)
	if !p.Deadline.IsZero() || p.OnDeadline != "" {
		t.Fatalf("no max_runtime, yet %+v", p)
	}
}

// Past the deadline the loop stops a running agent, and again after a wake
// that reached the hub another way; a resume through the broker is refused
// with past-deadline. Before it, nothing happens.
func TestDeadlineStopsAndRefusesResume(t *testing.T) {
	e := newDeadlineEnv(t, OnDeadlineStop)
	e.now = e.now.Add(29 * time.Minute)
	e.b0().agentsPass(context.Background())
	if len(e.rt.stopped) != 0 {
		t.Fatalf("stopped before the deadline: %v", e.rt.stopped)
	}
	e.now = e.now.Add(2 * time.Minute)
	e.b0().agentsPass(context.Background())
	if len(e.rt.stopped) != 2 {
		t.Fatalf("stopped %v, want both", e.rt.stopped)
	}
	// Stopped now: the pass leaves it alone.
	e.rt.mu.Lock()
	e.rt.agents[e.b0().instanceProject] = []agentrt.Agent{{Slug: e.a, Phase: "stopped"}, {Slug: e.b, Phase: "stopped"}}
	e.rt.mu.Unlock()
	e.b0().agentsPass(context.Background())
	if len(e.rt.stopped) != 2 {
		t.Fatalf("a stopped agent was stopped again: %v", e.rt.stopped)
	}
	rec := callOperator(t, e.b0(), http.MethodPost, PathOperatorWorkerResume, `{"worker":"`+e.a+`"}`)
	if rec.Code != http.StatusConflict || rec.Header().Get(ReasonHeader) != ReasonPastDeadline {
		t.Fatalf("resume past the deadline: %d %q %s", rec.Code, rec.Header().Get(ReasonHeader), rec.Body)
	}
	// Woken some other way: stopped again on the next pass.
	e.records(agentrt.ActivityWorking, time.Time{})
	e.b0().agentsPass(context.Background())
	if len(e.rt.stopped) != 4 {
		t.Fatalf("a woken agent past its deadline was not stopped again: %v", e.rt.stopped)
	}
	if r, _ := e.b0().workers.record(e.a); r.State != AgentActive {
		t.Fatalf("stop destroyed it: %s", r.State)
	}
}

// on_deadline: destroy destroys as a destroy with stop does: backup first,
// then the record is destroyed.
func TestDeadlineDestroys(t *testing.T) {
	e := newDeadlineEnv(t, OnDeadlineDestroy)
	e.now = e.now.Add(31 * time.Minute)
	e.b0().agentsPass(context.Background())
	e.b0().deadlineJobs.Wait()
	for _, n := range []string{e.a, e.b} {
		if r, _ := e.b0().workers.record(n); r.State != AgentDestroyed {
			t.Fatalf("%s is %s", n, r.State)
		}
	}
	if len(e.backups) != 2 {
		t.Fatalf("backups %v", e.backups)
	}
}

// A busy lock defers the deadline stop to the next pass.
func TestDeadlineStopWaitsForTheLock(t *testing.T) {
	e := newDeadlineEnv(t, OnDeadlineStop)
	e.now = e.now.Add(31 * time.Minute)
	unlock, ok := e.b0().tryLockWorker(e.a)
	if !ok {
		t.Fatal("lock")
	}
	e.b0().agentsPass(context.Background())
	unlock()
	for _, n := range e.rt.stopped {
		if n == e.a {
			t.Fatal("stopped under another verb's lock")
		}
	}
	e.b0().agentsPass(context.Background())
	found := false
	for _, n := range e.rt.stopped {
		found = found || n == e.a
	}
	if !found {
		t.Fatal("not stopped on the next pass")
	}
}

// A deadline destroy that fails (the backup) is not retried on the next pass
// but after deadlineRetry; then it finishes.
func TestDeadlineDestroyBacksOff(t *testing.T) {
	e := newDeadlineEnv(t, OnDeadlineDestroy)
	e.mu.Lock()
	e.backErr = errors.New("disk full")
	e.mu.Unlock()
	e.now = e.now.Add(31 * time.Minute)
	e.b0().agentsPass(context.Background())
	e.b0().deadlineJobs.Wait()
	if r, _ := e.b0().workers.record(e.a); r.State != AgentActive {
		t.Fatalf("destroyed despite the failed backup: %s", r.State)
	}
	e.mu.Lock()
	e.backErr = nil
	e.mu.Unlock()
	e.now = e.now.Add(time.Minute)
	e.b0().agentsPass(context.Background())
	e.b0().deadlineJobs.Wait()
	if r, _ := e.b0().workers.record(e.a); r.State != AgentActive {
		t.Fatal("retried before deadlineRetry")
	}
	e.now = e.now.Add(deadlineRetry)
	e.b0().agentsPass(context.Background())
	e.b0().deadlineJobs.Wait()
	if r, _ := e.b0().workers.record(e.a); r.State != AgentDestroyed {
		t.Fatalf("not destroyed after deadlineRetry: %s", r.State)
	}
}

// The manager may not read a sealed agent's inbox: what it sends a hub user
// lands there. Nor may the sealed agent itself: it is in no room.
func TestSealedInboxIsNotTheManagers(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{}, func(t *TemplateSpec) { t.Sealed = true; t.ManagerMay = true })
	rec := callWorker(t, e.b, "/agent/spawn", `{"template":"session"}`, "test-manager")
	var s SpawnResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &s) != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if _, err := e.b.resolveListSubject("test-manager", s.Name); err == nil || !strings.Contains(err.Error(), "unknown worker") {
		t.Fatalf("manager reads the sealed inbox: %v", err)
	}
	if got, err := e.b.resolveListSubject(s.Name, ""); !errors.Is(err, errSealedCaller) {
		t.Fatalf("its own inbox: %q %v", got, err)
	}
}

// A sealed agent's records survive a broker restart with the seal, the
// deadline and the message mode.
func TestSealAndDeadlineSurviveARestart(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{}, func(t *TemplateSpec) { t.Sealed = true; t.MaxRuntime, t.OnDeadline = time.Hour, OnDeadlineStop })
	name := e.spawn(t, `{"template":"session"}`).Name
	again := newSpawnEnv(t, e.state(), func(t *TemplateSpec) { t.MaxRuntime, t.OnDeadline = time.Hour, OnDeadlineStop })
	r, ok := again.b.workers.record(name)
	if !ok || !r.Sealed || r.Deadline.IsZero() || r.OnDeadline != OnDeadlineStop {
		t.Fatalf("%+v", r)
	}
	if spec, _ := again.b.workers.get(name); spec.MessageMode != agentrt.MessageModeOwner {
		t.Fatalf("the reloaded spec has message mode %q (the template no longer seals; the record does)", spec.MessageMode)
	}
}
