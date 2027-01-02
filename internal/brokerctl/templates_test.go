package brokerctl

import (
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/config"
)

// An instance's spec comes from its template only: its own dir under
// dir_root, its own ticket dir, the template's image and limits, and no
// shared folder.
func TestTemplateSpecs(t *testing.T) {
	app := &config.App{Name: "app", Tree: "/tree", Manager: config.Manager{Image: "lever.local/m:1"},
		Templates: []config.Template{{Name: "session", Prefix: "s", DirRoot: "sessions/", Image: "lever.local/s:1",
			Resources: config.Resources{Memory: "2GiB"}, MaxInstances: 3, MaxRunning: 2, Spawners: []string{"manager"},
			Obtain: []config.Grant{{Tool: "db", Op: "read"}}}}}
	specs := TemplateSpecs(app, "/lever", "1000", "v1")
	if len(specs) != 1 {
		t.Fatal(len(specs))
	}
	ts := specs[0]
	if ts.Prefix != "s" || ts.DirRoot != "sessions" || ts.OnDestroy != config.WorkspaceArchive || !ts.ManagerMay || len(ts.Obtain) != 1 || !strings.Contains(string(ts.Skill), "lever-version") {
		t.Fatalf("%+v", ts)
	}
	w := ts.Worker("s-abc234")
	if w.Name != "s-abc234" || w.WorkspaceSubdir != "sessions/s-abc234" || w.HostWorkspace != "/tree/sessions/s-abc234" ||
		!strings.HasSuffix(w.TicketDir, "/s-abc234") || !strings.Contains(w.Image, "s:1") || w.Resources.Memory == "" || w.Shared != nil || w.Recyclable {
		t.Fatalf("%+v", w)
	}
	if w.MemoryBytes != 2<<30 || len(ts.Sizes) != 1 || ts.DefaultMemory.Name != "2GiB" || ts.DefaultMemory.Limit != "2Gi" {
		t.Fatalf("memory: spec %d sizes %+v default %+v", w.MemoryBytes, ts.Sizes, ts.DefaultMemory)
	}
	app.Templates[0].MemorySizes = []string{"8GiB", "2GiB", "4GiB"}
	ts = TemplateSpecs(app, "/lever", "1000", "v1")[0]
	if ts.EgressClosed {
		t.Fatal("a template with no egress is closed")
	}
	app.Templates[0].Egress, app.Templates[0].InputRoot = config.EgressClosed, "/srv/inputs"
	if got := TemplateSpecs(app, "/lever", "1000", "v1")[0].InputRoot; got != "/srv/inputs" {
		t.Fatalf("input root %q", got)
	}
	if !TemplateSpecs(app, "/lever", "1000", "v1")[0].EgressClosed {
		t.Fatal("egress: closed is not in the spec")
	}
	if len(ts.Sizes) != 3 || ts.Sizes[0].Name != "2GiB" || ts.Sizes[2].Bytes != 8<<30 || ts.DefaultMemory.Name != "2GiB" {
		t.Fatalf("sizes %+v default %+v", ts.Sizes, ts.DefaultMemory)
	}
}

// A configured name that a spawned agent in the registry used refuses the
// broker's start.
func TestCheckRegistryNames(t *testing.T) {
	app := &config.App{Name: "app", Workers: []config.Worker{{Name: "s-abc234"}}}
	st := broker.AgentsState{Agents: []broker.AgentRecord{{Name: "s-abc234", State: broker.AgentDestroyed}}}
	if err := checkRegistryNames(app, st); err == nil {
		t.Fatal("collision allowed")
	}
	if err := checkRegistryNames(&config.App{Name: "app"}, st); err != nil {
		t.Fatal(err)
	}
}

// A template's caches reach each instance's spec read-only, from the
// in-jail tree, at /cache/<name>; a template with none mounts none.
// nested_virt is the template's alone: the other template's spec has none,
// and a worker's spec, which a template's agent is built from, never does.
func TestTemplateSpecsNestedVirt(t *testing.T) {
	app := &config.App{Backend: config.BackendLima, NestedVirt: true, Templates: []config.Template{{Name: "plain"}, {Name: "vm", NestedVirt: true}}}
	specs := TemplateSpecs(app, "/lever", "1000", "v1")
	if specs[0].NestedVirt || !specs[1].NestedVirt {
		t.Fatalf("plain %v, vm %v", specs[0].NestedVirt, specs[1].NestedVirt)
	}
	if specs[0].Worker("p-aaaaaa").NestedVirt || specs[1].Worker("v-aaaaaa").NestedVirt {
		t.Fatal("a worker's spec has nested_virt")
	}
}

func TestTemplateSpecsCache(t *testing.T) {
	app := &config.App{Name: "app", Tree: "/tree", Templates: []config.Template{
		{Name: "ci", DirRoot: "runs", Resources: config.Resources{Memory: "1GiB"}, MaxInstances: 1, MaxRunning: 1,
			Cache: []config.TemplateCache{{Host: "caches/go-mod", Path: "/cache/go-mod"}}},
		{Name: "plain", DirRoot: "plain", Resources: config.Resources{Memory: "1GiB"}, MaxInstances: 1, MaxRunning: 1},
	}}
	specs := TemplateSpecs(app, "/lever", "1000", "v1")
	w := specs[0].Worker("ci-abc234")
	if len(w.Cache) != 1 {
		t.Fatalf("cache = %+v", w.Cache)
	}
	m := w.Cache[0]
	if m.Rel != "caches/go-mod" || m.Volume.Source != "/lever/caches/go-mod" || m.Volume.Target != "/cache/go-mod" || !m.Volume.ReadOnly {
		t.Fatalf("cache mount = %+v", m)
	}
	if w.Shared != nil {
		t.Fatalf("a cache is no shared folder: %+v", w.Shared)
	}
	if p := specs[1].Worker("plain-abc234"); p.Cache != nil {
		t.Fatalf("a template with no cache mounts %+v", p.Cache)
	}
}
