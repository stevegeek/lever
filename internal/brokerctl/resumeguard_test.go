package brokerctl

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stevegeek/lever/v2/internal/apply"
	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/state"
)

// The broker reads the manager's lifecycle's refusal as its own, and an
// unknown change is refused.
func TestManagerLifecycleMapsRefusals(t *testing.T) {
	err := error(refusedChange{fmt.Errorf("%w: a read-only path is gone", apply.ErrManagerRefused)})
	if !errors.Is(err, broker.ErrManagerRefused) || !errors.Is(err, apply.ErrManagerRefused) {
		t.Fatalf("%v does not read as the broker's refusal", err)
	}
	app := &config.App{Name: "assistant", Tree: t.TempDir()}
	ensure := managerLifecycle(app, apply.Deps{Log: func(string, ...any) {}, JailMount: "/lever", ManagerLock: apply.HeldManagerLock})
	if _, err := ensure(context.Background(), broker.ManagerChange{Kind: 99}); err == nil {
		t.Fatal("an unknown change was accepted")
	}
}

// The broker takes the lifecycle lock without waiting: a held lock reads as
// busy and names the holder; with the state directory inside the tree there
// is no lock file.
func TestManagerLockIsTheLifecycleLock(t *testing.T) {
	root := t.TempDir()
	app := &config.App{Name: "assistant", Tree: filepath.Join(root, "tree")}
	st := state.State{Dir: filepath.Join(root, "state")}
	if err := os.MkdirAll(st.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lock := managerLock(app, st)
	release, err := lock("the broker's test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lock("a second taker"); !errors.Is(err, broker.ErrManagerBusy) {
		t.Fatalf("held: %v", err)
	}
	release()
	again, err := lock("after release")
	if err != nil {
		t.Fatal(err)
	}
	again()
	inTree := &config.App{Name: "assistant", Tree: root}
	free := managerLock(inTree, st)
	r1, err1 := free("x")
	r2, err2 := free("y")
	if err1 != nil || err2 != nil {
		t.Fatalf("in the tree: %v %v", err1, err2)
	}
	r1()
	r2()
}
