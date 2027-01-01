package host

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/proc"
	"github.com/stevegeek/lever/v2/internal/state"
)

// An instance that was never brought up reports the seven rows, each failed
// or informational, never a missing one; the report is not healthy, and it
// reads the run user first.
func TestHealthReportsEveryCheck(t *testing.T) {
	sb := &stubBackend{runner: proc.NewFakeRunner()}
	app := &config.App{Name: "assistant"}
	rep := runHealthChecks(context.Background(), app, state.State{Dir: t.TempDir()}, sb, productionProbes(proc.NewFakeRunner()))
	if !sb.resolvedRunUser {
		t.Fatal("the run user was not read")
	}
	if len(rep.Checks) != 7 {
		t.Fatalf("%d rows: %+v", len(rep.Checks), rep.Checks)
	}
	if rep.OK {
		t.Fatalf("an instance with no broker is healthy: %+v", rep)
	}
	for _, r := range rep.Checks {
		if r.Name == "" || r.Detail == "" {
			t.Fatalf("an empty row: %+v", r)
		}
	}
	b, err := json.Marshal(rep)
	if err != nil || !strings.Contains(string(b), `"checks":[`) || !strings.Contains(string(b), `"ok":false`) {
		t.Fatalf("%s %v", b, err)
	}
}
