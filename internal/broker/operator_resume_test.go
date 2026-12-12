package broker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/scion"
)

func postOperatorResume(t *testing.T, b *Broker, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, PathOperatorWorkerResume, strings.NewReader(body))
	rec := httptest.NewRecorder()
	b.OperatorHandler().ServeHTTP(rec, req)
	return rec
}

// `lever worker resume` runs the manager's resume verb as the operator: a
// fresh ticket, the resume (forced for an error-phase record), the wait, and
// an audit line naming the operator.
func TestOperatorResumeResumesARecord(t *testing.T) {
	for _, tc := range []struct {
		phase         string
		plain, forced int
	}{
		{"suspended", 1, 0},
		{"stopped", 1, 0},
		{"completed", 1, 0},
		{"error", 0, 1},
	} {
		rt := &fakeRuntime{agents: map[string][]agentrt.Agent{testInstanceProject: {{Slug: "worker", Phase: tc.phase}}}}
		b := newTestBroker(t, rt, wakeSpec)
		var buf bytes.Buffer
		b.log = slog.New(slog.NewTextHandler(&buf, nil))
		rec := postOperatorResume(t, b, `{"worker":"worker"}`)
		if rec.Code != http.StatusOK || len(rt.resumed) != tc.plain || len(rt.resumeForced) != tc.forced {
			t.Fatalf("%s: %d %s resumed=%d forced=%d", tc.phase, rec.Code, rec.Body, len(rt.resumed), len(rt.resumeForced))
		}
		if bs := rt.lastStaged(t, "worker"); bs.AgentCN != "worker" {
			t.Fatalf("%s: no fresh ticket staged", tc.phase)
		}
		if !strings.Contains(buf.String(), "caller=operator") || !strings.Contains(buf.String(), "decision=allow") {
			t.Fatalf("%s: audit must name the operator:\n%s", tc.phase, buf.String())
		}
		if rec.Header().Get("Deprecation") != "" {
			t.Fatalf("%s: the new route is not deprecated", tc.phase)
		}
	}
}

// A running worker is a no-op success: nothing staged, nothing resumed.
func TestOperatorResumeOfARunningWorkerIsANoOp(t *testing.T) {
	rt := &fakeRuntime{agents: map[string][]agentrt.Agent{testInstanceProject: {{Slug: "worker", Phase: "running"}}}}
	b := newTestBroker(t, rt, wakeSpec)
	rec := postOperatorResume(t, b, `{"worker":"worker"}`)
	if rec.Code != http.StatusOK || len(rt.resumed) != 0 || len(rt.staged) != 0 {
		t.Fatalf("%d resumed=%d staged=%d", rec.Code, len(rt.resumed), len(rt.staged))
	}
	if !strings.Contains(rec.Body.String(), `"phase":"running"`) {
		t.Fatalf("body %s", rec.Body)
	}
}

