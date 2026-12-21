package broker

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/agentrt"
)

// cacheVolume is the go-mod cache as the session template's instances
// mount it.
var cacheVolume = agentrt.VolumeMount{Source: "/lever/caches/go-mod", Target: "/cache/go-mod", ReadOnly: true}

// withCache gives the session template the go-mod cache.
func withCache(ts *TemplateSpec) {
	worker := ts.Worker
	ts.Worker = func(name string) WorkerSpec {
		s := worker(name)
		s.Cache = []SharedMount{{Rel: "caches/go-mod", Volume: cacheVolume}}
		return s
	}
}

func mkCache(t *testing.T, tree string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(tree, "caches", "go-mod"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// A spawned agent and a command run each mount the cache read-only.
func TestSpawnMountsTheCacheReadOnly(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{}, withCache)
	mkCache(t, e.tree)
	e.spawn(t, `{"template":"session","task":"t"}`)
	if len(e.rt.started) != 1 || !slices.Contains(e.rt.started[0].Volumes, cacheVolume) {
		t.Fatalf("started %+v", e.rt.started)
	}

	c, cr := commandEnv(t, withCache)
	mkCache(t, c.tree)
	c.spawn(t, `{"template":"session"}`)
	if len(cr.starts) != 1 || !slices.Equal(cr.starts[0].Mounts, []agentrt.VolumeMount{cacheVolume}) {
		t.Fatalf("command starts %+v", cr.starts)
	}
}

// A cache missing on the host, or reached through a link, refuses the
// spawn of an agent and of a command run, and nothing starts.
func TestSpawnRefusesABadCache(t *testing.T) {
	for name, breakIt := range map[string]func(t *testing.T, tree string){
		"missing": func(*testing.T, string) {},
		"a link": func(t *testing.T, tree string) {
			if err := os.MkdirAll(filepath.Join(tree, "elsewhere"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(tree, "caches"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("../elsewhere", filepath.Join(tree, "caches", "go-mod")); err != nil {
				t.Fatal(err)
			}
		},
		"a parent link": func(t *testing.T, tree string) {
			if err := os.MkdirAll(filepath.Join(tree, "elsewhere", "go-mod"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("elsewhere", filepath.Join(tree, "caches")); err != nil {
				t.Fatal(err)
			}
		},
		"a file": func(t *testing.T, tree string) {
			if err := os.MkdirAll(filepath.Join(tree, "caches"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(tree, "caches", "go-mod"), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSpawnEnv(t, AgentsState{}, withCache)
			breakIt(t, e.tree)
			rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentSpawn, `{"template":"session","task":"t"}`)
			if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "template cache") || len(e.rt.started) != 0 {
				t.Fatalf("agent: %d %s, started %d", rec.Code, rec.Body, len(e.rt.started))
			}

			c, cr := commandEnv(t, withCache)
			breakIt(t, c.tree)
			rec = callOperator(t, c.b, http.MethodPost, PathOperatorAgentSpawn, `{"template":"session"}`)
			if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "template cache") || len(cr.starts) != 0 {
				t.Fatalf("command run: %d %s, starts %d", rec.Code, rec.Body, len(cr.starts))
			}
		})
	}
}

// The mount-time check refuses a cache an agent mounts read-write, and one
// the spec would mount writable.
func TestVerifyCacheSources(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{}, withCache)
	mkCache(t, e.tree)
	spec := WorkerSpec{Name: "s-aaaaaa", WorkspaceSubdir: "sessions/s-aaaaaa", Cache: []SharedMount{{Rel: "caches/go-mod", Volume: cacheVolume}}}
	if err := e.b.verifyCacheSources(spec); err != nil {
		t.Fatal(err)
	}
	e.b.workers.put(WorkerSpec{Name: "worker", WorkspaceSubdir: "workers/worker"})
	for _, d := range []string{"sessions/cache", "workers/worker"} {
		if err := os.MkdirAll(filepath.Join(e.tree, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, tc := range map[string]struct {
		change func(*WorkerSpec)
		want   string
	}{
		"writable":          {func(s *WorkerSpec) { s.Cache[0].Volume.ReadOnly = false }, "read-write"},
		"in the dir_root":   {func(s *WorkerSpec) { s.Cache[0].Rel = "sessions/cache" }, `overlaps "sessions"`},
		"holds a workspace": {func(s *WorkerSpec) { s.Cache[0].Rel = "caches"; s.WorkspaceSubdir = "caches/go-mod/ws" }, `overlaps "caches/go-mod/ws"`},
		"a worker's dir":    {func(s *WorkerSpec) { s.Cache[0].Rel = "Workers/Worker" }, `overlaps "workers/worker"`},
		"escapes":           {func(s *WorkerSpec) { s.Cache[0].Rel = "../x" }, "outside the tree"},
	} {
		s := spec
		s.Cache = slices.Clone(spec.Cache)
		tc.change(&s)
		err := e.b.verifyCacheSources(s)
		if !errors.Is(err, ErrCacheDir) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}

// A resume is held to the cache plan as to the shared folders: a /cache
// mount the plan lacks, from another source, or writable is stale.
func TestStaleCacheMounts(t *testing.T) {
	ticket := agentrt.VolumeMount{Source: "/run/user/501/lever/tickets/s", Target: "/run/lever", ReadOnly: true}
	with := WorkerSpec{Name: "s", Cache: []SharedMount{{Rel: "caches/go-mod", Volume: cacheVolume}}}
	rw := cacheVolume
	rw.ReadOnly = false
	other := cacheVolume
	other.Source = "/lever/sessions/s-bbbbbb"
	for _, tc := range []struct {
		name  string
		spec  WorkerSpec
		vols  []agentrt.VolumeMount
		stale bool
	}{
		{"matches", with, []agentrt.VolumeMount{ticket, cacheVolume}, false},
		{"record lacks it", with, []agentrt.VolumeMount{ticket}, false},
		{"cache withdrawn", WorkerSpec{Name: "s"}, []agentrt.VolumeMount{ticket, cacheVolume}, true},
		{"other source", with, []agentrt.VolumeMount{ticket, other}, true},
		{"writable", with, []agentrt.VolumeMount{ticket, rw}, true},
		{"the root", with, []agentrt.VolumeMount{{Source: "/lever/caches", Target: "/cache", ReadOnly: true}}, true},
	} {
		if err := staleShares(tc.spec, tc.vols); errors.Is(err, ErrStaleSharedMount) != tc.stale {
			t.Errorf("%s: %v, want stale=%v", tc.name, err, tc.stale)
		}
	}
}
