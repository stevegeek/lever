package apply

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/config"
)

// buildApp is an instance with one template built from a recipe.
func buildApp(t *testing.T) *config.App {
	t.Helper()
	root := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(root, "img"), 0o755))
	must(os.WriteFile(filepath.Join(root, "img", "Containerfile"), []byte("ARG BASE\nFROM ${BASE}\n"), 0o644))
	cfg := "name: app\nbackend: orbstack\ntree: ./tree\nmanager: {}\nbroker:\n  llm_auth: subscription\n" +
		"templates:\n  - name: web\n    prefix: w\n    dir_root: webs\n    resources: {memory: 2GiB}\n    max_instances: 2\n    max_running: 1\n" +
		"    image_build:\n      context: img\n      args: {A: \"1\"}\n"
	must(os.WriteFile(filepath.Join(root, "lever.yaml"), []byte(cfg), 0o644))
	app, err := config.LoadNoHostChecks(filepath.Join(root, "lever.yaml"))
	must(err)
	return app
}

// A template with a recipe is built after every load, and is never loaded.
func TestPlanBuildsATemplatesImage(t *testing.T) {
	app := buildApp(t)
	var kinds []string
	for _, s := range Plan(app, PlanOpts{}) {
		kinds = append(kinds, string(s.Kind)+" "+s.Target)
	}
	ref := app.Templates[0].ImageBuild.Ref
	i := slices.Index(kinds, "build-image "+ref)
	if i < 0 {
		t.Fatalf("no build step in %q", kinds)
	}
	for j, k := range kinds {
		if k == "load-image "+ref {
			t.Fatalf("the built image is also loaded: %q", kinds)
		}
		if strings.HasPrefix(k, "load-image ") && j > i {
			t.Fatalf("a load after the build: %q", kinds)
		}
	}
	if lane(KindBuildImage) != "images" {
		t.Fatal("the build is not in the images lane")
	}
}

type buildFake struct {
	held     map[string]bool
	built    []BuildRequest
	err      error
	listed   []string
	removed  []string
	used     []string
	usedErr  error
	logLines []string
}

func (f *buildFake) deps(logDir string) Deps {
	return Deps{
		BuildImage: func(_ context.Context, r BuildRequest) (string, error) {
			f.built = append(f.built, r)
			return "STEP 1/2\nSTEP 2/2\n", f.err
		},
		ImageHeld:       func(_ context.Context, ref string) bool { return f.held[ref] },
		ListBuiltImages: func(context.Context, string) ([]string, error) { return f.listed, nil },
		RemoveImage:     func(_ context.Context, ref string) error { f.removed = append(f.removed, ref); return nil },
		UsedImages:      func() ([]string, error) { return f.used, f.usedErr },
		BuildLogDir:     logDir,
		Log:             func(format string, a ...any) {},
	}
}

func TestBuildImageStep(t *testing.T) {
	app := buildApp(t)
	ref := app.Templates[0].ImageBuild.Ref
	step := Step{Kind: KindBuildImage, Target: ref, Template: "web"}
	old := "lever.local/build-web:aaaaaaaaaaaaaaaa"
	inUse := "lever.local/build-web:bbbbbbbbbbbbbbbb"

	t.Run("built when missing, then the unused older ones are removed", func(t *testing.T) {
		f := &buildFake{held: map[string]bool{}, listed: []string{ref, old, inUse, "lever.local/build-web2:cccccccccccccccc"}, used: []string{inUse}}
		logDir := t.TempDir()
		if err := runBuildImage(context.Background(), step, f.deps(logDir), app); err != nil {
			t.Fatal(err)
		}
		if len(f.built) != 1 || f.built[0].Ref != ref || f.built[0].Base != app.ManagerImage() || f.built[0].Containerfile != "Containerfile" || f.built[0].Args["A"] != "1" {
			t.Fatalf("built %+v", f.built)
		}
		if !slices.Equal(f.removed, []string{old}) {
			t.Fatalf("removed %q: only the older image no record uses goes", f.removed)
		}
		b, err := os.ReadFile(BuildLogPath(logDir, "web"))
		if err != nil || !strings.Contains(string(b), "STEP 2/2") || !strings.Contains(string(b), "build ok: "+ref) {
			t.Fatalf("log %q %v", b, err)
		}
		if fi, _ := os.Stat(BuildLogPath(logDir, "web")); fi.Mode().Perm() != 0o600 {
			t.Fatalf("log mode %v", fi.Mode())
		}
	})
	t.Run("not built when the jail holds it", func(t *testing.T) {
		f := &buildFake{held: map[string]bool{ref: true}, listed: []string{old}}
		if err := runBuildImage(context.Background(), step, f.deps(t.TempDir()), app); err != nil {
			t.Fatal(err)
		}
		if len(f.built) != 0 || len(f.removed) != 0 {
			t.Fatalf("built %v removed %v", f.built, f.removed)
		}
	})
	t.Run("a failed build fails the step, keeps its log and removes nothing", func(t *testing.T) {
		f := &buildFake{held: map[string]bool{}, err: errors.New("podman build: exit 1\nmore"), listed: []string{old}}
		logDir := t.TempDir()
		err := runBuildImage(context.Background(), step, f.deps(logDir), app)
		if err == nil || !strings.Contains(err.Error(), "template web") || !strings.Contains(err.Error(), BuildLogPath(logDir, "web")) || strings.Contains(err.Error(), "more") {
			t.Fatalf("%v", err)
		}
		if len(f.removed) != 0 {
			t.Fatalf("removed %v after a failure", f.removed)
		}
		if b, _ := os.ReadFile(BuildLogPath(logDir, "web")); !strings.Contains(string(b), "build failed") {
			t.Fatalf("log %q", b)
		}
	})
	t.Run("nothing is removed when the records cannot be read", func(t *testing.T) {
		f := &buildFake{held: map[string]bool{}, listed: []string{old}, usedErr: errors.New("unreadable")}
		if err := runBuildImage(context.Background(), step, f.deps(t.TempDir()), app); err != nil {
			t.Fatal(err)
		}
		if len(f.removed) != 0 {
			t.Fatalf("removed %v", f.removed)
		}
	})
	t.Run("a step for a recipe the config no longer holds is refused", func(t *testing.T) {
		f := &buildFake{held: map[string]bool{}}
		bad := Step{Kind: KindBuildImage, Target: "lever.local/build-web:ffffffffffffffff", Template: "web"}
		if err := runBuildImage(context.Background(), bad, f.deps(t.TempDir()), app); err == nil || len(f.built) != 0 {
			t.Fatalf("%v %v", err, f.built)
		}
	})
	t.Run("a run that cannot build says so", func(t *testing.T) {
		if err := runBuildImage(context.Background(), step, Deps{}, app); err == nil {
			t.Fatal("no error")
		}
	})
}
