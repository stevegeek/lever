package podmanrt

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/jail"
)

// An agent with an input gets the copy in its workspace bound over itself
// read-only, at every start, and the mount check holds it to that path.
func TestInputIsMountedReadOnlyAtEveryStart(t *testing.T) {
	r, g, m := verbRuntime(t)
	ctx := context.Background()
	if err := r.StartShaped(ctx, startOpts("s-aaaaaa"), KindSpawned, Shape{Input: true}); err != nil {
		t.Fatal(err)
	}
	rec := mustRecord(t, r, "s-aaaaaa")
	if !rec.Input {
		t.Fatalf("record %+v", rec)
	}
	src := r.c.Tree + "/" + rec.Workspace + "/input"
	check := func(when string) {
		t.Helper()
		argv := g.callsOf("create")[0].argv
		if !slices.Contains(argv, "type=bind,src="+src+",dst=/workspace/input,ro") {
			t.Errorf("%s: argv %q", when, argv)
		}
		want := jail.LiveMount{Target: "/workspace/input", Source: src, ReadOnly: true}
		if len(m.calls) == 0 || !slices.Contains(m.calls[len(m.calls)-1], want) {
			t.Errorf("%s: the mount check does not expect it: %+v", when, m.calls)
		}
		if got := m.treeCalls[len(m.treeCalls)-1]["/workspace/input"]; got != rec.Workspace+"/input" {
			t.Errorf("%s: its path on the tree's mount is checked as %q", when, got)
		}
	}
	check("start")
	if err := r.Suspend(ctx, "s-aaaaaa", ""); err != nil {
		t.Fatal(err)
	}
	g.reset()
	if err := r.Resume(ctx, "s-aaaaaa", ""); err != nil {
		t.Fatal(err)
	}
	check("resume")
	g.reset()
	if err := r.StartShaped(ctx, startOpts("s-bbbbbb"), KindSpawned, Shape{}); err != nil {
		t.Fatal(err)
	}
	if argv := strings.Join(g.callsOf("create")[0].argv, " "); strings.Contains(argv, "/workspace/input") {
		t.Errorf("no input, yet mounted: %s", argv)
	}
}

func TestOnlyASpawnedAgentHasAnInput(t *testing.T) {
	rec := testRecord("worker")
	rec.Input = true
	if err := rec.check(); err == nil {
		t.Fatal("a worker's record with an input passed")
	}
	rec.Kind = KindSpawned
	if err := rec.check(); err != nil {
		t.Fatal(err)
	}
}
