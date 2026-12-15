package broker

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func attachCall(t *testing.T, e *spawnEnv, body string) *httptest.ResponseRecorder {
	t.Helper()
	return callOperator(t, e.b, http.MethodPost, PathOperatorAgentAttach, body)
}

// An attach opens only for a running agent the key spawned; each open and
// close is audited.
func TestAttachOpenAndClose(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{}, func(t *TemplateSpec) { t.MaxRunning = 3 })
	mine := e.spawn(t, `{"template":"session","by":"ssh:alice"}`)
	other := e.spawn(t, `{"template":"session","by":"ssh:bob"}`)
	e.setAgentPhase(mine.Name, "running")
	open := fmt.Sprintf(`{"name":%q,"by":"ssh:alice","event":"open"}`, mine.Name)
	if rec := attachCall(t, e, open); rec.Code != http.StatusOK {
		t.Fatalf("open: %d %s", rec.Code, rec.Body)
	}
	if rec := attachCall(t, e, fmt.Sprintf(`{"name":%q,"by":"ssh:alice","event":"close"}`, mine.Name)); rec.Code != http.StatusOK {
		t.Fatalf("close: %d %s", rec.Code, rec.Body)
	}
	// Another key's agent, no such agent, a bad caller or event: refused, none named.
	for _, body := range []string{
		fmt.Sprintf(`{"name":%q,"by":"ssh:alice","event":"open"}`, other.Name),
		`{"name":"s-zzzzzz","by":"ssh:alice","event":"open"}`,
		fmt.Sprintf(`{"name":%q,"by":"alice","event":"open"}`, mine.Name),
		fmt.Sprintf(`{"name":%q,"by":"ssh:alice","event":"resume"}`, mine.Name),
		fmt.Sprintf(`{"name":%q,"event":"open"}`, mine.Name),
	} {
		if rec := attachCall(t, e, body); rec.Code == http.StatusOK {
			t.Fatalf("%s: %d", body, rec.Code)
		}
	}
	// A suspended agent is not attached to; attach does not resume it.
	e.setAgentPhase(mine.Name, "suspended")
	rec := attachCall(t, e, open)
	if rec.Code != http.StatusConflict || rec.Header().Get(ReasonHeader) != ReasonNotRunning || strings.Contains(rec.Body.String(), other.Name) {
		t.Fatalf("suspended: %d %q %s", rec.Code, rec.Header().Get(ReasonHeader), rec.Body)
	}
}

func TestAttachOpensAreRateLimited(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{})
	mine := e.spawn(t, `{"template":"session","by":"ssh:alice"}`)
	e.setAgentPhase(mine.Name, "running")
	open := fmt.Sprintf(`{"name":%q,"by":"ssh:alice","event":"open"}`, mine.Name)
	for i := 0; i < attachOpensPerMinute; i++ {
		if rec := attachCall(t, e, open); rec.Code != http.StatusOK {
			t.Fatalf("open %d: %d", i, rec.Code)
		}
	}
	if rec := attachCall(t, e, open); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("over the limit: %d", rec.Code)
	}
}