// Every refusal carries its documented reason, and changes nothing.
func TestOperatorResumeRefusalReasons(t *testing.T) {
	asleep := []agentrt.Agent{{Slug: "worker", Phase: "suspended"}}
	for name, tc := range map[string]struct {
		agents []agentrt.Agent
		body   string
		setup  func(*Broker, *fakeRuntime)
		code   int
		reason string
	}{
		"bad body":  {asleep, `{`, nil, http.StatusBadRequest, ReasonBadRequest},
		"unknown":   {asleep, `{"worker":"zz"}`, nil, http.StatusForbidden, ReasonNotAWorker},
		"manager":   {asleep, `{"worker":"test-manager"}`, nil, http.StatusForbidden, ReasonNotAWorker},
		"no record": {nil, `{"worker":"worker"}`, nil, http.StatusNotFound, ReasonNoRecord},
		"revoked":   {asleep, `{"worker":"worker"}`, func(b *Broker, _ *fakeRuntime) { b.Revoke("worker") }, http.StatusForbidden, ReasonRevoked},
		"role": {asleep, `{"worker":"worker"}`, func(b *Broker, _ *fakeRuntime) {
			b.verifyRole = func(context.Context, string) error { return errors.New("stored role reads as full") }
		}, http.StatusConflict, ReasonRoleMismatch},
		"list fails":   {asleep, `{"worker":"worker"}`, func(_ *Broker, rt *fakeRuntime) { rt.listErr = errors.New("hub down") }, http.StatusBadGateway, ReasonRuntimeError},
		"no runtime":   {asleep, `{"worker":"worker"}`, func(b *Broker, _ *fakeRuntime) { b.runtime = nil }, http.StatusBadGateway, ReasonRuntimeUnavailable},
		"hub refuses":  {asleep, `{"worker":"worker"}`, func(_ *Broker, rt *fakeRuntime) { rt.resumeErr = errHubRefusedForTest }, http.StatusConflict, ReasonHubRefused},
		"resume fails": {asleep, `{"worker":"worker"}`, func(_ *Broker, rt *fakeRuntime) { rt.resumeErr = errors.New("podman: env SECRET=x") }, http.StatusBadGateway, ReasonRuntimeError},
		"hub: stopping": {asleep, `{"worker":"worker"}`, func(_ *Broker, rt *fakeRuntime) {
			rt.resumeErr = fmt.Errorf("scion resume worker: failed to start agent via Hub: conflict: agent \"worker\" is currently stopping; wait for it to finish stopping and retry 'scion resume worker' (status: 409) SECRET: %w", scion.ErrResumeTransitional)
		}, http.StatusServiceUnavailable, ReasonBusy},
		"hub: error phase": {asleep, `{"worker":"worker"}`, func(_ *Broker, rt *fakeRuntime) {
			rt.resumeErr = fmt.Errorf("conflict: agent \"worker\" is in the error phase and cannot be resumed without --force; inspect its logs or run 'scion resume --force worker' to recover (status: 409): %w", scion.ErrResumeTransitional)
		}, http.StatusServiceUnavailable, ReasonBusy},
		"task not applied": {asleep, `{"worker":"worker"}`, func(_ *Broker, rt *fakeRuntime) {
			rt.resumeErr = fmt.Errorf("scion resume worker: %w", agentrt.ErrTaskNotApplied)
		}, http.StatusConflict, ReasonHubRefused},
	} {
		rt := &fakeRuntime{agents: map[string][]agentrt.Agent{testInstanceProject: tc.agents}}
		b := newTestBroker(t, rt, wakeSpec)
		if tc.setup != nil {
			tc.setup(b, rt)
		}
		rec := postOperatorResume(t, b, tc.body)
		if rec.Code != tc.code || rec.Header().Get(ReasonHeader) != tc.reason {
			t.Errorf("%s: %d %q (want %d %q): %s", name, rec.Code, rec.Header().Get(ReasonHeader), tc.code, tc.reason, rec.Body)
		}
		if strings.Contains(rec.Body.String(), "SECRET") {
			t.Errorf("%s: runtime error text leaked: %s", name, rec.Body)
		}
		if (tc.reason == ReasonBusy || tc.reason == ReasonHubRefused) && strings.Contains(rec.Body.String(), "purge") {
			t.Errorf("%s: a kept record must not invite a purge: %s", name, rec.Body)
		}
		if tc.reason != ReasonHubRefused && tc.reason != ReasonRuntimeError && tc.reason != ReasonBusy && (len(rt.resumed) != 0 || len(rt.staged) != 0) {
			t.Errorf("%s: a refusal must change nothing: resumed=%d staged=%d", name, len(rt.resumed), len(rt.staged))
		}
	}
}

// The hub's refusal names the phase it refused, as a known label.
func TestOperatorResumeHubRefusalNamesThePhase(t *testing.T) {
	rt := &fakeRuntime{agents: map[string][]agentrt.Agent{testInstanceProject: {{Slug: "worker", Phase: "stopped"}}}, resumeErr: errHubRefusedForTest}
	b := newTestBroker(t, rt, wakeSpec)
	rec := postOperatorResume(t, b, `{"worker":"worker"}`)
	if rec.Header().Get(PhaseHeader) != "stopped" {
		t.Fatalf("phase header %q", rec.Header().Get(PhaseHeader))
	}
}

