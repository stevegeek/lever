package podmanrt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/jail"
	"github.com/stevegeek/lever/internal/scion/layout"
)

func managerRecord() Record {
	r := testRecord("mgr")
	r.Kind = KindManager
	r.Workspace = "."
	r.Env = fixedEnv(LLMAuthAPIKey, "1")
	return r
}

// --- the store ---

func TestStoreManagerRecordRoundTrips(t *testing.T) {
	s := testStore(t)
	rec := managerRecord()
	rec.TreeMounts = []TreeMount{{Rel: "kb", ReadOnly: true}, {Rel: "workers/w1"}}
	rec.NestedVirt = true
	rec.Mounts = []Mount{{Source: "/mnt/tree/shared/docs", Target: "/shared/docs", ReadOnly: true}}
	if err := s.Put(rec); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.Get("mgr")
	if err != nil || !ok {
		t.Fatalf("Get = %v, %v", ok, err)
	}
	if fmt.Sprint(got) != fmt.Sprint(rec) {
		t.Fatalf("round trip:\n got %+v\nwant %+v", got, rec)
	}
}

func TestStoreRefusesManagerFieldsElsewhere(t *testing.T) {
	for name, mut := range map[string]func(*Record){
		"worker workspace .":   func(r *Record) { r.Workspace = "." },
		"worker tree mounts":   func(r *Record) { r.TreeMounts = []TreeMount{{Rel: "kb", ReadOnly: true}} },
		"worker nested virt":   func(r *Record) { r.NestedVirt = true },
		"spawned tree mounts":  func(r *Record) { r.Kind = KindSpawned; r.TreeMounts = []TreeMount{{Rel: "kb"}} },
		"manager workspace":    func(r *Record) { r.Kind = KindManager },
		"manager rel .":        func(r *Record) { *r = managerRecord(); r.TreeMounts = []TreeMount{{Rel: "."}} },
		"manager rel dirty":    func(r *Record) { *r = managerRecord(); r.TreeMounts = []TreeMount{{Rel: "a/../b"}} },
		"manager rel up":       func(r *Record) { *r = managerRecord(); r.TreeMounts = []TreeMount{{Rel: "../b"}} },
		"manager rel absolute": func(r *Record) { *r = managerRecord(); r.TreeMounts = []TreeMount{{Rel: "/b"}} },
		"manager rel empty":    func(r *Record) { *r = managerRecord(); r.TreeMounts = []TreeMount{{Rel: ""}} },
		"manager rel slash":    func(r *Record) { *r = managerRecord(); r.TreeMounts = []TreeMount{{Rel: "kb/"}} },
		"manager rel newline":  func(r *Record) { *r = managerRecord(); r.TreeMounts = []TreeMount{{Rel: "k\nb"}} },
		"manager rel twice": func(r *Record) {
			*r = managerRecord()
			r.TreeMounts = []TreeMount{{Rel: "kb"}, {Rel: "kb", ReadOnly: true}}
		},
		"manager rel .scion":     func(r *Record) { *r = managerRecord(); r.TreeMounts = []TreeMount{{Rel: ".scion"}} },
		"manager rel in .scion":  func(r *Record) { *r = managerRecord(); r.TreeMounts = []TreeMount{{Rel: ".scion/templates"}} },
		"manager rel .SCION":     func(r *Record) { *r = managerRecord(); r.TreeMounts = []TreeMount{{Rel: ".SCION", ReadOnly: true}} },
		"manager workspace dir":  func(r *Record) { *r = managerRecord(); r.Workspace = "workers/mgr" },
		"manager unknown kind":   func(r *Record) { *r = managerRecord(); r.Kind = "boss" },
		"manager bad activity":   func(r *Record) { *r = managerRecord(); r.Activity = "x" },
		"manager workspace dots": func(r *Record) { *r = managerRecord(); r.Workspace = ".." },
	} {
		t.Run(name, func(t *testing.T) {
			rec := testRecord("worker")
			mut(&rec)
			if err := rec.check(); err == nil {
				t.Fatal("check accepted the record")
			}
			if err := testStore(t).Put(rec); err == nil {
				t.Fatal("Put saved the record")
			}
		})
	}
}

