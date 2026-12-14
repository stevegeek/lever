package host

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/cli"
	"github.com/stevegeek/lever/internal/cli/clitest"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/state"
	"github.com/stevegeek/lever/internal/testutil"
)

// destroy removes the agent records and their instructions, which describe
// the machine it deletes; the event log stays.
func TestRemoveRuntimeRecords(t *testing.T) {
	st := state.ForConfig(t.TempDir())
	for _, p := range []string{st.RuntimeAgents(), st.RuntimeInstructions("mgr"), st.RuntimeEvents()} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := removeRuntimeRecords(st); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{st.RuntimeAgents(), filepath.Dir(st.RuntimeInstructions("mgr"))} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s left: %v", p, err)
		}
	}
	if _, err := os.Stat(st.RuntimeEvents()); err != nil {
		t.Fatalf("the event log went: %v", err)
	}
	// Nothing there is not an error.
	if err := removeRuntimeRecords(state.ForConfig(t.TempDir())); err != nil {
		t.Fatal(err)
	}
}

// TestDestroyAlsoStopsRemoteProxy: destroy must stop the remote proxy as stop
// does. A surviving proxy keeps its listeners and the tailscale front pointed
// at a machine that is gone, and with its stamp left the next `lever up`
// reuses it, with a cached jail prefix naming the destroyed machine.
func TestDestroyAlsoStopsRemoteProxy(t *testing.T) {
	dir := writeInstance(t, managerYAML)
	t.Chdir(dir)

	st := state.ForConfig(dir)
	if err := os.MkdirAll(st.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// A real child, not the test's pid: destroy kills whatever remote.pid names.
	proxy, proxyDone := testutil.StartServeProcess(t, state.RemoteDaemon, filepath.Join(dir, "lever.yaml"))
	if err := os.WriteFile(st.RemotePID(), []byte(strconv.Itoa(proxy.Process.Pid)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Only the removal matters, whatever the stamp holds.
	if err := os.WriteFile(st.RemoteStamp(), []byte("v0.17.0 deadbeef\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	sb := &stubBackend{}
	root := stubRoot(sb)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"destroy"})
	if err := root.Execute(); err != nil {
		t.Fatalf("destroy: %v", err)
	}
	if !sb.down {
		t.Fatal("destroy must still tear the jail down")
	}

	// Reaped with Wait, not signal 0: signal 0 succeeds on an unreaped zombie.
	select {
	case <-proxyDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the remote proxy outlived `lever destroy`: it keeps serving a destroyed instance, and the next `up` would reuse it")
	}
	if _, err := os.Stat(st.RemotePID()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("remote.pid should be removed by destroy, stat err = %v", err)
	}
	if _, err := os.Stat(st.RemoteStamp()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("remote.stamp should be removed by destroy — a surviving stamp is what makes a later `up` accept a stale proxy as current; stat err = %v", err)
	}
}

func TestDestroyCallsTeardown(t *testing.T) { wantTeardownVia(t, "destroy") }

// TestDownAliasCallsTeardown: `lever down` must keep working as a hidden alias
// of `destroy`.
func TestDownAliasCallsTeardown(t *testing.T) { wantTeardownVia(t, "down") }

func wantTeardownVia(t *testing.T, verb string) {
	t.Helper()
	sb := &stubBackend{}
	if _, err := clitest.Exec(t, stubRoot(sb), verb, "--machine", "lever-x"); err != nil {
		t.Fatalf("%s: %v", verb, err)
	}
	if !sb.down {
		t.Fatalf("`lever %s` must call Backend.Teardown", verb)
	}
}

// TestLockForDestroy: destroy holds the lifecycle lock through the teardown,
// refuses with exit 6 naming the holder while another command holds it, and
// with --force goes on after a warning that names the holder.
func TestLockForDestroy(t *testing.T) {
	root := t.TempDir()
	st := state.State{Dir: filepath.Join(root, "state")}
	app := &config.App{Name: "mgr", Tree: filepath.Join(root, "tree")}

	unlock, err := lockForDestroy(context.Background(), app, st, false, 0, func(string) { t.Error("warned on a free lock") })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockLifecycle(context.Background(), app, st, "lever up", 0, nil); err == nil || !strings.Contains(err.Error(), "`lever destroy` (pid ") {
		t.Fatalf("up during destroy: %v", err)
	}
	unlock()

	held, err := lockLifecycle(context.Background(), app, st, "lever stop", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer held()
	_, err = lockForDestroy(context.Background(), app, st, false, 0, func(string) { t.Error("warned without --force") })
	var ee *cli.ExitError
	if !errors.As(err, &ee) || ee.Code != exitConversationLocked {
		t.Fatalf("held: %v", err)
	}
	pid := "(pid " + strconv.Itoa(os.Getpid())
	if msg := err.Error(); !strings.Contains(msg, "`lever stop` "+pid) || !strings.Contains(msg, "lever destroy --force") || !strings.Contains(msg, "nothing was destroyed") {
		t.Fatalf("held: %v", err)
	}
	var warned string
	unlock, err = lockForDestroy(context.Background(), app, st, true, 0, func(s string) { warned = s })
	if err != nil || unlock == nil {
		t.Fatalf("--force: %v", err)
	}
	unlock()
	if !strings.Contains(warned, "`lever stop` "+pid) || !strings.Contains(warned, "--force") {
		t.Fatalf("--force warning = %q", warned)
	}

	// A lock that cannot be taken at all refuses too, and --force goes on.
	blocked := state.State{Dir: filepath.Join(root, "file")}
	if err := os.WriteFile(blocked.Dir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := lockForDestroy(context.Background(), app, blocked, false, 0, func(string) {}); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("unlockable: %v", err)
	}
	warned = ""
	if _, err := lockForDestroy(context.Background(), app, blocked, true, 0, func(s string) { warned = s }); err != nil || !strings.Contains(warned, "without the lifecycle lock") {
		t.Fatalf("unlockable --force: %v, warned %q", err, warned)
	}

	in := &config.App{Name: "mgr", Tree: root}
	free, err := lockForDestroy(context.Background(), in, st, false, 0, func(string) { t.Error("warned with the state in the tree") })
	if err != nil {
		t.Fatalf("state in the tree: %v", err)
	}
	free()
}

// The agent records go only once the teardown succeeded, and with the
// instance's own machine named by --machine too: a failed teardown may leave
// every home in the VM, and records gone over it would make the next up
// start new agents over the old homes.
func TestDestroyRemovesRecordsOnlyAfterTheTeardown(t *testing.T) {
	dir := writeInstance(t, managerYAML)
	t.Chdir(dir)
	ia := loadInstanceApp()
	if ia.app == nil {
		t.Fatal(ia.err)
	}
	st := stateFor(ia.path)
	seed := func() {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(st.RuntimeAgents()), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(st.RuntimeAgents(), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	exists := func() bool {
		_, err := os.Stat(st.RuntimeAgents())
		return err == nil
	}
	seed()
	sb := &stubBackend{teardownErr: errors.New("limactl failed")}
	if _, err := clitest.Exec(t, stubRoot(sb), "destroy", "--no-tree-backup"); err == nil {
		t.Fatal("a failed teardown passed")
	}
	if !exists() {
		t.Fatal("the agent records went before a teardown that failed")
	}
	sb.teardownErr = nil
	if _, err := clitest.Exec(t, stubRoot(sb), "destroy", "--no-tree-backup"); err != nil {
		t.Fatal(err)
	}
	if exists() {
		t.Fatal("the agent records outlived the machine")
	}
	seed()
	if _, err := clitest.Exec(t, stubRoot(&stubBackend{}), "destroy", "--machine", machineName(ia.app.Name)); err != nil {
		t.Fatal(err)
	}
	if exists() {
		t.Fatal("destroy --machine of the instance's own machine left its agent records")
	}
	seed()
	if _, err := clitest.Exec(t, stubRoot(&stubBackend{}), "destroy", "--machine", "lever-someone-else"); err != nil {
		t.Fatal(err)
	}
	if !exists() {
		t.Fatal("destroying another machine removed this instance's agent records")
	}
}
