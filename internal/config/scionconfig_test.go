package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/testutil"
)

// No lever mount may name scion's in-tree project configuration directory:
// scion's broker reads templates and settings from it at every agent start.
func TestValidateRefusesScionConfigDir(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*App)
		want  []string
	}{
		{"worker dir", func(a *App) { a.Workers[0].Dir = ".scion" }, []string{`worker "alpha"`, ".scion"}},
		{"worker dir inside", func(a *App) { a.Workers[0].Dir = ".scion/templates/lever" }, []string{`worker "alpha"`}},
		{"worker dir, case", func(a *App) { a.Workers[0].Dir = ".SCION/templates" }, []string{`worker "alpha"`}},
		{"worker dir, long s", func(a *App) { a.Workers[0].Dir = ".ſcion" }, []string{`worker "alpha"`}},
		{"worker dir, nested", func(a *App) { a.Workers[0].Dir = "workers/.scion" }, []string{`worker "alpha"`}},
		{"worker dir, unclean", func(a *App) { a.Workers[0].Dir = "./.scion/" }, []string{`worker "alpha"`}},
		{"template dir_root", func(a *App) {
			a.Templates = []Template{{Name: "session", DirRoot: ".scion/templates", Resources: Resources{Memory: "1GiB"}, MaxInstances: 1, MaxRunning: 1}}
		}, []string{`template "session"`, "dir_root"}},
		{"read_only entry", func(a *App) { a.Manager.ReadOnly = []string{".scion"} }, []string{"manager.read_only", `".scion"`}},
		{"read_only inside", func(a *App) { a.Manager.ReadOnly = []string{".Scion/templates"} }, []string{"manager.read_only"}},
		{"shared folder", func(a *App) {
			a.SharedFolders = []SharedFolder{{Path: ".scion", Name: "scion", Readers: []string{"*"}}}
		}, []string{"shared_folders", ".scion"}},
		{"shared folder inside", func(a *App) {
			a.SharedFolders = []SharedFolder{{Path: ".scion/templates", Writers: []string{"alpha"}}}
		}, []string{"shared_folders"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := testApp(t, "workers/w", "workers/v")
			tc.setup(app)
			testutil.WantErrContaining(t, app.Validate(), tc.want...)
		})
	}
	// Names that only resemble it are fine.
	app := testApp(t, "workers/scion", "workers/.scion-old")
	app.Manager.ReadOnly = []string{"tools/.scionrc"}
	if err := app.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestCheckScionProjectTier(t *testing.T) {
	newApp := func(t *testing.T) (*App, string) {
		app := testApp(t, "workers/w", "workers/v")
		return app, filepath.Join(app.Tree, ".scion")
	}
	mkdir := func(t *testing.T, p string) {
		t.Helper()
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(t *testing.T, p string) {
		t.Helper()
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("absent", func(t *testing.T) {
		app, _ := newApp(t)
		if present, err := app.CheckScionProjectTier(); present || err != nil {
			t.Fatalf("present=%v err=%v", present, err)
		}
	})
	t.Run("as scion init leaves it", func(t *testing.T) {
		app, dir := newApp(t)
		mkdir(t, filepath.Join(dir, "templates"))
		mkdir(t, filepath.Join(dir, "agents", "x"))
		mkdir(t, filepath.Join(dir, "harness-configs"))
		write(t, filepath.Join(dir, "project-id"))
		if present, err := app.CheckScionProjectTier(); !present || err != nil {
			t.Fatalf("present=%v err=%v", present, err)
		}
		if err := app.PrepareManagerReadOnlyHost(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("retired marker file", func(t *testing.T) {
		app, dir := newApp(t)
		write(t, dir)
		if present, err := app.CheckScionProjectTier(); !present || err != nil {
			t.Fatalf("present=%v err=%v", present, err)
		}
	})
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, dir string)
		want  []string
	}{
		{"planted template", func(t *testing.T, dir string) { mkdir(t, filepath.Join(dir, "templates", "lever")) },
			[]string{"templates", `"lever"`, "lever does not delete it"}},
		{"many templates", func(t *testing.T, dir string) {
			for _, n := range []string{"a", "b", "c", "d", "e"} {
				mkdir(t, filepath.Join(dir, "templates", n))
			}
		}, []string{"and more"}},
		{"template name with a newline", func(t *testing.T, dir string) { mkdir(t, filepath.Join(dir, "templates", "x\ny")) },
			[]string{`"x\ny"`}},
		{"harness config", func(t *testing.T, dir string) { mkdir(t, filepath.Join(dir, "harness-configs", "claude")) },
			[]string{"harness-configs"}},
		{"settings.yaml", func(t *testing.T, dir string) { write(t, filepath.Join(dir, "settings.yaml")) }, []string{"settings.yaml", "exists"}},
		{"settings.yml", func(t *testing.T, dir string) { write(t, filepath.Join(dir, "settings.yml")) }, []string{"settings.yml"}},
		{"settings.json", func(t *testing.T, dir string) { write(t, filepath.Join(dir, "settings.json")) }, []string{"settings.json"}},
		{"settings as a directory", func(t *testing.T, dir string) { mkdir(t, filepath.Join(dir, "settings.yaml")) }, []string{"settings.yaml"}},
		{"templates a file", func(t *testing.T, dir string) { write(t, filepath.Join(dir, "templates")) }, []string{"templates", "exists"}},
		{"templates a link to an empty dir", func(t *testing.T, dir string) {
			empty := filepath.Join(t.TempDir(), "empty")
			mkdir(t, empty)
			if err := os.Symlink(empty, filepath.Join(dir, "templates")); err != nil {
				t.Fatal(err)
			}
		}, []string{"templates", "exists"}},
		{"settings a dangling link", func(t *testing.T, dir string) {
			if err := os.Symlink("/nonexistent/settings.yaml", filepath.Join(dir, "settings.yaml")); err != nil {
				t.Fatal(err)
			}
		}, []string{"settings.yaml"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, dir := newApp(t)
			mkdir(t, dir)
			tc.setup(t, dir)
			present, err := app.CheckScionProjectTier()
			if !present {
				t.Fatal("present = false")
			}
			testutil.WantErrContaining(t, err, tc.want...)
			// Every manager create and resume passes this gate.
			testutil.WantErrContaining(t, app.PrepareManagerReadOnlyHost(), tc.want...)
		})
	}
	t.Run(".scion a link", func(t *testing.T) {
		app, dir := newApp(t)
		elsewhere := filepath.Join(t.TempDir(), "cfg")
		mkdir(t, filepath.Join(elsewhere, "templates"))
		if err := os.Symlink(elsewhere, dir); err != nil {
			t.Fatal(err)
		}
		_, err := app.CheckScionProjectTier()
		testutil.WantErrContaining(t, err, "symbolic link")
	})
	t.Run("not followed through a link", func(t *testing.T) {
		// A link at .scion is refused before anything below it is read, so
		// a planted target's contents never reach the message.
		app, dir := newApp(t)
		elsewhere := filepath.Join(t.TempDir(), "cfg")
		mkdir(t, filepath.Join(elsewhere, "templates", "secret-name"))
		if err := os.Symlink(elsewhere, dir); err != nil {
			t.Fatal(err)
		}
		_, err := app.CheckScionProjectTier()
		if err == nil || strings.Contains(err.Error(), "secret-name") {
			t.Fatalf("err = %v", err)
		}
	})
}
