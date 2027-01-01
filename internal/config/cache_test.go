package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/testutil"
)

const ciTmpl = "  - name: ci\n    kind: command\n    command: [go, test, ./...]\n    max_runtime: 1h\n    dir_root: runs\n    resources: {memory: 1GiB}\n    max_instances: 4\n    max_running: 2\n"

// cacheBody is templateBase with the session template and a command
// template ci whose cache entries are entries (each "{host: X, path: Y}").
func cacheBody(entries ...string) string {
	body := templateBase + sessionTmpl + ciTmpl
	if len(entries) > 0 {
		body += "    cache:\n"
		for _, e := range entries {
			body += "      - " + e + "\n"
		}
	}
	return body
}

func TestTemplateCacheLoads(t *testing.T) {
	app := loadTemplates(t, cacheBody("{host: caches/go-mod, path: /cache/go-mod}", "{host: caches/npm, path: /cache/npm}"))
	tm, _ := app.TemplateByName("ci")
	got := tm.CacheMounts()
	if len(got) != 2 || got[0].Rel != "caches/go-mod" || got[0].Target != "/cache/go-mod" || got[0].Name != "go-mod" {
		t.Fatalf("cache mounts = %+v", got)
	}
	for _, m := range got {
		if !m.ReadOnly {
			t.Fatalf("cache mount %+v is not read-only", m)
		}
	}
	// The manager sees each cache read-only, its parent pinned.
	plan := map[string]TreeMount{}
	for _, m := range app.ManagerTreeMounts() {
		plan[m.Rel] = m
	}
	if m, ok := plan["caches/go-mod"]; !ok || !m.ReadOnly {
		t.Fatalf("cache not read-only for the manager: %+v", app.ManagerTreeMounts())
	}
	if m, ok := plan["caches"]; !ok || m.ReadOnly {
		t.Fatalf("cache's parent not pinned: %+v", app.ManagerTreeMounts())
	}
	// No worker workspace may be created over one.
	if pd := app.ProtectedDirs(); !strings.Contains(strings.Join(pd, ","), "caches/go-mod") {
		t.Fatalf("ProtectedDirs = %v", pd)
	}
	if got := strings.Join(app.TemplateCacheDirs(), ","); got != "caches/go-mod,caches/npm" {
		t.Fatalf("TemplateCacheDirs = %v", got)
	}
}

// An absolute host inside the tree is read tree-relative.
func TestTemplateCacheAbsoluteHostInTree(t *testing.T) {
	p := writeConfig(t, cacheBody("{host: CACHE, path: /cache/go-mod}"))
	tree := filepath.Join(filepath.Dir(p), "tree")
	body := cacheBody("{host: " + filepath.Join(tree, "caches", "go-mod") + ", path: /cache/go-mod}")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	app, err := LoadNoHostChecks(p)
	if err != nil {
		t.Fatal(err)
	}
	tm, _ := app.TemplateByName("ci")
	if tm.Cache[0].Host != "caches/go-mod" {
		t.Fatalf("host = %q", tm.Cache[0].Host)
	}
}

func TestTemplateCacheRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want []string
	}{
		"no host":           {cacheBody("{path: /cache/go-mod}"), []string{"no host"}},
		"outside the tree":  {cacheBody("{host: /var/cache/go, path: /cache/go-mod}"), []string{"outside the tree"}},
		"escapes":           {cacheBody("{host: ../go, path: /cache/go-mod}"), []string{"cache host", "inside the tree"}},
		"the tree":          {cacheBody("{host: ., path: /cache/go-mod}"), []string{"cache host", "not the tree itself"}},
		"trailing slash":    {cacheBody("{host: caches/, path: /cache/go-mod}"), []string{"cache host"}},
		"forbidden char":    {cacheBody("{host: \"a:b\", path: /cache/go-mod}"), []string{"must not contain"}},
		"non-ASCII":         {cacheBody("{host: café, path: /cache/go-mod}"), []string{"ASCII"}},
		"path not /cache":   {cacheBody("{host: caches/go-mod, path: /opt/go-mod}"), []string{"must be /cache/<name>"}},
		"path is /cache":    {cacheBody("{host: caches/go-mod, path: /cache}"), []string{"must be /cache/<name>"}},
		"path nested":       {cacheBody("{host: caches/go-mod, path: /cache/a/b}"), []string{"must be /cache/<name>"}},
		"path escapes":      {cacheBody("{host: caches/go-mod, path: /cache/../workspace}"), []string{"must be /cache/<name>"}},
		"path collides":     {cacheBody("{host: caches/a, path: /cache/go-mod}", "{host: caches/b, path: /cache/go-mod}"), []string{"both mount at /cache/go-mod"}},
		"host twice":        {cacheBody("{host: caches/a, path: /cache/a}", "{host: caches/a, path: /cache/b}"), []string{"twice"}},
		"nested caches":     {cacheBody("{host: caches, path: /cache/a}", "{host: caches/b, path: /cache/b}"), []string{"overlap"}},
		"in a workspace":    {cacheBody("{host: workers/scratch/cache, path: /cache/go-mod}"), []string{`worker "scratch"`, "read-write"}},
		"is a workspace":    {cacheBody("{host: workers/scratch, path: /cache/go-mod}"), []string{`worker "scratch"`}},
		"holds a workspace": {cacheBody("{host: workers, path: /cache/go-mod}"), []string{`worker "scratch"`}},
		"in a dir_root":     {cacheBody("{host: runs/cache, path: /cache/go-mod}"), []string{`template "ci" (dir_root`}},
		"other dir_root":    {cacheBody("{host: sessions, path: /cache/go-mod}"), []string{`template "session" (dir_root`}},
		"state dir":         {cacheBody("{host: x/.lever-state, path: /cache/go-mod}"), []string{".lever-state", "lever writes for the host"}},
		"bootstrap dir":     {cacheBody("{host: .lever, path: /cache/go-mod}"), []string{".lever"}},
		"file exchange":     {cacheBody("{host: .lever-files/x, path: /cache/go-mod}"), []string{".lever-files"}},
		"shared folder": {cacheBody("{host: shared/go, path: /cache/go-mod}") + "shared_folders:\n  - {path: shared, readers: [scratch]}\n",
			[]string{"overlaps shared_folders"}},
		"read_only": {strings.Replace(cacheBody("{host: tools/go, path: /cache/go-mod}"), "manager:\n", "manager:\n  read_only: [tools]\n", 1),
			[]string{"overlaps manager.read_only"}},
		"unknown key": {cacheBody("{host: caches/go-mod, path: /cache/go-mod, setup: [make]}"), []string{"setup"}},
	} {
		t.Run(name, func(t *testing.T) { rejectNoHost(t, tc.body, tc.want...) })
	}
}

// Another template may name the same cache, never one nested in it.
func TestTemplateCacheAcrossTemplates(t *testing.T) {
	two := func(other string) string {
		return cacheBody("{host: caches/go-mod, path: /cache/go-mod}") +
			"  - name: lint\n    kind: command\n    command: [true]\n    max_runtime: 1h\n    dir_root: lint\n    resources: {memory: 1GiB}\n    max_instances: 1\n    max_running: 1\n" +
			"    cache: [{host: " + other + ", path: /cache/go}]\n"
	}
	loadTemplates(t, two("caches/go-mod"))
	rejectNoHost(t, two("caches/go-mod/sub"), "overlap")
	rejectNoHost(t, two("caches/Go-Mod"), "differ only in case")
}

// A cache reached through a symbolic link is refused at load, and a missing
// or linked one at the manager's create.
func TestTemplateCacheHostChecks(t *testing.T) {
	p := writeConfig(t, cacheBody("{host: caches/go-mod, path: /cache/go-mod}"))
	tree := filepath.Join(filepath.Dir(p), "tree")
	if err := os.MkdirAll(filepath.Join(tree, "workers", "scratch"), 0o755); err != nil {
		t.Fatal(err)
	}
	app, err := LoadNoHostChecks(p)
	if err != nil {
		t.Fatal(err)
	}
	testutil.WantErrContaining(t, app.PrepareManagerReadOnlyHost(), `cache "caches/go-mod"`, "create it as a real directory")

	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(tree, "caches")); err != nil {
		t.Fatal(err)
	}
	_, err = LoadNoHostChecks(p)
	testutil.WantErrContaining(t, err, `cache "caches/go-mod"`, "symbolic link")
	testutil.WantErrContaining(t, app.PrepareManagerReadOnlyHost(), "symbolic link")

	if err := os.Remove(filepath.Join(tree, "caches")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(tree, "caches", "go-mod"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := app.PrepareManagerReadOnlyHost(); err != nil {
		t.Fatalf("a real cache dir: %v", err)
	}
	// A hard link out of the cache lets whoever writes the other name edit
	// the cache.
	in := filepath.Join(tree, "caches", "go-mod", "f")
	mustWriteFile(t, in, "x")
	if err := app.CheckTemplateCacheLinks(); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(in, filepath.Join(tree, "workers", "scratch", "f")); err != nil {
		t.Fatal(err)
	}
	testutil.WantErrContaining(t, app.CheckTemplateCacheLinks(), "hard links")
}
