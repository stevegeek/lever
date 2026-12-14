package broker

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/agentrt"
)

// shapedRuntime is a runtime that starts shaped agents and keeps a record of
// the closed ones, in call order.
type shapedRuntime struct {
	*fakeRuntime
	calls    []string
	closed   map[string]bool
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

func (s *shapedRuntime) EgressClosed(agent string) (bool, error) { return s.closed[agent], nil }

func (s *shapedRuntime) Resume(ctx context.Context, agent, project string) error {
	s.calls = append(s.calls, "resume")
	return s.fakeRuntime.Resume(ctx, agent, project)
}

func closedTemplate(t *TemplateSpec) { t.EgressClosed = true }

func shape(e *spawnEnv) *shapedRuntime {
	sr := &shapedRuntime{fakeRuntime: e.rt, closed: map[string]bool{}}
	e.b.runtime = sr
	return sr
}

func TestSpawnFromAClosedTemplate(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{}, closedTemplate)
	sr := shape(e)
	got := e.spawn(t, `{"template":"session"}`)
	if len(sr.shapes) != 1 || !sr.shapes[0].EgressClosed {
		t.Fatalf("shapes %+v", sr.shapes)
	}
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
	e.b.jailClosed = true
	list = e.b.agentList(context.Background(), false, "", true)
	if list.Templates[0].Egress != EgressClosed || list.Agents[0].Egress != EgressClosed {
		t.Fatalf("closed jail: %+v", list)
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
