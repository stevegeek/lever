package brokerctl

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/wire"
)

func TestWorkerSpecs(t *testing.T) {
	app := &config.App{
		Tree:    "/host/tree",
		Manager: config.Manager{Image: "mgr:img", Model: "mgr-model", Resources: config.Resources{Memory: "4GiB", CPU: "2"}},
		// Explicit subscription (api-key is the default), so the worker asserts
		// APIKey:false.
		Broker: config.Broker{LLMAuth: config.LLMAuthSubscription},
		Workers: []config.Worker{
			{Name: "worker", Dir: "workers/worker", LLMAuth: config.LLMAuthAPIKey, Egress: config.EgressClosed},
			{Name: "helper", Dir: "workers/helper", Image: "helper:img", Model: "helper-model", InstructionsFile: "helper-manual.md", Recyclable: true, SkipRmConfirm: true,
				ClaudeSettings: config.ClaudeSettings{AutoCompactWindow: 300000}, AfterCompactNote: "Re-read TASK.md",
				Resources: config.Resources{Memory: "1536MiB", CPU: "500m"}},
		},
	}
	specs := WorkerSpecs(app, "/lever", "501")
	if len(specs) != 2 {
		t.Fatalf("specs = %d, want 2", len(specs))
	}
	w := specs[0]
	if w.Name != "worker" || w.WorkspaceSubdir != "workers/worker" ||
		w.HostWorkspace != filepath.Join("/host/tree", "workers/worker") ||
		w.TicketDir != "/run/user/501/lever/tickets/worker" ||
		w.Image != "lever.local/mgr:img" /* inherits manager */ || w.Model != "mgr-model" /* ditto */ || !w.APIKey {
		t.Fatalf("bad worker spec: %+v", w)
	}
	if w.SkipRmConfirm || !specs[1].SkipRmConfirm {
		t.Fatalf("SkipRmConfirm = %v/%v, want the worker's own (false/true)", w.SkipRmConfirm, specs[1].SkipRmConfirm)
	}
	if !w.EgressClosed || specs[1].EgressClosed {
		t.Fatalf("EgressClosed = %v/%v, want workers[].egress (true/false)", w.EgressClosed, specs[1].EgressClosed)
	}
	if w.Recyclable || !specs[1].Recyclable {
		t.Fatalf("Recyclable = %v/%v, want workers[].recyclable (false/true)", w.Recyclable, specs[1].Recyclable)
	}
	if specs[1].Image != "lever.local/helper:img" || specs[1].Model != "helper-model" || specs[1].APIKey {
		t.Fatalf("bad helper spec: %+v", specs[1])
	}
	// instructions_file is the worker's OWN or nothing — never inherited from
	// the manager — and the spec carries the config-resolved host path.
	if specs[1].InstructionsPath != app.WorkerInstructionsPath(app.Workers[1]) || specs[1].InstructionsPath == "" {
		t.Fatalf("helper InstructionsPath = %q, want the config-resolved path", specs[1].InstructionsPath)
	}
	// claude_settings / after_compact_note: the worker's own, never the manager's.
	if c := specs[1].Claude; c == nil || c.AutoCompactWindow != 300000 || c.AfterCompactNote != "Re-read TASK.md" {
		t.Fatalf("helper Claude = %+v", c)
	}
	if c := specs[0].Claude; c == nil || *c != (wire.Claude{ManagedHooksOnly: true}) {
		t.Fatalf("worker Claude = %+v, want the default (none configured)", c)
	}
	if w.InstructionsPath != "" {
		t.Fatalf("worker without instructions_file must get none, got %q", w.InstructionsPath)
	}
	// resources: the worker's own, in the runtime's notation; never the manager's.
	if want := (agentrt.Resources{Memory: "1536Mi", CPU: "500m"}); specs[1].Resources != want {
		t.Fatalf("helper Resources = %+v, want %+v", specs[1].Resources, want)
	}
	if w.Resources != (agentrt.Resources{}) {
		t.Fatalf("worker Resources = %+v, want none (the manager's are not inherited)", w.Resources)
	}
}

// Without a jail uid there is no runtime dir to stage into: the spec carries
// no ticket directory and the broker refuses to dispatch the worker rather
// than fall back to a path inside the tree.
func TestWorkerSpecsWithoutJailUIDHaveNoTicketDir(t *testing.T) {
	app := &config.App{Tree: "/host/tree", Workers: []config.Worker{{Name: "worker", Dir: "workers/worker"}}}
	if specs := WorkerSpecs(app, "/lever", ""); specs[0].TicketDir != "" {
		t.Fatalf("TicketDir = %q, want empty", specs[0].TicketDir)
	}
}

// With no model on the worker or the manager, the worker gets
// config.DefaultModel: the host names a model for every agent it creates.
func TestWorkerSpecsDefaultModel(t *testing.T) {
	app := &config.App{Tree: "/host/tree", Workers: []config.Worker{{Name: "worker", Dir: "workers/worker"}}}
	if specs := WorkerSpecs(app, "/lever", "501"); specs[0].Model != config.DefaultModel {
		t.Fatalf("Model = %q, want %q", specs[0].Model, config.DefaultModel)
	}
}

func TestWorkerBrokerURL(t *testing.T) {
	if got := workerBrokerURL("10.0.0.2", 8080); got != "https://10.0.0.2:8080" {
		t.Fatalf("url = %q", got)
	}
}

// dispatchConfig needs a live backend, so the worker gate's value is pinned
// here and its wiring checked live.
func TestWorkerLiveSettleIsTenSeconds(t *testing.T) {
	if workerLiveSettle < 10*time.Second {
		t.Fatalf("workerLiveSettle = %s, want >= 10s", workerLiveSettle)
	}
}

func TestWorkerSpecsSharedFolders(t *testing.T) {
	app := &config.App{Name: "m", Tree: "/host/tree",
		Workers:       []config.Worker{{Name: "w", Dir: "workers/w"}, {Name: "r", Dir: "workers/r"}, {Name: "x", Dir: "workers/x"}},
		SharedFolders: []config.SharedFolder{{Path: "tools/releases", Writers: []string{"w"}, Readers: []string{"r"}}}}
	specs := WorkerSpecs(app, "/lever", "501")
	got := map[string][]broker.SharedMount{}
	for _, s := range specs {
		got[s.Name] = s.Shared
	}
	vol := agentrt.VolumeMount{Source: "/lever/tools/releases", Target: "/shared/releases"}
	if want := []broker.SharedMount{{Rel: "tools/releases", Volume: vol}}; !reflect.DeepEqual(got["w"], want) {
		t.Fatalf("writer: %+v, want %+v", got["w"], want)
	}
	vol.ReadOnly = true
	if want := []broker.SharedMount{{Rel: "tools/releases", Volume: vol}}; !reflect.DeepEqual(got["r"], want) {
		t.Fatalf("reader: %+v, want %+v", got["r"], want)
	}
	if got["x"] != nil {
		t.Fatalf("unlisted worker: %+v, want none", got["x"])
	}
}
