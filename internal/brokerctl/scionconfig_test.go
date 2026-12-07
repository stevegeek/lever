package brokerctl

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/state"
)

const (
	scID    = "0f1e2d3c-4b5a-4968-8776-655443322110"
	scLocal = "11111111-2222-4333-8444-555555555555"
)

// scTree is a tree whose marker names id, and a state recording hub project
// scID. The guest reads run on this machine, against the tree itself.
func scTree(t *testing.T, id string) (*config.App, state.State) {
	t.Helper()
	tree := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tree, ".scion", "templates"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree, ".scion", "project-id"), []byte(id+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st := state.ForConfig(t.TempDir())
	if err := st.SaveHubIdentity(state.HubIdentity{Version: state.HubIdentityVersion, Mode: state.HubModeFresh, ProjectID: scID}); err != nil {
		t.Fatal(err)
	}
	return &config.App{Tree: tree}, st
}

func TestScionConfigSound(t *testing.T) {
	pinned := func(want string) func(context.Context, string, string) (string, error) {
		return func(_ context.Context, _, key string) (string, error) {
			if key != "hub.projectId" {
				return "", errors.New("unexpected key " + key)
			}
			return want, nil
		}
	}
	for _, tc := range []struct {
		name   string
		id     string
		plant  func(t *testing.T, tree string)
		get    func(context.Context, string, string) (string, error)
		unsafe bool
		other  bool // an error that is not ErrScionConfigUnsafe
	}{
		{name: "as lever left it", id: scID},
		{name: "a local ID pinned to the project", id: scLocal, get: pinned(scID)},
		{name: "a rewritten project-id", id: scLocal, get: pinned(""), unsafe: true},
		{name: "a rewritten project-id, config unreadable", id: scLocal, get: func(context.Context, string, string) (string, error) { return "", errors.New("no") }, unsafe: true},
		{name: "planted settings", id: scID, plant: func(t *testing.T, tree string) {
			if err := os.WriteFile(filepath.Join(tree, ".scion", "settings.yaml"), []byte("runtimes: {}\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, unsafe: true},
		{name: "planted template", id: scID, plant: func(t *testing.T, tree string) {
			if err := os.MkdirAll(filepath.Join(tree, ".scion", "templates", "x"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, unsafe: true},
		{name: "project-id a link", id: scID, plant: func(t *testing.T, tree string) {
			p := filepath.Join(tree, ".scion", "project-id")
			if err := os.WriteFile(filepath.Join(tree, "elsewhere"), []byte(scID+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(tree, "elsewhere"), p); err != nil {
				t.Fatal(err)
			}
		}, unsafe: true},
		{name: ".scion a link", id: scID, plant: func(t *testing.T, tree string) {
			if err := os.Rename(filepath.Join(tree, ".scion"), filepath.Join(tree, "real")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("real", filepath.Join(tree, ".scion")); err != nil {
				t.Fatal(err)
			}
		}, unsafe: true},
		{name: "project-id a directory", id: scID, plant: func(t *testing.T, tree string) {
			p := filepath.Join(tree, ".scion", "project-id")
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(p, 0o755); err != nil {
				t.Fatal(err)
			}
		}, unsafe: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, st := scTree(t, tc.id)
			if tc.plant != nil {
				tc.plant(t, app.Tree)
			}
			err := ScionConfigSound(context.Background(), app, st, proc.RealRunner{}, tc.get, app.Tree)
			switch {
			case tc.unsafe && !errors.Is(err, broker.ErrScionConfigUnsafe):
				t.Fatalf("err = %v, want ErrScionConfigUnsafe", err)
			case !tc.unsafe && err != nil:
				t.Fatalf("err = %v, want none", err)
			}
		})
	}
	// No hub project recorded: refused, but not as planted content.
	app, _ := scTree(t, scID)
	err := ScionConfigSound(context.Background(), app, state.ForConfig(t.TempDir()), proc.RealRunner{}, nil, app.Tree)
	if err == nil || errors.Is(err, broker.ErrScionConfigUnsafe) || !strings.Contains(err.Error(), "lever apply") {
		t.Fatalf("no record: %v", err)
	}
}

func TestScionConfigLatch(t *testing.T) {
	st := state.ForConfig(t.TempDir())
	if err := ScionConfigLatched(st); err != nil {
		t.Fatalf("no record: %v", err)
	}
	if err := latchScionConfig(st, false)("w1", []string{"/workspace"}); err != nil {
		t.Fatal(err)
	}
	err := ScionConfigLatched(st)
	if !errors.Is(err, broker.ErrScionConfigLatched) || !strings.Contains(err.Error(), `"w1"`) {
		t.Fatalf("latched: %v", err)
	}
	if err := os.WriteFile(st.ScionConfigBreachFile(), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ScionConfigLatched(st); !errors.Is(err, broker.ErrScionConfigLatched) {
		t.Fatalf("an unreadable record must still latch: %v", err)
	}
	// With the state directory inside the tree the record is not trusted:
	// the broker is told to latch in memory.
	st = state.ForConfig(t.TempDir())
	if err := latchScionConfig(st, true)("w1", nil); err == nil {
		t.Fatal("a latch inside the tree must fail so the broker holds it in memory")
	}
	if _, found, _ := st.LoadScionConfigBreach(); found {
		t.Fatal("nothing should be written inside the tree")
	}
}

func TestLiveAgentContainers(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("podman", proc.Result{Stdout: "lever--w1\trunning\tid1\t100\t7\nlever--lever\trunning\tid2\t100\t8\nother--w1\trunning\tid3\t100\t9\nlever--\trunning\tid4\t100\t10\nlever--w2\texited\tid5\t100\t0\n"})
	got, err := liveAgentContainers(context.Background(), f, "lever")
	if err != nil || len(got) != 2 || got["w1"] != "id1 100 7" || got["lever"] != "id2 100 8" {
		t.Fatalf("got %q, %v", got, err)
	}
}
