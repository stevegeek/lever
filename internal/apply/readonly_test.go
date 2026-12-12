package apply

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/jail"
)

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

// The second check: the old manager is still running during the first one
// and can swap the tree until the --fresh delete removes it. A swap made in
// that window is refused right before the create.
func TestFreshRechecksReadOnlyBeforeCreate(t *testing.T) {
	dir, app := readOnlyConfig(t, true)
	tools := filepath.Join(dir, "workspace", "assistant", "tools")
	fm := newFakeManager(app.Name, "running")
	d := managerDeps(Deps{}, fm)
	d.ManagerRecord = func() (bool, bool, error) {
		present, fresh, err := fm.record()
		if !present { // the delete has run: swap the directory for a link
			_ = os.Remove(tools)
			_ = os.Symlink(t.TempDir(), tools)
		}
		return present, fresh, err
	}
	_, err := EnsureManager(context.Background(), app, d, ManagerRequest{Intent: ManagerFresh, TicketDeferred: true})
	if err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("want the pre-create check to refuse the swapped path, got %v", err)
	}
	if got := fm.called(); got != "delete" {
		t.Fatalf("verbs %q: no ticket and no create over a swapped path", got)
	}
}

// A manager kept running may predate the config's read_only, or a protected
// dir may have been replaced on the host since its start: apply warns
// (never fails) and says how to fix it.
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
			var refs []string
			var mu sync.Mutex
			deps := Deps{
				ManagerVerbs: newFakeManager(app.Name, "running"),
				Log:          func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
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
			if tc.inspect != nil && len(refs) != 1 {
				t.Fatalf("inspected %q, want the kept manager's container once", refs)
			}
			for _, ref := range refs {
				if ref != jail.ContainerName(path.Base(jp), "hello") {
					t.Fatalf("inspected %q, want the manager container by name", refs)
				}
			}
		})
	}
	// A manager this run started is not probed: podman's start checked the
	// mounts it was given, from the config.
	for _, phase := range []string{"", "suspended", "error"} {
		probed := false
		deps := Deps{
			ManagerVerbs: newFakeManager(app.Name, phase),
			InspectContainerMounts: func(context.Context, string) ([]jail.Mount, error) {
				probed = true
				return nil, nil
			},
		}
		if err := runApply(app, deps); err != nil {
			t.Fatalf("%q: Run: %v", phase, err)
		}
		if probed {
			t.Fatalf("%q: a manager this run started must not be probed", phase)
		}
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
	deps := Deps{
		ManagerVerbs: newFakeManager(app.Name, "running"),
		Log:          func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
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
