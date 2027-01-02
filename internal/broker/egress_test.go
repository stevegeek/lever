package broker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/rooms"
)

// shapedRuntime is a runtime that starts shaped agents and keeps a record of
// the closed ones, in call order.
type shapedRuntime struct {
	*fakeRuntime
	calls  []string
	closed map[string]bool
	// sealed is the container id proven sealed, by agent.
	sealed   map[string]string
	shapes   []SpawnShape
	closeErr error
	// nested is each agent's last SetNestedVirt.
	nested    map[string]bool
	nestedErr error
}

func (s *shapedRuntime) StartSpawnedShaped(ctx context.Context, o agentrt.StartOpts, sh SpawnShape) error {
	s.calls = append(s.calls, "start-shaped")
	s.shapes = append(s.shapes, sh)
	s.closed[o.Worker] = sh.EgressClosed
	return s.fakeRuntime.Start(ctx, o)
}

func (s *shapedRuntime) StartWorkerClosed(ctx context.Context, o agentrt.StartOpts) error {
	s.calls = append(s.calls, "start-worker-closed")
	s.closed[o.Worker] = true
	return s.fakeRuntime.Start(ctx, o)
}

func (s *shapedRuntime) CloseEgress(agent string) error {
	s.calls = append(s.calls, "close")
	if s.closeErr == nil {
		s.closed[agent] = true
	}
	return s.closeErr
}

func (s *shapedRuntime) SetNestedVirt(agent string, on bool) error {
	if s.nested == nil {
		s.nested = map[string]bool{}
	}
	s.nested[agent] = on
	return s.nestedErr
}

func (s *shapedRuntime) EgressState(agent, containerID string) (bool, bool, error) {
	return s.closed[agent], s.closed[agent] && containerID != "" && s.sealed[agent] == containerID, nil
}

func (s *shapedRuntime) Resume(ctx context.Context, agent, project string) error {
	s.calls = append(s.calls, "resume")
	return s.fakeRuntime.Resume(ctx, agent, project)
}

func (s *shapedRuntime) ResumeTask(ctx context.Context, agent, project, task string) error {
	s.calls = append(s.calls, "resume-task")
	return s.fakeRuntime.ResumeTask(ctx, agent, project, task)
}

func closedTemplate(t *TemplateSpec) { t.EgressClosed = true }

func shape(e *spawnEnv) *shapedRuntime {
	sr := &shapedRuntime{fakeRuntime: e.rt, closed: map[string]bool{}, sealed: map[string]string{}}
	e.b.runtime = sr
	return sr
}

func TestSpawnFromAClosedTemplate(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{}, closedTemplate)
	sr := shape(e)
	got := e.spawn(t, `{"template":"session"}`)
	if len(sr.shapes) != 1 || !sr.shapes[0].EgressClosed || got.Egress != EgressClosed {
		t.Fatalf("shapes %+v, answer %+v", sr.shapes, got)
	}
	e.runs(got.Name, "cid")
	sr.sealed[got.Name] = "cid"
	list := e.b.agentList(context.Background(), false, "", true)
	if list.Templates[0].Egress != EgressClosed || len(list.Agents) != 1 || list.Agents[0].Name != got.Name || list.Agents[0].Egress != EgressClosed {
		t.Fatalf("%+v", list)
	}

	// A runtime that cannot close it starts nothing.
	e = newSpawnEnv(t, AgentsState{}, closedTemplate)
	if rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentSpawn, `{"template":"session"}`); rec.Code == http.StatusOK || len(e.rt.started) != 0 {
		t.Fatalf("%d %s, started %d", rec.Code, rec.Body, len(e.rt.started))
	}
}

func TestListShowsAnOpenTemplate(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{})
	shape(e)
	e.spawn(t, `{"template":"session"}`)
	list := e.b.agentList(context.Background(), false, "", true)
	if list.Templates[0].Egress != EgressOpen || list.Agents[0].Egress != EgressOpen {
		t.Fatalf("%+v", list)
	}
}

// In a closed jail every posture is closed, the spawn's answer included.
func TestListInAClosedJail(t *testing.T) {
	e := newSpawnEnvWith(t, AgentsState{}, func(d *DispatchConfig) { d.JailClosed = true })
	shape(e)
	got := e.spawn(t, `{"template":"session"}`)
	list := e.b.agentList(context.Background(), false, "", true)
	if got.Egress != EgressClosed || list.Templates[0].Egress != EgressClosed || list.Agents[0].Egress != EgressClosed {
		t.Fatalf("%+v, %+v", got, list)
	}
}

