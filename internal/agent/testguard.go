package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/wire"
)

// guardTestExec stops a test binary from running a real program of the
// image: the harness runs Claude Code by its absolute path
// (wire.AgentClaudePath), and on a host that has Claude Code installed there
// a test that forgot its stand-in would run the real claude. In a test binary
// (testing.Testing) the harness and init exec only a program under the
// temporary directory (t.TempDir is made there), never one of the image's
// fixed paths; anything else panics, which fails the test loudly before
// anything runs. Outside a test it does nothing.
func guardTestExec(path string) {
	if !testing.Testing() {
		return
	}
	if why := testExecRefusal(path); why != "" {
		panic("lever-agent: a test tried to exec " + path + ": " + why +
			"; point the test at a stand-in under t.TempDir() (claudePath, InitConfig.ClaudeVersion, Tmux, Self)")
	}
}

// testExecRefusal says why a test may not exec path, or "" when it may.
func testExecRefusal(path string) string {
	switch path {
	case wire.AgentClaudePath, wire.AgentTmuxPath:
		return "it is the image's own program"
	}
	if !filepath.IsAbs(path) {
		return "it is not an absolute path under the temporary directory"
	}
	clean := filepath.Clean(path)
	tmp := filepath.Clean(os.TempDir())
	if !under(clean, tmp) {
		return "it is not under the temporary directory " + tmp
	}
	// A link in the temporary directory to a real program is refused too.
	if real, err := filepath.EvalSymlinks(clean); err == nil {
		realTmp, terr := filepath.EvalSymlinks(tmp)
		if terr != nil {
			realTmp = tmp
		}
		if real == wire.AgentClaudePath || !under(real, realTmp) {
			return "it resolves to " + real + ", outside the temporary directory"
		}
	}
	return ""
}

func under(p, dir string) bool {
	return strings.HasPrefix(p, strings.TrimSuffix(dir, string(filepath.Separator))+string(filepath.Separator))
}