func TestStoreTwoManagersDoNotLoad(t *testing.T) {
	a, b := managerRecord(), managerRecord()
	b.Name = "mgr2"
	body, err := json.Marshal(File{Version: 1, Migration: MigrationDone, Agents: []Record{a, b}})
	if err != nil {
		t.Fatal(err)
	}
	s := testStore(t)
	if err := os.WriteFile(s.path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load(); err == nil || !strings.Contains(err.Error(), "two manager records") {
		t.Fatalf("Load = %v", err)
	}
	s2 := testStore(t)
	if err := s2.Put(a); err != nil {
		t.Fatal(err)
	}
	if err := s2.Put(b); err == nil {
		t.Fatal("a second manager record was saved")
	}
}

// A stage 2 file (no manager, none of the new fields) loads as it was and
// is written back with none of them.
func TestStoreStage2FileLoadsUnchanged(t *testing.T) {
	const body = `{"version":1,"migration":"done","agents":[{"name":"w1","id":"0123456789abcdef0123456789abcdef",` +
		`"kind":"worker","image":"lever.local/agent:1","workspace":"workers/w1","mounts":[],"env":{"LEVER_LLM_AUTH":"api-key"},` +
		`"llm_auth":"api-key","desired":"suspended","next_start":"continue","created_at":"2026-12-12T10:00:00Z"}]}`
	s := testStore(t)
	if err := os.WriteFile(s.path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Agents) != 1 || f.Agents[0].TreeMounts != nil || f.Agents[0].NestedVirt || f.Agents[0].Workspace != "workers/w1" {
		t.Fatalf("loaded %+v", f.Agents)
	}
	if err := s.Update(func(*File) error { return nil }); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(s.path)
	if strings.Contains(string(b), "tree_mounts") || strings.Contains(string(b), "nested_virt") {
		t.Fatalf("a stage 2 record was written with the manager's fields: %s", b)
	}
}

// --- the argv ---

func managerArgvRecord() Record {
	r := managerRecord()
	return r
}

func managerHead(rec Record) []string {
	h := head(rec)
	h[slices.Index(h, "proj--worker")] = "proj--mgr"
	h[slices.Index(h, "lever.agent=worker")] = "lever.agent=mgr"
	return h
}

var managerFixedMounts = []string{
	"--mount", "type=bind,src=/mnt/tree,dst=/workspace",
	"--mount", "type=bind,src=/home/lever/.lever/agents/proj/mgr/home,dst=/home/scion",
	"--mount", "type=bind,src=/run/user/501/lever/tickets/mgr,dst=/run/lever,ro",
	// Built in for every manager start, first of the tree mounts by path.
	"--mount", "type=bind,src=/mnt/tree/.scion,dst=/workspace/.scion,ro",
}

func TestRunArgvManagerGolden(t *testing.T) {
	c := testConfig(t)
	tail := []string{"--", "lever.local/agent:1", "init"}

	plain := managerArgvRecord()
	trees := managerArgvRecord()
	// Out of order: the argv lists parents first.
	trees.TreeMounts = []TreeMount{{Rel: "kb/private", ReadOnly: true}, {Rel: "workers/w1"}, {Rel: "kb"}, {Rel: "kb-old", ReadOnly: true}}
	shared := managerArgvRecord()
	shared.Mounts = []Mount{{Source: "/mnt/tree/shared/docs", Target: "/shared/docs", ReadOnly: true}, {Source: "/mnt/tree/shared/out", Target: "/shared/out"}}
	shared.TreeMounts = []TreeMount{{Rel: "shared/docs", ReadOnly: true}, {Rel: "shared"}}
	kvm := managerArgvRecord()
	kvm.NestedVirt = true
	sub := managerArgvRecord()
	sub.LLMAuth = LLMAuthSubscription
	sub.Env = fixedEnv(LLMAuthSubscription, "0")
	limited := managerArgvRecord()
	limited.MemoryBytes = 8 << 30
	limited.CPUs = "4"

	for _, tc := range []struct {
		name    string
		rec     Record
		envPath string
		want    []string
	}{
		{"no tree mounts", plain, "", join(managerHead(plain), []string{"--cpus", "2"}, envFlags("api-key", "1"), managerFixedMounts, tail)},
		{"tree mounts, parents first", trees, "", join(managerHead(trees), []string{"--cpus", "2"}, envFlags("api-key", "1"), managerFixedMounts,
			[]string{
				"--mount", "type=bind,src=/mnt/tree/kb,dst=/workspace/kb",
				"--mount", "type=bind,src=/mnt/tree/kb-old,dst=/workspace/kb-old,ro",
				"--mount", "type=bind,src=/mnt/tree/kb/private,dst=/workspace/kb/private,ro",
				"--mount", "type=bind,src=/mnt/tree/workers/w1,dst=/workspace/workers/w1",
			}, tail)},
		{"shared", shared, "", join(managerHead(shared), []string{"--cpus", "2"}, envFlags("api-key", "1"), managerFixedMounts,
			[]string{
				"--mount", "type=bind,src=/mnt/tree/shared,dst=/workspace/shared",
				"--mount", "type=bind,src=/mnt/tree/shared/docs,dst=/workspace/shared/docs,ro",
				"--mount", "type=bind,src=/mnt/tree/shared/docs,dst=/shared/docs,ro",
				"--mount", "type=bind,src=/mnt/tree/shared/out,dst=/shared/out",
			}, tail)},
		{"kvm", kvm, "", join(managerHead(kvm), []string{"--cpus", "2"}, envFlags("api-key", "1"), managerFixedMounts,
			[]string{"--mount", "type=bind,src=/dev/kvm,dst=/dev/kvm"}, tail)},
		{"subscription", sub, "/run/user/501/lever/env/mgr.env", join(managerHead(sub), []string{"--cpus", "2"}, envFlags("subscription", "0"),
			[]string{"--env-file", "/run/user/501/lever/env/mgr.env"}, managerFixedMounts, tail)},
		{"limits", limited, "", join(managerHead(limited), []string{"--memory", "8589934592", "--cpus", "4"}, envFlags("api-key", "1"), managerFixedMounts, tail)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := runArgv(c, tc.rec, testTree, tc.envPath)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("argv:\n got %q\nwant %q", got, tc.want)
			}
			assertNoForbiddenFlags(t, got)
		})
	}
}

