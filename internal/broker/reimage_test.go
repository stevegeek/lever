package broker

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/agentrt"
)

func updateCall(t *testing.T, e *spawnEnv, body string) (int, UpdateResponse, string) {
	t.Helper()
	rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentUpdate, body)
	var got UpdateResponse
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
	}
	return rec.Code, got, rec.Header().Get(ReasonHeader)
}

// The operator moves any spawned agent, an ssh key only its own; the image
// asked of the runtime is the template's, never the caller's.
func TestUpdatePutsAnAgentOnTheTemplatesImage(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{}, func(t *TemplateSpec) { t.MaxRunning = 3 })
	mine := e.spawn(t, `{"template":"session","by":"ssh:alice"}`)
	other := e.spawn(t, `{"template":"session","by":"ssh:bob"}`)
	code, got, _ := updateCall(t, e, fmt.Sprintf(`{"name":%q,"by":"ssh:alice"}`, mine.Name))
	if code != http.StatusOK || got.Name != mine.Name || !got.Changed || got.ImageID != strings.Repeat("b", 12) || got.Image == "" {
		t.Fatalf("%d %+v", code, got)
	}
	if len(e.rt.reimaged) != 1 || !strings.HasPrefix(e.rt.reimaged[0], mine.Name+" ") || strings.HasSuffix(e.rt.reimaged[0], " ") {
		t.Fatalf("reimaged %q", e.rt.reimaged)
	}
	// Another key's agent, a name that is no agent, a bad caller: all alike.
	for _, body := range []string{
		fmt.Sprintf(`{"name":%q,"by":"ssh:alice"}`, other.Name),
		`{"name":"s-zzzzzz","by":"ssh:alice"}`,
		fmt.Sprintf(`{"name":%q,"by":"alice"}`, mine.Name),
	} {
		before := len(e.rt.reimaged)
		if code, _, _ := updateCall(t, e, body); code == http.StatusOK || len(e.rt.reimaged) != before {
			t.Fatalf("%s: %d", body, code)
		}
	}
	// The operator may move the other key's agent.
	if code, _, _ := updateCall(t, e, fmt.Sprintf(`{"name":%q}`, other.Name)); code != http.StatusOK {
		t.Fatalf("operator: %d", code)
	}
}

func TestUpdateRefusals(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{})
	mine := e.spawn(t, `{"template":"session","by":"ssh:alice"}`)
	body := fmt.Sprintf(`{"name":%q,"by":"ssh:alice"}`, mine.Name)
	for err, want := range map[error]struct {
		code   int
		reason string
	}{
		agentrt.ErrAgentRunning:       {http.StatusConflict, ReasonNotSuspended},
		agentrt.ErrImageNotLoaded:     {http.StatusConflict, ReasonImageNotLoaded},
		fmt.Errorf("/host/path boom"): {http.StatusBadGateway, ReasonRuntimeError},
	} {
		e.rt.reimageErr = err
		rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentUpdate, body)
		if rec.Code != want.code || rec.Header().Get(ReasonHeader) != want.reason || strings.Contains(rec.Body.String(), "/host/path") {
			t.Fatalf("%v: %d %q %s", err, rec.Code, rec.Header().Get(ReasonHeader), rec.Body)
		}
	}
	e.rt.reimageErr = nil
	// A destroyed agent is not updated.
	e.destroy(t, mine.Name)
	if code, _, _ := updateCall(t, e, body); code != http.StatusNotFound {
		t.Fatalf("destroyed: %d", code)
	}
}
