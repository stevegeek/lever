package broker

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stevegeek/lever/internal/agentrt"
)

// suspendedSpawn spawns an agent and leaves it suspended, ready to resume;
// it returns its name and its workspace's inode.
func suspendedSpawn(t *testing.T, e *spawnEnv) (name string, ino uint64) {
	t.Helper()
	name = e.spawn(t, `{"template":"session"}`).Name
	e.rt.staticPhases = true
	e.rt.agents[testInstanceProject] = []agentrt.Agent{{Slug: name, Phase: "suspended"}}
	fi, err := os.Lstat(filepath.Join(e.tree, "sessions", name))
	if err != nil {
		t.Fatal(err)
	}
	return name, fi.Sys().(*syscall.Stat_t).Ino
}

func setDirID(t *testing.T, e *spawnEnv, name, id string) {
	t.Helper()
	if _, err := e.b.workers.update(name, func(r *AgentRecord) { r.DirID = id }); err != nil {
		t.Fatal(err)
	}
}

// passedChecks: the runtime was asked to resume name, so the workspace
// checks let it through (the fake runtime then never shows it live).
func passedChecks(e *spawnEnv, name string) bool {
	for _, r := range e.rt.resumed {
		if r == name {
			return true
		}
	}
	return false
}

func resume(t *testing.T, e *spawnEnv, name string) (int, string, string) {
	t.Helper()
	rec := callOperator(t, e.b, http.MethodPost, PathOperatorWorkerResume, `{"worker":"`+name+`"}`)
	return rec.Code, rec.Header().Get(ReasonHeader), rec.Body.String()
}

// A spawn records the workspace by filesystem id and inode, not by
// st_dev, which btrfs draws again at every mount.
func TestSpawnRecordsARebootProofIdentity(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{})
	name, ino := suspendedSpawn(t, e)
	rec, _ := e.b.workers.record(name)
	if !strings.HasPrefix(rec.DirID, "fs:") && !strings.HasPrefix(rec.DirID, "dev:") || !strings.HasSuffix(rec.DirID, fmt.Sprintf(":%d", ino)) {
		t.Fatalf("dir_id %q", rec.DirID)
	}
	if code, _, body := resume(t, e, name); !passedChecks(e, name) {
		t.Fatalf("resume: %d %s", code, body)
	}
}

// Another inode, or the same inode on another filesystem, is another
// directory, and so is an identity with no filesystem: the agent does not
// run in it.
func TestAnotherIdentityIsASwap(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{})
	name, ino := suspendedSpawn(t, e)
	rec, _ := e.b.workers.record(name)
	for _, id := range []string{fmt.Sprintf("fs:%016x:%d", 0xdead, ino), rec.DirID + "0", fmt.Sprintf("1:%d", ino)} {
		setDirID(t, e, name, id)
		if code, reason, body := resume(t, e, name); code != http.StatusForbidden || reason != ReasonWorkspaceUnsafe || passedChecks(e, name) {
			t.Fatalf("%s: resume: %d %q %s", id, code, reason, body)
		}
	}
}
