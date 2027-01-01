package broker

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/stevegeek/lever/v2/internal/agentrt"
)

// inputEnv is a spawnEnv whose template has an input root holding the input
// "ticket-1".
func inputEnv(t *testing.T) (*spawnEnv, *shapedRuntime, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "inputs")
	in := filepath.Join(root, "ticket-1")
	if err := os.MkdirAll(filepath.Join(in, "src", "deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	for p, mode := range map[string]os.FileMode{"README": 0o600, "src/run.sh": 0o4755, "src/deep/a": 0o644} {
		if err := os.WriteFile(filepath.Join(in, p), []byte("data of "+p), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(in, p), mode); err != nil {
			t.Fatal(err)
		}
	}
	for link, to := range map[string]string{"src/link": "../README", "dirlink": "src/deep"} {
		if err := os.Symlink(to, filepath.Join(in, link)); err != nil {
			t.Fatal(err)
		}
	}
	e := newSpawnEnv(t, AgentsState{}, func(t *TemplateSpec) { t.InputRoot = root })
	return e, shape(e), root
}

func TestSpawnCopiesItsInput(t *testing.T) {
	e, sr, root := inputEnv(t)
	got := e.spawn(t, `{"template":"session","input":"ticket-1"}`)
	if len(sr.shapes) != 1 || !sr.shapes[0].Input {
		t.Fatalf("shapes %+v", sr.shapes)
	}
	in := filepath.Join(e.tree, "sessions", got.Name, InputDir)
	for p, mode := range map[string]os.FileMode{"README": 0o600, "src/run.sh": 0o755, "src/deep/a": 0o644} {
		data, err := os.ReadFile(filepath.Join(in, p))
		fi, serr := os.Stat(filepath.Join(in, p))
		if err != nil || serr != nil || string(data) != "data of "+p || fi.Mode() != mode {
			t.Errorf("%s: %q %v %v", p, data, err, fi)
		}
	}
	// No wider than the source, and the whole is its owner's only.
	if fi, err := os.Stat(in); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("the copy's own mode: %v %v", fi.Mode(), err)
	}
	for link, to := range map[string]string{"src/link": "../README", "dirlink": "src/deep"} {
		if tgt, err := os.Readlink(filepath.Join(in, link)); err != nil || tgt != to {
			t.Errorf("%s -> %q %v", link, tgt, err)
		}
	}
	if st := e.state(); st.Agents[0].Input != "ticket-1" || got.Input != "ticket-1" {
		t.Fatalf("registry %+v, answer %+v", st, got)
	}
	if list := e.b.agentList(context.Background(), false, "", false); !list.Templates[0].TakesInput || list.Agents[0].Input != "ticket-1" {
		t.Fatalf("%+v", list)
	}
	// A spawn with no input has none.
	if got := e.spawn(t, `{"template":"session"}`); got.Input != "" || len(sr.shapes) != 1 {
		t.Fatalf("%+v, shapes %+v", got, sr.shapes)
	}
	// Destroy archives and removes the copy, never the operator's directory.
	e.rt.mu.Lock()
	e.rt.agents[testInstanceProject] = []agentrt.Agent{{Slug: got.Name, Phase: "suspended"}}
	e.rt.staticPhases = true
	e.rt.mu.Unlock()
	if rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentDestroy, `{"name":"`+got.Name+`"}`); rec.Code != http.StatusOK {
		t.Fatalf("destroy: %d %s", rec.Code, rec.Body)
	}
	if _, err := os.Stat(in); !os.IsNotExist(err) {
		t.Fatalf("the copy is still there: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(root, "ticket-1", "src", "deep", "a")); err != nil || string(data) != "data of src/deep/a" {
		t.Fatalf("the operator's input: %q %v", data, err)
	}
}

