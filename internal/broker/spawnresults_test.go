package broker

import (
	"archive/tar"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/broker/rules"
)

func twoGrants(t *TemplateSpec) {
	t.Obtain = []rules.Grant{{Tool: "db", Op: "read"}, {Tool: "web", Op: "search"}}
}

// --obtain narrows the agent's grants to a subset of its template's, fixed
// in its record; an entry the template does not grant is refused and
// leaves nothing behind.
func TestSpawnObtainSubset(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{}, twoGrants)
	got := e.spawn(t, `{"template":"session","obtain":["web.search"]}`)
	if _, ok := e.b.rules.MayObtainRule(got.Name, got.Name, "web", "search"); !ok {
		t.Fatal("the chosen grant is missing")
	}
	if _, ok := e.b.rules.MayObtainRule(got.Name, got.Name, "db", "read"); ok {
		t.Fatal("a grant not chosen was given")
	}
	if r, _ := e.b.workers.record(got.Name); len(r.Obtain) != 1 || r.Obtain[0] != (GrantRef{Tool: "web", Op: "search"}) {
		t.Fatalf("record %+v", r.Obtain)
	}
	all := e.spawn(t, `{"template":"session"}`)
	if _, ok := e.b.rules.MayObtainRule(all.Name, all.Name, "db", "read"); !ok {
		t.Fatal("without --obtain the template's whole obtain is granted")
	}
	before := len(e.state().Agents)
	for _, body := range []string{`{"template":"session","obtain":["db.write"]}`, `{"template":"session","obtain":["db"]}`, `{"template":"session","obtain":[]}`} {
		rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentSpawn, body)
		if rec.Code != http.StatusBadRequest || rec.Header().Get(ReasonHeader) != ReasonBadObtain {
			t.Fatalf("%s: %d %q", body, rec.Code, rec.Header().Get(ReasonHeader))
		}
	}
	if len(e.state().Agents) != before {
		t.Fatal("a refused spawn left a record")
	}
}

// The subset holds across a broker restart, and a restore keeps it.
func TestObtainSubsetSurvivesRestartAndRestore(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{}, twoGrants)
	name := e.spawn(t, `{"template":"session","obtain":["web.search"]}`).Name
	again := newSpawnEnv(t, e.state(), twoGrants)
	if _, ok := again.b.rules.MayObtainRule(name, name, "db", "read"); ok {
		t.Fatal("a restart widened the agent to the template's whole obtain")
	}
	if _, ok := again.b.rules.MayObtainRule(name, name, "web", "search"); !ok {
		t.Fatal("a restart dropped the chosen grant")
	}
	if rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentDestroy, `{"name":"`+name+`","stop":true}`); rec.Code != http.StatusOK {
		t.Fatalf("destroy: %d %s", rec.Code, rec.Body)
	}
	res := e.restore(t, `{"archive":"`+name+`"}`)
	if _, ok := e.b.rules.MayObtainRule(res.Name, res.Name, "db", "read"); ok {
		t.Fatal("a restore widened the agent")
	}
	if r, _ := e.b.workers.record(res.Name); len(r.Obtain) != 1 {
		t.Fatalf("restored record %+v", r.Obtain)
	}
}

// A long brief is the agent's task as it is: a podman agent's task travels
// in its start file, up to agentrt.MaxTaskBytes.
func TestSpawnLongBriefIsTheTask(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{}, func(t *TemplateSpec) { t.MaxRunning = 3 })
	long := strings.Repeat("research this carefully. ", 1000) // ~25 KiB
	e.spawn(t, `{"template":"session","task":"`+long+`"}`)
	if task := e.rt.started[0].Task; task != long {
		t.Fatalf("task is %d bytes, want the %d-byte brief", len(task), len(long))
	}
	over := strings.Repeat("x", agentrt.MaxTaskBytes+1)
	if rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentSpawn, `{"template":"session","task":"`+over+`"}`); rec.Code == http.StatusOK {
		t.Fatal("a brief past MaxTaskBytes was spawned")
	}
}

func fetch(t *testing.T, e *spawnEnv, body string) (int, string, map[string]string) {
	t.Helper()
	rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentFetch, body)
	got := map[string]string{}
	if rec.Code != http.StatusOK {
		return rec.Code, rec.Header().Get(ReasonHeader), nil
	}
	tr := tar.NewReader(rec.Body)
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		b, _ := io.ReadAll(tr)
		if h.Typeflag == tar.TypeDir {
			got[h.Name] = "<dir>"
		} else {
			got[h.Name] = string(b)
		}
	}
	return rec.Code, "", got
}

