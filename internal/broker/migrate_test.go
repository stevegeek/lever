package broker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
)

// fakeWorld stands for scion's side (hub records, scion homes, containers)
// and Lever's (homes, records, the gate) of the migration. failAt makes
// that step fail once.
type fakeWorld struct {
	mu        sync.Mutex
	hub       map[string]agentrt.Agent
	scionHome map[string]bool
	newHome   map[string]bool
	running   map[string]bool
	records   map[string]AgentAdoption
	backups   []string
	done      bool
	begun     bool
	unmoved   []string
	failAt    string
	// keepOnDelete: a delete that answers success but leaves the record.
	keepOnDelete bool
	calls        []string
}

func newFakeWorld() *fakeWorld {
	return &fakeWorld{hub: map[string]agentrt.Agent{}, scionHome: map[string]bool{}, newHome: map[string]bool{},
		running: map[string]bool{}, records: map[string]AgentAdoption{}}
}

// onHub adds a hub record with a scion home.
func (f *fakeWorld) onHub(name, phase string) {
	f.hub[name] = agentrt.Agent{Slug: name, Phase: phase, Image: "hub.local/agent:old"}
	f.scionHome[name] = true
	f.running[name] = phase == agentrt.PhaseRunning
}

var errInjected = errors.New("injected failure")

func (f *fakeWorld) fail(step string) bool {
	if f.failAt == step {
		f.failAt = ""
		return true
	}
	return false
}

func (f *fakeWorld) HubAgents(context.Context) ([]agentrt.Agent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "list")
	if f.fail("list") {
		return nil, errInjected
	}
	out := []agentrt.Agent{{Slug: "appname", Phase: agentrt.PhaseRunning}}
	for _, a := range f.hub {
		out = append(out, a)
	}
	return out, nil
}

func (f *fakeWorld) Suspend(_ context.Context, agent, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "suspend "+agent)
	if f.fail("suspend") {
		return errInjected
	}
	a := f.hub[agent]
	a.Phase = agentrt.PhaseSuspended
	f.hub[agent] = a
	f.running[agent] = false
	return nil
}

func (f *fakeWorld) Delete(_ context.Context, agent, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "delete "+agent)
	if f.fail("delete") {
		return errInjected
	}
	if f.keepOnDelete {
		f.keepOnDelete = false
		return nil
	}
	// scion deletes the record, any container, and whatever is at its home
	// path.
	delete(f.hub, agent)
	delete(f.scionHome, agent)
	f.running[agent] = false
	return nil
}

func (f *fakeWorld) config() *MigrationConfig {
	return &MigrationConfig{
		Legacy:       f,
		HubAgents:    f.HubAgents,
		DefaultImage: "lever.local/default:1",
		Backup: func(_ context.Context, agent string) (string, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.calls = append(f.calls, "backup "+agent)
			if f.fail("backup") {
				return "", errInjected
			}
			if !f.scionHome[agent] {
				return "", nil
			}
			id := "b-" + agent
			f.backups = append(f.backups, id)
			return id, nil
		},
		CheckAdopt: func(a AgentAdoption) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.fail("check") {
				return errInjected
			}
			if a.Opts.Image == "" || a.Opts.WorkspaceSubdir == "" {
				return errors.New("an unstartable record")
			}
			return nil
		},
		MoveHome: func(_ context.Context, agent string) (bool, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.calls = append(f.calls, "move "+agent)
			if f.running[agent] {
				return false, errors.New("moved a running agent's home")
			}
			if f.fail("move") {
				return false, errInjected
			}
			switch {
			case f.scionHome[agent] && f.newHome[agent]:
				return false, errors.New("both exist")
			case f.scionHome[agent]:
				f.scionHome[agent], f.newHome[agent] = false, true
				return false, nil
			case f.newHome[agent]:
				return false, nil
			}
			f.newHome[agent] = true
			return true, nil
		},
		Adopt: func(a AgentAdoption) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.calls = append(f.calls, "adopt "+a.Opts.Worker)
			if f.fail("adopt") {
				return errInjected
			}
			if _, ok := f.records[a.Opts.Worker]; ok {
				return errors.New("exists")
			}
			f.records[a.Opts.Worker] = a
			return nil
		},
		Release: func(agent string) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.calls = append(f.calls, "release "+agent)
			if f.fail("release") {
				return errInjected
			}
			f.unmoved = slices.DeleteFunc(f.unmoved, func(n string) bool { return n == agent })
			return nil
		},
		Begin: func(names []string) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.calls = append(f.calls, "begin")
			if f.fail("begin") {
				return errInjected
			}
			if f.done {
				return nil
			}
			f.begun, f.unmoved = true, slices.Clone(names)
			return nil
		},
		Adopted: func(agent string) (string, bool, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			a, ok := f.records[agent]
			if !ok {
				return "", false, nil
			}
			return migrateNext(a.Fresh), true, nil
		},
		SetDone: func() error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.fail("gate") {
				return errInjected
			}
			f.done, f.unmoved = true, nil
			return nil
		},
	}
}

