package broker

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/agentrt"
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
}

func (s *shapedRuntime) StartSpawnedShaped(ctx context.Context, o agentrt.StartOpts, sh SpawnShape) error {
	s.calls = append(s.calls, "start-shaped")
	s.shapes = append(s.shapes, sh)
	s.closed[o.Worker] = sh.EgressClosed
	return s.fakeRuntime.Start(ctx, o)
}

func (s *shapedRuntime) CloseEgress(agent string) error {
	s.calls = append(s.calls, "close")
	if s.closeErr == nil {
		s.closed[agent] = true
	}
	return s.closeErr
}

func (s *shapedRuntime) EgressState(agent, containerID string) (bool, bool, error) {
	return s.closed[agent], s.closed[agent] && containerID != "" && s.sealed[agent] == containerID, nil
}

func (s *shapedRuntime) Resume(ctx context.Context, agent, project string) error {
	s.calls = append(s.calls, "resume")
	return s.fakeRuntime.Resume(ctx, agent, project)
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
