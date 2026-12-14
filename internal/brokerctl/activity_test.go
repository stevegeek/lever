package brokerctl

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/podmanrt"
	"github.com/stevegeek/lever/internal/proc"
)

func testPodmanRuntime(t *testing.T) *podmanrt.Runtime {
	t.Helper()
	dir := t.TempDir()
	store, err := podmanrt.OpenStore(filepath.Join(dir, "agents.json"), filepath.Join(dir, "agents.lock"))
	if err != nil {
		t.Fatal(err)
	}
	pr, err := podmanrt.New(podmanrt.Config{
		Runner: &proc.FakeRunner{}, Store: store, InstanceID: strings.Repeat("a", 32),
		Project: "lever", Tree: "/lever", UID: "501", GuestHome: "/home/lever",
		LockDir: filepath.Join(dir, "locks"), InstructionsDir: filepath.Join(dir, "instructions"),
	})
	if err != nil {
		t.Fatal(err)
	}
	return pr
}

func adoptionOpts(name string) agentrt.StartOpts {
	return agentrt.StartOpts{
		Worker: name, Harness: "claude", Image: "lever.local/agent:1", APIKey: true,
		WorkspaceSubdir: "workers/" + name, Instructions: "be good",
		Volumes: []agentrt.VolumeMount{{Source: "/run/user/501/lever/tickets/" + name, Target: "/run/lever", ReadOnly: true}},
		Env:     map[string]string{agentrt.SkipPermissionsEnv: "0", "LEVER_BOOTSTRAP": "/run/lever/bootstrap.json"},
	}
}

// Reported status reaches the record through the broker's ActivitySink.
func TestPodmanActivity(t *testing.T) {
	pr := testPodmanRuntime(t)
	rec, err := pr.AdoptRecord(adoptionOpts("worker"), podmanrt.KindWorker, podmanrt.DesiredSuspended, podmanrt.NextContinue)
	if err != nil {
		t.Fatal(err)
	}
	if err := pr.Adopt(rec, "be good"); err != nil {
		t.Fatal(err)
	}
	act := podmanActivity{rt: pr}
	if _, _, ok := act.Record("nobody"); ok {
		t.Fatal("a record for an unknown agent")
	}
	if err := act.ReportActivity("worker", agentrt.ActivityCompleted, time.Now()); err != nil {
		t.Fatal(err)
	}
	rec, _, _ = pr.Record("worker")
	id, activity, ok := act.Record("worker")
	if !ok || id != rec.ID || activity != agentrt.ActivityCompleted {
		t.Fatalf("Record = %q %q %v; want %q completed", id, activity, ok, rec.ID)
	}
	if _, _, ok := act.Record("../x"); ok {
		t.Fatal("a bad name read a record")
	}
}