func TestRunArgvManagerRefusals(t *testing.T) {
	c := testConfig(t)
	for name, tc := range map[string]struct {
		mut func(*Record)
		ws  string
	}{
		"rel comma":           {func(r *Record) { r.TreeMounts = []TreeMount{{Rel: "a,ro"}} }, testTree},
		"rel colon":           {func(r *Record) { r.TreeMounts = []TreeMount{{Rel: "a:b"}} }, testTree},
		"rel newline":         {func(r *Record) { r.TreeMounts = []TreeMount{{Rel: "a\nb"}} }, testTree},
		"rel up":              {func(r *Record) { r.TreeMounts = []TreeMount{{Rel: "../x"}} }, testTree},
		"manager below tree":  {func(*Record) {}, testTree + "/workers"},
		"worker at tree":      {func(r *Record) { *r = argvRecord() }, testTree},
		"worker tree mounts":  {func(r *Record) { *r = argvRecord(); r.TreeMounts = []TreeMount{{Rel: "kb"}} }, testTree + "/workers/worker"},
		"worker nested virt":  {func(r *Record) { *r = argvRecord(); r.NestedVirt = true }, testTree + "/workers/worker"},
		"shared at workspace": {func(r *Record) { r.Mounts = []Mount{{Source: "/mnt/tree/x", Target: "/workspace/x"}} }, testTree},
		"shared at home":      {func(r *Record) { r.Mounts = []Mount{{Source: "/mnt/tree/x", Target: "/home/scion/x"}} }, testTree},
	} {
		t.Run(name, func(t *testing.T) {
			rec := managerArgvRecord()
			tc.mut(&rec)
			if got, err := runArgv(c, rec, tc.ws, ""); err == nil {
				t.Fatalf("accepted: %q", got)
			}
		})
	}
	// A tree overlapping the run user's runtime directory is refused for the
	// manager, with or without tree mounts.
	c2 := testConfig(t)
	c2.Tree = "/run/user/501/tree"
	for _, trees := range [][]TreeMount{nil, {{Rel: "kb"}}} {
		rec := managerArgvRecord()
		rec.TreeMounts = trees
		if _, err := runArgv(c2, rec, c2.Tree, ""); err == nil {
			t.Fatalf("a tree in the runtime directory accepted (tree mounts %v)", trees)
		}
	}
	// So is a tree anywhere in the run user's home, outside the homes root
	// too (the hub's state and scion's homes lie there), or above it.
	for _, tree := range []string{"/home/lever/tree", "/home/lever/.scion", "/home"} {
		c3 := testConfig(t)
		c3.Tree = tree
		if _, err := runArgv(c3, managerArgvRecord(), c3.Tree, ""); err == nil {
			t.Fatalf("a tree at %s, in or over the run user's home, accepted", tree)
		}
	}
}

func TestPlannedMountsManager(t *testing.T) {
	c := testConfig(t)
	rec := managerArgvRecord()
	rec.TreeMounts = []TreeMount{{Rel: "kb/private", ReadOnly: true}, {Rel: "kb"}}
	rec.Mounts = []Mount{{Source: "/mnt/tree/shared/docs", Target: "/shared/docs", ReadOnly: true}}
	rec.NestedVirt = true
	want, err := plannedMounts(c, rec, testTree)
	if err != nil {
		t.Fatal(err)
	}
	exp := []jail.LiveMount{
		{Target: "/workspace", Source: "/mnt/tree"},
		{Target: "/home/scion", Source: "/home/lever/.lever/agents/proj/mgr/home"},
		{Target: "/run/lever", Source: "/run/user/501/lever/tickets/mgr", ReadOnly: true},
		{Target: "/workspace/.scion", Source: "/mnt/tree/.scion", ReadOnly: true},
		{Target: "/workspace/kb", Source: "/mnt/tree/kb"},
		{Target: "/workspace/kb/private", Source: "/mnt/tree/kb/private", ReadOnly: true},
		{Target: "/shared/docs", Source: "/mnt/tree/shared/docs", ReadOnly: true},
		{Target: "/dev/kvm", Source: "/dev/kvm"},
	}
	if !slices.Equal(want, exp) {
		t.Fatalf("plan:\n got %+v\nwant %+v", want, exp)
	}
	plan := treePlan(testTree, want)
	expPlan := map[string]string{"/workspace": ".", "/workspace/.scion": ".scion", "/workspace/kb": "kb", "/workspace/kb/private": "kb/private", "/shared/docs": "shared/docs"}
	if fmt.Sprint(plan) != fmt.Sprint(expPlan) {
		t.Fatalf("tree plan = %v, want %v", plan, expPlan)
	}
}

