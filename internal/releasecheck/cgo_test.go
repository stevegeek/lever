package releasecheck

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The lever binary is built without cgo by make install and by the release:
// with cgo, the chat server child's Landlock sandbox cannot cover every
// thread on a kernel below Landlock ABI 8 (Linux 7.0), so the child would
// run without it (chatserver.SandboxSupport).
func TestLeverBuiltWithoutCgo(t *testing.T) {
	raw, err := os.ReadFile("../../.goreleaser.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Builds []struct {
			ID  string   `yaml:"id"`
			Env []string `yaml:"env"`
		} `yaml:"builds"`
	}
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, b := range cfg.Builds {
		if b.ID != "lever" {
			continue
		}
		found = true
		if !slices.Contains(b.Env, "CGO_ENABLED=0") {
			t.Errorf(".goreleaser.yaml: build lever has env %v, without CGO_ENABLED=0", b.Env)
		}
	}
	if !found {
		t.Fatal(".goreleaser.yaml: no build with id lever")
	}

	mk, err := os.ReadFile("../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	// The recipe of install: the lines after "install:" up to the first
	// line that is not a recipe line (a tab) or a comment in it.
	lines := strings.Split(string(mk), "\n")
	start := slices.Index(lines, "install:")
	if start < 0 {
		t.Fatal("Makefile: no install target")
	}
	build := regexp.MustCompile(`go build .* \./cmd/lever$`)
	n := 0
	for _, l := range lines[start+1:] {
		if !strings.HasPrefix(l, "\t") {
			break
		}
		if build.MatchString(l) {
			n++
			if !strings.HasPrefix(strings.TrimSpace(l), "CGO_ENABLED=0 ") {
				t.Errorf("Makefile: install builds lever with cgo: %q", l)
			}
		}
	}
	if n != 1 {
		t.Fatalf("Makefile: install builds ./cmd/lever %d times, want 1", n)
	}
}