// fetch sends the agent's results/ as a tar: directories and regular files,
// never a link (not even one inside the workspace), and only the caller's
// own agents; list --json says whether results/report.json is there.
func TestFetchResultsOfALiveAgent(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{})
	name := e.spawn(t, `{"template":"session","by":"ssh:scheduler"}`).Name
	ws := filepath.Join(e.tree, "sessions", name)
	if code, reason, _ := fetch(t, e, `{"name":"`+name+`","by":"ssh:scheduler"}`); code != http.StatusNotFound || reason != ReasonNoResults {
		t.Fatalf("no results: %d %q", code, reason)
	}
	if a := listed(t, e, name); a.Report {
		t.Fatal("report before there is one")
	}
	must(t, os.MkdirAll(filepath.Join(ws, "results/sub"), 0o755))
	must(t, os.WriteFile(filepath.Join(ws, "results/report.json"), []byte(`{"ok":true}`), 0o644))
	must(t, os.WriteFile(filepath.Join(ws, "results/sub/notes.md"), []byte("notes"), 0o644))
	must(t, os.WriteFile(filepath.Join(ws, "secret.txt"), []byte("not a result"), 0o644))
	must(t, os.Symlink("../secret.txt", filepath.Join(ws, "results/link.txt")))
	must(t, os.Symlink("/etc/passwd", filepath.Join(ws, "results/passwd")))
	code, _, got := fetch(t, e, `{"name":"`+name+`","by":"ssh:scheduler"}`)
	if code != http.StatusOK || got["results/report.json"] != `{"ok":true}` || got["results/sub/notes.md"] != "notes" || got["results/sub/"] != "<dir>" {
		t.Fatalf("%d %v", code, got)
	}
	for n := range got {
		if strings.Contains(n, "link") || strings.Contains(n, "passwd") || strings.Contains(n, "secret") {
			t.Fatalf("a link was followed or sent: %s", n)
		}
	}
	if a := listed(t, e, name); !a.Report {
		t.Fatal("list does not show the report")
	}
	if code, reason, _ := fetch(t, e, `{"name":"`+name+`","by":"ssh:other"}`); code != http.StatusNotFound || reason != ReasonNotSpawned {
		t.Fatalf("another caller: %d %q", code, reason)
	}
	if code, _, _ := fetch(t, e, `{"name":"`+name+`"}`); code != http.StatusOK {
		t.Fatalf("the operator: %d", code)
	}
	// A results/ that is itself a link is no results.
	must(t, os.RemoveAll(filepath.Join(ws, "results")))
	must(t, os.MkdirAll(filepath.Join(ws, "elsewhere"), 0o755))
	must(t, os.Symlink("elsewhere", filepath.Join(ws, "results")))
	if code, reason, _ := fetch(t, e, `{"name":"`+name+`"}`); code != http.StatusNotFound || reason != ReasonNoResults {
		t.Fatalf("results as a link: %d %q", code, reason)
	}
}

func TestFetchLimits(t *testing.T) {
	old := fetchMaxBytes
	fetchMaxBytes = 10
	t.Cleanup(func() { fetchMaxBytes = old })
	e := newSpawnEnv(t, AgentsState{})
	name := e.spawn(t, `{"template":"session"}`).Name
	ws := filepath.Join(e.tree, "sessions", name)
	must(t, os.MkdirAll(filepath.Join(ws, "results"), 0o755))
	must(t, os.WriteFile(filepath.Join(ws, "results/big"), []byte(strings.Repeat("x", 11)), 0o644))
	if code, reason, _ := fetch(t, e, `{"name":"`+name+`"}`); code != http.StatusRequestEntityTooLarge || reason != ReasonResultsTooLarge {
		t.Fatalf("%d %q", code, reason)
	}
}

// A destroyed agent's results come from its workspace archive.
func TestFetchResultsOfADestroyedAgent(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{})
	name := e.spawn(t, `{"template":"session","by":"ssh:scheduler"}`).Name
	ws := filepath.Join(e.tree, "sessions", name)
	must(t, os.MkdirAll(filepath.Join(ws, "results"), 0o755))
	must(t, os.WriteFile(filepath.Join(ws, "results/report.json"), []byte(`{"done":1}`), 0o644))
	must(t, os.WriteFile(filepath.Join(ws, "other.txt"), []byte("x"), 0o644))
	if rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentDestroy, `{"name":"`+name+`","stop":true}`); rec.Code != http.StatusOK {
		t.Fatalf("destroy: %d %s", rec.Code, rec.Body)
	}
	code, _, got := fetch(t, e, `{"name":"`+name+`","by":"ssh:scheduler"}`)
	if code != http.StatusOK || got["results/report.json"] != `{"done":1}` {
		t.Fatalf("%d %v", code, got)
	}
	if _, ok := got["other.txt"]; ok {
		t.Fatal("a file outside results/ was sent")
	}
	if code, _, _ := fetch(t, e, `{"name":"`+name+`","by":"ssh:other"}`); code != http.StatusNotFound {
		t.Fatalf("another caller: %d", code)
	}
}

