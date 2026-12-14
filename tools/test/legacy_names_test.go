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

// legacyName is Lever 1.x's engine. Lever 2.0 holds none of it: the name
// may appear only where the upgrade from 1.x lives, and as the agent user's
// name, which 2.0 keeps.
var legacyName = regexp.MustCompile(`(?i)scion`)

// legacyNameFiles are the files and directories (a trailing "/") the name
// may appear in anywhere.
var legacyNameFiles = []string{
	// The upgrade tool and everything that still reads 1.x.
	"cmd/lever-upgrade-1x/",
	"internal/upgrade1x/",
	// The refusal of a 1.x config block and its test.
	"internal/config/removedkeys.go",
	"internal/config/removedkeys_test.go",
	// The stack e2e's upgrade section brings a 1.x install up and checks
	// that nothing of it is left after the import.
	"tools/test/lima-stack-e2e.sh",
	// The agent image: its user and the checks of it.
	"image/lever-agent/Dockerfile",
	"image/contract/in-image.sh",
	"image/contract/check-image.sh",
	"image/contract/contract_test.go",
	// The licence attribution of code derived from it.
	"NOTICE",
	"CHANGELOG.md",
	"docs-site/_guides/upgrade-from-1x.md",
	"tools/test/legacy_names_test.go",
}

// legacyNameSkipped are being rewritten elsewhere.
//
// TODO(stage 5 merge): the docs and the skills are rewritten on their own
// branch, and the workflows and RIGOR.md (a signed statement) are the
// maintainer's to change; drop these entries once they have landed.
var legacyNameSkipped = []string{
	"docs-site/",
	"internal/skills/",
	"examples/assistant-demo/workspace/.claude/skills/",
	"examples/assistant-demo/workspace/workers/todo/.claude/skills/",
	".github/workflows/",
	"RIGOR.md",
}

// legacyUserForms are the agent user's name and home as code names them:
// a line whose only mentions are these passes.
var legacyUserForms = regexp.MustCompile(`/home/scion\b|\bscion:scion\b|-o scion -g scion|(?i:--user[ =])scion\b|\bUSER scion\b`)

// AgentUser and the home constants: the user's name in Go.
var legacyUserConsts = map[string]bool{
	"internal/jail/agentprobe.go": true,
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
		if p == "" || listed(p, legacyNameFiles) || listed(p, legacyNameSkipped) {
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
			line := sc.Text()
			if !legacyName.MatchString(line) {
				continue
			}
			rest := legacyUserForms.ReplaceAllString(line, "")
			if legacyUserConsts[p] && strings.Contains(rest, `= "scion"`) {
				rest = strings.Replace(rest, `= "scion"`, "", 1)
			}
			if legacyName.MatchString(rest) {
				t.Errorf("%s:%d: %s", p, n, strings.TrimSpace(line))
			}
		}
	}
}