// Every bad input refuses the spawn before a name is drawn, a file is
// written or a daily spawn counted.
func TestSpawnInputRefusals(t *testing.T) {
	long := strings.Repeat("x", 129)
	for name, tc := range map[string]struct {
		input string
		setup func(t *testing.T, e *spawnEnv, root string)
	}{
		"absent":           {input: "ticket-2"},
		"dot":              {input: "."},
		"dot-dot":          {input: ".."},
		"a path":           {input: "ticket-1/src"},
		"climbing":         {input: "../inputs/ticket-1"},
		"absolute":         {input: "/etc"},
		"hidden":           {input: ".git"},
		"flag-shaped":      {input: "-x"},
		"too long":         {input: long},
		"a newline":        {input: "ticket-1\n"},
		"a file":           {input: "f", setup: func(t *testing.T, _ *spawnEnv, root string) { put(t, filepath.Join(root, "f")) }},
		"a link":           {input: "l", setup: func(t *testing.T, _ *spawnEnv, root string) { link(t, "ticket-1", filepath.Join(root, "l")) }},
		"a link out":       {input: "l", setup: func(t *testing.T, e *spawnEnv, root string) { link(t, e.tree, filepath.Join(root, "l")) }},
		"holds a link out": {input: "ticket-1", setup: func(t *testing.T, _ *spawnEnv, root string) { link(t, "../../x", filepath.Join(root, "ticket-1", "l")) }},
		"holds an absolute link": {input: "ticket-1", setup: func(t *testing.T, _ *spawnEnv, root string) {
			link(t, "/etc/passwd", filepath.Join(root, "ticket-1", "src", "l"))
		}},
		"holds a FIFO": {input: "ticket-1", setup: func(t *testing.T, _ *spawnEnv, root string) {
			if err := syscall.Mkfifo(filepath.Join(root, "ticket-1", "src", "p"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		"no input root": {input: "ticket-1", setup: func(_ *testing.T, e *spawnEnv, _ string) {
			ts := e.b.workers.templates["session"]
			ts.InputRoot = ""
			e.b.workers.templates["session"] = ts
		}},
	} {
		t.Run(name, func(t *testing.T) {
			e, _, root := inputEnv(t)
			if tc.setup != nil {
				tc.setup(t, e, root)
			}
			body, _ := json.Marshal(SpawnRequest{Template: "session", Input: tc.input})
			rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentSpawn, string(body))
			if rec.Code != http.StatusBadRequest || rec.Header().Get(ReasonHeader) != ReasonBadInput {
				t.Fatalf("%d %q %s", rec.Code, rec.Header().Get(ReasonHeader), rec.Body)
			}
			if strings.Contains(rec.Body.String(), root) {
				t.Errorf("the refusal names a host path: %s", rec.Body)
			}
			if len(e.state().Agents) != 0 || len(e.rt.started) != 0 {
				t.Errorf("left %+v, started %d", e.state(), len(e.rt.started))
			}
			if entries, _ := os.ReadDir(e.tree); len(entries) != 0 {
				t.Errorf("the tree holds %v", entries)
			}
		})
	}
}

func put(t *testing.T, p string) {
	t.Helper()
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func link(t *testing.T, to, p string) {
	t.Helper()
	if err := os.Symlink(to, p); err != nil {
		t.Fatal(err)
	}
}

// An input root put in the tree after the config was read is refused.
func TestInputRootInTheTreeIsRefusedAtSpawn(t *testing.T) {
	e, _, root := inputEnv(t)
	in := filepath.Join(e.tree, "in", "ticket-1")
	if err := os.MkdirAll(in, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	link(t, filepath.Join(e.tree, "in"), root)
	rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentSpawn, `{"template":"session","input":"ticket-1"}`)
	if rec.Header().Get(ReasonHeader) != ReasonBadInput || len(e.rt.started) != 0 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

// The manager names no input: its spawn refuses the field.
func TestTheManagerNamesNoInput(t *testing.T) {
	e, _, _ := inputEnv(t)
	ts := e.b.workers.templates["session"]
	ts.ManagerMay = true
	e.b.workers.templates["session"] = ts
	if rec := callWorker(t, e.b, "/agent/spawn", `{"template":"session","input":"ticket-1"}`, "test-manager"); rec.Code != http.StatusBadRequest || len(e.rt.started) != 0 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

// refusedInput posts a spawn with the input ticket-1 and requires its refusal
// with reason, nothing started and, when undone, no workspace left.
func refusedInput(t *testing.T, e *spawnEnv, reason string) {
	t.Helper()
	rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentSpawn, `{"template":"session","input":"ticket-1"}`)
	if rec.Code == http.StatusOK || rec.Header().Get(ReasonHeader) != reason || len(e.rt.started) != 0 {
		t.Fatalf("%d %q %s, started %d", rec.Code, rec.Header().Get(ReasonHeader), rec.Body, len(e.rt.started))
	}
	if left, _ := filepath.Glob(filepath.Join(e.tree, "sessions", "*")); len(left) != 0 {
		t.Fatalf("left %v", left)
	}
}

// freeSpace answers freeBytes with each value in turn, the last repeated.
func freeSpace(t *testing.T, vals ...uint64) {
	t.Helper()
	old := freeBytes
	freeBytes = func(string) (uint64, error) {
		v := vals[0]
		if len(vals) > 1 {
			vals = vals[1:]
		}
		return v, nil
	}
	t.Cleanup(func() { freeBytes = old })
}

// Too little free space is the host's trouble, not the input's: it is asked
// before anything is made, when the copy starts and while it runs.
func TestInputNeedsFreeSpace(t *testing.T) {
	oldLim := defaultInputLimits
	t.Cleanup(func() { defaultInputLimits = oldLim })
	defaultInputLimits.freeEvery = 1
	const low, high = archiveStopFree - 1, 1 << 50
	for name, vals := range map[string][]uint64{
		"before": {low}, "room for the floor only": {archiveStopFree}, "at the copy": {high, low}, "during the copy": {high, high, high, low},
	} {
		t.Run(name, func(t *testing.T) {
			e, _, _ := inputEnv(t)
			freeSpace(t, vals...)
			refusedInput(t, e, ReasonRuntimeError)
			if name == "before" && len(e.state().Agents) != 0 {
				t.Fatalf("a name was drawn: %+v", e.state())
			}
		})
	}
}

// What is opened is what was listed: a file or directory swapped in between
// refuses the input, in the check and in the copy (which undoes the spawn).
func TestInputSwappedMeanwhile(t *testing.T) {
	for name, p := range map[string]string{"file": "README", "directory": "src", "deeper file": "src/deep/a", "the input": ""} {
		for pass, nth := range map[string]int{"check": 1, "copy": 2} {
			if name == "the input" && pass == "copy" {
				continue // held open since the check
			}
			t.Run(name+"/"+pass, func(t *testing.T) {
				e, _, root := inputEnv(t)
				victim := filepath.Join(root, "ticket-1", p)
				other := filepath.Join(root, "other")
				if fi, err := os.Stat(victim); err != nil {
					t.Fatal(err)
				} else if fi.IsDir() {
					if err := os.Mkdir(other, 0o755); err != nil {
						t.Fatal(err)
					}
				} else if err := os.WriteFile(other, make([]byte, fi.Size()), 0o644); err != nil {
					t.Fatal(err)
				}
				seen := 0
				beforeInputOpen = func(n string) {
					if n != filepath.Base(victim) {
						return
					}
					if seen++; seen == nth {
						if err := os.Rename(victim, victim+".gone"); err != nil {
							t.Fatal(err)
						}
						if err := os.Rename(other, victim); err != nil {
							t.Fatal(err)
						}
					}
				}
				t.Cleanup(func() { beforeInputOpen = func(string) {} })
				refusedInput(t, e, ReasonBadInput)
				if seen < nth {
					t.Fatalf("the swap never ran (%d)", seen)
				}
			})
		}
	}
}

// A template that takes no input says so whatever else would refuse the
// spawn: a caller reads busy and rate-limited as "try again".
func TestAnImpossibleInputIsNeverBusy(t *testing.T) {
	for name, tc := range map[string]struct {
		root  bool
		input string
	}{
		"no input root": {false, "ticket-1"}, "a bad name": {true, "../x"}, "absent": {true, "nope"},
	} {
		t.Run(name, func(t *testing.T) {
			e, _, _ := inputEnv(t)
			ts := e.b.workers.templates["session"]
			ts.MaxRunning = 1
			if !tc.root {
				ts.InputRoot = ""
			}
			e.b.workers.templates["session"] = ts
			e.spawn(t, `{"template":"session"}`)
			body, _ := json.Marshal(SpawnRequest{Template: "session", Input: tc.input, By: "ssh:sched"})
			if rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentSpawn, string(body)); rec.Header().Get(ReasonHeader) != ReasonBadInput {
				t.Fatalf("busy: %d %q", rec.Code, rec.Header().Get(ReasonHeader))
			}
			if tc.input == "nope" {
				return // needs the disk, so it is asked after the rate limit
			}
			for range 2 * managerSpawnRateLimit {
				if rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentSpawn, string(body)); rec.Header().Get(ReasonHeader) != ReasonBadInput {
					t.Fatalf("rate: %d %q", rec.Code, rec.Header().Get(ReasonHeader))
				}
			}
		})
	}
}

// A file the broker may not read is the input's fault.
func TestUnreadableInputIsRefused(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	e, _, root := inputEnv(t)
	if err := os.Chmod(filepath.Join(root, "ticket-1", "README"), 0); err != nil {
		t.Fatal(err)
	}
	refusedInput(t, e, ReasonBadInput)
}

func TestInputLimits(t *testing.T) {
	_, _, root := inputEnv(t)
	dir, err := os.OpenRoot(filepath.Join(root, "ticket-1"))
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	// 3 files (50 bytes), 2 directories and 2 links; the deepest file lies
	// under 2 directories.
	ok := inputLimits{maxBytes: 50, maxEntries: 7, maxDepth: 2}
	if n, err := copyInput(context.Background(), dir, nil, ok, nil); err != nil || n != 50+7*inputEntryCost {
		t.Fatalf("at the limits: %d %v", n, err)
	}
	for _, lim := range []inputLimits{{maxBytes: 49, maxEntries: 7, maxDepth: 2}, {maxBytes: 50, maxEntries: 6, maxDepth: 2}, {maxBytes: 50, maxEntries: 7, maxDepth: 1}} {
		if _, err := copyInput(context.Background(), dir, nil, lim, nil); err == nil {
			t.Errorf("%+v passed", lim)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := copyInput(ctx, dir, nil, ok, nil); err == nil {
		t.Error("a cancelled copy went on")
	}
}

func TestLinkStaysInside(t *testing.T) {
	in := []string{"a b", "a/b", "../README", "../x/y/", "."}
	out := []string{"", "/etc", "../..", "../../x", "d/../y", "a//b", "./a", "a/.."}
	for _, tgt := range slices.Concat(in, out) {
		if got, want := linkStaysInside("src/l", tgt), slices.Contains(in, tgt); got != want {
			t.Errorf("%q: %v", tgt, got)
		}
	}
	if linkStaysInside("l", "..") {
		t.Error("a top link to the workspace passed")
	}
}