// runs makes the fake list name running in container cid, and nothing else.
func (e *spawnEnv) runs(name, cid string) {
	e.rt.mu.Lock()
	defer e.rt.mu.Unlock()
	e.rt.staticPhases = true
	e.rt.agents[testInstanceProject] = []agentrt.Agent{{Slug: name, Phase: "running", ContainerStatus: "Up 1 second", ContainerID: cid}}
}

// A closed agent whose running container was never proven sealed is listed
// as unproven, and no verb answers "already running" for it: each goes to
// the runtime, which proves it or starts it again.
func TestAnUnprovenContainerIsNotTakenAsClosed(t *testing.T) {
	for name, tc := range map[string]struct {
		opts         []func(*TemplateSpec)
		closed       bool
		sealed       string
		listed, want string
	}{
		"open":                      {listed: EgressOpen},
		"sealed":                    {closed: true, sealed: "cid", listed: EgressClosed},
		"closed, not proven":        {closed: true, listed: EgressUnproven, want: "resume"},
		"closed, an older one":      {closed: true, sealed: "old", listed: EgressUnproven, want: "resume"},
		"open, its template is not": {opts: []func(*TemplateSpec){closedTemplate}, listed: EgressOpen, want: "close resume"},
	} {
		for verb, call := range map[string]func(e *spawnEnv, agent string) *httptest.ResponseRecorder{
			"resume": func(e *spawnEnv, a string) *httptest.ResponseRecorder {
				return callOperator(t, e.b, http.MethodPost, PathOperatorWorkerResume, `{"worker":"`+a+`"}`)
			},
			"start": func(e *spawnEnv, a string) *httptest.ResponseRecorder {
				return callOperator(t, e.b, http.MethodPost, PathOperatorWorkerStart, `{"worker":"`+a+`"}`)
			},
			"wake": func(e *spawnEnv, a string) *httptest.ResponseRecorder {
				return callOperator(t, e.b, http.MethodPost, PathOperatorWorkerResume, `{"for":{"worker":"`+a+`","login":"op@x"}}`)
			},
		} {
			t.Run(name+"/"+verb, func(t *testing.T) {
				e := newSpawnEnvWith(t, AgentsState{}, func(d *DispatchConfig) { d.Rooms.Operators = []string{"op@x"} }, tc.opts...)
				sr := shape(e)
				got := e.spawn(t, `{"template":"session"}`)
				e.runs(got.Name, "cid")
				sr.closed[got.Name], sr.sealed[got.Name], sr.calls = tc.closed, tc.sealed, nil
				if l := e.b.agentList(context.Background(), false, "", true); l.Agents[0].Egress != tc.listed {
					t.Errorf("listed %q, want %q", l.Agents[0].Egress, tc.listed)
				}
				rec := call(e, got.Name)
				if calls := strings.Join(sr.calls, " "); rec.Code != http.StatusOK || calls != tc.want {
					t.Errorf("%d %s, calls %q, want %q", rec.Code, rec.Body, calls, tc.want)
				}
			})
		}
	}
}

// The re-enrolment bounce resumes as every other verb does: a template that
// is closed now closes the record first.
func TestReenrolBounceTightensEgress(t *testing.T) {
	for _, phase := range []string{"suspended", "running"} {
		e := newSpawnEnv(t, AgentsState{}, closedTemplate)
		sr := shape(e)
		got := e.spawn(t, `{"template":"session"}`)
		e.rt.mu.Lock()
		e.rt.staticPhases = true
		e.rt.agents[testInstanceProject] = []agentrt.Agent{{Slug: got.Name, Phase: phase, ContainerStatus: "Up 1 second"}}
		e.rt.mu.Unlock()
		sr.calls = nil
		if _, ok := e.b.bounceForReenrol(context.Background(), got.Name, got.Name); !ok || strings.Join(sr.calls, " ") != "close resume" {
			t.Errorf("%s: bounced %v, calls %q", phase, ok, sr.calls)
		}
	}
}