// Only the operator socket serves the route: never the jail's mTLS listener
// or the admin loopback.
func TestOperatorResumeIsNotOnTheTCPListeners(t *testing.T) {
	b := newTestBroker(t, &fakeRuntime{}, wakeSpec)
	for name, h := range map[string]http.Handler{"admin": b.AdminHandler(), "jail": b.JailHandler()} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, PathOperatorWorkerResume, strings.NewReader(`{"worker":"worker"}`)))
		if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s handler answers %s: %d", name, PathOperatorWorkerResume, rec.Code)
		}
	}
}

// The remote chat page's resume answers with reasons and phases too.
func TestOperatorResumeForReasons(t *testing.T) {
	for _, tc := range []struct {
		agents       []agentrt.Agent
		body         string
		reason, phse string
	}{
		{[]agentrt.Agent{{Slug: "worker", Phase: "stopped"}}, `{"worker":"worker","login":"c@x","tier":"contact"}`, ReasonStoppedByOperator, "stopped"},
		{[]agentrt.Agent{{Slug: "worker", Phase: "halted"}}, `{"worker":"worker","login":"c@x","tier":"contact"}`, ReasonStoppedByOperator, "halted"},
		{[]agentrt.Agent{{Slug: "worker", Phase: "error"}}, `{"worker":"worker","login":"c@x"}`, ReasonNotAsleep, "error"},
		{nil, `{"worker":"worker","login":"c@x"}`, ReasonNoRecord, ""},
		{nil, `{"worker":"zz","login":"c@x"}`, ReasonNotAWorker, ""},
	} {
		rt := &fakeRuntime{agents: map[string][]agentrt.Agent{testInstanceProject: tc.agents}}
		rec := postWake(t, newTestBroker(t, rt, wakeSpec), tc.body)
		if rec.Header().Get(ReasonHeader) != tc.reason || rec.Header().Get(PhaseHeader) != tc.phse {
			t.Errorf("%s: reason %q phase %q (want %q %q)", tc.body, rec.Header().Get(ReasonHeader), rec.Header().Get(PhaseHeader), tc.reason, tc.phse)
		}
	}
}

// A note to a worker that is not running is refused with a reason and its
// phase (#239), and the text names the host command.
func TestOperatorNoteRefusalReason(t *testing.T) {
	for _, tc := range []struct {
		agents        []agentrt.Agent
		reason, phase string
		text          string
	}{
		{[]agentrt.Agent{{Slug: "worker", Phase: "suspended"}}, ReasonNotRunning, "suspended", "lever worker resume worker"},
		{nil, ReasonNoRecord, "", "has no record"},
	} {
		rt := &fakeRuntime{agents: map[string][]agentrt.Agent{testInstanceProject: tc.agents}}
		b := newTestBroker(t, rt, wakeSpec)
		rec := postNote(t, b, `{"to":"worker","body":"x"}`)
		if rec.Code != http.StatusConflict || rec.Header().Get(ReasonHeader) != tc.reason || rec.Header().Get(PhaseHeader) != tc.phase {
			t.Errorf("%v: %d reason %q phase %q", tc.agents, rec.Code, rec.Header().Get(ReasonHeader), rec.Header().Get(PhaseHeader))
		}
		if !strings.Contains(rec.Body.String(), tc.text) {
			t.Errorf("%v: body %q lacks %q", tc.agents, rec.Body, tc.text)
		}
	}
}

// errHubRefusedForTest reads as a hub refusal to scion.IsRefusedByHub.
var errHubRefusedForTest = errors.New("resume: missing required scope agent:lifecycle")

// A revoke that lands while the resume waits for the worker's lock is seen
// under the lock: nothing is staged or resumed.
func TestOperatorResumeRechecksRevocationUnderTheLock(t *testing.T) {
	rt := &fakeRuntime{agents: map[string][]agentrt.Agent{testInstanceProject: {{Slug: "worker", Phase: "suspended"}}}}
	b := newTestBroker(t, rt, wakeSpec)
	unlock, err := b.lockWorker(context.Background(), "worker")
	if err != nil {
		t.Fatal(err)
	}
	b.onWorkerLockWait = func(string) {
		b.Revoke("worker")
		unlock()
	}
	rec := postOperatorResume(t, b, `{"worker":"worker"}`)
	if rec.Code != http.StatusForbidden || rec.Header().Get(ReasonHeader) != ReasonRevoked || len(rt.resumed) != 0 || len(rt.staged) != 0 {
		t.Fatalf("%d %q resumed=%d staged=%d", rec.Code, rec.Header().Get(ReasonHeader), len(rt.resumed), len(rt.staged))
	}
}

