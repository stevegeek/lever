package podmanrt

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// A suspended agent is put on a loaded image; its record keeps everything
// else, and its next start continues its conversation.
func TestReimageSuspendedAgent(t *testing.T) {
	r, g, _ := verbRuntime(t)
	ctx := context.Background()
	if err := r.Start(ctx, startOpts("worker")); err != nil {
		t.Fatal(err)
	}
	before := mustRecord(t, r, "worker")
	if err := r.Suspend(ctx, "worker", ""); err != nil {
		t.Fatal(err)
	}
	suspended := mustRecord(t, r, "worker")
	g.reset()
	res, err := r.Reimage(ctx, "worker", "lever.local/new:2")
	if err != nil {
		t.Fatal(err)
	}
	if res.Was != before.Image || res.Now != "lever.local/new:2" || !strings.HasPrefix(res.NowID, "sha256:") {
		t.Fatalf("result %+v", res)
	}
	rec := mustRecord(t, r, "worker")
	if rec.Image != "lever.local/new:2" || rec.ImageID != res.NowID {
		t.Fatalf("record %+v", rec)
	}
	// Nothing else moved: the id, the workspace, the mounts, the conversation.
	if rec.ID != suspended.ID || rec.Workspace != suspended.Workspace || rec.Desired != suspended.Desired ||
		rec.NextStart != NextContinue || len(rec.Mounts) != len(suspended.Mounts) || rec.MemoryBytes != suspended.MemoryBytes {
		t.Fatalf("record %+v, was %+v", rec, suspended)
	}
	if got := g.steps(); !slices.Equal(got, []string{"ps", "image"}) {
		t.Fatalf("steps = %q", got)
	}
}

// The container of an agent that crashed is there until its next start: it does
// not keep the agent on its image.
func TestReimageAfterACrash(t *testing.T) {
	r, g, _ := verbRuntime(t)
	ctx := context.Background()
	if err := r.Start(ctx, startOpts("worker")); err != nil {
		t.Fatal(err)
	}
	for _, c := range g.containers {
		c.state = "exited"
	}
	if _, err := r.Reimage(ctx, "worker", "lever.local/new:2"); err != nil {
		t.Fatal(err)
	}
	if rec := mustRecord(t, r, "worker"); rec.Image != "lever.local/new:2" {
		t.Fatalf("record %+v", rec)
	}
}

func TestReimageRefusals(t *testing.T) {
	r, g, _ := verbRuntime(t)
	ctx := context.Background()
	if err := r.Start(ctx, startOpts("worker")); err != nil {
		t.Fatal(err)
	}
	// A running agent: its container exists.
	if _, err := r.Reimage(ctx, "worker", "lever.local/new:2"); !errors.Is(err, ErrAgentRunning) {
		t.Fatalf("running: %v", err)
	}
	if err := r.Suspend(ctx, "worker", ""); err != nil {
		t.Fatal(err)
	}
	// An image the guest does not hold.
	if _, err := r.Reimage(ctx, "worker", "lever.local/missing:2"); !errors.Is(err, ErrImageNotLoaded) {
		t.Fatalf("missing image: %v", err)
	}
	// A name that is no image reference, and an agent with no record.
	if _, err := r.Reimage(ctx, "worker", "bad image;rm"); err == nil {
		t.Fatal("a bad image reference was accepted")
	}
	if _, err := r.Reimage(ctx, "nobody", "lever.local/new:2"); !errors.Is(err, ErrNoRecord) {
		t.Fatalf("no record: %v", err)
	}
	if rec := mustRecord(t, r, "worker"); rec.Image == "lever.local/new:2" || rec.ImageID != "" {
		t.Fatalf("a refused reimage changed the record: %+v", rec)
	}
	// The manager's shape follows the config, not a reimage.
	g.reset()
	if _, err := r.Reimage(ctx, "worker", "lever.local/new:2"); err != nil {
		t.Fatalf("after the refusals: %v", err)
	}
}

func TestImageLabel(t *testing.T) {
	r, _, _ := verbRuntime(t)
	ctx := context.Background()
	for image, want := range map[string]string{"lever.local/new:2": "7", "lever.local/bare:2": ""} {
		if got, err := r.ImageLabel(ctx, image, "lever_jail_abi"); err != nil || got != want {
			t.Errorf("%s: %q %v, want %q", image, got, err, want)
		}
	}
	if _, err := r.ImageLabel(ctx, "lever.local/missing:2", "lever_jail_abi"); !errors.Is(err, ErrImageNotLoaded) {
		t.Errorf("an image that is not loaded: %v", err)
	}
	if _, err := r.ImageLabel(ctx, "--all", "lever_jail_abi"); err == nil {
		t.Error("a flag was taken for an image")
	}
}