// --- the verbs ---

func managerOpts() ManagerOpts {
	return ManagerOpts{
		Name: "mgr", Image: "lever.local/agent:1", Model: "opus", Instructions: "be the manager",
		APIKey: true, SkipRmConfirm: true,
		Resources:  agentrt.Resources{Memory: "8Gi", CPU: "4"},
		TreeMounts: []TreeMount{{Rel: "kb", ReadOnly: true}},
	}
}

func TestStartManager(t *testing.T) {
	r, g, m := verbRuntime(t)
	ctx := context.Background()
	if err := r.StartManager(ctx, managerOpts(), "the prompt"); err != nil {
		t.Fatal(err)
	}
	rec, ok, _ := r.Record("mgr")
	if !ok || rec.Kind != KindManager || rec.Workspace != "." || rec.Model != "opus" || rec.MemoryBytes != 8<<30 || rec.CPUs != "4" ||
		rec.LLMAuth != LLMAuthAPIKey || rec.Env[agentrt.SkipPermissionsEnv] != "1" || len(rec.TreeMounts) != 1 || rec.Desired != DesiredRunning {
		t.Fatalf("record %+v", rec)
	}
	if instr, _ := r.readInstructions("mgr"); instr != "be the manager" {
		t.Fatalf("instructions %q", instr)
	}
	// The workspace and the tree mount were resolved in the guest before
	// the run, and the post-start check covered the tree mount.
	var resolved []string
	for _, c := range g.callsOf("resolve") {
		resolved = append(resolved, c.argv[5])
	}
	if !slices.Equal(resolved, []string{".", ".scion", "kb"}) {
		t.Fatalf("resolved %q", resolved)
	}
	if len(m.treeCalls) != 1 || m.treeCalls[0]["/workspace"] != "." || m.treeCalls[0]["/workspace/kb"] != "kb" || m.treeCalls[0]["/workspace/.scion"] != ".scion" {
		t.Fatalf("tree check %v", m.treeCalls)
	}
	if st := lastStart(t, g); st.Mode != ModeFresh || st.Task != "the prompt" || st.Instructions != "be the manager" || st.Model != "opus" {
		t.Fatalf("start file %+v", st)
	}
	if err := r.StartManager(ctx, managerOpts(), "again"); !errors.Is(err, ErrExists) {
		t.Fatalf("second StartManager = %v", err)
	}
	// A second manager of another name is refused at the save.
	o := managerOpts()
	o.Name = "mgr2"
	if err := r.StartManager(ctx, o, ""); err == nil {
		t.Fatal("a second manager record was made")
	}
	if _, ok, _ := r.Record("mgr2"); ok {
		t.Fatal("a second manager record was saved")
	}
}

func TestStartManagerRefusesBadOpts(t *testing.T) {
	r, g, _ := verbRuntime(t)
	for name, mut := range map[string]func(*ManagerOpts){
		"name":         func(o *ManagerOpts) { o.Name = "../x" },
		"no image":     func(o *ManagerOpts) { o.Image = "" },
		"flag image":   func(o *ManagerOpts) { o.Image = "--privileged" },
		"model flag":   func(o *ManagerOpts) { o.Model = "--dangerous" },
		"memory":       func(o *ManagerOpts) { o.Resources.Memory = "lots" },
		"cpu":          func(o *ManagerOpts) { o.Resources.CPU = "all" },
		"rel":          func(o *ManagerOpts) { o.TreeMounts = []TreeMount{{Rel: "../out"}} },
		"rel comma":    func(o *ManagerOpts) { o.TreeMounts = []TreeMount{{Rel: "a,b"}} },
		"rel twice":    func(o *ManagerOpts) { o.TreeMounts = []TreeMount{{Rel: "a"}, {Rel: "a"}} },
		"shared guard": func(o *ManagerOpts) { o.Shared = []Mount{{Source: "/run/user/501/lever", Target: "/x"}} },
		"instructions": func(o *ManagerOpts) { o.Instructions = strings.Repeat("x", agentrt.MaxInstructionsBytes+1) },
	} {
		t.Run(name, func(t *testing.T) {
			o := managerOpts()
			mut(&o)
			if err := r.StartManager(context.Background(), o, ""); err == nil {
				t.Fatal("accepted")
			}
		})
	}
	if len(g.callsOf("create")) != 0 {
		t.Fatal("a refused start reached podman create")
	}
}