func (f *fakeWorld) pending() (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.done, nil
}

// migrated is podmanrt's per-agent gate on the fake world.
func (f *fakeWorld) migrated(agent string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.done || (f.begun && !slices.Contains(f.unmoved, agent)), nil
}

func (f *fakeWorld) containerRunning(_ context.Context, agent string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.running[agent], nil
}

// migrateBroker is a broker with the config worker "worker" and the fake
// world wired.
func migrateBroker(t *testing.T) (*Broker, *fakeWorld) {
	t.Helper()
	b, _, _, _ := recycleBroker(t, "", true)
	w := newFakeWorld()
	b.migration = w.config()
	b.migrationPending = w.pending
	b.agentMigrated = w.migrated
	b.containerRunning = w.containerRunning
	migrateStopPoll = time.Millisecond
	return b, w
}

func runMigrate(t *testing.T, b *Broker) MigrateReport {
	t.Helper()
	rec := callOperator(t, b, http.MethodPost, PathOperatorMigrateAgents, `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("migrate: %d %s", rec.Code, rec.Body)
	}
	var rep MigrateReport
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	return rep
}

// Each step's failure leaves a state the next run continues from: fail each
// step once, check what is left, then run again to the end.
func TestMigrateEveryPrefixThenContinue(t *testing.T) {
	for _, step := range []string{"check", "suspend", "backup", "move", "adopt", "delete", "unconfirmed", "release", "gate"} {
		t.Run(step, func(t *testing.T) {
			b, w := migrateBroker(t)
			w.onHub("worker", agentrt.PhaseRunning)
			if step == "unconfirmed" {
				w.keepOnDelete = true
			} else {
				w.failAt = step
			}
			rep := runMigrate(t, b)
			if rep.Done || len(rep.Failed) != 1 || w.done {
				t.Fatalf("first run: %+v (gate done %v); want one failure and the gate pending", rep, w.done)
			}
			switch step {
			case "check", "suspend", "backup":
				// Nothing has changed: the agent is wholly on scion.
				if !w.scionHome["worker"] || w.newHome["worker"] || len(w.records) != 0 {
					t.Fatalf("%s failed but something changed: %+v", step, w)
				}
			case "move":
				if !w.scionHome["worker"] || len(w.records) != 0 {
					t.Fatalf("a failed move changed something: %+v", w)
				}
			case "delete", "unconfirmed", "release", "gate":
				// Adopted: the record is Lever's even with the hub record left.
				if _, ok := w.records["worker"]; !ok || !w.newHome["worker"] {
					t.Fatalf("%s failed before the agent was adopted: %+v", step, w)
				}
			}
			// The gate lifts only after a confirmed hub delete (and its
			// release): until then the adopted agent stays refused.
			if ok, _ := w.migrated("worker"); ok != (step == "gate") {
				t.Fatalf("%s failed: worker migrated = %v", step, ok)
			}
			if step == "backup" && slices.Contains(w.calls, "move worker") {
				t.Fatal("the home moved after a failed backup")
			}
			rep = runMigrate(t, b)
			if !rep.Done || len(rep.Failed) != 0 || !w.done {
				t.Fatalf("second run: %+v", rep)
			}
			if _, ok := w.hub["worker"]; ok || w.scionHome["worker"] || !w.newHome["worker"] {
				t.Fatalf("not wholly moved: %+v", w)
			}
			a := w.records["worker"]
			if a.Stopped || a.Fresh || a.Spawned || a.Opts.Image != fakeRecordImage || a.Opts.WorkspaceSubdir != "workers/worker" {
				t.Fatalf("adopted = %+v", a)
			}
			if !slices.Contains(a.Opts.Volumes, agentrt.VolumeMount{Source: "/run/user/501/lever/tickets/worker", Target: workerTicketMount, ReadOnly: true}) {
				t.Fatalf("no ticket mount: %+v", a.Opts.Volumes)
			}
			// The backup always came before the move.
			bi, mi := slices.Index(w.calls, "backup worker"), slices.Index(w.calls, "move worker")
			if bi < 0 || mi < bi {
				t.Fatalf("calls %v: the backup must come first", w.calls)
			}
		})
	}
}

func TestMigrateRunningAgentIsSuspendedFirst(t *testing.T) {
	b, w := migrateBroker(t)
	w.onHub("worker", agentrt.PhaseRunning)
	rep := runMigrate(t, b)
	if !rep.Done || len(rep.Migrated) != 1 || rep.Migrated[0] != (MigratedAgent{Name: "worker", Backup: "b-worker", NextStart: "continue"}) {
		t.Fatalf("report %+v", rep)
	}
	si, bi := slices.Index(w.calls, "suspend worker"), slices.Index(w.calls, "backup worker")
	if si < 0 || bi < si {
		t.Fatalf("calls %v: suspend must come first", w.calls)
	}
}

// A hub phase that reads suspended does not hide a running container:
// podman's own state is read too.
func TestMigrateRunningContainerUnderAQuietPhase(t *testing.T) {
	b, w := migrateBroker(t)
	w.onHub("worker", agentrt.PhaseSuspended)
	w.running["worker"] = true
	if rep := runMigrate(t, b); !rep.Done {
		t.Fatalf("report %+v", rep)
	}
	if !slices.Contains(w.calls, "suspend worker") {
		t.Fatalf("calls %v: the running container was not suspended", w.calls)
	}
}

// A container that does not go within the wait stops this agent with
// nothing moved.
func TestMigrateContainerThatStaysUp(t *testing.T) {
	b, w := migrateBroker(t)
	old := migrateStopWait
	migrateStopWait = 20 * time.Millisecond
	t.Cleanup(func() { migrateStopWait = old })
	w.onHub("worker", agentrt.PhaseRunning)
	b.containerRunning = func(context.Context, string) (bool, error) { return true, nil }
	rep := runMigrate(t, b)
	if rep.Done || len(rep.Failed) != 1 || rep.Failed[0].Step != migrateStepSuspend {
		t.Fatalf("report %+v", rep)
	}
	if slices.Contains(w.calls, "backup worker") || slices.Contains(w.calls, "move worker") {
		t.Fatalf("calls %v: went on with the container up", w.calls)
	}
}

func TestMigrateNextStart(t *testing.T) {
	for phase, want := range map[string]string{
		agentrt.PhaseStopped:   "fresh",
		agentrt.PhaseSuspended: "continue",
		agentrt.PhaseError:     "continue",
		"halted":               "continue",
		agentrt.PhaseRunning:   "continue",
	} {
		b, w := migrateBroker(t)
		w.onHub("worker", phase)
		rep := runMigrate(t, b)
		if !rep.Done || len(rep.Migrated) != 1 || rep.Migrated[0].NextStart != want {
			t.Fatalf("%s: %+v, want next start %s", phase, rep, want)
		}
		if a := w.records["worker"]; a.Stopped != (phase == agentrt.PhaseStopped) {
			t.Fatalf("%s: stopped = %v", phase, a.Stopped)
		}
	}
}

// No home to move: an empty one is made and the next start is fresh.
func TestMigrateNoHomeStartsFresh(t *testing.T) {
	b, w := migrateBroker(t)
	w.onHub("worker", agentrt.PhaseSuspended)
	w.scionHome["worker"] = false
	rep := runMigrate(t, b)
	if !rep.Done || rep.Migrated[0].NextStart != "fresh" || rep.Migrated[0].Backup != "" || !w.records["worker"].Fresh {
		t.Fatalf("report %+v, record %+v", rep, w.records["worker"])
	}
}

func TestMigrateSpawnedAgents(t *testing.T) {
	b, w := migrateBroker(t)
	tmpl := TemplateSpec{Name: "session", DirRoot: "sessions", Worker: func(name string) WorkerSpec {
		return WorkerSpec{Name: name, WorkspaceSubdir: "sessions/" + name, TicketDir: "/run/user/501/lever/tickets/" + name, Image: "lever.local/agent:1"}
	}}
	now := time.Now()
	b.workers.load([]TemplateSpec{tmpl}, AgentsState{Agents: []AgentRecord{
		{Name: "s-live", Template: "session", State: AgentActive, Dir: "sessions/s-live", CreatedAt: now},
		{Name: "s-gone", Template: "removed", State: AgentActive, Dir: "removed/s-gone", CreatedAt: now},
		{Name: "s-dead", Template: "session", State: AgentDestroyed, Dir: "sessions/s-dead", CreatedAt: now},
	}}, "/tree")
	w.onHub("s-live", agentrt.PhaseSuspended)
	w.onHub("s-gone", agentrt.PhaseSuspended)
	w.onHub("s-dead", agentrt.PhaseSuspended)
	w.onHub("stranger", agentrt.PhaseRunning)
	w.hub["Bad Name"] = agentrt.Agent{Slug: "Bad Name"}
	rep := runMigrate(t, b)
	if !rep.Done || len(rep.Failed) != 0 {
		t.Fatalf("report %+v", rep)
	}
	live, gone := w.records["s-live"], w.records["s-gone"]
	if !live.Spawned || live.Stopped || live.Opts.Image != "lever.local/agent:1" {
		t.Fatalf("s-live adopted %+v", live)
	}
	// Its template is gone: adopted stopped, for destroy, on the configured
	// default image, never the hub's.
	if !gone.Spawned || !gone.Stopped || gone.Opts.Image != "lever.local/default:1" || gone.Opts.WorkspaceSubdir != "removed/s-gone" {
		t.Fatalf("s-gone adopted %+v", gone)
	}
	// Unknown records are named and left alone.
	if _, ok := w.records["s-dead"]; ok {
		t.Fatal("a destroyed agent was adopted")
	}
	for _, n := range []string{"s-dead", "stranger"} {
		if !slices.Contains(rep.Left, n) {
			t.Fatalf("left %v, want %s", rep.Left, n)
		}
		if _, ok := w.hub[n]; !ok || slices.Contains(w.calls, "suspend "+n) || slices.Contains(w.calls, "delete "+n) {
			t.Fatalf("%s was touched: %v", n, w.calls)
		}
	}
	for _, l := range rep.Left {
		if strings.Contains(l, "Bad Name") {
			t.Fatal("a hub record's bad name was echoed")
		}
	}
	if len(rep.Left) != 3 {
		t.Fatalf("left %v", rep.Left)
	}
	// The manager's record is never touched.
	if slices.Contains(w.calls, "delete appname") || slices.Contains(w.calls, "suspend appname") {
		t.Fatalf("the manager was touched: %v", w.calls)
	}
}

// With no configured default image, a spawned agent whose template is gone
// is not adopted on the hub's image: it fails, and stays refused.
func TestMigrateNoDefaultImageNeverUsesTheHubs(t *testing.T) {
	b, w := migrateBroker(t)
	b.migration.DefaultImage = ""
	b.workers.load(nil, AgentsState{Agents: []AgentRecord{
		{Name: "s-gone", Template: "removed", State: AgentActive, Dir: "removed/s-gone", CreatedAt: time.Now()},
	}}, "/tree")
	w.onHub("s-gone", agentrt.PhaseSuspended)
	rep := runMigrate(t, b)
	if rep.Done || len(rep.Failed) != 1 || rep.Failed[0].Name != "s-gone" {
		t.Fatalf("report %+v", rep)
	}
	if _, ok := w.records["s-gone"]; ok {
		t.Fatal("adopted with no configured image")
	}
	if ok, _ := w.migrated("s-gone"); ok {
		t.Fatal("s-gone is not gated")
	}
}

// An agent whose backup keeps failing is finished by the operator's
// --move-without-backup: moved, its conversation not backed up, reported.
func TestMigrateMoveWithoutBackup(t *testing.T) {
	b, w := migrateBroker(t)
	w.onHub("worker", agentrt.PhaseSuspended)
	w.failAt = "backup"
	if rep := runMigrate(t, b); rep.Done || len(rep.Failed) != 1 || rep.Failed[0].Step != migrateStepBackup {
		t.Fatalf("first run: %+v", rep)
	}
	w.calls = nil
	rec := callOperator(t, b, http.MethodPost, PathOperatorMigrateAgents, `{"move_without_backup":["worker"]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("migrate: %d %s", rec.Code, rec.Body)
	}
	var rep MigrateReport
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if !rep.Done || len(rep.Migrated) != 1 || !rep.Migrated[0].BackupSkipped || rep.Migrated[0].Backup != "" {
		t.Fatalf("report %+v", rep)
	}
	if slices.Contains(w.calls, "backup worker") || !slices.Contains(w.calls, "move worker") {
		t.Fatalf("calls %v", w.calls)
	}
	for _, body := range []string{`{"move_without_backup":["Bad Name"]}`, `{"nope":1}`} {
		if rec := callOperator(t, b, http.MethodPost, PathOperatorMigrateAgents, body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
}

// The gate: "done" only with no failure, and a second call is a no-op that
// reads nothing from the hub.
func TestMigrateGate(t *testing.T) {
	b, w := migrateBroker(t)
	w.onHub("worker", agentrt.PhaseSuspended)
	w.onHub("other", agentrt.PhaseSuspended) // unknown: left, does not hold the gate
	w.failAt = "backup"
	if rep := runMigrate(t, b); rep.Done || w.done {
		t.Fatal("the gate opened with a failure")
	}
	if rep := runMigrate(t, b); !rep.Done || !w.done {
		t.Fatalf("report %+v", rep)
	}
	w.calls = nil
	rep := runMigrate(t, b)
	if !rep.Done || len(rep.Migrated)+len(rep.Failed)+len(rep.Left) != 0 || len(w.calls) != 0 {
		t.Fatalf("second call: %+v, calls %v", rep, w.calls)
	}
	// Once done, worker verbs run again.
	if rec := callOperator(t, b, http.MethodPost, PathOperatorWorkerSuspend, `{"worker":"worker"}`); rec.Code == http.StatusServiceUnavailable {
		t.Fatalf("a verb after the migration: %d %s", rec.Code, rec.Body)
	}
}

// One agent that keeps failing holds up no other: before any run every
// agent waits; after a run with one failure only that agent is refused, by
// name, and the agents adopted work.
func TestMigrateGateIsPerAgent(t *testing.T) {
	b, w := migrateBroker(t)
	b.workers.put(WorkerSpec{Name: "w2", WorkspaceSubdir: "workers/w2", Image: fakeRecordImage})
	w.onHub("worker", agentrt.PhaseSuspended)
	w.onHub("w2", agentrt.PhaseSuspended)
	suspend := func(name string) *httptest.ResponseRecorder {
		return callOperator(t, b, http.MethodPost, PathOperatorWorkerSuspend, `{"worker":"`+name+`"}`)
	}
	assertMigrationRefusal(t, "worker before any run", suspend("worker"))
	w.failAt = "backup" // w2 sorts first
	rep := runMigrate(t, b)
	if rep.Done || len(rep.Failed) != 1 || rep.Failed[0].Name != "w2" || len(rep.Migrated) != 1 {
		t.Fatalf("report %+v", rep)
	}
	if rec := suspend("worker"); rec.Code == http.StatusServiceUnavailable {
		t.Fatalf("an adopted agent is held by another's failure: %d %s", rec.Code, rec.Body)
	}
	rec := suspend("w2")
	assertMigrationRefusal(t, "w2 after its failure", rec)
	if !strings.Contains(rec.Body.String(), "agent w2 ") {
		t.Fatalf("the refusal does not name w2: %s", rec.Body)
	}
	if rep := runMigrate(t, b); !rep.Done {
		t.Fatalf("second run: %+v", rep)
	}
	if rec := suspend("w2"); rec.Code == http.StatusServiceUnavailable {
		t.Fatalf("w2 after the gate is done: %d %s", rec.Code, rec.Body)
	}
}

// A run that cannot record who waits changes nothing.
func TestMigrateBeginFails(t *testing.T) {
	b, w := migrateBroker(t)
	w.onHub("worker", agentrt.PhaseSuspended)
	w.failAt = "begin"
	if rec := callOperator(t, b, http.MethodPost, PathOperatorMigrateAgents, `{}`); rec.Code != http.StatusBadGateway {
		t.Fatalf("begin failed: %d %s", rec.Code, rec.Body)
	}
	if len(w.records) != 0 || len(w.backups) != 0 || w.begun {
		t.Fatalf("a failed begin changed something: records=%v backups=%v", w.records, w.backups)
	}
}

func TestMigrateRefusals(t *testing.T) {
	b, _, _, _ := recycleBroker(t, "", true)
	if rec := callOperator(t, b, http.MethodPost, PathOperatorMigrateAgents, `{}`); rec.Code != http.StatusBadGateway {
		t.Fatalf("not wired: %d", rec.Code)
	}
	b, w := migrateBroker(t)
	w.failAt = "list"
	if rec := callOperator(t, b, http.MethodPost, PathOperatorMigrateAgents, `{}`); rec.Code != http.StatusBadGateway || w.done {
		t.Fatalf("hub list failed: %d", rec.Code)
	}
	b.migrateMu.Lock()
	rec := callOperator(t, b, http.MethodPost, PathOperatorMigrateAgents, `{}`)
	b.migrateMu.Unlock()
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("a second migration at once: %d", rec.Code)
	}
}

// A purge, recycle or destroy logs DELETED for the record it deleted; a
// failed one logs nothing.
func TestPurgeLogsDeleted(t *testing.T) {
	b, rt, _, _ := recycleBroker(t, agentrt.PhaseSuspended, true)
	b.activity = newFakeActivity("worker")
	b.events = newEventLog(t.TempDir())
	rt.purgeErr = errors.New("unconfirmed")
	if rec := callOperator(t, b, http.MethodPost, PathOperatorWorkerPurge, `{"worker":"worker"}`); rec.Code == http.StatusOK {
		t.Fatalf("failed purge answered %d", rec.Code)
	}
	if got, _ := b.events.For("rec-worker", "", false); len(got) != 0 {
		t.Fatalf("a failed purge logged %v", got)
	}
	rt.purgeErr = nil
	if rec := callOperator(t, b, http.MethodPost, PathOperatorWorkerPurge, `{"worker":"worker"}`); rec.Code != http.StatusOK {
		t.Fatalf("purge: %d %s", rec.Code, rec.Body)
	}
	got, _ := b.events.For("rec-worker", "", false)
	if len(got) != 1 || got[0]["status"] != EventDeleted || got[0]["source"] != EventSourceLever {
		t.Fatalf("events %v, want one DELETED", got)
	}
}

func TestRecycleLogsDeleted(t *testing.T) {
	b, _, _, _ := recycleBroker(t, agentrt.PhaseSuspended, true)
	b.activity = newFakeActivity("worker")
	b.events = newEventLog(t.TempDir())
	if rec := callWorker(t, b, "/worker/recycle", recycleBody, "test-manager"); rec.Code != http.StatusOK {
		t.Fatalf("recycle: %d %s", rec.Code, rec.Body)
	}
	got, _ := b.events.For("rec-worker", "", false)
	if len(got) != 1 || got[0]["status"] != EventDeleted {
		t.Fatalf("events %v, want one DELETED", got)
	}
}

// A failed delivery to any agent, the manager included, logs
// DELIVERY_FAILED, with fixed text; a held message logs nothing.
func TestDeliveryFailedIsLogged(t *testing.T) {
	b, act, _, _ := statusBroker(t)
	act.ids[b.managerSlug] = "rec-manager"
	rt := &fakeDirectiveRuntime{msgErr: errors.New("podman: exit status 1 (secret text)")}
	rt.agents = map[string][]agentrt.Agent{}
	b.runtime = rt
	if err := b.deliver(context.Background(), "worker", agentrt.MsgOpts{To: "agent:worker", Body: "x"}); err == nil {
		t.Fatal("no error")
	}
	got, _ := b.events.For("rec-worker", "", false)
	if len(got) != 1 || got[0]["status"] != EventDeliveryFailed || strings.Contains(got[0]["message"].(string), "secret") {
		t.Fatalf("events %v, want one DELIVERY_FAILED with fixed text", got)
	}
	_ = b.deliver(context.Background(), b.managerSlug, agentrt.MsgOpts{To: "agent:" + b.managerSlug, Body: "x"})
	if got, _ := b.events.For("rec-manager", "", false); len(got) != 1 || got[0]["status"] != EventDeliveryFailed || got[0]["agent"] != b.managerSlug {
		t.Fatalf("the manager's failed delivery: %v, want one DELIVERY_FAILED", got)
	}
	rt.msgErr = agentrt.ErrMessageHeld
	_ = b.deliver(context.Background(), "worker", agentrt.MsgOpts{To: "agent:worker", Body: "x"})
	if got, _ := b.events.For("rec-worker", "", false); len(got) != 1 {
		t.Fatalf("a held message was logged: %v", got)
	}
}

// TestMigrateListsTheHubByTheRecordedProject: the hub's records come from
// MigrationConfig.HubAgents (the recorded hub project id), never from a
// scion list through the tree. With no recorded id the list fails, and the
// migration and the hub-orphan purge fail closed: nothing is begun,
// suspended or deleted. A config without the lister is not wired at all.
func TestMigrateListsTheHubByTheRecordedProject(t *testing.T) {
	errNoID := errors.New("no hub project id is recorded")
	b, w := migrateBroker(t)
	w.onHub("worker", agentrt.PhaseRunning)
	w.onHub("hubghost", agentrt.PhaseStopped)
	b.migration.HubAgents = func(context.Context) ([]agentrt.Agent, error) { return nil, errNoID }
	if rec := callOperator(t, b, http.MethodPost, PathOperatorMigrateAgents, `{}`); rec.Code != http.StatusBadGateway {
		t.Fatalf("migrate with no recorded project: %d %s", rec.Code, rec.Body)
	}
	if rec := callOperator(t, b, http.MethodPost, PathOperatorWorkerPurge, `{"worker":"hubghost","orphan":true}`); rec.Code != http.StatusBadGateway {
		t.Fatalf("purge with no recorded project: %d %s", rec.Code, rec.Body)
	}
	if w.begun || len(w.records) != 0 || len(w.calls) != 0 {
		t.Fatalf("a failed hub list changed something: begun=%v records=%v calls=%v", w.begun, w.records, w.calls)
	}
	b.migration.HubAgents = nil
	if b.migration.complete() {
		t.Fatal("a migration config without HubAgents is complete")
	}
	if rec := callOperator(t, b, http.MethodPost, PathOperatorMigrateAgents, `{}`); rec.Code != http.StatusBadGateway {
		t.Fatalf("migrate without a hub lister: %d %s", rec.Code, rec.Body)
	}
}
