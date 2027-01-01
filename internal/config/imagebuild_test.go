package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/testutil"
)

// buildInstance writes lever.yaml with one template that builds from
// context "img" (plus extra template keys) and the recipe's files.
func buildInstance(t *testing.T, tmplExtra string, files map[string]string) (cfg, root string) {
	t.Helper()
	root = t.TempDir()
	cfg = filepath.Join(root, "lever.yaml")
	body := templateBase + sessionTmpl + "    image_build:\n      context: img\n" + tmplExtra
	if err := os.WriteFile(cfg, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "img"), 0o755); err != nil {
		t.Fatal(err)
	}
	for n, c := range files {
		p := filepath.Join(root, "img", n)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return cfg, root
}

func TestImageBuildResolvesTheTemplateImage(t *testing.T) {
	cfg, root := buildInstance(t, "      args: {MISE_VERSION: 2026.11.7}\n", map[string]string{"Containerfile": "ARG BASE\nFROM ${BASE}\n"})
	app, err := LoadNoHostChecks(cfg)
	if err != nil {
		t.Fatal(err)
	}
	tm, _ := app.TemplateByName("session")
	if !strings.HasPrefix(tm.Image, "lever.local/build-session:") || tm.ImageBuild == nil || tm.ImageBuild.Ref != tm.Image {
		t.Fatalf("%+v", tm)
	}
	if tm.ImageBuild.Dir != filepath.Join(root, "img") || tm.ImageBuild.Base != app.ManagerImage() {
		t.Fatalf("%+v", tm.ImageBuild)
	}
	// An instance of the template runs on the built image.
	if got := app.WorkerImage(tm.Worker("s-abc234")); got != tm.Image {
		t.Fatalf("instance image %q, want %q", got, tm.Image)
	}
	// Loaded again: the same files are the same name.
	app2, _ := LoadNoHostChecks(cfg)
	if tm2, _ := app2.TemplateByName("session"); tm2.Image != tm.Image {
		t.Fatal("the name is not stable")
	}
	// A change to a file is another name; so is one to an argument.
	if err := os.WriteFile(filepath.Join(root, "img", "Containerfile"), []byte("ARG BASE\nFROM ${BASE}\nRUN true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	app3, _ := LoadNoHostChecks(cfg)
	if tm3, _ := app3.TemplateByName("session"); tm3.Image == tm.Image {
		t.Fatal("a changed Containerfile kept the name")
	}
	BuildVersionForTest(t, "9.9.9")
	app4, _ := LoadNoHostChecks(cfg)
	if tm4, _ := app4.TemplateByName("session"); tm4.Image == tm.Image {
		t.Fatal("a new Lever version kept the name")
	}
}

// BuildVersionForTest sets BuildVersion until the test ends.
func BuildVersionForTest(t *testing.T, v string) {
	old := BuildVersion
	BuildVersion = v
	t.Cleanup(func() { BuildVersion = old })
}

func TestImageBuildRefusals(t *testing.T) {
	ok := map[string]string{"Containerfile": "FROM ${BASE}\n"}
	for name, tc := range map[string]struct {
		extra string
		files map[string]string
		want  string
	}{
		"no Containerfile":           {"", map[string]string{"other": "x"}, "Containerfile"},
		"named Containerfile":        {"      containerfile: ../x\n", ok, "containerfile"},
		"absolute Containerfile":     {"      containerfile: /etc/passwd\n", ok, "containerfile"},
		"lower-case arg":             {"      args: {mise: x}\n", ok, "image_build.args"},
		"BASE arg":                   {"      args: {BASE: evil}\n", ok, "BASE"},
		"newline in an arg":          {"      args: {A: \"x\\ny\"}\n", ok, "letters, digits"},
		"image too":                  {"    image: foo/bar:1\n", ok, "image_build and image"},
		"image_tar too":              {"    image_tar: x.tar\n", ok, "image_build and image"},
		"Containerfile with a space": {"      containerfile: \"my file\"\n", ok, "containerfile"},
		"a link in the context":      {"", map[string]string{"Containerfile": "x"}, "regular files"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, root := buildInstance(t, tc.extra, tc.files)
			if strings.HasPrefix(name, "a link") {
				if err := os.Symlink("/etc/passwd", filepath.Join(root, "img", "p")); err != nil {
					t.Fatal(err)
				}
			}
			_, err := LoadNoHostChecks(cfg)
			testutil.WantErrContaining(t, err, tc.want)
		})
	}
}

func TestImageBuildContextPlacement(t *testing.T) {
	for name, ctx := range map[string]string{
		"absolute":     "/etc",
		"escapes":      "../img",
		"inside tree":  "tree/img",
		"not existing": "nope",
		"is the root":  ".",
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, "tree", "img"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "tree", "img", "Containerfile"), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			cfg := filepath.Join(root, "lever.yaml")
			if err := os.WriteFile(cfg, []byte(templateBase+sessionTmpl+"    image_build:\n      context: "+ctx+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadNoHostChecks(cfg); err == nil || !strings.Contains(err.Error(), "image_build") {
				t.Fatalf("%v", err)
			}
		})
	}
	// A context above the tree would pack what the agents wrote.
	aroot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(aroot, "ctx", "tree"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(aroot, "ctx", "Containerfile"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	above := filepath.Join(aroot, "lever.yaml")
	abody := strings.Replace(templateBase, "tree: ./tree", "tree: ./ctx/tree", 1) + sessionTmpl + "    image_build:\n      context: ctx\n"
	if err := os.WriteFile(above, []byte(abody), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadNoHostChecks(above); err == nil || !strings.Contains(err.Error(), "holds the mounted tree") {
		t.Fatalf("a context above the tree: %v", err)
	}
	// A link as the context is refused.
	cfg, root := buildInstance(t, "", map[string]string{"Containerfile": "x"})
	out := filepath.Join(t.TempDir(), "out")
	if err := os.Rename(filepath.Join(root, "img"), out); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(out, filepath.Join(root, "img")); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadNoHostChecks(cfg); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("a linked context: %v", err)
	}
}