// A resume closes the record first when the template is closed now, and
// resumes nothing when that fails. A template that is open again changes
// nothing: no call opens a record.
func TestResumeKeepsOrTightensEgress(t *testing.T) {
	for name, tc := range map[string]struct {
		opts     []func(*TemplateSpec)
		closeErr error
		want     string
		ok       bool
	}{
		"template open":      {want: "resume", ok: true},
		"template closed":    {opts: []func(*TemplateSpec){closedTemplate}, want: "close resume", ok: true},
		"closing is refused": {opts: []func(*TemplateSpec){closedTemplate}, closeErr: errors.New("subscription"), want: "close"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSpawnEnv(t, AgentsState{}, tc.opts...)
			sr := shape(e)
			got := e.spawn(t, `{"template":"session"}`)
			if rec := callOperator(t, e.b, http.MethodPost, PathOperatorWorkerSuspend, `{"worker":"`+got.Name+`"}`); rec.Code != http.StatusOK {
				t.Fatalf("suspend: %d %s", rec.Code, rec.Body)
			}
			e.rt.mu.Lock()
			e.rt.listFirst = [][]agentrt.Agent{{{Slug: got.Name, Phase: "suspended"}}}
			e.rt.mu.Unlock()
			sr.calls, sr.closeErr = nil, tc.closeErr
			rec := callOperator(t, e.b, http.MethodPost, PathOperatorWorkerResume, `{"worker":"`+got.Name+`"}`)
			if calls := strings.Join(sr.calls, " "); calls != tc.want || (rec.Code == http.StatusOK) != tc.ok {
				t.Fatalf("%d %s, calls %q", rec.Code, rec.Body, calls)
			}
		})
	}
}

// closeWorker sets workers[].egress: closed on b's worker and gives b a
// runtime that can close one, over rt.
func closeWorker(b *Broker, rt *fakeRuntime) *shapedRuntime {
	spec, _ := b.workers.get("worker")
	spec.EgressClosed = true
	b.workers.put(spec)
	sr := &shapedRuntime{fakeRuntime: rt, closed: map[string]bool{}, sealed: map[string]string{}}
	b.runtime = sr
	return sr
}

// phasesClosed is a phaseRuntime that can close a worker's record.
type phasesClosed struct {
	phaseRuntime
	sr *shapedRuntime
}

func (p phasesClosed) StartSpawnedShaped(ctx context.Context, o agentrt.StartOpts, sh SpawnShape) error {
	return p.sr.StartSpawnedShaped(ctx, o, sh)
}
func (p phasesClosed) StartWorkerClosed(ctx context.Context, o agentrt.StartOpts) error {
	return p.sr.StartWorkerClosed(ctx, o)
}
func (p phasesClosed) CloseEgress(a string) error            { return p.sr.CloseEgress(a) }
func (p phasesClosed) SetNestedVirt(a string, on bool) error { return p.sr.SetNestedVirt(a, on) }
func (p phasesClosed) EgressState(a, id string) (bool, bool, error) {
	return p.sr.EgressState(a, id)
}
func (p phasesClosed) Resume(ctx context.Context, w, proj string) error {
	p.sr.calls = append(p.sr.calls, "resume")
	return p.phaseRuntime.Resume(ctx, w, proj)
}
func (p phasesClosed) ResumeTask(ctx context.Context, w, proj, task string) error {
	p.sr.calls = append(p.sr.calls, "resume-task")
	return p.phaseRuntime.ResumeTask(ctx, w, proj, task)
}

// Every verb that creates a closed worker's record creates it closed, and as
// a worker's, never a spawned agent's.
func TestAClosedWorkerIsCreatedClosed(t *testing.T) {
	const body = `{"worker":"worker","task":"job"}`
	for name, tc := range map[string]struct {
		phase string
		call  func(b *Broker) *httptest.ResponseRecorder
	}{
		"operator start": {"", func(b *Broker) *httptest.ResponseRecorder {
			return callOperator(t, b, http.MethodPost, PathOperatorWorkerStart, body)
		}},
		"manager start": {"", func(b *Broker) *httptest.ResponseRecorder {
			return callWorker(t, b, "/worker/start", body, "test-manager")
		}},
		"operator recycle": {"suspended", func(b *Broker) *httptest.ResponseRecorder {
			return callOperator(t, b, http.MethodPost, PathOperatorWorkerRecycle, body)
		}},
		"manager recycle": {"stopped", func(b *Broker) *httptest.ResponseRecorder {
			return callWorker(t, b, "/worker/recycle", body, "test-manager")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			b, rt, _ := operatorStartBroker(t, tc.phase, true, "")
			sr := closeWorker(b, rt)
			rec := tc.call(b)
			if rec.Code != http.StatusOK || strings.Join(sr.calls, " ") != "start-worker-closed" || len(rt.started) != 1 {
				t.Fatalf("%d %s, calls %q, started %d", rec.Code, rec.Body, sr.calls, len(rt.started))
			}
			// A runtime that cannot close it starts nothing.
			b, rt, _ = operatorStartBroker(t, tc.phase, true, "")
			closeWorker(b, rt)
			b.runtime = rt
			if rec := tc.call(b); rec.Code == http.StatusOK || len(rt.started) != 0 {
				t.Fatalf("no shaped runtime: %d %s, started %d", rec.Code, rec.Body, len(rt.started))
			}
		})
	}
}

