package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/testutil"
)

const dirTmpl = "name: review\nprefix: r\ndir_root: reviews\nresources: {memory: 2GiB}\nmax_instances: 4\nmax_running: 2\n"

// dirInstance writes lever.yaml (templateBase, plus templates_dir: td and
// extra) and the files of the directory, and returns the config path.
func dirInstance(t *testing.T, extra string, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	cfg := filepath.Join(root, "lever.yaml")
	if err := os.WriteFile(cfg, []byte(templateBase+"templates_dir: td\n"+extra), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "td"), 0o755); err != nil {
		t.Fatal(err)
	}
	for n, body := range files {
		if err := os.WriteFile(filepath.Join(root, "td", n), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return cfg
}

func TestTemplatesDirLoadsTemplates(t *testing.T) {
	cfg := dirInstance(t, sessionTmpl, map[string]string{
		"review.yaml": dirTmpl + "instructions_file: td/review.md\n",
		".review.swp": "not yaml at all: [",
	})
	app, err := LoadNoHostChecks(cfg)
	if err != nil {
		t.Fatal(err)
	}
	tm, ok := app.TemplateByName("review")
	if !ok || tm.EffectivePrefix() != "r" || tm.InstructionsFile != "td/review.md" || len(app.Templates) != 2 {
		t.Fatalf("%+v", app.Templates)
	}
	if _, ok := app.TemplateOf("r-abc234"); !ok {
		t.Fatal("an instance of the directory's template is not recognised")
	}
}

func TestTemplatesDirRefusals(t *testing.T) {
	big := dirTmpl + "# " + strings.Repeat("x", MaxTemplateFileBytes) + "\n"
	for name, tc := range map[string]struct {
		extra string
		files map[string]string
		want  string
	}{
		"a removed key":         {"", map[string]string{"a.yaml": dirTmpl + "llm_auth: subscription\n"}, "td/a.yaml: llm_auth was removed"},
		"unknown key":           {"", map[string]string{"a.yaml": dirTmpl + "max_runing: 3\n"}, "max_runing"},
		"invalid template":      {"", map[string]string{"a.yaml": strings.Replace(dirTmpl, "max_running: 2", "max_running: 0", 1)}, "max_running"},
		"empty file":            {"", map[string]string{"a.yaml": ""}, "empty"},
		"two documents":         {"", map[string]string{"a.yaml": dirTmpl + "---\n" + dirTmpl}, "one template a file"},
		"not a yaml file":       {"", map[string]string{"a.yml": dirTmpl}, "a.yml"},
		"too large":             {"", map[string]string{"a.yaml": big}, "a.yaml"},
		"duplicate with yml":    {sessionTmpl, map[string]string{"a.yaml": strings.Replace(dirTmpl, "name: review", "name: session", 1)}, "declared twice"},
		"duplicate prefix":      {sessionTmpl, map[string]string{"a.yaml": strings.Replace(dirTmpl, "prefix: r", "prefix: s", 1)}, "prefix"},
		"two files, one name":   {"", map[string]string{"a.yaml": dirTmpl, "b.yaml": dirTmpl}, "overlap"},
		"escaping instructions": {"", map[string]string{"a.yaml": dirTmpl + "instructions_file: ../x.md\n"}, "instructions_file"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := LoadNoHostChecks(dirInstance(t, tc.extra, tc.files))
			testutil.WantErrContaining(t, err, tc.want)
		})
	}
}

func TestTemplatesDirPlacement(t *testing.T) {
	for name, td := range map[string]string{
		"absolute":     "/etc",
		"escapes":      "../td",
		"inside tree":  "tree/td",
		"not existing": "nope",
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, "tree", "td"), 0o755); err != nil {
				t.Fatal(err)
			}
			cfg := filepath.Join(root, "lever.yaml")
			if err := os.WriteFile(cfg, []byte(templateBase+"templates_dir: "+td+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadNoHostChecks(cfg); err == nil || !strings.Contains(err.Error(), "templates_dir") {
				t.Fatalf("%v", err)
			}
		})
	}
}

// A link is never followed: not as the directory, not as a file in it.
func TestTemplatesDirRefusesLinks(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "x.yaml")
	if err := os.WriteFile(outside, []byte(dirTmpl), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(root, "lever.yaml")
	if err := os.WriteFile(cfg, []byte(templateBase+"templates_dir: td\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(outside), filepath.Join(root, "td")); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadNoHostChecks(cfg); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("a link as the directory: %v", err)
	}
	if err := os.Remove(filepath.Join(root, "td")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "td"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "td", "a.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadNoHostChecks(cfg); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("a link as a file: %v", err)
	}
}

func TestTemplatesDirTooManyFiles(t *testing.T) {
	files := map[string]string{}
	for i := 0; i <= MaxTemplateFiles; i++ {
		files[strings.Repeat("a", 1)+string(rune('a'+i%26))+strings.Repeat("b", i/26)+".yaml"] = dirTmpl
	}
	_, err := LoadNoHostChecks(dirInstance(t, "", files))
	testutil.WantErrContaining(t, err, "at most")
}
