package broker

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A record whose filesystem id changed is refused with the cause
// named, until the operator rebinds it; then it resumes.
func TestAFilesystemChangeIsRefusedUntilRebound(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{})
	name, ino := suspendedSpawn(t, e)
	want, _ := e.b.workers.record(name)
	setDirID(t, e, name, fmt.Sprintf("fs:%016x:%d", 0xdead, ino))
	code, reason, body := resume(t, e, name)
	if code != http.StatusConflict || reason != ReasonWorkspaceUnsafe || !strings.Contains(body, "filesystem's id changed") || !strings.Contains(body, "lever agent rebind "+name) || len(e.rt.resumed) != 0 {
		t.Fatalf("resume: %d %q %s", code, reason, body)
	}
	rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentRebind, `{"name":"`+name+`"}`)
	var got RebindResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.New != want.DirID || got.Old != fmt.Sprintf("fs:%016x:%d", 0xdead, ino) || got.Unchanged {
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

// Another inode is another directory: a swap, never a filesystem change, and
// rebind refuses it. So is a link in the workspace's place.
func TestRebindRefusesAnotherDirectory(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{})
	name, ino := suspendedSpawn(t, e)
	other := fmt.Sprintf("fs:%016x:%d", 0xdead, ino+1000)
	setDirID(t, e, name, other)
	if code, reason, body := resume(t, e, name); code != http.StatusForbidden || reason != ReasonWorkspaceUnsafe || strings.Contains(body, "filesystem's id") {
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
	setDirID(t, e, name, fmt.Sprintf("fs:%016x:%d", 0xdead, ino))
	rec = callOperator(t, e.b, http.MethodPost, PathOperatorAgentRebind, `{"name":"`+name+`"}`)
	if rec.Code == http.StatusOK {
		t.Fatalf("rebind through a link: %d %s", rec.Code, rec.Body)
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