// Every verb that brings a closed worker's record up closes the record
// first, and resumes nothing when that fails.
func TestAClosedWorkerIsResumedClosed(t *testing.T) {
	op := func(path, body string) func(b *Broker) bool {
		return func(b *Broker) bool { return callOperator(t, b, http.MethodPost, path, body).Code == http.StatusOK }
	}
	const w = `{"worker":"worker"}`
	for name, tc := range map[string]struct {
		phase string
		call  func(b *Broker) bool
		want  string
	}{
		"operator resume": {agentrt.PhaseSuspended, op(PathOperatorWorkerResume, w), "close resume"},
		"operator start":  {agentrt.PhaseSuspended, op(PathOperatorWorkerStart, w), "close resume"},
		"wake":            {agentrt.PhaseSuspended, op(PathOperatorWorkerResume, `{"for":{"worker":"worker","login":"op@x"}}`), "close resume"},
		"restart":         {agentrt.PhaseRunning, op(PathOperatorWorkerRestart, w), "close resume"},
		"new session":     {agentrt.PhaseRunning, op(PathOperatorWorkerNewSession, `{"worker":"worker","task":"job"}`), "close resume-task"},
		"session switch":  {agentrt.PhaseSuspended, op(PathOperatorWorkerSessionSwitch, `{"worker":"worker","session":"s2"}`), "close resume-task"},
		"manager resume": {agentrt.PhaseSuspended, func(b *Broker) bool {
			return callWorker(t, b, "/worker/resume", w, "test-manager").Code == http.StatusOK
		}, "close resume"},
		"re-enrolment": {agentrt.PhaseRunning, func(b *Broker) bool {
			_, ok := b.bounceForReenrol(context.Background(), "worker", "worker")
			return ok
		}, "close resume"},
		// Running open when its config closed: no verb calls it running.
		"start while running open":  {agentrt.PhaseRunning, op(PathOperatorWorkerStart, w), "close resume"},
		"resume while running open": {agentrt.PhaseRunning, op(PathOperatorWorkerResume, w), "close resume"},
	} {
		t.Run(name, func(t *testing.T) {
			for _, mode := range []string{"closes", "cannot be closed", "no shaped runtime"} {
				b, pr, home, _, _ := sessionsBroker(t, tc.phase, nil)
				setRoomsConfig(t, b, rooms.Config{Manager: b.managerSlug, Workers: []string{"worker"}, Operators: []string{"op@x"}})
				home.transcript = "{\"conv\":\"first\"}\n"
				sr := closeWorker(b, pr.fakeRuntime)
				b.runtime = phasesClosed{pr, sr}
				want, ok := tc.want, true
				switch mode {
				case "cannot be closed":
					sr.closeErr = errors.New("subscription")
					want, ok = "close", false
				case "no shaped runtime":
					b.runtime = pr
					want, ok = "", false
				}
				if got := tc.call(b); got != ok || strings.Join(sr.calls, " ") != want {
					t.Errorf("%s: ok %v, calls %q, want %q", mode, got, sr.calls, want)
				}
				if !ok && len(pr.resumed)+len(pr.resumeTasks) != 0 {
					t.Errorf("%s: resumed open", mode)
				}
			}
		})
	}
}

