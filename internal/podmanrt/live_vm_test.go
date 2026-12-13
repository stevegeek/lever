//go:build integration

package podmanrt

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/jail"
	"github.com/stevegeek/lever/internal/proc"
)

// TestPodmanRuntimeLiveInRealGuest drives the podman runtime's verbs against
// real rootless podman in a lever-provisioned guest: the jail's fixed
// scripts, keep-id ownership, the env file, the post-start mount check
// (guest perl and mountinfo) and every podman argv meet the real thing.
//
// The image is LEVER_PODMANRT_IMAGE (already in the guest, with sh and
// tmux; the Lever agent image will do) with two scripts on top: a stand-in
// for lever-agent init, which records start.json and starts a fake Claude
// in tmux session scion, and that fake Claude, which writes a transcript and
// appends every line it reads to /home/scion/fake-claude.log. The stand-in
// goes once package 3's lever-agent init can boot without a broker.
//
// The tree must be the guest mount point of a host directory, as Lever's
// tree is, since the post-start check reads the tree's own mount.
//
// Gated behind the integration tag and skipped unless all are set:
//
//	LEVER_PODMANRT_VM_PREFIX='limactl,shell,<vm>' \
//	LEVER_PODMANRT_IMAGE=lever.local/lever-claude-slim:amd64 \
//	LEVER_PODMANRT_TREE_HOST=<host tree dir> LEVER_PODMANRT_TREE_GUEST=/lever \
//	  go test -tags integration ./internal/podmanrt/ -run TestPodmanRuntimeLiveInRealGuest -v
//
// It then runs the manager's cases (liveManager): a manager record over
// the whole tree with a read-only entry, its pin and a worker pin.
//
// It makes a podmanrt-e2e-* scratch directory in the tree, an image and
// containers named lever-podmanrt-e2e-* / pmrte2e*--*, and a homes root
// under the run user's ~/.lever/agents/pmrte2e*, and removes them all at
// the end.
func TestPodmanRuntimeLiveInRealGuest(t *testing.T) {
	prefix, base := os.Getenv("LEVER_PODMANRT_VM_PREFIX"), os.Getenv("LEVER_PODMANRT_IMAGE")
	hostTree, tree := os.Getenv("LEVER_PODMANRT_TREE_HOST"), os.Getenv("LEVER_PODMANRT_TREE_GUEST")
	if prefix == "" || base == "" || hostTree == "" || tree == "" {
		t.Skip("set LEVER_PODMANRT_VM_PREFIX (e.g. 'limactl,shell,<vm>'), LEVER_PODMANRT_IMAGE (an image in the guest with sh and tmux), " +
			"LEVER_PODMANRT_TREE_HOST and LEVER_PODMANRT_TREE_GUEST (the tree's host directory and its guest mount point)")
	}
	if !regexp.MustCompile(`^/[A-Za-z0-9/._-]*$`).MatchString(tree) {
		t.Fatalf("LEVER_PODMANRT_TREE_GUEST %q must be an absolute path of [A-Za-z0-9/._-]", tree)
	}
	if !imageRE.MatchString(base) {
		t.Fatalf("LEVER_PODMANRT_IMAGE %q is not an image reference", base)
	}
	pre := strings.Split(prefix, ",")
	guest := func(script string) (proc.Result, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		argv := append(append([]string{}, pre...), "sh", "-s")
		return proc.RealRunner{}.RunStdin(ctx, strings.NewReader("set -eu\nexport XDG_RUNTIME_DIR=/run/user/$(id -u)\n"+script), nil, argv[0], argv[1:]...)
	}
	sh := func(script string) string {
		t.Helper()
		res, err := guest(script)
		if err != nil {
			t.Fatalf("guest script failed: %v\nstdout: %s\nstderr: %s\nscript:\n%s", err, res.Stdout, res.Stderr, script)
		}
		return strings.TrimSpace(res.Stdout)
	}

	suffix := randHex(t, 3)
	project := "pmrte2e" + suffix
	image := "localhost/lever-podmanrt-e2e-" + suffix
	instance := randHex(t, 16)
	const token = "fake-oauth-token-for-the-live-test"

	uid := sh("id -u")
	jr := jail.New(jail.Config{Host: proc.RealRunner{}, Prefix: pre, UID: uid})
	ctx := context.Background()
	home, err := ResolveGuestHome(ctx, jr)
	if err != nil {
		t.Fatal(err)
	}
	hostScratch, err := os.MkdirTemp(hostTree, "podmanrt-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	scratch := filepath.Base(hostScratch)
	t.Cleanup(func() {
		if err := os.RemoveAll(hostScratch); err != nil {
			t.Logf("cleanup: %v", err)
		}
	})
	homes := filepath.Join(home, ".lever", "agents", project)
	t.Cleanup(func() {
		for _, step := range []string{
			"podman ps -aq --filter label=" + LabelInstance + "=" + instance + " | xargs -r podman rm -f -t 0",
			"podman rmi -f " + image,
			"[ ! -e '" + homes + "' ] || podman unshare rm -rf -- '" + homes + "'",
			"rm -rf -- \"$XDG_RUNTIME_DIR/lever/tickets/w1\" \"$XDG_RUNTIME_DIR/lever/tickets/w2\" \"$XDG_RUNTIME_DIR/lever/env/w1.env\"",
		} {
			if res, err := guest(step + " >/dev/null"); err != nil {
				t.Logf("cleanup in the guest (%s): %v: %s", step, err, res.Stderr)
			}
		}
	})
	t.Logf("guest: %s", sh("uname -r; podman --version; echo home="+home))
	if sh("podman run --rm --pull=never --entrypoint sh "+base+" -c 'command -v tmux >/dev/null && echo yes || echo no'") != "yes" {
		t.Fatalf("%s has no tmux", base)
	}

	sh(`d=$(mktemp -d)
trap 'rm -rf "$d"' EXIT
cat > "$d/lever-agent" <<'EOF'
#!/bin/sh
# Stand-in for lever-agent init (stage 2 package 3).
[ "$1" = init ] || exit 2
[ -r /run/lever/start.json ] || exit 3
cp /run/lever/start.json "$HOME/last-start.json"
echo "$(id -u):$(id -g)" > "$HOME/init-id"
printf '%s' "${#CLAUDE_CODE_OAUTH_TOKEN}" > "$HOME/token-len"
tmux -f /dev/null new-session -d -s scion -n agent /usr/local/bin/fake-claude || exit 4
trap 'tmux kill-server 2>/dev/null; exit 0' TERM INT
while tmux has-session -t scion 2>/dev/null; do sleep 1 & wait $!; done
EOF
cat > "$d/fake-claude" <<'EOF'
#!/bin/sh
stty -icanon -isig -echo
mkdir -p "$HOME/.claude/projects/-workspace"
echo '{"type":"start"}' >> "$HOME/.claude/projects/-workspace/fake.jsonl"
printf '> '
while IFS= read -r l; do printf '%s\n' "$l" >> "$HOME/fake-claude.log"; done
exec sleep 1000000
EOF
cat > "$d/Containerfile" <<'EOF'
FROM ` + base + `
USER root
COPY --chmod=755 lever-agent fake-claude /usr/local/bin/
EOF
podman build --pull=never -q -t ` + image + ` "$d" >/dev/null`)
	if err := os.MkdirAll(filepath.Join(hostScratch, "workers", "w1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc", filepath.Join(hostScratch, "escape")); err != nil {
		t.Fatal(err)
	}

	st, err := OpenStore(filepath.Join(t.TempDir(), "agents.json"), filepath.Join(t.TempDir(), "agents.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Update(func(f *File) error { f.Migration = MigrationDone; return nil }); err != nil {
		t.Fatal(err)
	}
	r, err := New(Config{
		Runner: jr, Store: st, InstanceID: instance, Project: project, Tree: tree, UID: uid, GuestHome: home,
		LockDir: t.TempDir(), InstructionsDir: t.TempDir(),
		Credential: func() (string, error) { return token, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	agentHome := r.HomeDir("w1")
	cname := ContainerName(project, "w1")
	envGone := func() {
		t.Helper()
		if sh("[ -e "+r.EnvFile("w1")+" ] && echo present || echo gone") != "gone" {
			t.Fatal("the env file is still there after the start")
		}
	}
	phase := func() string {
		t.Helper()
		agents, err := r.List(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range agents {
			if a.Slug == "w1" {
				return a.Phase
			}
		}
		return ""
	}
	waitPhase := func(want string) {
		t.Helper()
		deadline := time.Now().Add(90 * time.Second)
		for {
			got := phase()
			if got == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("phase %q, want %q; container: %s", got, want,
					sh("podman ps -a --filter name=^"+cname+"$ --format '{{.State}} {{.Status}}'; podman logs --tail 20 "+cname+" 2>&1 || true"))
			}
			time.Sleep(time.Second)
		}
	}
	lastStart := func() StartFile {
		t.Helper()
		// Wait for the stand-in to copy this start's file.
		var sf StartFile
		if err := json.Unmarshal([]byte(sh("for i in $(seq 30); do [ -s "+agentHome+"/last-start.json ] && break; sleep 1; done; cat "+agentHome+"/last-start.json; rm -f "+agentHome+"/last-start.json")), &sf); err != nil {
			t.Fatal(err)
		}
		return sf
	}
	noContainer := func() {
		t.Helper()
		if out := sh("podman ps -aq --filter name=^" + cname + "$"); out != "" {
			t.Fatalf("a container is left: %s", out)
		}
	}

	// Create.
	o := agentrt.StartOpts{
		Worker: "w1", Task: "hello", Image: image, WorkspaceSubdir: scratch + "/workers/w1",
		Instructions: "live test", Resources: agentrt.Resources{Memory: "512Mi"},
		Env:     map[string]string{agentrt.SkipPermissionsEnv: "1", bootstrapEnv: bootstrapPath},
		Volumes: []agentrt.VolumeMount{{Source: jail.WorkerTicketDir(uid, "w1"), Target: containerStartDir, ReadOnly: true}},
	}
	if err := r.Start(ctx, o); err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitPhase(agentrt.PhaseRunning)
	envGone()
	if sf := lastStart(); sf.Mode != ModeFresh || sf.Task != "hello" || sf.Instructions != "live test" {
		t.Fatalf("first start file = %+v", sf)
	}
	if got := sh("cat " + agentHome + "/init-id"); got != "1000:1000" {
		t.Fatalf("init ran as %q", got)
	}
	if got := sh("cat " + agentHome + "/token-len"); got != strconv.Itoa(len(token)) {
		t.Fatalf("token length in the container = %q", got)
	}
	if got := sh("stat -c %u " + agentHome + "/init-id " + agentHome + " | sort -u"); got != uid {
		t.Fatalf("home files owned by %q, want the run user %s", got, uid)
	}
	if got := sh("stat -c %a " + homes + " " + filepath.Dir(agentHome) + " | sort -u"); got != "700" {
		t.Fatalf("homes root modes %q", got)
	}

	// Suspend and resume: the same conversation.
	if err := r.Suspend(ctx, "w1", ""); err != nil {
		t.Fatalf("Suspend: %v", err)
	}
	if got := phase(); got != agentrt.PhaseSuspended {
		t.Fatalf("after suspend: %q", got)
	}
	noContainer()
	if err := r.Resume(ctx, "w1", ""); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	waitPhase(agentrt.PhaseRunning)
	envGone()
	if sf := lastStart(); sf.Mode != ModeContinue || sf.Task != "" {
		t.Fatalf("resume after suspend = %+v", sf)
	}
	if got := sh("for i in $(seq 30); do [ $(wc -l < " + agentHome + "/.claude/projects/-workspace/fake.jsonl) -ge 2 ] && break; sleep 1; done; wc -l < " + agentHome + "/.claude/projects/-workspace/fake.jsonl"); got != "2" {
		t.Fatalf("transcript lines after a resume = %s", got)
	}

	// Stop and resume: a fresh session.
	if err := r.Stop(ctx, "w1", ""); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if got := phase(); got != agentrt.PhaseStopped {
		t.Fatalf("after stop: %q", got)
	}
	noContainer()
	if err := r.ResumeTask(ctx, "w1", "", "again"); err != nil {
		t.Fatalf("ResumeTask: %v", err)
	}
	waitPhase(agentrt.PhaseRunning)
	if sf := lastStart(); sf.Mode != ModeFresh || sf.Task != "again" {
		t.Fatalf("resume after stop = %+v", sf)
	}
	if err := r.ResumeTask(ctx, "w1", "", "dropped"); !errors.Is(err, agentrt.ErrTaskNotApplied) {
		t.Fatalf("ResumeTask on a running agent = %v", err)
	}

	// A crash: phase error, then a resume continues.
	sh("podman kill " + cname + " >/dev/null")
	waitPhase(agentrt.PhaseError)
	if err := r.Resume(ctx, "w1", ""); err != nil {
		t.Fatalf("Resume after a crash: %v", err)
	}
	waitPhase(agentrt.PhaseRunning)
	envGone()
	if sf := lastStart(); sf.Mode != ModeContinue {
		t.Fatalf("resume after a crash = %+v", sf)
	}

	// A workspace that leaves the tree through a link is refused in the
	// guest, and leaves nothing.
	o2 := o
	o2.Worker, o2.WorkspaceSubdir = "w2", scratch+"/escape"
	o2.Volumes = []agentrt.VolumeMount{{Source: jail.WorkerTicketDir(uid, "w2"), Target: containerStartDir, ReadOnly: true}}
	if err := r.Start(ctx, o2); !errors.Is(err, jail.ErrEscapesTree) {
		t.Fatalf("Start through a link out of the tree = %v", err)
	}
	if _, ok, _ := r.Record("w2"); ok {
		t.Fatal("a refused start left a record")
	}

	// Delete: container, home, start directory, record.
	if err := r.Delete(ctx, "w1", ""); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	noContainer()
	if _, ok, _ := r.Record("w1"); ok {
		t.Fatal("the record is still there")
	}
	if got := sh("for p in " + filepath.Dir(agentHome) + " " + r.StartDir("w1") + " " + r.EnvFile("w1") + "; do [ -e $p ] && echo $p; done; true"); got != "" {
		t.Fatalf("left after delete: %s", got)
	}

	liveManager(t, ctx, r, sh, image, project, hostScratch, scratch)
}

// liveManager drives the manager's record over the test tree: the whole tree
// read-write, one read-only entry, its ancestor pin and a worker pin, each
// bound by podman exactly as runArgv lists them and checked after the start.
func liveManager(t *testing.T, ctx context.Context, r *Runtime, sh func(string) string, image, project, hostScratch, scratch string) {
	t.Helper()
	const name = "mgr"
	t.Cleanup(func() {
		_ = r.Delete(context.Background(), name, "")
		sh(`rm -rf -- "$XDG_RUNTIME_DIR/lever/tickets/` + name + `" "$XDG_RUNTIME_DIR/lever/env/` + name + `.env"`)
	})
	cname := ContainerName(project, name)
	for _, d := range []string{"kb", "notes", filepath.Join("workers", "w1")} {
		if err := os.MkdirAll(filepath.Join(hostScratch, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Every manager start binds the tree's .scion read-only, and refuses a
	// tree without it (lever apply's scion init makes it).
	if err := os.MkdirAll(filepath.Join(filepath.Dir(hostScratch), scionProjectDir), 0o755); err != nil {
		t.Fatal(err)
	}
	phase := func() string {
		t.Helper()
		agents, err := r.List(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range agents {
			if a.Slug == name {
				return a.Phase
			}
		}
		return ""
	}
	waitRunning := func() {
		t.Helper()
		deadline := time.Now().Add(90 * time.Second)
		for phase() != agentrt.PhaseRunning {
			if time.Now().After(deadline) {
				t.Fatalf("manager phase %q; container: %s", phase(),
					sh("podman ps -a --filter name=^"+cname+"$ --format '{{.State}} {{.Status}}'; podman logs --tail 20 "+cname+" 2>&1 || true"))
			}
			time.Sleep(time.Second)
		}
	}
	// try runs a command in the manager's container and reports whether it
	// succeeded.
	try := func(cmd string) bool {
		t.Helper()
		return sh("podman exec "+cname+" sh -c '"+cmd+"' >/dev/null 2>&1 && echo ok || echo refused") == "ok"
	}
	noContainer := func() {
		t.Helper()
		if out := sh("podman ps -aq --filter name=^" + cname + "$"); out != "" {
			t.Fatalf("a manager container is left: %s", out)
		}
	}

	o := ManagerOpts{
		Name: name, Image: image, Instructions: "manager live test", SkipRmConfirm: true,
		Resources: agentrt.Resources{Memory: "512Mi"},
		TreeMounts: []TreeMount{
			{Rel: scratch + "/kb", ReadOnly: true}, // the entry
			{Rel: scratch},                         // its ancestor pin
			{Rel: scratch + "/workers/w1"},         // a worker pin
		},
	}
	if err := r.StartManager(ctx, o, "manage"); err != nil {
		t.Fatalf("StartManager: %v", err)
	}
	waitRunning()
	ws := "/workspace/" + scratch
	if try("touch " + ws + "/kb/x") {
		t.Fatal("the manager wrote a read-only entry")
	}
	if try("touch /workspace/.scion/x") || try("mv /workspace/.scion /workspace/.scion-moved") {
		t.Fatal("the manager wrote or moved the tree's .scion")
	}
	if try("mv " + ws + " " + ws + "-moved") {
		t.Fatal("the manager renamed a pinned ancestor")
	}
	if try("mv " + ws + "/workers/w1 " + ws + "/workers/w1-moved") {
		t.Fatal("the manager renamed a pinned worker directory")
	}
	if !try("echo hi > " + ws + "/free") {
		t.Fatal("the manager could not write elsewhere in the workspace")
	}
	fi, err := os.Stat(filepath.Join(hostScratch, "free"))
	if err != nil {
		t.Fatal(err)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != os.Getuid() {
		t.Fatalf("a file the manager wrote is not owned by the run user on the host: %+v", fi.Sys())
	}

	// The entry replaced by a symbolic link on the host: the next start is
	// refused before podman binds anything.
	if err := r.Suspend(ctx, name, ""); err != nil {
		t.Fatalf("Suspend: %v", err)
	}
	kb := filepath.Join(hostScratch, "kb")
	if err := os.Rename(kb, kb+".real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("kb.real", kb); err != nil {
		t.Fatal(err)
	}
	if err := r.Resume(ctx, name, ""); !errors.Is(err, ErrTreeMountMoved) {
		t.Fatalf("Resume over a linked entry = %v", err)
	}
	noContainer()
	if got := phase(); got != agentrt.PhaseSuspended {
		t.Fatalf("after a refused resume: %q", got)
	}
	if err := os.Remove(kb); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(kb+".real", kb); err != nil {
		t.Fatal(err)
	}

	// Nested virtualization: the device when the guest has one, a refusal
	// when it does not.
	o.NestedVirt = true
	if err := r.Reshape(ctx, o); err != nil {
		t.Fatalf("Reshape with nested virtualization: %v", err)
	}
	if sh("test -c /dev/kvm && echo yes || echo no") == "yes" {
		if err := r.Resume(ctx, name, ""); err != nil {
			t.Fatalf("Resume with /dev/kvm: %v", err)
		}
		waitRunning()
		if !try("test -c /dev/kvm") {
			t.Fatal("the manager does not see /dev/kvm as a character device")
		}
		if err := r.Suspend(ctx, name, ""); err != nil {
			t.Fatalf("Suspend: %v", err)
		}
	} else {
		if err := r.Resume(ctx, name, ""); err == nil || !strings.Contains(err.Error(), "not a character device") {
			t.Fatalf("Resume with nested virtualization and no /dev/kvm = %v", err)
		}
		noContainer()
	}
	o.NestedVirt = false

	// Suspend, resume, reshape with one more entry, resume: the new entry is
	// read-only.
	if err := r.Resume(ctx, name, ""); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	waitRunning()
	if !try("touch " + ws + "/notes/x") {
		t.Fatal("notes is not writable before the reshape")
	}
	o.TreeMounts = append(o.TreeMounts, TreeMount{Rel: scratch + "/notes", ReadOnly: true})
	if err := r.Reshape(ctx, o); !errors.Is(err, ErrManagerRunning) {
		t.Fatalf("Reshape of a running manager = %v", err)
	}
	if err := r.Suspend(ctx, name, ""); err != nil {
		t.Fatalf("Suspend: %v", err)
	}
	if err := r.Reshape(ctx, o); err != nil {
		t.Fatalf("Reshape: %v", err)
	}
	if err := r.Resume(ctx, name, ""); err != nil {
		t.Fatalf("Resume after the reshape: %v", err)
	}
	waitRunning()
	if try("touch " + ws + "/notes/y") {
		t.Fatal("the new entry is writable after the reshape")
	}
	if code, exited, err := r.LastExit(ctx, name); err != nil || exited {
		t.Fatalf("LastExit on a running manager = %d, %v, %v", code, exited, err)
	}

	if err := r.Delete(ctx, name, ""); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	noContainer()
}

func randHex(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}
