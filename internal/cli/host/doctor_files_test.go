package host

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/chatfiles"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/state"
)

// filesApp is a remote app with one worker and its state directory
// outside the tree, or, with inside, in it.
func filesApp(t *testing.T, inside bool) (*config.App, state.State) {
	t.Helper()
	root := t.TempDir()
	tree := filepath.Join(root, "workspace")
	st := state.ForConfig(root)
	if inside {
		tree = root
	}
	for _, d := range []string{tree, st.Dir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return &config.App{Name: "boss", Tree: tree, Workers: []config.Worker{{Name: "w1", Dir: "workers/w1"}},
		Remote: config.Remote{Enabled: true, BaseURL: "https://mac.ts.net",
			AllowedUsers: []config.RemoteUser{{Login: "op@x"}, {Login: "c@x", Tier: config.TierContact, Agents: []string{"w1"}}}}}, st
}

func TestCheckFiles(t *testing.T) {
	app, st := filesApp(t, false)
	if r := checkFiles(app, st); !r.ok || !strings.Contains(r.detail, "off") {
		t.Fatalf("off: %+v", r)
	}
	app.Remote.Files.Enabled = true
	if r := checkFiles(app, st); !r.ok || !strings.Contains(r.detail, "uploads on, shares on, scripts in previews on, max 25 MiB") || strings.Contains(r.detail, "no files for") {
		t.Fatalf("on: %+v", r)
	}
	no := false
	app.Remote.Files.Shares, app.Remote.Files.Scripts, app.Remote.AllowedUsers[1].Files = &no, &no, &no
	if r := checkFiles(app, st); !r.ok || !strings.Contains(r.detail, "uploads on, shares off, scripts in previews off") || !strings.Contains(r.detail, "no files for c@x") {
		t.Fatalf("switches: %+v", r)
	}
	for _, at := range []string{chatfiles.Dir + "/in", chatfiles.Dir} {
		p := filepath.Join(app.Tree, "workers/w1", at)
		_ = os.RemoveAll(filepath.Join(app.Tree, "workers/w1", chatfiles.Dir))
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.Symlink(t.TempDir(), p); err != nil {
			t.Fatal(err)
		}
		if r := checkFiles(app, st); r.ok || !strings.Contains(r.detail, "workers/w1/"+at) {
			t.Fatalf("a link at %s: %+v", at, r)
		}
	}
}

func TestCheckFilesStateInsideTree(t *testing.T) {
	app, st := filesApp(t, true)
	app.Remote.Files.Enabled = true
	if r := checkFiles(app, st); r.ok {
		t.Fatalf("%+v", r)
	}
}

func TestRemoteFilesConfig(t *testing.T) {
	app, _ := filesApp(t, false)
	if remoteFiles(app) != nil {
		t.Fatal("off")
	}
	app.Remote.Files.Enabled = true
	if c := remoteFiles(app); c.MaxBytes != 25<<20 || len(c.Extensions) == 0 || c.NoUploads || c.NoScripts || len(c.Excluded) != 0 {
		t.Fatalf("defaults: %+v", c)
	}
	no := false
	app.Remote.Files.Uploads, app.Remote.Files.Scripts, app.Remote.AllowedUsers[1].Files = &no, &no, &no
	if c := remoteFiles(app); !c.NoUploads || !c.NoScripts || !slices.Equal(c.Excluded, []string{"c@x"}) {
		t.Fatalf("%+v", c)
	}
}

// The row names the allowed types that can carry macros (the defaults hold
// xlsm, xls and doc on purpose): a note, not a warning.
func TestCheckFilesNamesMacroCapableTypes(t *testing.T) {
	app, st := filesApp(t, false)
	app.Remote.Files.Enabled = true
	r := checkFiles(app, st)
	if !r.ok || r.fix != "" || !strings.Contains(r.detail, "(xlsm,xls,doc can carry macros") {
		t.Fatalf("defaults: %+v", r)
	}
	app.Remote.Files.Extensions = []string{"pdf", "csv"}
	if r := checkFiles(app, st); !r.ok || strings.Contains(r.detail, "macros") {
		t.Fatalf("no macro type: %+v", r)
	}
	app.Remote.Files.Extensions = []string{"pdf", "docm"}
	if r := checkFiles(app, st); !strings.Contains(r.detail, "(docm can carry macros") {
		t.Fatalf("docm: %+v", r)
	}
}
