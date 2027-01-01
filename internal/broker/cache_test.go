package broker

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/agentrt"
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

// A resume goes through the same checks: a cache missing on the host, or a
// record holding a /cache mount the plan does not, is refused with the
// cause and the record kept; a sound record resumes.
func TestResumeChecksTheCache(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{}, withCache)
	mkCache(t, e.tree)
	got := e.spawn(t, `{"template":"session","task":"t"}`)
	e.setAgentPhase(got.Name, "suspended")
	vols := []agentrt.VolumeMount{cacheVolume}
	e.b.recordVolumes = func(context.Context, string) ([]agentrt.VolumeMount, error) { return vols, nil }
	resume := func() *httptest.ResponseRecorder {
		return callOperator(t, e.b, http.MethodPost, PathOperatorWorkerResume, `{"worker":"`+got.Name+`"}`)
	}

	if err := os.Remove(filepath.Join(e.tree, "caches", "go-mod")); err != nil {
		t.Fatal(err)
	}
	rec := resume()
	if body := rec.Body.String(); rec.Code != http.StatusForbidden || rec.Header().Get(ReasonHeader) != ReasonWorkspaceUnsafe ||
		!strings.Contains(body, `caches/go-mod`) || !strings.Contains(body, "does not exist on the host") || !strings.Contains(body, "record was kept") {
		t.Fatalf("missing cache: %d %s %s", rec.Code, rec.Header().Get(ReasonHeader), body)
	}

	mkCache(t, e.tree)
	stale := cacheVolume
	stale.Source = "/lever/caches/other"
	vols = []agentrt.VolumeMount{stale}
	rec = resume()
	if rec.Code != http.StatusForbidden || rec.Header().Get(ReasonHeader) != ReasonSharedAccess || !strings.Contains(rec.Body.String(), "template cache plan") {
		t.Fatalf("stale /cache record: %d %s %s", rec.Code, rec.Header().Get(ReasonHeader), rec.Body)
	}
	e.rt.mu.Lock()
	n := len(e.rt.resumed)
	e.rt.mu.Unlock()
	if n != 0 {
		t.Fatalf("a refused resume reached the runtime %d times", n)
	}

	// A sound record passes the checks and reaches the runtime (whose
	// static phase then keeps it from reading live).
	vols = []agentrt.VolumeMount{cacheVolume}
	rec = resume()
	e.rt.mu.Lock()
	n = len(e.rt.resumed)
	e.rt.mu.Unlock()
	if n != 1 {
		t.Fatalf("sound record: %d %s, resumed %d", rec.Code, rec.Body, n)
	}
}

// A command run with a cache is refused while the manager does not hold
// its pins, before anything starts.
func TestCommandRunWithACacheNeedsTheManagerPins(t *testing.T) {
	c, cr := commandEnv(t, withCache)
	mkCache(t, c.tree)
	c.b.sharedGuard = func(context.Context) error { return errors.New("manager lacks pins") }
	rec := callOperator(t, c.b, http.MethodPost, PathOperatorAgentSpawn, `{"template":"session"}`)
	if rec.Code != http.StatusForbidden || rec.Header().Get(ReasonHeader) != ReasonSharedAccess || len(cr.starts) != 0 {
		t.Fatalf("%d %s %s, starts %d", rec.Code, rec.Header().Get(ReasonHeader), rec.Body, len(cr.starts))
	}
}

// Both branches of the workspace checks, with manager.read_only set and
// unset, check the caches: a missing one refuses each.
func TestWorkspaceChecksVerifyTheCache(t *testing.T) {
	for name, readOnly := range map[string][]string{"read_only unset": nil, "read_only set": {"protected"}} {
		t.Run(name, func(t *testing.T) {
			e := newSpawnEnv(t, AgentsState{}, withCache)
			e.b.readOnlyDirs = readOnly
			ws := filepath.Join(e.tree, "workers", "w")
			if err := os.MkdirAll(ws, 0o755); err != nil {
				t.Fatal(err)
			}
			spec := WorkerSpec{Name: "w", WorkspaceSubdir: "workers/w", HostWorkspace: ws,
				Cache: []SharedMount{{Rel: "caches/go-mod", Volume: cacheVolume}}}
			checks := map[string]func(WorkerSpec) error{
				"verifyStrictWorkspace": e.b.verifyStrictWorkspace,
				"ensureWorkspaceDir":    e.b.ensureWorkspaceDir,
			}
			for check, fn := range checks {
				if err := fn(spec); !errors.Is(err, ErrCacheDir) {
					t.Errorf("%s, cache missing: %v, want ErrCacheDir", check, err)
				}
			}
			mkCache(t, e.tree)
			for check, fn := range checks {
				if err := fn(spec); err != nil {
					t.Errorf("%s, cache present: %v", check, err)
				}
			}
		})
	}
}

// The refusal names the cache and the cause.
func TestCacheDirTextNamesTheCause(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{}, withCache)
	err := e.b.verifyCacheSources(WorkerSpec{Name: "s", Cache: []SharedMount{{Rel: "caches/go-mod", Volume: cacheVolume}}})
	if got := cacheDirText("s", err); !strings.Contains(got, `template cache "caches/go-mod" of s does not exist on the host`) {
		t.Fatalf("%q", got)
	}
}
