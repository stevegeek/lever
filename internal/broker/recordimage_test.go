package broker

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stevegeek/lever/internal/agentrt"
)

var imageSpec = WorkerSpec{Name: "worker", WorkspaceSubdir: "workers/worker", TicketDir: "/run/user/501/lever/tickets/worker", Image: "lever.local/lever-claude:1"}

// imagePaths are the ways a host program, the manager or the chat page bring
// a worker's existing record up.
var imagePaths = map[string]func(t *testing.T, b *Broker) *httptest.ResponseRecorder{
	"manager resume": func(t *testing.T, b *Broker) *httptest.ResponseRecorder {
		return callWorker(t, b, "/worker/resume", `{"worker":"worker"}`, "test-manager")
	},
	"manager start": func(t *testing.T, b *Broker) *httptest.ResponseRecorder {
		return callWorker(t, b, "/worker/start", `{"worker":"worker"}`, "test-manager")
	},
	"operator resume": func(t *testing.T, b *Broker) *httptest.ResponseRecorder {
		return callOperator(t, b, http.MethodPost, PathOperatorWorkerResume, `{"worker":"worker"}`)
	},
	// Autostart is the operator's start with no task.
	"operator start": func(t *testing.T, b *Broker) *httptest.ResponseRecorder {
		return callOperator(t, b, http.MethodPost, PathOperatorWorkerStart, `{"worker":"worker"}`)
	},
	"chat resume": func(t *testing.T, b *Broker) *httptest.ResponseRecorder {
		return postWake(t, b, `{"worker":"worker","login":"c@x","tier":"operator"}`)
	},
}

func imageRuntime(phase, image string) *fakeRuntime {
	return &fakeRuntime{keepEmptyImage: image == "", agents: map[string][]agentrt.Agent{
		testInstanceProject: {{Slug: "worker", Phase: phase, Image: image}},
	}}
}

// Every record image resumes: a podman record runs the image it was created
// with, --pull=never, so no registry rewrites an unqualified name.
func TestWorkerPathsResumeAFixedRecordImage(t *testing.T) {
	for name, call := range imagePaths {
		for _, image := range []string{"lever.local/lever-claude:1", "ghcr.io/org/x:1", "scionlocal/x@sha256:abc", "evil:1"} {
			rt := imageRuntime(agentrt.PhaseSuspended, image)
			rec := call(t, newTestBroker(t, rt, imageSpec))
			if rec.Code != http.StatusOK || len(rt.resumed) != 1 {
				t.Errorf("%s %s: %d %s resumed=%v", name, image, rec.Code, rec.Body, rt.resumed)
			}
		}
	}
}

// A fresh start with no image configured would make a record every later
// start refuses: it is refused itself, before the ticket.
func TestFreshStartRefusesNoImage(t *testing.T) {
	for name, call := range map[string]func(t *testing.T, b *Broker) *httptest.ResponseRecorder{
		"manager start":  imagePaths["manager start"],
		"operator start": imagePaths["operator start"],
		"operator recycle": func(t *testing.T, b *Broker) *httptest.ResponseRecorder {
			return callOperator(t, b, http.MethodPost, PathOperatorWorkerRecycle, `{"worker":"worker"}`)
		},
	} {
		rt := &fakeRuntime{agents: map[string][]agentrt.Agent{}}
		b := newTestBroker(t, rt, imageSpec)
		s := workerSpecOf(b, "worker")
		s.Image = ""
		b.workers.put(s)
		rec := call(t, b)
		if rec.Code != http.StatusConflict || rec.Header().Get(ReasonHeader) != ReasonImageUnqualified || len(rt.started)+len(rt.staged) != 0 {
			t.Errorf("%s: %d %q started=%d staged=%d: %s", name, rec.Code, rec.Header().Get(ReasonHeader), len(rt.started), len(rt.staged), rec.Body)
		}
	}
}

// A record that is gone by the image check is not resumed: scion would
// create it from the template, with no image.
func TestResumeRefusesARecordGoneByTheImageCheck(t *testing.T) {
	rt := &fakeRuntime{listFirst: [][]agentrt.Agent{{{Slug: "worker", Phase: agentrt.PhaseSuspended}}, {}}, agents: map[string][]agentrt.Agent{}}
	b := newTestBroker(t, rt, imageSpec)
	rec := callOperator(t, b, http.MethodPost, PathOperatorWorkerResume, `{"worker":"worker"}`)
	if rec.Code != http.StatusNotFound || rec.Header().Get(ReasonHeader) != ReasonNoRecord || len(rt.resumed)+len(rt.staged) != 0 {
		t.Fatalf("%d %q resumed=%v staged=%d: %s", rec.Code, rec.Header().Get(ReasonHeader), rt.resumed, len(rt.staged), rec.Body)
	}
}
