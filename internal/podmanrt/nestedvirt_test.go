package podmanrt

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

const kvmBind = "type=bind,src=/dev/kvm,dst=/dev/kvm"

// A spawned agent gets /dev/kvm from its shape at create, and gains or loses
// it at its next start, on the same conversation. The guest's device is
// checked before every such start, and another agent never gets it.
func TestSpawnedNestedVirt(t *testing.T) {
	r, g, _ := verbRuntime(t)
	ctx := context.Background()
	start := func(name string, on bool) error {
		return r.StartShaped(ctx, startOpts(name), KindSpawned, Shape{NestedVirt: on})
	}
	g.fail["check-char"] = 27
	if err := start("v-aaaaaa", true); err == nil || !strings.Contains(err.Error(), "may not read and write") || !strings.Contains(err.Error(), "lever start") {
		t.Fatalf("a device the run user cannot open = %v", err)
	}
	if len(g.callsOf("create")) != 0 {
		t.Fatal("a refused start reached podman create")
	}
	if _, ok, err := r.Record("v-aaaaaa"); ok || err != nil {
		t.Fatalf("a refused start left a record (%v)", err)
	}
	delete(g.fail, "check-char")

	if err := start("v-aaaaaa", true); err != nil {
		t.Fatal(err)
	}
	if err := start("s-aaaaaa", false); err != nil {
		t.Fatal(err)
	}
	runs := g.callsOf("create")
	if len(runs) != 2 || !slices.Contains(runs[0].argv, kvmBind) || slices.Contains(runs[1].argv, kvmBind) {
		t.Fatalf("create argv %q", runs)
	}

	restart := func() []string {
		t.Helper()
		if err := r.Suspend(ctx, "v-aaaaaa", ""); err != nil {
			t.Fatal(err)
		}
		if err := r.Resume(ctx, "v-aaaaaa", ""); err != nil {
			t.Fatal(err)
		}
		runs := g.callsOf("create")
		return runs[len(runs)-1].argv
	}
	id := mustRecord(t, r, "v-aaaaaa").ID
	for _, on := range []bool{false, true} {
		if err := r.SetNestedVirt("v-aaaaaa", on); err != nil {
			t.Fatal(err)
		}
		if got := slices.Contains(restart(), kvmBind); got != on {
			t.Fatalf("set %v: the next start has the device = %v", on, got)
		}
	}
	if rec := mustRecord(t, r, "v-aaaaaa"); rec.ID != id || rec.NextStart != NextContinue {
		t.Fatalf("the conversation did not go on: %+v", rec)
	}
}

func TestSetNestedVirtRefusals(t *testing.T) {
	r, _, _ := verbRuntime(t)
	ctx := context.Background()
	if err := r.SetNestedVirt("nobody", true); !errors.Is(err, ErrNoRecord) {
		t.Fatalf("no record: %v", err)
	}
	if err := r.Start(ctx, startOpts("worker")); err != nil {
		t.Fatal(err)
	}
	if err := r.StartManager(ctx, managerOpts(), "p"); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"worker", managerOpts().Name} {
		if err := r.SetNestedVirt(n, true); err == nil {
			t.Fatalf("%s: accepted", n)
		}
		if mustRecord(t, r, n).NestedVirt {
			t.Fatalf("%s: has it", n)
		}
	}
	if err := r.StartShaped(ctx, startOpts("other"), KindWorker, Shape{NestedVirt: true}); err == nil {
		t.Fatal("a worker was created with nested virtualization")
	}
}
