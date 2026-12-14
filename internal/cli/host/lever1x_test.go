package host

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/podmanrt"
	"github.com/stevegeek/lever/internal/state"
)

// A 1.x install (its hub files, no records file) is refused with the one
// message, a dry run included; a new install is marked 2.x on the first
// run that may write, and passes from then on even once a hub file exists.
func TestRefuseLever1x(t *testing.T) {
	for _, name := range lever1xFiles {
		st := state.State{Dir: t.TempDir()}
		if err := os.WriteFile(filepath.Join(st.Dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, mark := range []bool{false, true} {
			err := refuseLever1x(st, mark)
			if !errors.Is(err, errLever1x) || !strings.Contains(err.Error(), "lever-upgrade-1x") {
				t.Fatalf("%s (mark %v): %v", name, mark, err)
			}
		}
		if _, err := os.Lstat(st.RuntimeAgents()); err == nil {
			t.Fatalf("%s: a refused run wrote the records file", name)
		}
	}

	st := state.State{Dir: t.TempDir()}
	if err := refuseLever1x(st, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(st.RuntimeAgents()); err == nil {
		t.Fatal("a dry run wrote the records file")
	}
	if err := refuseLever1x(st, true); err != nil {
		t.Fatal(err)
	}
	if gate, err := recordsGate(st); err != nil || gate != podmanrt.MigrationDone {
		t.Fatalf("new install not marked: %q %v", gate, err)
	}
	if err := os.WriteFile(filepath.Join(st.Dir, "controller.pat"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := refuseLever1x(st, true); err != nil {
		t.Fatalf("a marked install refused: %v", err)
	}
}

// A records file with its gate pending: refused while a 1.x file is there
// (an upgrade not started), else opened.
func TestRefuseLever1xPendingGate(t *testing.T) {
	st := state.State{Dir: t.TempDir()}
	store, err := podmanrt.OpenStore(st.RuntimeAgents(), st.RuntimeLock())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(*podmanrt.File) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(st.Dir, "controller.pat"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := refuseLever1x(st, true); !errors.Is(err, errLever1x) {
		t.Fatalf("pending gate with a 1.x file: %v", err)
	}
	if err := os.Remove(filepath.Join(st.Dir, "controller.pat")); err != nil {
		t.Fatal(err)
	}
	if err := refuseLever1x(st, true); err != nil {
		t.Fatalf("pending gate, no 1.x file: %v", err)
	}
	if gate, _ := recordsGate(st); gate != podmanrt.MigrationDone {
		t.Fatalf("gate %q, want done", gate)
	}
}

// An upgrade that has not finished (the gate held) is refused.
func TestRefuseLever1xUnfinishedUpgrade(t *testing.T) {
	st := state.State{Dir: t.TempDir()}
	store, err := podmanrt.OpenStore(st.RuntimeAgents(), st.RuntimeLock())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(f *podmanrt.File) error {
		f.Migration, f.Unmoved = podmanrt.MigrationPartial, []string{"w1"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := refuseLever1x(st, true); !errors.Is(err, errLever1x) {
		t.Fatalf("unfinished upgrade: %v", err)
	}
}

func TestStage1StoreNotice(t *testing.T) {
	st := state.State{Dir: t.TempDir()}
	if msg := stage1StoreNotice(st); msg != "" {
		t.Fatalf("notice with no store: %q", msg)
	}
	room := filepath.Join(st.MsgStore(), "0123")
	if err := os.MkdirAll(room, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(room, "log.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	msg := stage1StoreNotice(st)
	if !strings.Contains(msg, st.MsgStore()) || !strings.Contains(msg, "not shown") || strings.Count(msg, "\n") != 0 {
		t.Fatalf("notice = %q", msg)
	}
}
