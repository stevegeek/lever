package podmanrt

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// The record says an old container holds the token until that container is
// gone: the sweep removes one that does not run, a halt or a start the rest.
func TestSweepOldToken(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef"
	r, g, _ := verbRuntime(t)
	var recs []string
	for _, n := range []string{"runs", "exited", "gone"} {
		recs = append(recs, fmt.Sprintf(`{"name":%q,"id":%q,"kind":"worker","image":"lever.local/agent:1","workspace":"workers/%s","mounts":[],"env":{},`+
			`"llm_auth":"subscription","desired":"running","next_start":"continue","created_at":"2026-12-12T10:00:00Z"}`, n, id, n))
	}
	recs = append(recs, strings.NewReplacer(`"gone"`, `"key"`, "workers/gone", "workers/key", "subscription", "api-key").Replace(recs[2]))
	if err := writeRaw(r.c.Store, `{"version":1,"migration":"done","agents":[`+strings.Join(recs, ",")+`]}`); err != nil {
		t.Fatal(err)
	}
	for n, state := range map[string]string{"runs": "running", "exited": "exited"} {
		g.put("proj--"+n, state, map[string]string{LabelInstance: r.c.InstanceID, LabelAgent: n, LabelRecord: id})
	}
	if got, err := r.OldTokenAgents(); err != nil || !slices.Equal(got, []string{"runs", "exited", "gone"}) {
		t.Fatalf("%v %v", got, err)
	}
	ctx := context.Background()
	left, err := r.SweepOldToken(ctx)
	if err != nil || !slices.Equal(left, []string{"runs"}) {
		t.Fatalf("left %v, %v", left, err)
	}
	if row, err := r.containerByName(ctx, "exited"); err != nil || row != nil {
		t.Fatalf("the exited container is still there: %+v %v", row, err)
	}
	if row, err := r.containerByName(ctx, "runs"); err != nil || row == nil {
		t.Fatalf("the running container was removed: %v", err)
	}
	if err := r.Suspend(ctx, "runs", ""); err != nil {
		t.Fatal(err)
	}
	if got, err := r.OldTokenAgents(); err != nil || len(got) != 0 {
		t.Fatalf("after the suspend: %v %v", got, err)
	}
}
