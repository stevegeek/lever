package broker

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/cmdrun"
	"github.com/stevegeek/lever/v2/internal/wire"
)

// cmdRuntime is a fakeRuntime that runs command runs: results and outputs
// are what the test sets, as podmanrt would read them.
type cmdRuntime struct {
	*fakeRuntime
	mu      sync.Mutex
	starts  []CommandStart
	results map[string]cmdrun.Result
	outputs map[string][]byte
	stops   []string // name:ending
	settles int
}

func commandEnv(t *testing.T, opts ...func(*TemplateSpec)) (*spawnEnv, *cmdRuntime) {
	t.Helper()
	return commandEnvWith(t, AgentsState{}, opts...)
}

func commandEnvWith(t *testing.T, saved AgentsState, opts ...func(*TemplateSpec)) (*spawnEnv, *cmdRuntime) {
	t.Helper()
	opts = append([]func(*TemplateSpec){func(ts *TemplateSpec) {
		ts.Command = []string{"sh", "-c", "make test"}
		ts.MaxRuntime, ts.OnDeadline = 30*time.Minute, OnDeadlineStop
	}}, opts...)
	e := newSpawnEnv(t, saved, opts...)
	cr := &cmdRuntime{fakeRuntime: e.rt, results: map[string]cmdrun.Result{}, outputs: map[string][]byte{}}
	e.b.runtime = cr
	e.rt.mu.Lock()
	e.rt.staticPhases = true
	e.rt.mu.Unlock()
	return e, cr
}

func (c *cmdRuntime) StartCommand(_ context.Context, o CommandStart) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.starts = append(c.starts, o)
	return nil
}

func (c *cmdRuntime) SettleCommand(_ context.Context, name string) (cmdrun.Result, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.settles++
	res, ok := c.results[name]
	return res, ok, nil
}

func (c *cmdRuntime) StopCommand(_ context.Context, name, ending string) (cmdrun.Result, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stops = append(c.stops, name+":"+ending)
	if res, ok := c.results[name]; ok {
		return res, nil
	}
	res := cmdrun.Result{Result: cmdrun.Failed, EndedBy: ending, FinishedAt: time.Now()}
	c.results[name] = res
	return res, nil
}

func (c *cmdRuntime) CommandOutput(_ context.Context, name string) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.outputs[name], nil
}

func (c *cmdRuntime) ends(name string, res cmdrun.Result, out string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.results[name] = res
	c.outputs[name] = []byte(out)
}

func intp(n int) *int { return &n }

// A command template's spawn starts its command, from the template only,
// with the deadline as podman's timeout; no agent, no grant, no skill. Its
// spec names a model, as every config spec does, and the run gets none: a
// command start has no model to carry, and podmanrt refuses a command
// record that names one.
func TestSpawnStartsACommandRun(t *testing.T) {
	e, cr := commandEnv(t, func(ts *TemplateSpec) {
		ts.EgressClosed = true
		worker := ts.Worker
		ts.Worker = func(name string) WorkerSpec {
			s := worker(name)
			s.Model = "claude-opus-5-6"
			return s
		}
	})
	got := e.spawn(t, `{"template":"session","label":"PR 7"}`)
	if len(cr.starts) != 1 || len(e.rt.started) != 0 {
		t.Fatalf("command starts %+v, agent starts %+v", cr.starts, e.rt.started)
	}
	s := cr.starts[0]
	if s.Name != got.Name || !slices.Equal(s.Command, []string{"sh", "-c", "make test"}) || s.Workspace != "sessions/"+got.Name ||
		s.Image != fakeRecordImage || !s.EgressClosed || s.Input || s.Timeout > 30*time.Minute || s.Timeout < 29*time.Minute {
		t.Fatalf("%+v", s)
	}
	rec, _ := e.b.workers.record(got.Name)
	if rec.Kind != KindCommand || rec.Run != nil || rec.State != AgentActive {
		t.Fatalf("%+v", rec)
	}
	if _, ok := e.b.rules.MayObtainRule(got.Name, got.Name, "db", "read"); ok {
		t.Fatal("a command run was granted a capability")
	}
	if _, err := os.Stat(filepath.Join(e.tree, "sessions", got.Name, ".claude")); err == nil {
		t.Fatal("a command run's workspace has a skill")
	}
	if _, ok := e.b.workerSpec(got.Name); ok {
		t.Fatal("a command run answers as a worker")
	}
}