// A record the hub calls running while its container is down goes out as
// one token in PhaseHeader.
func TestRefusePhaseTokenizesContainerDown(t *testing.T) {
	rec := httptest.NewRecorder()
	refusePhase(rec, ReasonNotRunning, phaseRunningContainerDown, "x", http.StatusConflict)
	if got := rec.Header().Get(PhaseHeader); got != PhaseRunningContainerDownToken {
		t.Fatalf("phase header %q", got)
	}
}

// The operator's refusals name what the operator can run; the manager's
// text is unchanged.
func TestResumeHubRefusalHintByActor(t *testing.T) {
	asleep := map[string][]agentrt.Agent{testInstanceProject: {{Slug: "worker", Phase: "stopped"}}}
	rt := &fakeRuntime{agents: asleep, resumeErr: errHubRefusedForTest}
	b := newTestBroker(t, rt, wakeSpec)
	if body := postOperatorResume(t, b, `{"worker":"worker"}`).Body.String(); strings.Contains(body, "lever-manager") || !strings.Contains(body, "lever doctor") {
		t.Fatalf("operator text: %s", body)
	}
	rt2 := &fakeRuntime{agents: map[string][]agentrt.Agent{testInstanceProject: {{Slug: "worker", Phase: "stopped"}}}, resumeErr: errHubRefusedForTest}
	b2 := newTestBroker(t, rt2, wakeSpec)
	if body := callWorker(t, b2, "/worker/resume", `{"worker":"worker"}`, "test-manager").Body.String(); !strings.Contains(body, "check `lever-manager agent list`") {
		t.Fatalf("manager text changed: %s", body)
	}
}