// A worker proven closed is left alone while it runs, and one whose key was
// dropped stays closed until its record is made again.
func TestAClosedWorkerRunningOrReopened(t *testing.T) {
	b, rt, _ := operatorStartBroker(t, agentrt.PhaseRunning, true, "")
	sr := closeWorker(b, rt)
	rt.staticPhases = true
	rt.agents[testInstanceProject] = []agentrt.Agent{{Slug: "worker", Phase: "running", ContainerStatus: "Up 1 second", ContainerID: "cid"}}
	sr.closed["worker"], sr.sealed["worker"] = true, "cid"
	list := func() string {
		var got WorkerListResponse
		if err := json.Unmarshal(callOperator(t, b, http.MethodGet, PathOperatorWorkerList, "").Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return got.Workers[0].Egress
	}
	const body = `{"worker":"worker"}`
	if rec := callOperator(t, b, http.MethodPost, PathOperatorWorkerStart, body); rec.Code != http.StatusOK || len(sr.calls) != 0 || list() != EgressClosed {
		t.Fatalf("%d, calls %q, listed %q", rec.Code, sr.calls, list())
	}
	sr.sealed["worker"] = "old"
	if got := list(); got != EgressUnproven {
		t.Fatalf("listed %q", got)
	}
	spec, _ := b.workers.get("worker")
	spec.EgressClosed = false
	b.workers.put(spec)
	if rec := callOperator(t, b, http.MethodPost, PathOperatorWorkerResume, body); rec.Code != http.StatusOK || strings.Join(sr.calls, " ") != "resume" || !sr.closed["worker"] {
		t.Fatalf("%d, calls %q, closed %v", rec.Code, sr.calls, sr.closed)
	}
	if !b.llmEgressClosed("worker") {
		t.Fatal("a closed record's model calls are not held")
	}
	b, rt, _ = operatorStartBroker(t, agentrt.PhaseStopped, true, "")
	sr = closeWorker(b, rt)
	sr.closed["worker"] = true
	b.workers.put(spec)
	if rec := callOperator(t, b, http.MethodPost, PathOperatorWorkerRecycle, `{"worker":"worker","task":"job"}`); rec.Code != http.StatusOK || len(sr.calls) != 0 || len(rt.started) != 1 {
		t.Fatalf("recycle: %d %s, calls %q", rec.Code, rec.Body, sr.calls)
	}
}

// A spawned agent has /dev/kvm by its template's word: in the shape of its
// start, and set again, on or off, before each resume. A failure to set it
// resumes nothing.
func TestSpawnedNestedVirtFollowsTheTemplate(t *testing.T) {
	for _, on := range []bool{true, false} {
		e := newSpawnEnv(t, AgentsState{}, func(ts *TemplateSpec) { ts.NestedVirt = on })
		sr := shape(e)
		got := e.spawn(t, `{"template":"session"}`)
		if shaped := len(sr.shapes) == 1 && sr.shapes[0].NestedVirt; shaped != on {
			t.Fatalf("nested_virt %v: shapes %+v", on, sr.shapes)
		}
		body := `{"worker":"` + got.Name + `"}`
		resume := func() int {
			if rec := callOperator(t, e.b, http.MethodPost, PathOperatorWorkerSuspend, body); rec.Code != http.StatusOK {
				t.Fatalf("suspend: %d %s", rec.Code, rec.Body)
			}
			e.rt.mu.Lock()
			e.rt.listFirst = [][]agentrt.Agent{{{Slug: got.Name, Phase: "suspended"}}}
			e.rt.mu.Unlock()
			sr.calls = nil
			return callOperator(t, e.b, http.MethodPost, PathOperatorWorkerResume, body).Code
		}
		if code := resume(); code != http.StatusOK {
			t.Fatalf("resume: %d", code)
		}
		if v, set := sr.nested[got.Name]; !set || v != on {
			t.Fatalf("nested_virt %v: the resume set %v (%v)", on, v, set)
		}
		sr.nestedErr = errors.New("no")
		if code := resume(); code == http.StatusOK || len(sr.calls) != 0 {
			t.Fatalf("a failed set: %d, calls %q", code, sr.calls)
		}
	}
	// A runtime that cannot give the device starts nothing.
	e := newSpawnEnv(t, AgentsState{}, func(ts *TemplateSpec) { ts.NestedVirt = true })
	if rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentSpawn, `{"template":"session"}`); rec.Code == http.StatusOK || len(e.rt.started) != 0 {
		t.Fatalf("%d, started %d", rec.Code, len(e.rt.started))
	}
}