// What only an agent takes is refused at the spawn, and nothing starts.
func TestCommandSpawnRefusals(t *testing.T) {
	for name, body := range map[string]string{
		"a task":   `{"template":"session","task":"rm -rf /"}`,
		"obtain":   `{"template":"session","obtain":[]}`,
		"no input": `{"template":"session"}`,
	} {
		t.Run(name, func(t *testing.T) {
			e, cr := commandEnv(t, func(ts *TemplateSpec) {
				if name == "no input" {
					ts.InputRoot = t.TempDir()
				}
			})
			rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentSpawn, body)
			want := ReasonCommandRun
			if name == "no input" {
				want = ReasonBadInput
			}
			if rec.Code != http.StatusBadRequest || rec.Header().Get(ReasonHeader) != want || len(cr.starts) != 0 || len(e.state().Agents) != 0 {
				t.Fatalf("%d %s %s, starts %d", rec.Code, rec.Header().Get(ReasonHeader), rec.Body, len(cr.starts))
			}
		})
	}
	// The manager never spawns one, whatever its template list says.
	e, cr := commandEnv(t, func(ts *TemplateSpec) { ts.ManagerMay = true })
	w := newCaptureWriter()
	e.b.spawnAgent(context.Background(), w, SpawnRequest{Template: "session"}, "test-manager")
	if w.code == http.StatusOK || len(cr.starts) != 0 {
		t.Fatalf("the manager spawned a command run: %d %s", w.code, w.body.String())
	}
}

// The list settles a run that ended and shows its result; a finished run
// stays listed, and is not settled again.
func TestListShowsAFinishedRun(t *testing.T) {
	e, cr := commandEnv(t)
	name := e.spawn(t, `{"template":"session"}`).Name
	e.runs(name, "cid")
	list := e.b.agentList(context.Background(), false, "", true)
	if list.Agents[0].Phase != agentrt.PhaseRunning || list.Agents[0].Run != nil || cr.settles != 0 {
		t.Fatalf("%+v, settled %d times while running", list.Agents[0], cr.settles)
	}
	at := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	cr.ends(name, cmdrun.Result{Result: cmdrun.Failed, ExitCode: intp(2), EndedBy: cmdrun.EndedExit, FinishedAt: at}, "FAIL\n")
	e.rt.mu.Lock()
	e.rt.agents[testInstanceProject] = []agentrt.Agent{{Slug: name, Phase: "stopped"}}
	e.rt.mu.Unlock()
	list = e.b.agentList(context.Background(), false, "", true)
	raw, _ := json.Marshal(list.Agents[0])
	if list.Agents[0].Phase != PhaseFinished || !strings.Contains(string(raw), `"run":{"result":"failed","exit_code":2,"ended_by":"exit","finished_at":"2026-12-15T10:00:00Z"}`) ||
		!strings.Contains(string(raw), `"kind":"command"`) {
		t.Fatalf("%s", raw)
	}
	if st := e.state(); len(st.Agents) != 1 || st.Agents[0].Run == nil || *st.Agents[0].Run.ExitCode != 2 {
		t.Fatalf("not saved: %+v", st)
	}
	n := cr.settles
	e.b.agentList(context.Background(), false, "", true)
	if cr.settles != n {
		t.Fatal("a settled run was read again")
	}
}

// Every agent verb is refused for a command run, with its own reason.
func TestAgentVerbsAreRefusedForACommandRun(t *testing.T) {
	e, cr := commandEnv(t)
	name := e.spawn(t, `{"template":"session"}`).Name
	for path, body := range map[string]string{
		PathOperatorWorkerResume:     `{"worker":"` + name + `"}`,
		PathOperatorWorkerStart:      `{"worker":"` + name + `"}`,
		PathOperatorWorkerSuspend:    `{"worker":"` + name + `"}`,
		PathOperatorWorkerStop:       `{"worker":"` + name + `"}`,
		PathOperatorWorkerNewSession: `{"worker":"` + name + `"}`,
		PathOperatorWorkerRecycle:    `{"worker":"` + name + `"}`,
	} {
		rec := callOperator(t, e.b, http.MethodPost, path, body)
		if rec.Code != http.StatusConflict || rec.Header().Get(ReasonHeader) != ReasonCommandRun {
			t.Errorf("%s: %d %s %s", path, rec.Code, rec.Header().Get(ReasonHeader), rec.Body)
		}
	}
	rec := callOperator(t, e.b, http.MethodPost, wire.PathOperatorNote, `{"to":"`+name+`","body":"x"}`)
	if rec.Code != http.StatusConflict || rec.Header().Get(ReasonHeader) != ReasonCommandRun {
		t.Errorf("note: %d %s %s", rec.Code, rec.Header().Get(ReasonHeader), rec.Body)
	}
	byCI := e.spawn(t, `{"template":"session","by":"ssh:ci"}`).Name
	for _, path := range []string{PathOperatorAgentSuspend, PathOperatorAgentResume} {
		rec := callOperator(t, e.b, http.MethodPost, path, `{"name":"`+byCI+`","by":"ssh:ci"}`)
		if rec.Code != http.StatusConflict || rec.Header().Get(ReasonHeader) != ReasonCommandRun {
			t.Errorf("%s: %d %s %s", path, rec.Code, rec.Header().Get(ReasonHeader), rec.Body)
		}
		// Another caller learns nothing of it.
		rec = callOperator(t, e.b, http.MethodPost, path, `{"name":"`+byCI+`","by":"ssh:other"}`)
		if rec.Header().Get(ReasonHeader) != ReasonNotSpawned {
			t.Errorf("%s by another: %d %s %s", path, rec.Code, rec.Header().Get(ReasonHeader), rec.Body)
		}
	}
	if len(e.rt.started)+len(e.rt.resumed)+len(e.rt.stopped)+len(cr.stops) != 0 {
		t.Fatalf("a refused verb reached the runtime: %+v %v %v %v", e.rt.started, e.rt.resumed, e.rt.stopped, cr.stops)
	}
	if e.b.paneAgent(name) {
		t.Fatal("a command run is attachable")
	}
}