func TestStartManagerFailedLaunchRemovesRecord(t *testing.T) {
	r, g, _ := verbRuntime(t)
	g.fail["create"] = 125
	if err := r.StartManager(context.Background(), managerOpts(), "p"); err == nil {
		t.Fatal("a failed run succeeded")
	}
	if _, ok, _ := r.Record("mgr"); ok {
		t.Fatal("the record is left")
	}
	if _, err := os.Stat(r.instructionsFile("mgr")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the instructions are left: %v", err)
	}
}

func TestManagerLaunchRefusesMovedTreeMount(t *testing.T) {
	r, g, _ := verbRuntime(t)
	g.resolveTo = map[string]string{"kb": testTree + "/elsewhere"}
	err := r.StartManager(context.Background(), managerOpts(), "p")
	if !errors.Is(err, ErrTreeMountMoved) {
		t.Fatalf("StartManager = %v", err)
	}
	if len(g.callsOf("create")) != 0 || len(g.callsOf("stage-start")) != 0 {
		t.Fatalf("a refused start went on: %q", g.steps())
	}
	if _, ok, _ := r.Record("mgr"); ok {
		t.Fatal("the record is left")
	}
	// The workspace itself resolving elsewhere (the tree's mount point a
	// link) is refused too.
	g.resolveTo = map[string]string{".": "/mnt/other"}
	if err := r.StartManager(context.Background(), managerOpts(), "p"); err == nil {
		t.Fatal("a tree that resolves elsewhere was accepted")
	}
	if len(g.callsOf("create")) != 0 {
		t.Fatal("a refused start reached podman create")
	}
}

func TestManagerLaunchChecksKVM(t *testing.T) {
	r, g, m := verbRuntime(t)
	o := managerOpts()
	o.NestedVirt = true
	g.fail["check-char"] = 26
	if err := r.StartManager(context.Background(), o, "p"); err == nil || !strings.Contains(err.Error(), "not a character device") {
		t.Fatalf("StartManager without a KVM device = %v", err)
	}
	if len(g.callsOf("create")) != 0 {
		t.Fatal("a refused start reached podman create")
	}
	if cs := g.callsOf("check-char"); len(cs) != 1 || cs[0].argv[len(cs[0].argv)-1] != "/dev/kvm" {
		t.Fatalf("device check calls %q", cs)
	}
	delete(g.fail, "check-char")
	if err := r.StartManager(context.Background(), o, "p"); err != nil {
		t.Fatal(err)
	}
	run := g.callsOf("create")
	if len(run) != 1 || !slices.Contains(run[0].argv, "type=bind,src=/dev/kvm,dst=/dev/kvm") {
		t.Fatalf("run argv %q", run)
	}
	last := m.calls[len(m.calls)-1]
	if last[len(last)-1] != (jail.LiveMount{Target: "/dev/kvm", Source: "/dev/kvm"}) {
		t.Fatalf("planned mounts %+v", last)
	}
}

// A post-start mismatch on a tree mount removes the container and puts the
// record back as it was before the resume.
func TestManagerResumeMountMismatchRestoresRecord(t *testing.T) {
	r, g, m := verbRuntime(t)
	ctx := context.Background()
	if err := r.StartManager(ctx, managerOpts(), "p"); err != nil {
		t.Fatal(err)
	}
	if err := r.Suspend(ctx, "mgr", ""); err != nil {
		t.Fatal(err)
	}
	before, _, _ := r.Record("mgr")
	m.treeProblems = []jail.LiveMountProblem{{Target: "/workspace/kb", Reason: jail.LiveMountElsewhere}}
	err := r.Resume(ctx, "mgr", "")
	if !errors.Is(err, ErrMountMismatch) || !strings.Contains(err.Error(), "/workspace/kb") {
		t.Fatalf("Resume = %v", err)
	}
	if len(g.callsOf("rm-force")) != 1 || len(g.containers) != 0 {
		t.Fatalf("the container is left: %q", g.steps())
	}
	after, _, _ := r.Record("mgr")
	if fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatalf("record not restored:\n got %+v\nwant %+v", after, before)
	}
}