// TestOperatorResumeRecoversAStrandedCreatedContainer (T0314): a worker the
// hub reads running over a container podman lists as created resumes with
// --force only when podman made that container in an earlier guest boot; a
// created container from this boot (a start under way), an unwired probe or
// an unreadable one leaves the running worker as it is.
func TestOperatorResumeRecoversAStrandedCreatedContainer(t *testing.T) {
	for _, tc := range []struct {
		name     string
		stranded func(context.Context, string) (bool, error)
		forced   int
	}{
		{"made in an ended boot", func(context.Context, string) (bool, error) { return true, nil }, 1},
		{"made in this boot", func(context.Context, string) (bool, error) { return false, nil }, 0},
		{"probe fails", func(context.Context, string) (bool, error) { return true, errors.New("podman hung") }, 0},
		{"unwired", nil, 0},
	} {
		rt := &fakeRuntime{agents: map[string][]agentrt.Agent{testInstanceProject: {{Slug: "worker", Phase: "running", ContainerStatus: "Created"}}}}
		b := newTestBroker(t, rt, wakeSpec)
		var asked []string
		if tc.stranded != nil {
			b.containerStranded = func(ctx context.Context, worker string) (bool, error) {
				asked = append(asked, worker)
				return tc.stranded(ctx, worker)
			}
		}
		rec := postOperatorResume(t, b, `{"worker":"worker"}`)
		if rec.Code != http.StatusOK || len(rt.resumeForced) != tc.forced || len(rt.resumed) != 0 {
			t.Fatalf("%s: %d %s resumed=%d forced=%d", tc.name, rec.Code, rec.Body, len(rt.resumed), len(rt.resumeForced))
		}
		if tc.stranded != nil && (len(asked) == 0 || asked[0] != "worker") {
			t.Fatalf("%s: podman was not asked about the worker: %v", tc.name, asked)
		}
	}
	// A live container is never probed.
	rt := &fakeRuntime{agents: map[string][]agentrt.Agent{testInstanceProject: {{Slug: "worker", Phase: "running", ContainerStatus: "Up 3 minutes"}}}}
	b := newTestBroker(t, rt, wakeSpec)
	b.containerStranded = func(context.Context, string) (bool, error) {
		t.Fatal("a live container must not be probed")
		return false, nil
	}
	if rec := postOperatorResume(t, b, `{"worker":"worker"}`); rec.Code != http.StatusOK || len(rt.resumeForced)+len(rt.resumed) != 0 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

// TestOperatorResumeCancelsAStrandedStart (T0314): the hub refuses the resume
// over the claim a guest kill stranded. With podman's stranded container
// removed, the record is stopped and resumed once; a stop claim the hub has
// not released yet is a 503 to retry, never a purge hint; with nothing
// removed (a start under way, or no remover) the refusal stands.
func TestOperatorResumeCancelsAStrandedStart(t *testing.T) {
	const startHeld = "failed to start agent via Hub: start_in_progress: A start is already in progress for this agent (a user start, since 12:40). It will finish or be released by 12:52; run scion stop to cancel it. (status: 409, request: 42f9)"
	const stopHeld = "failed to start agent via Hub: start_in_progress: A stop is in progress for this agent (since 12:41). It is released when the broker reports the agent stopped; start it again then. (status: 409)"
	stranded := func(context.Context, string) (bool, error) { return true, nil }
	for _, tc := range []struct {
		name       string
		firstErr   string
		removed    bool
		removeErr  error
		stopErr    error
		secondErr  error
		code       int
		stopped    int
		resumeRuns int
	}{
		{"start claim: recovered", startHeld, true, nil, nil, nil, http.StatusOK, 1, 2},
		{"start claim: stop claim not yet released", startHeld, true, nil, nil, errors.New(stopHeld), http.StatusServiceUnavailable, 1, 2},
		{"start claim: stop fails", startHeld, true, nil, errors.New("hub down"), nil, http.StatusServiceUnavailable, 1, 1},
		{"start claim: nothing removed (a start under way)", startHeld, false, nil, nil, nil, http.StatusServiceUnavailable, 0, 1},
		{"start claim: removal fails", startHeld, false, errors.New("podman hung"), nil, nil, http.StatusServiceUnavailable, 0, 1},
		{"stop claim: removed, kept in its session", stopHeld, true, nil, nil, nil, http.StatusOK, 0, 2},
	} {
		runs := 0
		rt := &fakeRuntime{agents: map[string][]agentrt.Agent{testInstanceProject: {{Slug: "worker", Phase: "running", ContainerStatus: "Created"}}},
			stopErr: tc.stopErr}
		first, second := errors.New(tc.firstErr), tc.secondErr
		b := newTestBroker(t, &resumeSeq{fakeRuntime: rt, runs: &runs, errs: []error{first, second}}, wakeSpec)
		b.containerStranded = stranded
		b.removeStranded = func(context.Context, string) (bool, error) { return tc.removed, tc.removeErr }
		rec := postOperatorResume(t, b, `{"worker":"worker"}`)
		if rec.Code != tc.code || len(rt.stopped) != tc.stopped || runs != tc.resumeRuns {
			t.Fatalf("%s: %d %s stopped=%d resumes=%d", tc.name, rec.Code, rec.Body, len(rt.stopped), runs)
		}
		if strings.Contains(rec.Body.String(), "purge") {
			t.Fatalf("%s: a claim the hub is releasing must not suggest a purge: %s", tc.name, rec.Body)
		}
	}
}

// resumeSeq answers the worker's forced resume (a running record over a down
// container) with errs in turn, then nil, counting every run: the retry after
// a stranded start must use the same resume.
type resumeSeq struct {
	*fakeRuntime
	runs *int
	errs []error
}

func (r *resumeSeq) ResumeForce(ctx context.Context, worker, project string) error {
	_ = r.fakeRuntime.ResumeForce(ctx, worker, project)
	*r.runs++
	if *r.runs <= len(r.errs) {
		return r.errs[*r.runs-1]
	}
	return nil
}

func (r *resumeSeq) Resume(context.Context, string, string) error {
	panic("a forced resume's retry must not fall back to a plain resume")
}
