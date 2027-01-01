package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/jail"
)

func TestCleanPane(t *testing.T) {
	// Escape sequences go, rows stay rows, trailing blanks are dropped.
	got, n, trunc := cleanPane("a\x1b]0;title\x07b\r\n\x1b[31mred\x1b[0m   \n\n\n", 10, 1000)
	if got != "ab\nred" || n != 2 || trunc {
		t.Fatalf("%q %d %v", got, n, trunc)
	}
	// A control or format character becomes the replacement character.
	if got, _, _ := cleanPane("x\x00y‮z", 10, 1000); got != "x�y�z" {
		t.Fatalf("%q", got)
	}
	// Rows are kept from the bottom.
	if got, n, trunc := cleanPane("1\n2\n3\n4", 2, 1000); got != "3\n4" || n != 2 || !trunc {
		t.Fatalf("%q %d %v", got, n, trunc)
	}
	// Bytes are capped on a row boundary, from the bottom.
	if got, n, trunc := cleanPane("aaaa\nbbbb\ncccc", 10, 10); got != "bbbb\ncccc" || n != 2 || !trunc {
		t.Fatalf("%q %d %v", got, n, trunc)
	}
	// One row past the cap is dropped whole.
	if got, n, trunc := cleanPane(strings.Repeat("x", 50), 10, 10); got != "" || n != 0 || !trunc {
		t.Fatalf("%q %d %v", got, n, trunc)
	}
}

func tailCall(t *testing.T, e *spawnEnv, body string) (int, TailResponse) {
	t.Helper()
	rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentTail, body)
	var got TailResponse
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
	}
	return rec.Code, got
}

// An ssh key tails only the agents it spawned; the operator tails any agent.
// The answer is cleaned, and the rows asked for reach the capture.
func TestTailPerCaller(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{}, func(t *TemplateSpec) { t.MaxRunning = 3 })
	mine := e.spawn(t, `{"template":"session","by":"ssh:alice"}`)
	other := e.spawn(t, `{"template":"session","by":"ssh:bob"}`)
	var rows int
	e.b.capturePane = func(_ context.Context, agent string, n int) (string, error) {
		rows = n
		return "line one\x1b[2J\nsecret-" + agent + "\n\n", nil
	}
	code, got := tailCall(t, e, fmt.Sprintf(`{"name":%q,"by":"ssh:alice","lines":25}`, mine.Name))
	if code != http.StatusOK || got.Text != "line one\nsecret-"+mine.Name || got.Lines != 2 || rows != 25 {
		t.Fatalf("%d %+v rows %d", code, got, rows)
	}
	// The default row count.
	tailCall(t, e, fmt.Sprintf(`{"name":%q,"by":"ssh:alice"}`, mine.Name))
	if rows != TailDefaultLines {
		t.Fatalf("rows %d", rows)
	}
	// Another key's agent, a name that is no agent, and a bad caller name.
	for _, body := range []string{
		fmt.Sprintf(`{"name":%q,"by":"ssh:alice"}`, other.Name),
		`{"name":"s-zzzzzz","by":"ssh:alice"}`,
		fmt.Sprintf(`{"name":%q,"by":"alice"}`, mine.Name),
	} {
		rows = 0
		if code, _ := tailCall(t, e, body); code == http.StatusOK || rows != 0 {
			t.Fatalf("%s: %d, rows %d", body, code, rows)
		}
	}
	// The operator reads any spawned agent.
	if code, got := tailCall(t, e, fmt.Sprintf(`{"name":%q}`, other.Name)); code != http.StatusOK || !strings.Contains(got.Text, other.Name) {
		t.Fatalf("%d %+v", code, got)
	}
}

func TestTailRefusals(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{})
	mine := e.spawn(t, `{"template":"session","by":"ssh:alice"}`)
	e.b.capturePane = func(context.Context, string, int) (string, error) { return "", fmt.Errorf("x: %w", jail.ErrNotRunning) }
	if code, _ := tailCall(t, e, fmt.Sprintf(`{"name":%q,"by":"ssh:alice"}`, mine.Name)); code != http.StatusConflict {
		t.Fatalf("not running: %d", code)
	}
	e.b.capturePane = func(context.Context, string, int) (string, error) { return "", fmt.Errorf("/host/path secret") }
	rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentTail, fmt.Sprintf(`{"name":%q,"by":"ssh:alice"}`, mine.Name))
	if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), "secret") {
		t.Fatalf("capture failure: %d %s", rec.Code, rec.Body)
	}
	for _, lines := range []int{-1, TailMaxLines + 1} {
		if code, _ := tailCall(t, e, fmt.Sprintf(`{"name":%q,"lines":%d}`, mine.Name, lines)); code != http.StatusBadRequest {
			t.Fatalf("lines %d: %d", lines, code)
		}
	}
	// A destroyed agent is not tailed.
	e.destroy(t, mine.Name)
	if code, _ := tailCall(t, e, fmt.Sprintf(`{"name":%q,"by":"ssh:alice"}`, mine.Name)); code != http.StatusNotFound {
		t.Fatalf("destroyed: %d", code)
	}
}

func TestTailRateLimitsRemoteCallers(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{})
	mine := e.spawn(t, `{"template":"session","by":"ssh:alice"}`)
	e.b.capturePane = func(context.Context, string, int) (string, error) { return "x", nil }
	body := fmt.Sprintf(`{"name":%q,"by":"ssh:alice"}`, mine.Name)
	for i := 0; i < tailRateLimit; i++ {
		if code, _ := tailCall(t, e, body); code != http.StatusOK {
			t.Fatalf("call %d: %d", i, code)
		}
	}
	if code, _ := tailCall(t, e, body); code != http.StatusTooManyRequests {
		t.Fatalf("over the limit: %d", code)
	}
}