func TestReshape(t *testing.T) {
	r, g, _ := verbRuntime(t)
	ctx := context.Background()
	if err := r.StartManager(ctx, managerOpts(), "p"); err != nil {
		t.Fatal(err)
	}
	// Refused while the container runs.
	o := managerOpts()
	o.Image = "lever.local/agent:2"
	if err := r.Reshape(ctx, o); !errors.Is(err, ErrManagerRunning) {
		t.Fatalf("Reshape over a running container = %v", err)
	}
	if err := r.Suspend(ctx, "mgr", ""); err != nil {
		t.Fatal(err)
	}
	before, _, _ := r.Record("mgr")
	o = ManagerOpts{
		Name: "mgr", Image: "lever.local/agent:2", Model: "sonnet", Instructions: "new instructions",
		APIKey: false, SkipRmConfirm: false,
		Resources:  agentrt.Resources{Memory: "4Gi", CPU: "500m"},
		TreeMounts: []TreeMount{{Rel: "kb", ReadOnly: true}, {Rel: "notes", ReadOnly: true}},
		Shared:     []Mount{{Source: "/mnt/tree/shared/out", Target: "/shared/out"}},
		NestedVirt: true,
	}
	if err := r.Reshape(ctx, o); err != nil {
		t.Fatal(err)
	}
	after, _, _ := r.Record("mgr")
	if after.ID != before.ID || after.Desired != before.Desired || after.NextStart != before.NextStart || !after.CreatedAt.Equal(before.CreatedAt) ||
		after.StartID != before.StartID || after.Kind != KindManager || after.Workspace != "." {
		t.Fatalf("kept fields changed:\n got %+v\nwant %+v", after, before)
	}
	if after.Image != o.Image || after.Model != "sonnet" || after.LLMAuth != LLMAuthSubscription || after.Env[llmAuthEnv] != LLMAuthSubscription ||
		after.Env[agentrt.SkipPermissionsEnv] != "0" || after.MemoryBytes != 4<<30 || after.CPUs != "500m" ||
		fmt.Sprint(after.TreeMounts) != fmt.Sprint(o.TreeMounts) || fmt.Sprint(after.Mounts) != fmt.Sprint(o.Shared) || !after.NestedVirt {
		t.Fatalf("shape not replaced: %+v", after)
	}
	if instr, _ := r.readInstructions("mgr"); instr != "new instructions" {
		t.Fatalf("instructions %q", instr)
	}
	// No instructions removes the file.
	o.Instructions = ""
	if err := r.Reshape(ctx, o); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(r.instructionsFile("mgr")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("instructions file left: %v", err)
	}
	// The next start uses the new shape.
	g.reset()
	if err := r.Resume(ctx, "mgr", ""); err != nil {
		t.Fatal(err)
	}
	run := g.callsOf("create")
	if len(run) != 1 || !slices.Contains(run[0].argv, "type=bind,src=/mnt/tree/notes,dst=/workspace/notes,ro") ||
		!slices.Contains(run[0].argv, "lever.local/agent:2") {
		t.Fatalf("resume argv %q", run)
	}
}

func TestReshapeRefusals(t *testing.T) {
	r, _, _ := verbRuntime(t)
	ctx := context.Background()
	if err := r.Reshape(ctx, managerOpts()); !errors.Is(err, ErrNoRecord) {
		t.Fatalf("Reshape with no record = %v", err)
	}
	if err := r.Start(ctx, startOpts("w1")); err != nil {
		t.Fatal(err)
	}
	if err := r.Suspend(ctx, "w1", ""); err != nil {
		t.Fatal(err)
	}
	before, _, _ := r.Record("w1")
	o := managerOpts()
	o.Name = "w1"
	if err := r.Reshape(ctx, o); !errors.Is(err, ErrNotManager) {
		t.Fatalf("Reshape on a worker = %v", err)
	}
	if after, _, _ := r.Record("w1"); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatal("a refused reshape changed the worker")
	}
	// A bad shape changes nothing.
	if err := r.StartManager(ctx, managerOpts(), "p"); err != nil {
		t.Fatal(err)
	}
	if err := r.Suspend(ctx, "mgr", ""); err != nil {
		t.Fatal(err)
	}
	before, _, _ = r.Record("mgr")
	bad := managerOpts()
	bad.Instructions = "changed"
	bad.TreeMounts = []TreeMount{{Rel: "../out"}}
	if err := r.Reshape(ctx, bad); err == nil {
		t.Fatal("a bad shape accepted")
	}
	if after, _, _ := r.Record("mgr"); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatal("a refused reshape changed the record")
	}
	if instr, _ := r.readInstructions("mgr"); instr != "be the manager" {
		t.Fatalf("a refused reshape changed the instructions: %q", instr)
	}
}

