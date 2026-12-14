package test

import (
	"bufio"
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// legacyName is Lever 1.x's engine. Lever 2.0 holds none of it, and its
// agent user is lever: the name may appear only where the upgrade from 1.x
// lives.
var legacyName = regexp.MustCompile(`(?i)scion`)

// legacyNameFiles are the files and directories (a trailing "/") the name
// may appear in.
var legacyNameFiles = []string{
	// The upgrade tool and everything that still reads 1.x.
	"cmd/lever-upgrade-1x/",
	"internal/upgrade1x/",
	// The 1.x detection: the refusal of a 1.x config block, and its test.
	"internal/config/removedkeys.go",
	"internal/config/removedkeys_test.go",
	// The stack e2e's upgrade section brings a 1.x install up, upgrades it
	// and checks that nothing of it is left.
	"tools/test/lima-stack-e2e.sh",
	// The changelog, the upgrade guide and this test.
	"CHANGELOG.md",
	"docs-site/_guides/upgrade-from-1x.md",
	"tools/test/legacy_names_test.go",
	// The licence attribution of code derived from it.
	"NOTICE",
}

// legacyNameMaintainer are the maintainer's to change: the release
// workflow and the signed disclosure statement.
var legacyNameMaintainer = []string{
	".github/workflows/",
	"RIGOR.md",
}

func TestNoLegacyNameOutsideTheUpgrade(t *testing.T) {
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Skip("not a git checkout")
	}
	dir := strings.TrimSpace(string(root))
	out, err := exec.Command("git", "-C", dir, "ls-files", "-z").Output()
	if err != nil {
		t.Skipf("git ls-files: %v", err)
	}
	listed := func(p string, list []string) bool {
		for _, e := range list {
			if p == e || strings.HasSuffix(e, "/") && strings.HasPrefix(p, e) {
				return true
			}
		}
		return false
	}
	for _, p := range strings.Split(strings.TrimRight(string(out), "\x00"), "\x00") {
		if p == "" || listed(p, legacyNameFiles) || listed(p, legacyNameMaintainer) {
			continue
		}
		if legacyName.MatchString(p) {
			t.Errorf("%s: the path names Lever 1.x's engine", p)
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, p))
		if err != nil {
			if os.IsNotExist(err) {
				continue // deleted in the work tree
			}
			t.Fatal(err)
		}
		if bytes.IndexByte(b, 0) >= 0 {
			continue // binary
		}
		sc := bufio.NewScanner(bytes.NewReader(b))
		sc.Buffer(make([]byte, 1<<20), 1<<24)
		for n := 1; sc.Scan(); n++ {
			if line := sc.Text(); legacyName.MatchString(line) {
				t.Errorf("%s:%d: %s", p, n, strings.TrimSpace(line))
			}
		}
	}
}
