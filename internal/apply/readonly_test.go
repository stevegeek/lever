package apply

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/jail"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/scion"
)

func TestManagerTreeVolumes(t *testing.T) {
	if got := managerTreeVolumes("/lever", nil); got != nil {
		t.Fatalf("no plan must give no volumes (so no inline config), got %v", got)
	}
	got := managerTreeVolumes("/lever", []config.TreeMount{
		{Rel: "assistant", ReadOnly: false},
		{Rel: "assistant/tools", ReadOnly: true},
	})
	want := []agentrt.VolumeMount{
		{Source: "/lever/assistant", Target: "/workspace/assistant", ReadOnly: false},
		{Source: "/lever/assistant/tools", Target: "/workspace/assistant/tools", ReadOnly: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("volumes =\n%v\nwant\n%v", got, want)
	}
}

// readOnlyConfig protects assistant/tools; makeDir=false lets the caller
// shape the tree itself.
func readOnlyConfig(t *testing.T, makeDir bool) (dir string, app *config.App) {
	t.Helper()
	dir = t.TempDir()
	if makeDir {
		if err := os.MkdirAll(filepath.Join(dir, "workspace", "assistant", "tools"), 0o755); err != nil {
			t.Fatal(err)
		}
	} else if err := os.MkdirAll(filepath.Join(dir, "workspace"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, config.CanonicalName)
	body := "name: hello\nbackend: orbstack\ntree: workspace\nbroker:\n  llm_auth: subscription\nmanager:\n  image: img\n  read_only:\n    - assistant/tools\n"
	if err := os.WriteFile(cfg, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	app, err := config.Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return dir, app
}

// manager.read_only reaches the CREATE as inline-config volumes on stdin:
// the entry read-only and its ancestor pinned read-write, both over their
// own place in the workspace.
func TestStartManagerCarriesReadOnlyVolumes(t *testing.T) {
	_, app := readOnlyConfig(t, true)
	f := scionOKRunner()
	if err := runApply(app, Deps{Scion: scion.New(&agentLifecycleRunner{FakeRunner: f, slug: app.Name}, scion.Options{})}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	var start *proc.Call
	for i := range f.Calls {
		if strings.Contains(strings.Join(f.Calls[i].Args, " "), "-- hello") {
			start = &f.Calls[i]
		}
	}
	if start == nil {
		t.Fatalf("no manager start call; calls=%+v", f.Calls)
	}
	if !slices.Contains(start.Args, "--config") {
		t.Fatalf("start argv %q must send inline config", start.Args)
	}
	var body struct {
		Volumes []agentrt.VolumeMount `json:"volumes"`
	}
	if err := json.Unmarshal([]byte(start.Stdin), &body); err != nil {
		t.Fatalf("stdin %q: %v", start.Stdin, err)
	}
	jp := JailPath(app.Tree, app.Tree, "")
	want := []agentrt.VolumeMount{
		{Source: filepath.ToSlash(filepath.Join(jp, "assistant")), Target: "/workspace/assistant"},
		{Source: filepath.ToSlash(filepath.Join(jp, "assistant", "tools")), Target: "/workspace/assistant/tools", ReadOnly: true},
	}
	if !reflect.DeepEqual(body.Volumes, want) {
		t.Fatalf("volumes =\n%v\nwant\n%v", body.Volumes, want)
	}
}

// A read_only path reached through a symlink fails the apply naming the
// link, with no start attempted (and so, under --fresh, no delete either:
// the check runs before the record is touched).
func TestStartManagerRefusesSymlinkedReadOnlyPath(t *testing.T) {
	dir, app := readOnlyConfig(t, false)
	elsewhere := t.TempDir()
	if err := os.MkdirAll(filepath.Join(elsewhere, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "workspace", "assistant")
	if err := os.Symlink(elsewhere, link); err != nil {
		t.Fatal(err)
	}
	f := scionOKRunner()
	err := runApply(app, Deps{Scion: scion.New(&agentLifecycleRunner{FakeRunner: f, slug: app.Name}, scion.Options{})})
	if err == nil || !strings.Contains(err.Error(), "symbolic link") || !strings.Contains(err.Error(), "assistant/tools") {
		t.Fatalf("want a symlink refusal naming the entry, got %v", err)
	}
	for _, c := range f.Calls {
		if j := strings.Join(c.Args, " "); strings.Contains(j, "-- hello") || slices.Contains(c.Args, "delete") {
			t.Fatalf("no start or delete may be attempted; got %q", j)
		}
	}
}

// swapOnDeleteRunner runs onDelete just before the manager delete reaches
// the fake: the moment the old (unprotected) manager could still change the
// tree, after start-manager's first read_only check.
type swapOnDeleteRunner struct {
	*agentLifecycleRunner
	onDelete func()
}

func (r *swapOnDeleteRunner) hook(name string, args []string) {
	if name == "scion" && r.verb(args) == "delete" && r.onDelete != nil {
		r.onDelete()
		r.onDelete = nil
	}
}

func (r *swapOnDeleteRunner) RunIn(ctx context.Context, dir string, env map[string]string, name string, args ...string) (proc.Result, error) {
	r.hook(name, args)
	return r.agentLifecycleRunner.RunIn(ctx, dir, env, name, args...)
}

func (r *swapOnDeleteRunner) Run(ctx context.Context, env map[string]string, name string, args ...string) (proc.Result, error) {
	return r.RunIn(ctx, "", env, name, args...)
}

func (r *swapOnDeleteRunner) RunStdin(ctx context.Context, stdin io.Reader, env map[string]string, name string, args ...string) (proc.Result, error) {
	r.hook(name, args)
	return r.agentLifecycleRunner.RunStdin(ctx, stdin, env, name, args...)
}

// Under --fresh a symlinked read_only path is refused BEFORE the delete:
// refusing only at the create would discard the old session and start
// nothing. (The record exists, so the "no delete" assertion has teeth.)
func TestStartManagerFreshRefusesSymlinkedReadOnlyPathBeforeDelete(t *testing.T) {
	dir, app := readOnlyConfig(t, false)
	elsewhere := t.TempDir()
	if err := os.MkdirAll(filepath.Join(elsewhere, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(dir, "workspace", "assistant")); err != nil {
		t.Fatal(err)
	}
	f := scionOKRunner()
	r := &agentLifecycleRunner{FakeRunner: f, slug: app.Name, initPhase: "suspended", initContainerStatus: "stopped"}
	err := runApplyFresh(app, Deps{Scion: scion.New(r, scion.Options{})})
	if err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("want a symlink refusal, got %v", err)
	}
	if r.deleteCalls != 0 || r.startCalls != 0 || r.resumeCalls != 0 {
		t.Fatalf("delete=%d start=%d resume=%d, want 0/0/0: the session must be left alone", r.deleteCalls, r.startCalls, r.resumeCalls)
	}
}

// The second check: the old manager is still running during the first one
// and can swap the tree until the --fresh delete removes it. A swap made in
// that window is refused right before the create.
func TestStartManagerFreshRechecksReadOnlyBeforeCreate(t *testing.T) {
	dir, app := readOnlyConfig(t, true)
	f := scionOKRunner()
	inner := &agentLifecycleRunner{FakeRunner: f, slug: app.Name, initPhase: "running", initContainerStatus: "running"}
	tools := filepath.Join(dir, "workspace", "assistant", "tools")
	r := &swapOnDeleteRunner{agentLifecycleRunner: inner, onDelete: func() {
		if err := os.Remove(tools); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(t.TempDir(), tools); err != nil {
			t.Fatal(err)
		}
	}}
	err := runApplyFresh(app, Deps{Scion: scion.New(r, scion.Options{})})
	if err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("want the pre-create check to refuse the swapped path, got %v", err)
	}
	if inner.deleteCalls != 1 {
		t.Fatalf("deleteCalls = %d, want 1 (the swap happens at the delete)", inner.deleteCalls)
	}
	if inner.startCalls != 0 {
		t.Fatalf("startCalls = %d, want 0: no manager may be created over a swapped path", inner.startCalls)
	}
}

// A resumed or kept manager may predate read_only, or a protected dir may
// have been replaced on the host since its create: apply warns (never
// fails) and says how to fix it.
func TestStartManagerWarnsWhenKeptManagerLacksReadOnlyMounts(t *testing.T) {
	_, app := readOnlyConfig(t, true)
	jp := JailPath(app.Tree, app.Tree, "")
	held := []jail.Mount{
		{Source: jp, Destination: "/workspace", RW: true},
		{Source: path.Join(jp, "assistant"), Destination: "/workspace/assistant", RW: true},
		{Source: path.Join(jp, "assistant/tools"), Destination: "/workspace/assistant/tools"},
	}
	refused := func(context.Context, string, []jail.LiveMount) ([]jail.LiveMountProblem, error) { return nil, nil }
	failing := func(err error) LiveMountChecker {
		return func(context.Context, string, []jail.LiveMount) ([]jail.LiveMountProblem, error) { return nil, err }
	}
	for _, tc := range []struct {
		name     string
		inspect  func(context.Context, string) ([]jail.Mount, error)
		probe    LiveMountChecker
		wantWarn string
	}{
		{"lacks the mounts", func(context.Context, string) ([]jail.Mount, error) {
			return []jail.Mount{{Source: jp, Destination: "/workspace", RW: true}}, nil
		}, refused, "not mounted read-only"},
		{"holds them", func(context.Context, string) ([]jail.Mount, error) { return held, nil }, refused, ""},
		{"replaced on the host", func(context.Context, string) ([]jail.Mount, error) { return held, nil },
			func(_ context.Context, _ string, want []jail.LiveMount) ([]jail.LiveMountProblem, error) {
				return []jail.LiveMountProblem{{Target: "/workspace/assistant/tools", Reason: jail.LiveMountReplaced}}, nil
			},
			"edit protected directories in place"},
		{"probe cannot run", func(context.Context, string) ([]jail.Mount, error) { return held, nil },
			failing(errors.New("cannot read the running container's mounts from the guest")), "could not check manager"},

		{"cannot inspect", func(context.Context, string) ([]jail.Mount, error) { return nil, errors.New("podman exploded") }, refused, "lever doctor"},
		{"no probe wired", nil, nil, "lever doctor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs []string
			f := scionOKRunner()
			r := &agentLifecycleRunner{FakeRunner: f, slug: app.Name, initPhase: "suspended", initContainerStatus: "stopped"}
			var refs []string
			var mu sync.Mutex // start-manager and its post-live probes both inspect
			deps := Deps{
				Scion: scion.New(r, scion.Options{}),
				Log:   func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
			}
			if tc.inspect != nil {
				deps.InspectContainerMounts = func(ctx context.Context, ref string) ([]jail.Mount, error) {
					mu.Lock()
					refs = append(refs, ref)
					mu.Unlock()
					return tc.inspect(ctx, ref)
				}
				deps.CheckLiveMounts = tc.probe
			}
			if err := runApply(app, deps); err != nil {
				t.Fatalf("a missing mount must not fail apply: %v", err)
			}
			joined := strings.Join(logs, "\n")
			if tc.wantWarn == "" {
				if strings.Contains(joined, "warning:") {
					t.Fatalf("no warning expected, got %q", joined)
				}
			} else if !strings.Contains(joined, "warning:") || !strings.Contains(joined, tc.wantWarn) {
				t.Fatalf("want a warning mentioning %q, got %q", tc.wantWarn, joined)
			}
			// On a resume: the stale-mount check before it, the check of
			// where the resumed mounts come from (once more when it could
			// not run the first time), and the protection check after.
			if tc.inspect != nil && len(refs) < 3 {
				t.Fatalf("inspected %q, want the manager container before and after the resume", refs)
			}
			for _, ref := range refs {
				if ref != jail.ContainerName(path.Base(jp), "hello") {
					t.Fatalf("inspected %q, want the manager container by name", refs)
				}
			}
		})
	}
	// A manager this run CREATED is not probed: the create carried the mounts.
	f := scionOKRunner()
	probed := false
	deps := Deps{
		Scion: scion.New(&agentLifecycleRunner{FakeRunner: f, slug: app.Name}, scion.Options{}),
		InspectContainerMounts: func(context.Context, string) ([]jail.Mount, error) {
			probed = true
			return nil, nil
		},
	}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if probed {
		t.Fatal("a freshly created manager must not be probed")
	}
}

func TestManagerTreeMountGaps(t *testing.T) {
	want := []config.TreeMount{{Rel: "a"}, {Rel: "w", WorkerPin: true}, {Rel: "a/tools", ReadOnly: true}}
	ok := []jail.Mount{
		{Source: "/lever/a", Destination: "/workspace/a", RW: true},
		{Source: "/lever/w", Destination: "/workspace/w", RW: true},
		{Source: "/lever/a/tools", Destination: "/workspace/a/tools"},
	}
	if g := ManagerTreeMountGaps("/lever", want, ok); !g.Empty() {
		t.Fatalf("a matching container must have no gaps, got %+v", g)
	}
	g := ManagerTreeMountGaps("/lever", want, []jail.Mount{{Source: "/other/a/tools", Destination: "/workspace/a/tools"}})
	if !reflect.DeepEqual(g.MissingPins, []string{"a"}) || !reflect.DeepEqual(g.MissingWorkerPins, []string{"w"}) || !reflect.DeepEqual(g.WrongSource, []string{"a/tools"}) {
		t.Fatalf("gaps = %+v", g)
	}
	if s := g.String(); !strings.Contains(s, "w (a worker dir) not pinned: the manager can replace it with a symbolic link") || strings.Contains(s, "w (a worker dir) not pinned: the agent can write") {
		t.Fatalf("a missing worker pin must be worded as a redirect, got %q", s)
	}
	g = ManagerTreeMountGaps("/lever", want, nil)
	if !reflect.DeepEqual(g.Missing, []string{"a/tools"}) {
		t.Fatalf("gaps = %+v", g)
	}
	g = ManagerTreeMountGaps("/lever", want, []jail.Mount{ok[0], ok[1], {Source: "/lever/a/tools", Destination: "/workspace/a/tools", RW: true}})
	if !reflect.DeepEqual(g.Writable, []string{"a/tools"}) || !strings.Contains(g.String(), "a/tools mounted read-write") {
		t.Fatalf("gaps = %+v (%s)", g, g)
	}
}

// The live half: the whole plan goes to the guest-side check, at its
// container paths from the in-jail tree, and each problem comes back as
// the gap of its kind; a check that cannot run is an error, never "held".
func TestLiveTreeMountGaps(t *testing.T) {
	want := []config.TreeMount{{Rel: "a"}, {Rel: "w", WorkerPin: true}, {Rel: "a/tools", ReadOnly: true}, {Rel: "b"}, {Rel: "c", ReadOnly: true}}
	var asked []jail.LiveMount
	answer := []jail.LiveMountProblem{
		{Target: "/workspace/a/tools", Reason: jail.LiveMountReplaced},
		{Target: "/workspace/w", Reason: jail.LiveMountMissing},
		{Target: "/workspace/a", Reason: jail.LiveMountMissing},
		{Target: "/workspace/c", Reason: jail.LiveMountWritable},
		{Target: "/workspace/b", Reason: jail.LiveMountElsewhere},
	}
	live := func(_ context.Context, ref string, w []jail.LiveMount) ([]jail.LiveMountProblem, error) {
		if ref != "ctr" {
			t.Errorf("ref = %q", ref)
		}
		asked = w
		return answer, nil
	}
	g, err := LiveTreeMountGaps(context.Background(), live, "/lever", "ctr", want)
	if err != nil {
		t.Fatal(err)
	}
	wantAsked := []jail.LiveMount{
		{Target: "/workspace/a", Source: "/lever/a", SelfMount: true},
		{Target: "/workspace/w", Source: "/lever/w", SelfMount: true},
		{Target: "/workspace/a/tools", Source: "/lever/a/tools", ReadOnly: true, SelfMount: true},
		{Target: "/workspace/b", Source: "/lever/b", SelfMount: true},
		{Target: "/workspace/c", Source: "/lever/c", ReadOnly: true, SelfMount: true},
	}
	if !reflect.DeepEqual(asked, wantAsked) {
		t.Fatalf("asked %+v", asked)
	}
	if !reflect.DeepEqual(g, TreeMountGaps{Replaced: []string{"a/tools"}, MissingWorkerPins: []string{"w"}, MissingPins: []string{"a"}, Writable: []string{"c"}, Elsewhere: []string{"b"}}) {
		t.Fatalf("gaps = %+v", g)
	}
	if !strings.Contains(g.String(), "a/tools covers another directory than the host has there now") || !strings.Contains(g.String(), "b mounted from another place") || !g.Stale() {
		t.Fatalf("replaced wording: %s", g)
	}
	answer = []jail.LiveMountProblem{{Target: "/workspace/a/tools", Reason: jail.LiveMountMissing}}
	if g, err := LiveTreeMountGaps(context.Background(), live, "/lever", "ctr", want); err != nil || !reflect.DeepEqual(g.Missing, []string{"a/tools"}) {
		t.Fatalf("missing entry: %+v %v", g, err)
	}
	for _, bad := range [][]jail.LiveMountProblem{
		{{Target: "/workspace/elsewhere", Reason: jail.LiveMountMissing}},
		{{Target: "/workspace/a", Reason: "something new"}},
	} {
		answer = bad
		if _, err := LiveTreeMountGaps(context.Background(), live, "/lever", "ctr", want); err == nil {
			t.Fatalf("an answer outside the plan or with an unknown reason must be an error: %+v", bad)
		}
	}
	for _, e := range []error{errors.New("cannot read"), jail.ErrForeignNamespace, jail.ErrContainerNotRunning} {
		if _, err := LiveTreeMountGaps(context.Background(), func(context.Context, string, []jail.LiveMount) ([]jail.LiveMountProblem, error) {
			return nil, e
		}, "/lever", "ctr", want); !errors.Is(err, e) {
			t.Fatalf("err = %v, want %v", err, e)
		}
	}
	if g, err := LiveTreeMountGaps(context.Background(), nil, "/lever", "ctr", nil); err != nil || !g.Empty() {
		t.Fatal("an empty plan has nothing to check")
	}
}

// A manager record keeps the mounts of its create. A directory it
// mounts that is gone on the host refuses the resume up front, naming the
// directory and both fixes; an entry the config dropped is a warning; the
// mounts of the current plan, the workspace and scion's own say nothing.
func TestStartManagerStaleTreeMounts(t *testing.T) {
	_, app := readOnlyConfig(t, true)
	jp := JailPath(app.Tree, app.Tree, "")
	if err := os.MkdirAll(filepath.Join(app.Tree, "kb"), 0o755); err != nil {
		t.Fatal(err)
	}
	base := []jail.Mount{
		{Source: jp, Destination: "/workspace", RW: true},
		{Source: "/home/u/.scion/x", Destination: "/workspace/.scion-volumes/x", RW: true},
		{Source: path.Join(jp, "assistant"), Destination: "/workspace/assistant", RW: true},
		{Source: path.Join(jp, "assistant/tools"), Destination: "/workspace/assistant/tools"},
	}
	goneRO := []jail.Mount{{Source: path.Join(jp, "gone"), Destination: "/workspace/gone"}}
	noContainer := func(context.Context, string) ([]jail.Mount, error) { return nil, jail.ErrNoContainer }
	const goneMsg = `"gone" mounted by the manager record but no longer on the host`
	refused := func(context.Context, string, []jail.LiveMount) ([]jail.LiveMountProblem, error) { return nil, nil }
	for _, tc := range []struct {
		name             string
		extra            []jail.Mount
		phase, cstatus   string
		wantErr, wantLog string
		// inspect overrides the container inspect; record, when set, is the
		// hub record's volumes (the fallback).
		inspect func(context.Context, string) ([]jail.Mount, error)
		record  []jail.Mount
	}{
		{name: "current plan", phase: "suspended", cstatus: "stopped"},
		{name: "dropped entry, dir kept", extra: []jail.Mount{{Source: path.Join(jp, "kb"), Destination: "/workspace/kb"}}, phase: "suspended", cstatus: "stopped",
			wantLog: `"kb" still mounted read-only although no longer in manager.read_only`},
		{name: "dropped entry, dir gone, stopped", extra: goneRO, phase: "suspended", cstatus: "stopped", wantErr: goneMsg},
		// Kept as it is (phase running): no resume, so only a warning.
		{name: "dropped pin, dir gone, running", extra: []jail.Mount{{Source: path.Join(jp, "old"), Destination: "/workspace/old", RW: true}}, phase: "running", cstatus: "Up 2 hours",
			wantLog: `"old" mounted by the manager record but no longer on the host`},
		// The forced resume of an error phase recreates the container even
		// while it is up: refused like a plain resume.
		{name: "dir gone, error phase, container up", extra: goneRO, phase: "error", cstatus: "Up 3 hours", wantErr: goneMsg},
		// No container to inspect: the hub record's volumes are read instead.
		{name: "no container, record mounts a gone dir", phase: "suspended", cstatus: "stopped", wantErr: goneMsg, inspect: noContainer, record: goneRO},
		{name: "no container, record current", phase: "suspended", cstatus: "stopped", inspect: noContainer, record: base},
		{name: "no container, no record", phase: "suspended", cstatus: "stopped", inspect: noContainer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs []string
			f := scionOKRunner()
			r := &agentLifecycleRunner{FakeRunner: f, slug: app.Name, initPhase: tc.phase, initContainerStatus: tc.cstatus}
			mounts := append(append([]jail.Mount{}, base...), tc.extra...)
			inspect := tc.inspect
			if inspect == nil {
				inspect = func(context.Context, string) ([]jail.Mount, error) { return mounts, nil }
			}
			deps := Deps{
				Scion:                  scion.New(r, scion.Options{}),
				Log:                    func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
				InspectContainerMounts: inspect,
				CheckLiveMounts:        refused,
			}
			if tc.record != nil {
				deps.RecordVolumes = func(_ context.Context, project, agent string) ([]jail.Mount, error) {
					if project != path.Base(jp) || agent != app.Name {
						t.Errorf("record read for %q/%q", project, agent)
					}
					return tc.record, nil
				}
			}
			err := runApply(app, deps)
			joined := strings.Join(logs, "\n")
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || !strings.Contains(err.Error(), "recreate each missing directory") || !strings.Contains(err.Error(), "lever up --fresh") {
					t.Fatalf("err = %v, want a refusal naming %q and both fixes", err, tc.wantErr)
				}
				if f.Called(proc.ArgvContains("resume")) {
					t.Fatal("a resume ran although its container cannot be recreated")
				}
				return
			}
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if tc.wantLog == "" {
				// (The inspect fakes stay unreadable after the resume, so
				// warnManagerTreeMounts may warn; that is not this check.)
				if strings.Contains(joined, "no longer") {
					t.Fatalf("no stale-mount warning expected, got %q", joined)
				}
				return
			}
			if !strings.Contains(joined, "warning:") || !strings.Contains(joined, tc.wantLog) || !strings.Contains(joined, "lever up --fresh") {
				t.Fatalf("want a warning mentioning %q and the fix, got %q", tc.wantLog, joined)
			}
		})
	}
}

func TestManagerStaleTreeMounts(t *testing.T) {
	tree := t.TempDir()
	for _, d := range []string{"a/tools", "kb", "w"} {
		if err := os.MkdirAll(filepath.Join(tree, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	want := []config.TreeMount{{Rel: "a"}, {Rel: "a/tools", ReadOnly: true}}
	got := []jail.Mount{
		{Source: "/lever", Destination: "/workspace", RW: true},
		{Source: "/lever/a", Destination: "/workspace/a", RW: true},
		{Source: "/lever/a/tools", Destination: "/workspace/a/tools"},
		{Source: "/lever/kb", Destination: "/workspace/kb"},
		{Source: "/lever/w", Destination: "/workspace/w", RW: true},
		{Source: "/lever/gone", Destination: "/workspace/gone"},
		{Source: "/elsewhere/x", Destination: "/workspace/x"},       // not lever's shape
		{Source: "/lever/../etc", Destination: "/workspace/../etc"}, // not a clean path
		{Source: "/lever/tmp", Destination: "/tmp"},                 // outside the workspace
	}
	// A dropped dir replaced by a symbolic link to a missing target is gone
	// too (lever does not follow links on the host).
	if err := os.Symlink(filepath.Join(tree, "nowhere"), filepath.Join(tree, "dangling")); err != nil {
		t.Fatal(err)
	}
	got = append(got, jail.Mount{Source: "/lever/dangling", Destination: "/workspace/dangling"})
	s := ManagerStaleTreeMounts("/lever", tree, want, got)
	if !reflect.DeepEqual(s.Gone, []string{"dangling", "gone"}) || !reflect.DeepEqual(s.DroppedReadOnly, []string{"kb"}) || !reflect.DeepEqual(s.DroppedPins, []string{"w"}) {
		t.Fatalf("stale = %+v", s)
	}
	if !strings.Contains(s.Fix(), "recreate each missing directory") {
		t.Fatalf("fix with a gone dir = %q", s.Fix())
	}
	s.Gone = nil
	if !strings.Contains(s.Fix(), "keep these directories") || !strings.Contains(s.String(), `"kb" still mounted read-only`) || !strings.Contains(s.String(), `"w" still pinned`) {
		t.Fatalf("dropped only: %q / %q", s, s.Fix())
	}
	if !ManagerStaleTreeMounts("/lever", tree, want, got[:3]).Empty() {
		t.Fatal("the current plan alone is not stale")
	}
	// Paths are quoted for the terminal, cut to a bound, and the list is
	// capped; a leading "/" after the workspace prefix is not lever's shape.
	var many []string
	for i := range maxStalePaths + 3 {
		many = append(many, fmt.Sprintf("d%d", i))
	}
	long := (StaleTreeMounts{Gone: append([]string{strings.Repeat("x", 500)}, many...)}).String()
	if !strings.Contains(long, "and 4 more") || strings.Contains(long, strings.Repeat("x", maxStalePathBytes+1)) {
		t.Fatalf("unbounded: %q", long)
	}
	if _, ok := treeSelfMount("/lever", jail.Mount{Source: "/lever/etc", Destination: "/workspace//etc"}); ok {
		t.Fatal("a doubled slash after the workspace prefix must not count as a tree mount")
	}
	// Paths are sanitized for the terminal.
	if str := (StaleTreeMounts{Gone: []string{"x\x1b[2J"}}).String(); strings.Contains(str, "\x1b") {
		t.Fatalf("unsanitized: %q", str)
	}
}

// A symbolic link anywhere on a mounted path counts as gone without being
// followed on the host, even one to an existing directory, which an agent
// could aim at a path whose stat blocks (macOS autofs /net/<host>/x) or at
// anything a resume would then mount into the manager.
func TestManagerStaleTreeMountsDoesNotFollowLinks(t *testing.T) {
	tree := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(tree, "kb")); err != nil {
		t.Fatal(err)
	}
	// An intermediate component replaced by a link: the leaf exists through
	// it, but the walk stops at the link.
	if err := os.MkdirAll(filepath.Join(outside, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(tree, "a")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(tree, "real", "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	want := []config.TreeMount{{Rel: "real/dir", ReadOnly: true}}
	got := []jail.Mount{
		{Source: "/lever/kb", Destination: "/workspace/kb"},
		{Source: "/lever/a/tools", Destination: "/workspace/a/tools"},
		{Source: "/lever/real/dir", Destination: "/workspace/real/dir"},
	}
	s := ManagerStaleTreeMounts("/lever", tree, want, got)
	if !reflect.DeepEqual(s.Gone, []string{"a/tools", "kb"}) || len(s.DroppedReadOnly) != 0 {
		t.Fatalf("stale = %+v", s)
	}
	if !strings.Contains(s.String(), "replaced by a symbolic link") || !strings.Contains(s.Fix(), "replace a symbolic link") {
		t.Fatalf("wording: %q / %q", s, s.Fix())
	}
}

// A kept manager that lacks the mounts also names the broker tools held
// back for it: their program sits in the protected directory.
func TestStartManagerWarnsAboutToolsOnReadOnly(t *testing.T) {
	dir, _ := readOnlyConfig(t, true)
	if err := os.WriteFile(filepath.Join(dir, "workspace", "assistant", "tools", "asst"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, config.CanonicalName)
	body := "name: hello\nbackend: orbstack\ntree: workspace\nbroker:\n  llm_auth: subscription\n  tools:\n" +
		"    - {name: asst, backend: 127.0.0.1:3201, operations: [{name: read}], command: [workspace/assistant/tools/asst]}\n" +
		"manager:\n  image: img\n  read_only:\n    - assistant/tools\n"
	if err := os.WriteFile(cfg, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	app, err := config.Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	jp := JailPath(app.Tree, app.Tree, "")
	var logs []string
	f := scionOKRunner()
	deps := Deps{
		Scion: scion.New(&agentLifecycleRunner{FakeRunner: f, slug: app.Name, initPhase: "suspended", initContainerStatus: "stopped"}, scion.Options{}),
		Log:   func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
		InspectContainerMounts: func(context.Context, string) ([]jail.Mount, error) {
			return []jail.Mount{{Source: jp, Destination: "/workspace", RW: true}}, nil
		},
		CheckLiveMounts: func(context.Context, string, []jail.LiveMount) ([]jail.LiveMountProblem, error) { return nil, nil },
	}
	if err := runApply(app, deps); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if joined := strings.Join(logs, "\n"); !strings.Contains(joined, "does not start tool(s) asst") {
		t.Fatalf("want the held tool named, got %q", joined)
	}
}

// scion's read-only mount of its project configuration has the shape of a
// lever self-mount but is scion's: never a dropped mount, still gone when
// the directory is.
func TestManagerStaleTreeMountsScionConfig(t *testing.T) {
	tree := t.TempDir()
	scionMount := jail.Mount{Source: "/lever/.scion", Destination: "/workspace/.scion"}
	got := []jail.Mount{{Source: "/lever", Destination: "/workspace", RW: true}, scionMount}
	if s := ManagerStaleTreeMounts("/lever", tree, nil, got); !reflect.DeepEqual(s.Gone, []string{".scion"}) || len(s.DroppedReadOnly) != 0 {
		t.Fatalf("no .scion on the host: %+v", s)
	}
	if err := os.Mkdir(filepath.Join(tree, ".scion"), 0o755); err != nil {
		t.Fatal(err)
	}
	if s := ManagerStaleTreeMounts("/lever", tree, nil, got); !s.Empty() {
		t.Fatalf("scion's own mount read as stale: %+v", s)
	}
	if g := ManagerTreeMountGaps("/lever", ScionConfigPlan(), got); !g.Empty() {
		t.Fatalf("gaps %+v", g)
	}
	if g := ManagerTreeMountGaps("/lever", ScionConfigPlan(), got[:1]); !reflect.DeepEqual(g.Missing, []string{".scion"}) {
		t.Fatalf("gaps without the mount %+v", g)
	}
}

// A manager without scion's read-only mount of the tree's .scion is named
// after every bring-up, the check reading the guest's view too.
func TestWarnScionConfigMount(t *testing.T) {
	ws := jail.Mount{Source: "/lever", Destination: "/workspace", RW: true}
	ro := jail.Mount{Source: "/lever/.scion", Destination: "/workspace/.scion"}
	for _, tc := range []struct {
		name     string
		scionDir bool
		mounts   []jail.Mount
		live     []jail.LiveMountProblem
		liveErr  error
		want     string
	}{
		{"held", true, []jail.Mount{ws, ro}, nil, nil, ""},
		{"no .scion directory", false, []jail.Mount{ws}, nil, nil, ""},
		{"missing", true, []jail.Mount{ws}, nil, nil, "lacks scion's read-only mount"},
		{"read-write", true, []jail.Mount{ws, {Source: "/lever/.scion", Destination: "/workspace/.scion", RW: true}}, nil, nil, "mounted read-write"},
		{"writable live", true, []jail.Mount{ws, ro}, []jail.LiveMountProblem{{Target: "/workspace/.scion", Reason: jail.LiveMountWritable}}, nil, "mounted read-write"},
		{"live check fails", true, []jail.Mount{ws, ro}, nil, errors.New("boom"), "could not check"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := &config.App{Name: "hello", Tree: t.TempDir()}
			if tc.scionDir {
				if err := os.Mkdir(filepath.Join(app.Tree, ".scion"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			var logs []string
			r := &run{app: app, d: Deps{
				Log:                    func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
				InspectContainerMounts: func(context.Context, string) ([]jail.Mount, error) { return tc.mounts, nil },
				CheckLiveMounts: func(context.Context, string, []jail.LiveMount) ([]jail.LiveMountProblem, error) {
					return tc.live, tc.liveErr
				},
			}}
			r.warnScionConfigMount(context.Background(), "/lever")
			got := strings.Join(logs, "\n")
			if tc.want == "" && got != "" || !strings.Contains(got, tc.want) {
				t.Fatalf("logs %q, want %q", got, tc.want)
			}
		})
	}
}