func TestAdoptManager(t *testing.T) {
	r, g, _ := verbRuntime(t)
	if err := r.AdoptManager(managerOpts(), DesiredSuspended, NextContinue); err != nil {
		t.Fatal(err)
	}
	rec, ok, _ := r.Record("mgr")
	if !ok || rec.Kind != KindManager || rec.Desired != DesiredSuspended || rec.NextStart != NextContinue || rec.StartID != "" || len(rec.TreeMounts) != 1 {
		t.Fatalf("record %+v", rec)
	}
	if instr, _ := r.readInstructions("mgr"); instr != "be the manager" {
		t.Fatalf("instructions %q", instr)
	}
	if len(g.calls) != 0 {
		t.Fatalf("adopt ran guest commands: %q", g.steps())
	}
	if err := r.AdoptManager(managerOpts(), DesiredStopped, NextFresh); !errors.Is(err, ErrExists) {
		t.Fatalf("second AdoptManager = %v", err)
	}
	r2, _, _ := verbRuntime(t)
	for _, c := range [][2]string{{DesiredRunning, NextContinue}, {DesiredSuspended, "later"}, {"", NextFresh}} {
		if err := r2.AdoptManager(managerOpts(), c[0], c[1]); err == nil {
			t.Errorf("%q accepted", c)
		}
	}
	if err := r2.AdoptManager(managerOpts(), DesiredStopped, NextFresh); err != nil {
		t.Fatal(err)
	}
	// Adopt (the workers' path) does not write a manager record.
	r3, _, _ := verbRuntime(t)
	if err := r3.Adopt(managerRecord(), ""); err == nil {
		t.Fatal("Adopt wrote a manager record")
	}
}

// An adopted manager is held while the hub still holds its record (and a
// hub credential that works): no resume starts it, a suspend, a stop and a
// reshape keep the hold, and only ReleaseManagerHold lets it start.
func TestAdoptedManagerHeldUntilReleased(t *testing.T) {
	r, g, _ := verbRuntime(t)
	ctx := context.Background()
	if err := r.AdoptManager(managerOpts(), DesiredSuspended, NextContinue); err != nil {
		t.Fatal(err)
	}
	if rec := mustRecord(t, r, "mgr"); !rec.HubDeletePending {
		t.Fatalf("adopted without the hold: %+v", rec)
	}
	if err := r.Resume(ctx, "mgr", ""); !errors.Is(err, ErrMigrationPending) {
		t.Fatalf("resume while held = %v", err)
	}
	if err := r.ResumeTask(ctx, "mgr", "", "task"); !errors.Is(err, ErrMigrationPending) {
		t.Fatalf("resume with a task while held = %v", err)
	}
	if err := r.Reshape(ctx, managerOpts()); err != nil {
		t.Fatal(err)
	}
	if err := r.Stop(ctx, "mgr", ""); err != nil {
		t.Fatal(err)
	}
	if rec := mustRecord(t, r, "mgr"); !rec.HubDeletePending {
		t.Fatalf("a reshape or a stop dropped the hold: %+v", rec)
	}
	if slices.Contains(g.steps(), "run") {
		t.Fatalf("a held manager was started: %q", g.steps())
	}
	if err := r.ReleaseManagerHold("mgr"); err != nil {
		t.Fatal(err)
	}
	if rec := mustRecord(t, r, "mgr"); rec.HubDeletePending {
		t.Fatalf("still held: %+v", rec)
	}
	if err := r.Resume(ctx, "mgr", ""); err != nil {
		t.Fatalf("resume after the release = %v", err)
	}
	// Nothing to release is not an error.
	if err := r.ReleaseManagerHold("mgr"); err != nil {
		t.Fatal(err)
	}
	if err := r.ReleaseManagerHold("nobody"); err != nil {
		t.Fatal(err)
	}
	// A worker's record never carries the hold.
	w := testRecord("w1")
	if err := w.check(); err != nil {
		t.Fatal(err)
	}
	w.HubDeletePending = true
	if err := w.check(); err == nil {
		t.Fatal("a worker record held for the hub delete passed its check")
	}
}

func TestLastExit(t *testing.T) {
	r, g, _ := verbRuntime(t)
	ctx := context.Background()
	if code, exited, err := r.LastExit(ctx, "mgr"); err != nil || exited || code != 0 {
		t.Fatalf("no container: %d %v %v", code, exited, err)
	}
	g.put("proj--mgr", "running", map[string]string{LabelInstance: testInstance})
	if _, exited, err := r.LastExit(ctx, "mgr"); err != nil || exited {
		t.Fatalf("running: %v %v", exited, err)
	}
	c := g.containers["proj--mgr"]
	c.state, c.exitCode = "exited", 70
	if code, exited, err := r.LastExit(ctx, "mgr"); err != nil || !exited || code != 70 {
		t.Fatalf("exited: %d %v %v", code, exited, err)
	}
	// A container this instance did not make is no answer.
	c.labels = map[string]string{LabelInstance: strings.Repeat("b", 32)}
	if _, exited, err := r.LastExit(ctx, "mgr"); err != nil || exited {
		t.Fatalf("foreign: %v %v", exited, err)
	}
	if _, _, err := r.LastExit(ctx, "../x"); err == nil {
		t.Fatal("a bad name accepted")
	}
	g.fail["ps"] = 125
	if _, _, err := r.LastExit(ctx, "mgr"); err == nil {
		t.Fatal("a failed ps is no error")
	}
}