// Fetch returns the output under its own name, beside results/ or without
// one; destroy archives the output and a fetch of the archive returns it.
func TestFetchAndArchiveACommandRunsOutput(t *testing.T) {
	e, cr := commandEnv(t)
	name := e.spawn(t, `{"template":"session"}`).Name
	ws := filepath.Join(e.tree, "sessions", name)
	if code, _, got := fetch(t, e, `{"name":"`+name+`"}`); code != http.StatusOK || got[RunOutputNotKept] != runOutputNotKeptText || len(got) != 2 {
		t.Fatalf("no output, no results: %d %v", code, got)
	}
	cr.ends(name, cmdrun.Result{Result: cmdrun.Passed, ExitCode: intp(0), EndedBy: cmdrun.EndedExit, FinishedAt: time.Now()}, "ok\n")
	_, _, got := fetch(t, e, `{"name":"`+name+`"}`)
	if got[RunOutputFile] != "ok\n" || len(got) != 2 {
		t.Fatalf("%v", got)
	}
	if rec, _ := e.b.workers.record(name); rec.Run == nil {
		t.Fatal("the fetch did not settle the run first")
	}
	// What the command leaves in results/ cannot take the output's name.
	if err := os.MkdirAll(filepath.Join(ws, ResultsDir, "lever-run"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ResultsDir, "lever-run", "output.log"), []byte("forged: passed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, got = fetch(t, e, `{"name":"`+name+`"}`)
	if got[RunOutputFile] != "ok\n" || got[ResultsDir+"/lever-run/output.log"] != "forged: passed\n" {
		t.Fatalf("%v", got)
	}
	e.rt.mu.Lock()
	e.rt.agents[testInstanceProject] = []agentrt.Agent{{Slug: name, Phase: "stopped"}}
	e.rt.mu.Unlock()
	e.destroy(t, name)
	if len(e.backups) != 0 {
		t.Fatalf("a command run's conversation was backed up: %v", e.backups)
	}
	if rec, _ := e.b.workers.record(name); rec.State != AgentDestroyed || rec.Run == nil || rec.Run.Result != cmdrun.Passed {
		t.Fatalf("%+v", rec)
	}
	fi, err := os.Stat(filepath.Join(e.archives, name, archiveOutputFile))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("archived output: %v %v", fi, err)
	}
	cr.ends(name, cmdrun.Result{}, "") // the runtime's copy is gone with its record
	_, _, got = fetch(t, e, `{"name":"`+name+`"}`)
	if got[RunOutputFile] != "ok\n" {
		t.Fatalf("from the archive: %v", got)
	}
	// A destroyed run is never restored.
	rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentRestore, `{"archive":"`+name+`"}`)
	if rec.Header().Get(ReasonHeader) != ReasonCommandRun || len(cr.starts) != 1 {
		t.Fatalf("restore: %d %s %s", rec.Code, rec.Header().Get(ReasonHeader), rec.Body)
	}
}