func listed(t *testing.T, e *spawnEnv, name string) AgentEntry {
	t.Helper()
	for _, a := range e.b.agentList(context.Background(), false, "", true).Agents {
		if a.Name == name {
			return a
		}
	}
	t.Fatalf("%s is not listed", name)
	return AgentEntry{}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

var _ = time.Second

// An empty choice (a restore whose chosen grants are all gone from the
// template) is saved as empty, not dropped: after a broker restart the
// agent still has no grants, never the template's whole obtain.
func TestEmptyObtainSurvivesARestart(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{}, twoGrants)
	name := e.spawn(t, `{"template":"session","obtain":["web.search"]}`).Name
	if _, err := e.b.workers.update(name, func(r *AgentRecord) { r.Obtain = []GrantRef{} }); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(e.state())
	if err != nil {
		t.Fatal(err)
	}
	var saved AgentsState
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	again := newSpawnEnv(t, saved, twoGrants)
	for _, g := range []string{"db.read", "web.search"} {
		tool, op, _ := strings.Cut(g, ".")
		if _, ok := again.b.rules.MayObtainRule(name, name, tool, op); ok {
			t.Fatalf("after a restart an empty choice granted %s", g)
		}
	}
}

// --obtain none asks for no grant of the template's: the record holds an
// empty choice, a broker restart and a restore keep it, and "none" cannot be
// listed with real grants. A bare empty list is still refused.
func TestObtainNoneGrantsNothing(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{}, twoGrants)
	name := e.spawn(t, `{"template":"session","obtain":["none"]}`).Name
	for _, g := range []string{"db.read", "web.search"} {
		tool, op, _ := strings.Cut(g, ".")
		if _, ok := e.b.rules.MayObtainRule(name, name, tool, op); ok {
			t.Fatalf("a spawn with none was granted %s", g)
		}
	}
	if r, _ := e.b.workers.record(name); r.Obtain == nil || len(r.Obtain) != 0 {
		t.Fatalf("record %#v: want an empty, not nil, choice", r.Obtain)
	}
	// It survives the registry file and a broker restart.
	raw, err := json.Marshal(e.state())
	if err != nil {
		t.Fatal(err)
	}
	var saved AgentsState
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	again := newSpawnEnv(t, saved, twoGrants)
	if _, ok := again.b.rules.MayObtainRule(name, name, "db", "read"); ok {
		t.Fatal("a restart widened an agent spawned with none")
	}
	// A restore keeps it.
	if rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentDestroy, `{"name":"`+name+`","stop":true}`); rec.Code != http.StatusOK {
		t.Fatalf("destroy: %d %s", rec.Code, rec.Body)
	}
	res := e.restore(t, `{"archive":"`+name+`"}`)
	if _, ok := e.b.rules.MayObtainRule(res.Name, res.Name, "web", "search"); ok {
		t.Fatal("a restore widened an agent spawned with none")
	}
	if r, _ := e.b.workers.record(res.Name); r.Obtain == nil || len(r.Obtain) != 0 {
		t.Fatalf("restored record %#v", r.Obtain)
	}
	// none with others, and a bare empty list, are refused.
	for _, body := range []string{`{"template":"session","obtain":["none","web.search"]}`, `{"template":"session","obtain":["web.search","none"]}`, `{"template":"session","obtain":[]}`} {
		rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentSpawn, body)
		if rec.Code != http.StatusBadRequest || rec.Header().Get(ReasonHeader) != ReasonBadObtain {
			t.Fatalf("%s: %d %q", body, rec.Code, rec.Header().Get(ReasonHeader))
		}
	}
}

// Skipped names count against the entry limit, and a FIFO is never opened.
func TestFetchCountsSkippedNames(t *testing.T) {
	old := fetchMaxEntries
	fetchMaxEntries = 4
	t.Cleanup(func() { fetchMaxEntries = old })
	e := newSpawnEnv(t, AgentsState{})
	name := e.spawn(t, `{"template":"session"}`).Name
	ws := filepath.Join(e.tree, "sessions", name)
	must(t, os.MkdirAll(filepath.Join(ws, "results"), 0o755))
	must(t, syscall.Mkfifo(filepath.Join(ws, "results/fifo"), 0o644))
	must(t, os.WriteFile(filepath.Join(ws, "results/report.json"), []byte("{}"), 0o644))
	code, _, got := fetch(t, e, `{"name":"`+name+`"}`)
	if code != http.StatusOK || got["results/report.json"] != "{}" {
		t.Fatalf("%d %v", code, got)
	}
	if _, ok := got["results/fifo"]; ok {
		t.Fatal("a FIFO was sent")
	}
	for i := range 4 {
		must(t, os.Symlink("report.json", filepath.Join(ws, "results", "l"+string(rune('a'+i)))))
	}
	if code, reason, _ := fetch(t, e, `{"name":"`+name+`"}`); code != http.StatusRequestEntityTooLarge || reason != ReasonResultsTooLarge {
		t.Fatalf("skipped links not counted: %d %q", code, reason)
	}
}

// A remote caller's fetches are rate limited.
func TestFetchRateLimit(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{})
	name := e.spawn(t, `{"template":"session","by":"ssh:scheduler"}`).Name
	limited := false
	for range fetchRateLimit + 1 {
		if code, reason, _ := fetch(t, e, `{"name":"`+name+`","by":"ssh:scheduler"}`); code == http.StatusTooManyRequests && reason == ReasonRateLimited {
			limited = true
		}
	}
	if !limited {
		t.Fatal("no rate limit")
	}
}
