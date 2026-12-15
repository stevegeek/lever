package broker

import (
	"encoding/json"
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
// it returns its name and its workspace's inode and device.
func suspendedSpawn(t *testing.T, e *spawnEnv) (name string, ino, dev uint64) {
	t.Helper()
	name = e.spawn(t, `{"template":"session"}`).Name
	e.rt.staticPhases = true
	e.rt.agents[testInstanceProject] = []agentrt.Agent{{Slug: name, Phase: "suspended"}}
	fi, err := os.Lstat(filepath.Join(e.tree, "sessions", name))
	if err != nil {
		t.Fatal(err)
	}
	st := fi.Sys().(*syscall.Stat_t)
	return name, st.Ino, uint64(st.Dev)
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

// T2033: a spawn records the workspace by filesystem id and inode, not by
// st_dev, which btrfs draws again at every mount.
func TestSpawnRecordsARebootProofIdentity(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{})
	name, ino, _ := suspendedSpawn(t, e)
	rec, _ := e.b.workers.record(name)
	if !strings.HasPrefix(rec.DirID, "fs:") && !strings.HasPrefix(rec.DirID, "dev:") || !strings.HasSuffix(rec.DirID, fmt.Sprintf(":%d", ino)) {
		t.Fatalf("dir_id %q", rec.DirID)
	}
	if code, _, body := resume(t, e, name); !passedChecks(e, name) {
		t.Fatalf("resume: %d %s", code, body)
	}
}

// A record from before alpha.3 that still matches is accepted and rewritten
// in the new form.
func TestALegacyIdentityThatMatchesIsRewritten(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{})
	name, ino, dev := suspendedSpawn(t, e)
	want, _ := e.b.workers.record(name)
	setDirID(t, e, name, fmt.Sprintf("%d:%d", dev, ino))
	if code, _, body := resume(t, e, name); !passedChecks(e, name) {
		t.Fatalf("resume: %d %s", code, body)
	}
	if got, _ := e.b.workers.record(name); got.DirID != want.DirID {
		t.Fatalf("dir_id %q, want %q", got.DirID, want.DirID)
	}
}

// A legacy record whose device number changed is refused with the cause
// named, until the operator rebinds it; then it resumes.
func TestADeviceChangeIsRefusedUntilRebound(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{})
	name, ino, dev := suspendedSpawn(t, e)
	want, _ := e.b.workers.record(name)
	setDirID(t, e, name, fmt.Sprintf("%d:%d", dev+1, ino))
	code, reason, body := resume(t, e, name)
	if code != http.StatusConflict || reason != ReasonWorkspaceUnsafe || !strings.Contains(body, "device number changed") || !strings.Contains(body, "lever agent rebind "+name) || len(e.rt.resumed) != 0 {
		t.Fatalf("resume: %d %q %s", code, reason, body)
	}
	rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentRebind, `{"name":"`+name+`"}`)
	var got RebindResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.New != want.DirID || got.Old != fmt.Sprintf("%d:%d", dev+1, ino) || got.Unchanged {
		t.Fatalf("rebind: %d %s", rec.Code, rec.Body)
	}
	if r, _ := e.b.workers.record(name); r.DirID != want.DirID || e.state().Agents[0].DirID != want.DirID {
		t.Fatalf("record %q saved %q", r.DirID, e.state().Agents[0].DirID)
	}
	if code, _, body := resume(t, e, name); !passedChecks(e, name) {
		t.Fatalf("resume after rebind: %d %s", code, body)
	}
	rec = callOperator(t, e.b, http.MethodPost, PathOperatorAgentRebind, `{"name":"`+name+`"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"unchanged":true`) {
		t.Fatalf("second rebind: %d %s", rec.Code, rec.Body)
	}
}

// Another inode is another directory: a swap, never a device change, and
// rebind refuses it. So is a link in the workspace's place.
func TestRebindRefusesAnotherDirectory(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{})
	name, ino, dev := suspendedSpawn(t, e)
	other := fmt.Sprintf("%d:%d", dev+1, ino+1000)
	setDirID(t, e, name, other)
	if code, reason, body := resume(t, e, name); code != http.StatusForbidden || reason != ReasonWorkspaceUnsafe || strings.Contains(body, "device number") {
		t.Fatalf("resume: %d %q %s", code, reason, body)
	}
	rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentRebind, `{"name":"`+name+`"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "another directory") {
		t.Fatalf("rebind: %d %s", rec.Code, rec.Body)
	}
	if r, _ := e.b.workers.record(name); r.DirID != other {
		t.Fatalf("record changed to %q", r.DirID)
	}

	ws := filepath.Join(e.tree, "sessions", name)
	moved := filepath.Join(e.tree, "workers", "moved")
	if err := os.MkdirAll(filepath.Dir(moved), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(ws, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, ws); err != nil {
		t.Fatal(err)
	}
	setDirID(t, e, name, fmt.Sprintf("%d:%d", dev+1, ino))
	rec = callOperator(t, e.b, http.MethodPost, PathOperatorAgentRebind, `{"name":"`+name+`"}`)
	if rec.Code == http.StatusOK {
		t.Fatalf("rebind through a link: %d %s", rec.Code, rec.Body)
	}
}

// A new-form record is never read as a device change: the same inode on
// another filesystem is another directory.
func TestANewFormMismatchIsASwap(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{})
	name, ino, _ := suspendedSpawn(t, e)
	setDirID(t, e, name, fmt.Sprintf("fs:%016x:%d", 0xdead, ino))
	if code, _, body := resume(t, e, name); code != http.StatusForbidden || strings.Contains(body, "device number") {
		t.Fatalf("resume: %d %s", code, body)
	}
}

// Only a live spawned agent is rebound.
func TestRebindRefusals(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{})
	for _, body := range []string{`{}`, `{"name":"s-nobody"}`, `{"name":"worker"}`, `{"name":"x","extra":1}`} {
		if rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentRebind, body); rec.Code == http.StatusOK {
			t.Errorf("%s: %d", body, rec.Code)
		}
	}
}