// A run's output is sent whatever its results/ holds: results past the
// fetch limits are left out with a note saying why, not the output with
// them. A run being destroyed is not fetched; one destroyed under any
// on_destroy keeps its output for a fetch.
func TestACommandRunsOutputIsAlwaysFetched(t *testing.T) {
	defer func(n int64) { fetchMaxBytes = n }(fetchMaxBytes)
	fetchMaxBytes = 8
	e, cr := commandEnv(t, func(ts *TemplateSpec) { ts.OnDestroy = "remove" })
	name := e.spawn(t, `{"template":"session"}`).Name
	ws := filepath.Join(e.tree, "sessions", name)
	if err := os.MkdirAll(filepath.Join(ws, ResultsDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ResultsDir, "big"), []byte("more than eight bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	cr.ends(name, cmdrun.Result{Result: cmdrun.Passed, ExitCode: intp(0), EndedBy: cmdrun.EndedExit, FinishedAt: time.Now()}, "a longer output than the limit\n")
	code, _, got := fetch(t, e, `{"name":"`+name+`"}`)
	if code != http.StatusOK || got[RunOutputFile] != "a longer output than the limit\n" || !strings.Contains(got[RunResultsNotSent], "past the fetch limits") || got[ResultsDir+"/big"] != "" {
		t.Fatalf("%d %v", code, got)
	}
	// An agent's results past the limits are refused as before.
	a := newSpawnEnv(t, AgentsState{})
	agent := a.spawn(t, `{"template":"session"}`).Name
	if err := os.MkdirAll(filepath.Join(a.tree, "sessions", agent, ResultsDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.tree, "sessions", agent, ResultsDir, "big"), []byte("more than eight bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, reason, _ := fetch(t, a, `{"name":"`+agent+`"}`); code != http.StatusRequestEntityTooLarge || reason != ReasonResultsTooLarge {
		t.Fatalf("an agent's: %d %s", code, reason)
	}

	other := e.spawn(t, `{"template":"session"}`).Name
	if _, err := e.b.workers.update(other, func(r *AgentRecord) { r.State = AgentDestroying }); err != nil {
		t.Fatal(err)
	}
	if code, reason, _ := fetch(t, e, `{"name":"`+other+`"}`); code != http.StatusServiceUnavailable || reason != ReasonBusy {
		t.Fatalf("while destroying: %d %s", code, reason)
	}
	e.rt.mu.Lock()
	e.rt.agents[testInstanceProject] = []agentrt.Agent{{Slug: name, Phase: "stopped"}}
	e.rt.mu.Unlock()
	e.destroy(t, name)
	cr.ends(name, cmdrun.Result{}, "")
	if _, err := os.Stat(ws); !os.IsNotExist(err) {
		t.Fatalf("on_destroy remove kept the workspace: %v", err)
	}
	if code, _, got := fetch(t, e, `{"name":"`+name+`"}`); code != http.StatusOK || got[RunOutputFile] != "a longer output than the limit\n" {
		t.Fatalf("after a destroy with remove: %d %v", code, got)
	}
}

// Destroy of a run still going ends it as stopped; the deadline ends one as
// deadline, through the runtime's command stop.
func TestDestroyAndDeadlineEndACommandRun(t *testing.T) {
	e, cr := commandEnv(t)
	name := e.spawn(t, `{"template":"session"}`).Name
	e.runs(name, "cid")
	e.destroy(t, name)
	if !slices.Equal(cr.stops, []string{name + ":" + cmdrun.EndedStopped}) || len(e.rt.stopped) != 0 {
		t.Fatalf("stops %v, agent stops %v", cr.stops, e.rt.stopped)
	}
	if rec, _ := e.b.workers.record(name); rec.Run == nil || rec.Run.EndedBy != cmdrun.EndedStopped {
		t.Fatalf("%+v", rec)
	}

	other := e.spawn(t, `{"template":"session"}`).Name
	e.runs(other, "cid2")
	rec, _ := e.b.workers.record(other)
	e.b.clock = func() time.Time { return rec.Deadline.Add(time.Minute) }
	e.b.agentsPass(context.Background())
	if !slices.Contains(cr.stops, other+":"+cmdrun.EndedDeadline) {
		t.Fatalf("stops %v", cr.stops)
	}
	if rec, _ := e.b.workers.record(other); rec.Run == nil || rec.Run.EndedBy != cmdrun.EndedDeadline || rec.State != AgentActive {
		t.Fatalf("%+v", rec)
	}
}

// A run's record is no agent's: one older Lever or a changed template takes
// for the other kind is out of place, so no verb drives it.
func TestACommandRunsKindMustMatchItsTemplate(t *testing.T) {
	e, _ := commandEnv(t)
	name := e.spawn(t, `{"template":"session"}`).Name
	again := newSpawnEnv(t, e.state())
	if _, ok := again.b.workerSpec(name); ok {
		t.Fatal("a command run's record answers as an agent of an agent template")
	}
	// An agent whose template became a command template is driven no more.
	a := newSpawnEnv(t, AgentsState{})
	agent := a.spawn(t, `{"template":"session"}`).Name
	now, _ := commandEnvWith(t, a.state())
	if _, ok := now.b.workerSpec(agent); ok {
		t.Fatal("an agent's record answers as a worker under a command template")
	}
	if list := now.b.agentList(context.Background(), false, "", false); len(list.Agents) != 1 || !list.Agents[0].Orphaned {
		t.Fatalf("%+v", list.Agents)
	}
}
