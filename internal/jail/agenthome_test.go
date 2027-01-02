package jail

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/proc"
)

// realDir is dir with every symbolic link resolved (TMPDIR may hold one).
func realDir(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func runScript(t *testing.T, env map[string]string, script string, args ...string) (proc.Result, error) {
	t.Helper()
	return proc.RealRunner{}.Run(context.Background(), env, "sh", append([]string{"-c", script, "_"}, args...)...)
}

func TestResolveInTreeScriptWithRealShell(t *testing.T) {
	tree := realDir(t)
	outside := realDir(t)
	for _, d := range []string{"workers/a", "-dash"} {
		if err := os.MkdirAll(filepath.Join(tree, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Symlink(outside, filepath.Join(tree, "workers", "out")))
	must(os.Symlink(filepath.Join(tree, "workers", "a"), filepath.Join(tree, "workers", "in")))
	must(os.Symlink("..", filepath.Join(tree, "workers", "up")))
	must(os.WriteFile(filepath.Join(tree, "file"), nil, 0o644))

	for rel, want := range map[string]string{
		"workers/a":  filepath.Join(tree, "workers", "a"),
		"workers/in": filepath.Join(tree, "workers", "a"), // a link inside the tree stays inside
		"-dash":      filepath.Join(tree, "-dash"),
		"workers/up": tree,
	} {
		res, err := runScript(t, nil, resolveInTreeScript, tree, rel)
		if err != nil || res.Stdout != want {
			t.Errorf("%s: %q, %v; want %q", rel, res.Stdout, err, want)
		}
	}
	for rel, code := range map[string]int{
		"workers/out": homeExitEscapes,
		"missing":     homeExitNoDir,
		"file":        homeExitNoDir,
	} {
		res, err := runScript(t, nil, resolveInTreeScript, tree, rel)
		if err == nil || res.Code != code {
			t.Errorf("%s: code %d, %v; want %d", rel, res.Code, err, code)
		}
	}
	if res, _ := runScript(t, nil, resolveInTreeScript, filepath.Join(tree, "nope"), "x"); res.Code != homeExitNoTree {
		t.Errorf("missing tree: code %d", res.Code)
	}
}

func TestResolveInTreeMapsExits(t *testing.T) {
	ctx := context.Background()
	r := codeRunner{res: proc.Result{Code: homeExitEscapes}, calls: new([]string)}
	if _, err := ResolveInTree(ctx, r, "/lever", "workers/a"); !errors.Is(err, ErrEscapesTree) {
		t.Fatalf("exit 20 = %v", err)
	}
	if !strings.Contains((*r.calls)[0], "_ /lever workers/a") {
		t.Fatalf("argv = %q", (*r.calls)[0])
	}
	for _, bad := range [][2]string{
		{"/lever", "../x"}, {"/lever", "/abs"}, {"/lever", "a/../b"}, {"/lever", "a\nb"}, {"/lever", ""},
		{"lever", "a"}, {"/", "a"}, {"/lever/", "a"},
	} {
		if _, err := ResolveInTree(ctx, r, bad[0], bad[1]); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if len(*r.calls) != 1 {
		t.Fatal("a refused path reached the guest")
	}
	fr := proc.NewFakeRunner()
	fr.Script("timeout", proc.Result{Stdout: "relative/path"})
	if _, err := ResolveInTree(ctx, fr, "/lever", "a"); err == nil {
		t.Fatal("a relative answer accepted")
	}
}

func TestEnsureAgentHomeScriptWithRealShell(t *testing.T) {
	base := realDir(t)
	root := filepath.Join(base, ".lever", "agents", "proj")
	res, err := runScript(t, nil, ensureAgentHomeScript, root, "w")
	want := filepath.Join(root, "w", "home")
	if err != nil || res.Stdout != want {
		t.Fatalf("ensure = %q, %v (%s)", res.Stdout, err, res.Stderr)
	}
	for _, d := range []string{filepath.Join(base, ".lever"), filepath.Join(base, ".lever", "agents"), root, filepath.Join(root, "w"), want} {
		if got := mode(t, d).Perm(); got != 0o700 {
			t.Errorf("%s mode %o", d, got)
		}
	}
	// Again: an existing home is fine, and a loosened root is tightened.
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if res, err := runScript(t, nil, ensureAgentHomeScript, root, "w"); err != nil || res.Stdout != want {
		t.Fatalf("second ensure = %q, %v", res.Stdout, err)
	}
	if got := mode(t, root).Perm(); got != 0o700 {
		t.Errorf("root mode %o after a second ensure", got)
	}
	// A home that is a link (to anywhere) is refused.
	elsewhere := realDir(t)
	if err := os.Symlink(elsewhere, filepath.Join(root, "x")); err != nil {
		t.Fatal(err)
	}
	if res, err := runScript(t, nil, ensureAgentHomeScript, root, "x"); err == nil {
		t.Fatalf("a linked agent directory accepted: %q", res.Stdout)
	}
	if err := os.MkdirAll(filepath.Join(root, "y"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(root, "y", "home")); err != nil {
		t.Fatal(err)
	}
	if res, err := runScript(t, nil, ensureAgentHomeScript, root, "y"); err == nil || res.Code != homeExitNotOwned {
		t.Fatalf("a linked home: code %d, %v", res.Code, err)
	}
	// A root reached through a link is refused.
	link := filepath.Join(base, "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	if res, err := runScript(t, nil, ensureAgentHomeScript, link, "w"); err == nil {
		t.Fatalf("a linked root accepted: %q", res.Stdout)
	}
}

func TestEnsureAgentHomeChecks(t *testing.T) {
	ctx := context.Background()
	fr := proc.NewFakeRunner()
	fr.Script("timeout", proc.Result{Stdout: "/home/u/.lever/agents/p/w/home"})
	h, err := EnsureAgentHome(ctx, fr, "/home/u/.lever/agents/p", "w")
	if err != nil || h != "/home/u/.lever/agents/p/w/home" {
		t.Fatalf("EnsureAgentHome = %q, %v", h, err)
	}
	if got := guestArgs(t, fr.Calls[0]); got[2] != ensureAgentHomeScript || got[4] != "/home/u/.lever/agents/p" || got[5] != "w" {
		t.Fatalf("argv = %q", got)
	}
	for _, bad := range [][2]string{{"/home/u/.lever/agents/p", "../w"}, {"rel", "w"}, {"/", "w"}, {"/a/../b", "w"}, {"/a\n", "w"}} {
		if _, err := EnsureAgentHome(ctx, fr, bad[0], bad[1]); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	fr.Script("timeout", proc.Result{Stdout: "/elsewhere"})
	if _, err := EnsureAgentHome(ctx, fr, "/home/u/.lever/agents/p", "w"); err == nil {
		t.Fatal("another resolved path accepted")
	}
	r := codeRunner{res: proc.Result{Code: homeExitMoved}, calls: new([]string)}
	if _, err := EnsureAgentHome(ctx, r, "/home/u/.lever/agents/p", "w"); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("exit 23 = %v", err)
	}
}

// fakePodmanBin puts a podman on PATH whose "unshare" runs the rest of its
// argv, so the removal script can be run without podman.
func fakePodmanBin(t *testing.T) map[string]string {
	t.Helper()
	bin := t.TempDir()
	script := "#!/bin/sh\n[ \"$1\" = unshare ] || exit 99\nshift\nexec \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "podman"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return map[string]string{"PATH": bin + ":" + os.Getenv("PATH")}
}

func TestRemoveAgentHomeScriptWithRealShell(t *testing.T) {
	env := fakePodmanBin(t)
	base := realDir(t)
	root := filepath.Join(base, "agents", "proj")
	if err := os.MkdirAll(filepath.Join(root, "w", "home", ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(root, "other", "home")
	if err := os.MkdirAll(keep, 0o700); err != nil {
		t.Fatal(err)
	}
	// A link in the home to a file outside is removed, not followed.
	victim := filepath.Join(base, "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(base, filepath.Join(root, "w", "home", "escape")); err != nil {
		t.Fatal(err)
	}
	if res, err := runScript(t, env, removeAgentHomeScript, root, "w"); err != nil {
		t.Fatalf("remove: %v (%s)", err, res.Stderr)
	}
	if _, err := os.Lstat(filepath.Join(root, "w")); !os.IsNotExist(err) {
		t.Fatalf("agent dir still there: %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("another agent's home went: %v", err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Fatal("followed a link out of the home")
	}
	// Nothing to remove, or no root at all, is fine.
	for _, r := range []string{root, filepath.Join(base, "none")} {
		if res, err := runScript(t, env, removeAgentHomeScript, r, "w"); err != nil {
			t.Fatalf("remove of nothing in %s: %v (%s)", r, err, res.Stderr)
		}
	}
	// A root reached through a link removes nothing.
	link := filepath.Join(base, "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	if res, err := runScript(t, env, removeAgentHomeScript, link, "other"); err == nil || res.Code != homeExitMoved {
		t.Fatalf("a linked root: code %d, %v", res.Code, err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatal("removed through a linked root")
	}
	// A removal that leaves the directory is not done.
	failing := t.TempDir()
	if err := os.WriteFile(filepath.Join(failing, "podman"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if res, err := runScript(t, map[string]string{"PATH": failing + ":" + os.Getenv("PATH")}, removeAgentHomeScript, root, "other"); err == nil || res.Code != homeExitLeft {
		t.Fatalf("an unconfirmed removal: code %d, %v", res.Code, err)
	}
}

func TestRemoveAgentHomeArgv(t *testing.T) {
	fr := proc.NewFakeRunner()
	fr.Script("timeout", proc.Result{})
	if err := RemoveAgentHome(context.Background(), fr, "/home/u/.lever/agents/p", "w"); err != nil {
		t.Fatal(err)
	}
	got := guestArgs(t, fr.Calls[0])
	if got[2] != removeAgentHomeScript || got[4] != "/home/u/.lever/agents/p" || got[5] != "w" {
		t.Fatalf("argv = %q", got)
	}
	if !strings.Contains(removeAgentHomeScript, "podman unshare rm -rf -- ") {
		t.Fatal("the removal must go through podman unshare")
	}
	for _, bad := range [][2]string{{"/r", ".."}, {"/r", "a/b"}, {"/", "w"}, {"r", "w"}} {
		if err := RemoveAgentHome(context.Background(), fr, bad[0], bad[1]); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if len(fr.Calls) != 1 {
		t.Fatal("a refused removal reached the guest")
	}
}

func TestContainerMountsFromTree(t *testing.T) {
	plan := map[string]string{"/workspace": "work/w1", "/shared/docs": "shared/docs"}
	miDocs := "511 500 0:60 /shared/docs /shared/docs ro - virtiofs mac rw\n"
	cases := []struct {
		name string
		r    liveRunner
		want []LiveMountProblem
		err  error // nil = no error expected; errLiveMounts = any error
	}{
		{"as planned", liveRunner{pids: []string{"4242"}, mountinfo: miRoot + miWorker + miDocs, guest: miGuestTree}, nil, nil},
		// A parent was a link when podman bound the workspace: the kernel
		// records the resolved root.
		{"bound through a link", liveRunner{pids: []string{"4242"}, mountinfo: miRoot + "510 500 0:60 /other/w1 /workspace rw - virtiofs mac rw\n" + miDocs, guest: miGuestTree},
			[]LiveMountProblem{{"/workspace", LiveMountElsewhere}}, nil},
		{"from another device", liveRunner{pids: []string{"4242"}, mountinfo: miRoot + "510 500 0:70 /work/w1 /workspace rw - tmpfs tmpfs rw\n" + miDocs, guest: miGuestTree},
			[]LiveMountProblem{{"/workspace", LiveMountElsewhere}}, nil},
		// A directory whose name differs only in case is another
		// directory on a case-sensitive file system: compared exactly.
		{"another case", liveRunner{pids: []string{"4242"}, mountinfo: miRoot + "510 500 0:60 /work/W1 /workspace rw - virtiofs mac rw\n" + miDocs, guest: miGuestTree},
			[]LiveMountProblem{{"/workspace", LiveMountElsewhere}}, nil},
		{"a deeper directory", liveRunner{pids: []string{"4242"}, mountinfo: miRoot + "510 500 0:60 /work/w1/sub /workspace rw - virtiofs mac rw\n" + miDocs, guest: miGuestTree},
			[]LiveMountProblem{{"/workspace", LiveMountElsewhere}}, nil},
		{"missing", liveRunner{pids: []string{"4242"}, mountinfo: miRoot + miWorker, guest: miGuestTree},
			[]LiveMountProblem{{"/shared/docs", LiveMountMissing}}, nil},
		{"share root below the device root", liveRunner{pids: []string{"4242"}, mountinfo: miRoot + "510 500 0:60 /Users/me/tree/work/w1 /workspace rw - virtiofs mac rw\n" + "511 500 0:60 /Users/me/tree/shared/docs /shared/docs rw - virtiofs mac rw\n",
			guest: "30 1 0:60 /Users/me/tree /lever rw - virtiofs mac rw\n"}, nil, nil},
		{"no tree mount in the guest", liveRunner{pids: []string{"4242"}, mountinfo: miRoot + miWorker + miDocs, guest: "30 1 0:60 / /other rw - virtiofs mac rw\n"}, nil, errLiveMounts},
		{"not running", liveRunner{pids: []string{"0"}, mountinfo: miRoot, guest: miGuestTree}, nil, ErrContainerNotRunning},
		{"pid changed", liveRunner{pids: []string{"4242", "4343"}, mountinfo: miRoot + miWorker + miDocs, guest: miGuestTree}, nil, errLiveMounts},
		{"nested namespace", liveRunner{pids: []string{"4242"}, mountinfo: miRoot + miWorker + miDocs, guest: miGuestTree, ns: []string{nsNested}}, nil, ErrForeignNamespace},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := tc.r
			got, err := ContainerMountsFromTree(context.Background(), &r, "lever--w1", "/lever", plan)
			switch {
			case tc.err == nil && err != nil:
				t.Fatalf("unexpected error %v", err)
			case tc.err != nil && !errors.Is(err, tc.err):
				t.Fatalf("error = %v, want %v", err, tc.err)
			case tc.err == nil && !slices.Equal(got, tc.want):
				t.Fatalf("problems = %+v, want %+v", got, tc.want)
			}
			if r.unbounded {
				t.Fatal("every guest read must run under the guest's timeout")
			}
		})
	}
	r := &liveRunner{pids: []string{"4242"}, mountinfo: miRoot + miWorker, guest: miGuestTree}
	for _, bad := range []struct {
		ref, tree string
		plan      map[string]string
	}{
		{"--all", "/lever", plan}, {"c", "lever", plan}, {"c", "/", plan}, {"c", "/lever", nil},
		{"c", "/lever", map[string]string{"/w": "../x"}}, {"c", "/lever", map[string]string{"w": "x"}},
	} {
		if _, err := ContainerMountsFromTree(context.Background(), r, bad.ref, bad.tree, bad.plan); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
	if len(r.calls) != 0 {
		t.Fatal("a refused check reached the guest")
	}
}

func TestCheckCharDeviceScriptWithRealShell(t *testing.T) {
	if _, err := os.Stat("/dev/null"); err != nil {
		t.Skip("no /dev/null")
	}
	d := realDir(t)
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Symlink("/dev/null", filepath.Join(d, "link")))
	must(os.WriteFile(filepath.Join(d, "file"), nil, 0o644))
	must(os.Symlink("/dev", filepath.Join(d, "devlink")))
	if res, err := runScript(t, nil, checkCharDeviceScript, "/dev/null"); err != nil {
		t.Fatalf("/dev/null: %v (exit %d)", err, res.Code)
	}
	for p, code := range map[string]int{
		filepath.Join(d, "link"):         homeExitMoved,   // the device through a link
		filepath.Join(d, "devlink/null"): homeExitMoved,   // a link on the way
		filepath.Join(d, "file"):         homeExitNotChar, // a regular file
		filepath.Join(d, "missing"):      homeExitNotChar,
		filepath.Join(d, "no/such"):      homeExitNoDir,
	} {
		if res, _ := runScript(t, nil, checkCharDeviceScript, p); res.Code != code {
			t.Errorf("%s: exit %d, want %d", p, res.Code, code)
		}
	}
}

func TestCheckCharDeviceChecks(t *testing.T) {
	ctx := context.Background()
	r := codeRunner{res: proc.Result{Code: homeExitNotChar}, calls: new([]string)}
	err := CheckCharDevice(ctx, r, "/dev/kvm")
	if err == nil || !strings.Contains(err.Error(), "not a character device") {
		t.Fatalf("exit 26 = %v", err)
	}
	if !strings.Contains((*r.calls)[0], "_ /dev/kvm") {
		t.Fatalf("argv = %q", (*r.calls)[0])
	}
	for _, bad := range []string{"", "dev/kvm", "/", "/dev/../kvm", "/dev/kvm/", "/dev/k\nvm"} {
		if err := CheckCharDevice(ctx, r, bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if len(*r.calls) != 1 {
		t.Fatal("a refused path reached the guest")
	}
	ok := codeRunner{res: proc.Result{}, calls: new([]string)}
	if err := CheckCharDevice(ctx, ok, "/dev/kvm"); err != nil {
		t.Fatalf("a character device refused: %v", err)
	}
}

func TestCheckUsableDeviceScriptWithRealShell(t *testing.T) {
	if res, err := runScript(t, nil, checkUsableDeviceScript, "/dev/null"); err != nil {
		t.Fatalf("/dev/null: %v (exit %d)", err, res.Code)
	}
	f := filepath.Join(realDir(t), "file")
	if err := os.WriteFile(f, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if res, _ := runScript(t, nil, checkUsableDeviceScript, f); res.Code != homeExitNotChar {
		t.Errorf("a file: exit %d", res.Code)
	}
	// /dev/mem is root's alone; root reads and writes anything.
	if fi, err := os.Stat("/dev/mem"); err == nil && fi.Mode().Perm()&0o006 == 0 && os.Getuid() != 0 {
		if res, _ := runScript(t, nil, checkUsableDeviceScript, "/dev/mem"); res.Code != homeExitNoAccess {
			t.Errorf("/dev/mem: exit %d", res.Code)
		}
	}
	r := codeRunner{res: proc.Result{Code: homeExitNoAccess}, calls: new([]string)}
	if err := CheckUsableCharDevice(context.Background(), r, "/dev/kvm"); err == nil || !strings.Contains(err.Error(), "may not read and write") {
		t.Fatalf("exit 27 = %v", err)
	}
}