// A worker whose workspace resolves to the tree itself (a link to ".") is
// refused before podman runs: only the manager gets the whole tree.
func TestWorkerWorkspaceResolvingToTreeRefused(t *testing.T) {
	r, g, _ := verbRuntime(t)
	g.resolveTo = map[string]string{"workers/w1": testTree}
	if err := r.Start(context.Background(), startOpts("w1")); err == nil {
		t.Fatal("a worker got the whole tree")
	}
	if len(g.callsOf("create")) != 0 {
		t.Fatal("the refused start reached podman create")
	}
	if _, ok, _ := r.Record("w1"); ok {
		t.Fatal("the record is left")
	}
}

// A reshape whose record write fails puts the old instructions back.
func TestReshapeRestoresInstructionsOnFailedWrite(t *testing.T) {
	r, _, _ := verbRuntime(t)
	ctx := context.Background()
	if err := r.StartManager(ctx, managerOpts(), "p"); err != nil {
		t.Fatal(err)
	}
	if err := r.Suspend(ctx, "mgr", ""); err != nil {
		t.Fatal(err)
	}
	renameFile = func(string, string) error { return errors.New("crash") }
	t.Cleanup(func() { renameFile = os.Rename })
	o := managerOpts()
	o.Instructions = "changed"
	if err := r.Reshape(ctx, o); err == nil {
		t.Fatal("a reshape with a failed record write succeeded")
	}
	if instr, _ := r.readInstructions("mgr"); instr != "be the manager" {
		t.Fatalf("instructions after a failed reshape: %q", instr)
	}
}

// TestManagerAlwaysHasScionReadOnly: every manager start binds the tree's
// .scion read-only over /workspace/.scion, with no tree mount configured
// too, and the post-start check holds it to its exact path on the tree's
// mount. Before the start it must resolve to itself in the guest: a
// missing .scion, or one that is a link, refuses the start before podman
// creates anything.
func TestManagerAlwaysHasScionReadOnly(t *testing.T) {
	c := testConfig(t)
	got, err := runArgv(c, managerArgvRecord(), testTree, "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got, "type=bind,src=/mnt/tree/.scion,dst=/workspace/.scion,ro") {
		t.Fatalf("no read-only .scion bind: %q", got)
	}
	want, err := plannedMounts(c, managerArgvRecord(), testTree)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(want, jail.LiveMount{Target: "/workspace/.scion", Source: "/mnt/tree/.scion", ReadOnly: true}) {
		t.Fatalf("the post-start plan has no read-only .scion: %+v", want)
	}
	if treePlan(testTree, want)["/workspace/.scion"] != ".scion" {
		t.Fatal("the tree check does not hold .scion to its path")
	}
	// A worker has none.
	if got, err := runArgv(c, argvRecord(), testTree+"/workers/worker", ""); err != nil || slices.ContainsFunc(got, func(a string) bool { return strings.Contains(a, ".scion") }) {
		t.Fatalf("worker argv %q %v", got, err)
	}

	for name, set := range map[string]func(*fakeGuest){
		"missing": func(g *fakeGuest) { g.resolveFail = map[string]int{".scion": 22} },
		"a link":  func(g *fakeGuest) { g.resolveTo = map[string]string{".scion": testTree + "/workers/w1"} },
	} {
		t.Run(name, func(t *testing.T) {
			r, g, _ := verbRuntime(t)
			set(g)
			o := managerOpts()
			o.TreeMounts = nil
			err := r.StartManager(context.Background(), o, "p")
			if err == nil || !strings.Contains(err.Error(), ".scion") {
				t.Fatalf("StartManager = %v, want a .scion refusal", err)
			}
			if len(g.callsOf("create")) != 0 || len(g.callsOf("stage-start")) != 0 {
				t.Fatalf("a refused start went on: %q", g.steps())
			}
		})
	}
}

// podmanrt imports nothing of scion, so its name for scion's in-tree
// project directory is checked against scion's layout here.
func TestScionProjectDirIsScionsMarker(t *testing.T) {
	if scionProjectDir != layout.ProjectMarker {
		t.Fatalf("scionProjectDir %q, scion's marker %q", scionProjectDir, layout.ProjectMarker)
	}
}
