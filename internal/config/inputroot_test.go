package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// inputRootEnv is an instance directory with a tree and a second directory
// outside it.
func inputRootEnv(t *testing.T) (inst, outside string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	inst, outside = filepath.Join(base, "inst"), filepath.Join(base, "inputs")
	for _, d := range []string{filepath.Join(inst, "tree", "sub"), filepath.Join(inst, ".lever-state", "x"), filepath.Join(outside, "deep"), filepath.Join(base, "home", "in")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", filepath.Join(base, "home"))
	return inst, outside
}

func loadInputRoot(t *testing.T, inst, root, more string) (*App, error) {
	t.Helper()
	p := filepath.Join(inst, "lever.yaml")
	mustWriteFile(t, p, templateBase+sessionTmpl+"    input_root: "+root+"\n"+more)
	return LoadNoHostChecks(p)
}

func TestInputRootLoads(t *testing.T) {
	inst, outside := inputRootEnv(t)
	if err := os.Mkdir(filepath.Join(inst, "in"), 0o755); err != nil {
		t.Fatal(err)
	}
	other := "  - name: other\n    prefix: o\n    dir_root: others\n    resources: {memory: 1GiB}\n    max_instances: 1\n    max_running: 1\n    input_root: "
	for name, tc := range map[string]struct{ root, more, want string }{
		"absolute":           {root: outside, want: outside},
		"from the instance":  {root: "in", want: filepath.Join(inst, "in")},
		"below the home":     {root: "~/in", want: filepath.Join(filepath.Dir(inst), "home", "in")},
		"not there yet":      {root: outside + "/later", want: outside + "/later"},
		"shared by two":      {root: outside, more: other + outside + "\n", want: outside},
		"beside another one": {root: outside, more: other + "in\n", want: outside},
	} {
		app, err := loadInputRoot(t, inst, tc.root, tc.more)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if tm, _ := app.TemplateByName("session"); tm.InputRoot != tc.want {
			t.Errorf("%s: %q", name, tm.InputRoot)
		}
	}
}

// An input root is read by the host and copied into a workspace: it may not
// hold, or lie in, what an agent must not read or can write.
func TestInputRootRefusals(t *testing.T) {
	inst, outside := inputRootEnv(t)
	base := filepath.Dir(inst)
	mustWriteFile(t, filepath.Join(outside, "file"), "x")
	for link, to := range map[string]string{"to-tree": filepath.Join(inst, "tree", "sub"), "to-root": "/"} {
		if err := os.Symlink(to, filepath.Join(outside, link)); err != nil {
			t.Fatal(err)
		}
	}
	other := "  - name: other\n    prefix: o\n    dir_root: others\n    resources: {memory: 1GiB}\n    max_instances: 1\n    max_running: 1\n    input_root: "
	for name, tc := range map[string]struct{ root, more, want string }{
		"the tree":               {root: "tree", want: "tree"},
		"in the tree":            {root: "tree/sub", want: "tree"},
		"a link into the tree":   {root: outside + "/to-tree", want: "tree"},
		"the instance directory": {root: ".", want: "lever.yaml"},
		"above the instance":     {root: base, want: "lever.yaml"},
		"the state directory":    {root: ".lever-state", want: "state directory"},
		"in the state directory": {root: ".lever-state/x", want: "state directory"},
		"the home":               {root: "~/", want: "home"},
		"the filesystem":         {root: "/", want: "input_root"},
		"a link to /":            {root: outside + "/to-root", want: "input_root"},
		"a file":                 {root: outside + "/file", want: "not a directory"},
		"dot-dot":                {root: outside + "/../inputs", want: `".."`},
		"nested in another":      {root: outside, more: other + outside + "/deep\n", want: "overlap"},
	} {
		if _, err := loadInputRoot(t, inst, tc.root, tc.more); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	// A secret the config names lies under it.
	key := filepath.Join(outside, "deep", "key")
	mustWriteFile(t, key, "sk-x\n")
	p := filepath.Join(inst, "lever.yaml")
	mustWriteFile(t, p, strings.Replace(templateBase, "llm_auth: subscription", "llm_auth: api-key\n  api_key_file: "+key, 1)+sessionTmpl+"    input_root: "+outside+"\n")
	if _, err := LoadNoHostChecks(p); err == nil || !strings.Contains(err.Error(), "broker.api_key_file") {
		t.Errorf("a secret below it: %v", err)
	}
}
