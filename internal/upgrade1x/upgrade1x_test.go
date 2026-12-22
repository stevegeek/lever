package upgrade1x

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/convbackup"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/podmanrt"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/rooms"
	"github.com/stevegeek/lever/internal/state"
	"github.com/stevegeek/lever/internal/upgrade1x/hubauth"
	"github.com/stevegeek/lever/internal/upgrade1x/hubread"
)

// The guest in these tests is the host's own shell with HOME set to a
// fixture home, and a fake podman on PATH: `unshare` runs its command,
// `ps` prints $FAKE_PODMAN_DIR/ps, and `rm` logs its arguments and empties
// the list.
const fakePodman = `#!/bin/sh
case "$1" in
unshare) shift; exec "$@" ;;
ps) cat "$FAKE_PODMAN_DIR/ps" 2>/dev/null; exit 0 ;;
rm) shift; echo "$@" >> "$FAKE_PODMAN_DIR/rm.log"; : > "$FAKE_PODMAN_DIR/ps"; exit 0 ;;
esac
exit 99
`

const (
	jailMount = "/srv/lever"
	projectID = "proj-1"
	pat       = "controller-token"
)

type guestRunner struct {
	env    map[string]string
	podman string
	calls  *[]string
}

func (g guestRunner) Run(ctx context.Context, env map[string]string, name string, args ...string) (proc.Result, error) {
	op := name
	if name == "sh" && len(args) > 2 {
		op = args[2]
	}
	*g.calls = append(*g.calls, op+" "+strings.Join(tail(args), " "))
	if name == "podman" {
		name = g.podman
	}
	return proc.RealRunner{}.Run(ctx, g.env, name, args...)
}

func tail(args []string) []string {
	if len(args) > 3 && args[0] == "-c" {
		return args[3:]
	}
	if len(args) > 0 && args[0] != "-c" {
		return args
	}
	return nil
}

func (g guestRunner) RunIn(ctx context.Context, _ string, env map[string]string, name string, args ...string) (proc.Result, error) {
	return g.Run(ctx, env, name, args...)
}

func (g guestRunner) RunStdin(ctx context.Context, stdin io.Reader, _ map[string]string, name string, args ...string) (proc.Result, error) {
	if name == "podman" {
		name = g.podman
	}
	return proc.RealRunner{}.RunStdin(ctx, stdin, g.env, name, args...)
}

type fixture struct {
	t        *testing.T
	env      *Env
	home     string // the guest's run user home
	podDir   string
	root     *proc.FakeRunner
	calls    *[]string
	stops    *atomic.Int32
	hub      *httptest.Server
	instance string
}

func realDir(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func write(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// newFixture is a 1.x instance: its state directory (instance id, hub
// identity, controller token, assertion key), its tree, and a guest home
// holding scion's registration of the tree, the homes of the manager
// (demo) and worker w1, and the hub database.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	for _, tool := range []string{"sha256sum", "base64", "tar", "gzip"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	base := realDir(t)
	tree := filepath.Join(base, "tree")
	write(t, filepath.Join(tree, "workers", "w1", "CLAUDE.md"), "be a worker\n")
	write(t, filepath.Join(tree, ".lever", "bootstrap.json"), "{}")
	st := state.State{Dir: filepath.Join(base, "inst", state.DirName)}
	if err := os.MkdirAll(st.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	instance, err := st.EnsureInstanceID()
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(st.Dir, hubIdentityFile), `{"v":1,"mode":"fresh","project_id":"`+projectID+`","users":{"op@example.com":"u-op"}}`)
	write(t, filepath.Join(st.Dir, controllerPAT), pat+"\n")
	write(t, filepath.Join(st.Dir, "remote.pat"), "x")
	if _, _, err := hubauth.EnsureKey(filepath.Join(st.Dir, hubAuthKey)); err != nil {
		t.Fatal(err)
	}

	home := filepath.Join(base, "u")
	entry := filepath.Join(home, ".scion", "project-configs", "lever__c857bb16", ".scion")
	write(t, filepath.Join(entry, "settings.yaml"), "workspace_path: "+jailMount+"\n")
	for _, a := range []string{"demo", "w1"} {
		h := filepath.Join(entry, "agents", a, "home")
		write(t, filepath.Join(h, ".claude", "projects", "-workspace", "s.jsonl"), `{"agent":"`+a+`"}`+"\n")
		write(t, filepath.Join(h, ".scion", "agent-token"), "secret")
	}
	write(t, filepath.Join(home, ".scion", "hub.db"), "SQLite format 3\x00 the hub")

	bin := t.TempDir()
	podman := filepath.Join(bin, "podman")
	if err := os.WriteFile(podman, []byte(fakePodman), 0o755); err != nil {
		t.Fatal(err)
	}
	podDir := t.TempDir()
	calls := new([]string)
	g := guestRunner{env: map[string]string{"HOME": home, "PATH": bin + ":" + os.Getenv("PATH"), "FAKE_PODMAN_DIR": podDir},
		podman: podman, calls: calls}

	app := &config.App{
		Name: "demo", Backend: config.BackendLima, Tree: tree,
		Manager: config.Manager{Image: "lever.local/agent:1"},
		Broker:  config.Broker{LLMAuth: config.LLMAuthAPIKey},
		Workers: []config.Worker{{Name: "w1", Dir: "workers/w1"}},
		Remote: config.Remote{Enabled: true, BaseURL: "https://h.example.test",
			AllowedUsers: []config.RemoteUser{{Login: "op@example.com"}}},
	}
	f := &fixture{t: t, home: home, podDir: podDir, root: proc.NewFakeRunner(), calls: calls,
		stops: new(atomic.Int32), instance: instance}
	f.root.Script("sh -c", proc.Result{})
	f.hub = fakeHub(t)
	target, _ := url.Parse(f.hub.URL)
	f.env = &Env{
		App: app, State: st, Out: io.Discard,
		Jail: g, Root: f.root, JailMount: jailMount, JailUID: "501", Version: "test",
		Hub:        hubread.Hub{Target: target},
		GuestClock: func(context.Context) (hubauth.Clock, error) { return hubauth.Clock{}, nil },
		StopLever1x: func(context.Context) error {
			f.stops.Add(1)
			return nil
		},
		Runtime: func() (*podmanrt.Runtime, error) {
			store, err := podmanrt.OpenStore(st.RuntimeAgents(), st.RuntimeLock())
			if err != nil {
				return nil, err
			}
			return podmanrt.New(podmanrt.Config{
				Runner: g, Store: store, InstanceID: instance, Project: "lever", Tree: jailMount,
				UID: "501", GuestHome: home, LockDir: filepath.Join(st.Dir, "runtime", "locks"),
				InstructionsDir: filepath.Dir(st.RuntimeInstructions("x")),
			})
		},
	}
	return f
}

// fakeHub is the 1.x hub: the agent list under the controller token, the
// sign-in by assertion, and op@example.com's DM with w1 (its own rows, an
// agent's answer, another agent's row and a status line).
func fakeHub(t *testing.T) *httptest.Server {
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/agents":
			if r.Header.Get("Authorization") != "Bearer "+pat || r.URL.Query().Get("projectId") != projectID {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_, _ = io.WriteString(w, `{"agents":[
 {"id":"id-demo","slug":"demo","phase":"running"},
 {"id":"id-w1","slug":"w1","phase":"suspended"},
 {"id":"id-ghost","slug":"ghost","phase":"stopped"}]}`)
		case "/":
			if r.Header.Get(hubauth.Header) == "" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "scion_sess", Value: "sess"})
		case "/api/v1/auth/me":
			_, _ = io.WriteString(w, `{"id":"u-op"}`)
		case "/api/v1/chat/conversations/dm:agent:id-w1:user:u-op/messages":
			_, _ = io.WriteString(w, `{"messages":[
 {"id":"m2","sender":"agent:w1","senderId":"id-w1","type":"instruction","msg":"an answer","createdAt":"2026-10-06T10:01:00Z"},
 {"id":"m3","sender":"agent:w2","senderId":"id-w2","type":"instruction","msg":"another agent","createdAt":"2026-10-06T10:01:30Z"},
 {"id":"m4","sender":"agent:w1","senderId":"id-w1","type":"state-change","msg":"idle","createdAt":"2026-10-06T10:01:40Z"},
 {"id":"m1","sender":"user:op@example.com","senderId":"u-op","type":"instruction","msg":"a question","createdAt":"2026-10-06T10:00:00Z"}]}`)
		default:
			_, _ = io.WriteString(w, `{"messages":[]}`)
		}
	}))
	t.Cleanup(h.Close)
	return h
}

func (f *fixture) export() {
	f.t.Helper()
	if err := Export(context.Background(), f.env); err != nil {
		f.t.Fatalf("export: %v", err)
	}
}

func (f *fixture) bundle() string { return BundleDir(f.env.State) }

func mode(t *testing.T, p string) os.FileMode {
	t.Helper()
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

// Export reads the hub once into the bundle, stops 1.x once, saves the
// conversations and the hub database, and is done from then on.
func TestExport(t *testing.T) {
	f := newFixture(t)
	f.export()
	dir := f.bundle()
	if mode(t, dir) != 0o700 {
		t.Fatalf("bundle mode %o", mode(t, dir))
	}
	var m Manifest
	if err := readJSON(dir, manifestFile, &m); err != nil {
		t.Fatal(err)
	}
	if m.Format != BundleFormat || m.InstanceID != f.instance {
		t.Fatalf("manifest %+v", m)
	}
	for _, name := range []string{hubFile, chatFile, "hub.db", "conv-demo.tgz", "conv-w1.tgz", "state.controller.pat", "state.hub-identity.json", "state.hub-auth.key", "state.remote.pat"} {
		if _, ok := m.Files[name]; !ok {
			t.Errorf("the manifest does not list %s", name)
		}
		if mode(t, filepath.Join(dir, name)) != 0o600 {
			t.Errorf("%s is not 0600", name)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "hub.db")); string(b) != "SQLite format 3\x00 the hub" {
		t.Fatalf("hub.db copy %q", b)
	}
	var hub HubData
	if err := readJSON(dir, hubFile, &hub); err != nil {
		t.Fatal(err)
	}
	if hub.ProjectID != projectID || hub.Manager != "demo" || len(hub.Agents) != 3 || hub.Agents[2].Name != "w1" || hub.Agents[2].ID != "id-w1" {
		t.Fatalf("hub %+v", hub)
	}
	var chat ChatData
	if err := readJSON(dir, chatFile, &chat); err != nil {
		t.Fatal(err)
	}
	var w1 *ChatRoom
	for i := range chat.Rooms {
		if chat.Rooms[i].Agent == "w1" {
			w1 = &chat.Rooms[i]
		}
	}
	if w1 == nil || w1.Login != "op@example.com" || len(w1.Rows) != 2 || w1.Rows[0].Source != "m1" || w1.Rows[0].From != "user" || w1.Rows[1].From != "agent" {
		t.Fatalf("chat %+v", chat)
	}
	if f.stops.Load() != 1 {
		t.Fatalf("1.x stopped %d times", f.stops.Load())
	}
	if ok, _ := exists(partialDir(f.env.State)); ok {
		t.Fatal("the partial bundle is still there")
	}
	f.hub.Close()
	f.export()
	if f.stops.Load() != 1 {
		t.Fatal("a second export stopped 1.x again")
	}
}

// An export the hub cannot answer changes nothing and stops nothing; once
// the hub answers, a run again finishes it.
func TestExportHubDown(t *testing.T) {
	f := newFixture(t)
	good := f.env.Hub
	down, _ := url.Parse("http://127.0.0.1:1")
	f.env.Hub = hubread.Hub{Target: down}
	if err := Export(context.Background(), f.env); err == nil || !strings.Contains(err.Error(), "Is Lever 1.x up") {
		t.Fatalf("export with the hub down: %v", err)
	}
	if f.stops.Load() != 0 {
		t.Fatal("1.x was stopped though the hub was not read")
	}
	f.env.Hub = good
	f.export()
	if ok, _ := exists(f.bundle()); !ok || f.stops.Load() != 1 {
		t.Fatal("the export did not finish on a run again")
	}
}

// Export refuses what is not a 1.x install, and an instance already
// upgraded.
func TestExportRefusals(t *testing.T) {
	f := newFixture(t)
	for _, name := range []string{hubIdentityFile, controllerPAT} {
		if err := os.Remove(filepath.Join(f.env.State.Dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := Export(context.Background(), f.env); err == nil || !strings.Contains(err.Error(), "not a Lever 1.x install") {
		t.Fatalf("no hub identity: %v", err)
	}

	f = newFixture(t)
	if err := os.Remove(filepath.Join(f.env.State.Dir, hubIdentityFile)); err != nil {
		t.Fatal(err)
	}
	if err := Export(context.Background(), f.env); err == nil || !strings.Contains(err.Error(), "latest Lever 1.x") {
		t.Fatalf("no hub identity, a controller token: %v", err)
	}

	for gate, want := range map[string]string{podmanrt.MigrationDone: "2.x agent records", podmanrt.MigrationPartial: "import has started"} {
		f = newFixture(t)
		store, err := podmanrt.OpenStore(f.env.State.RuntimeAgents(), f.env.State.RuntimeLock())
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Update(func(file *podmanrt.File) error {
			file.Migration = gate
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := Export(context.Background(), f.env); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("gate %s: %v", gate, err)
		}
		if f.stops.Load() != 0 {
			t.Fatal("a refused export stopped 1.x")
		}
	}
}

func (f *fixture) runtime() *podmanrt.Runtime {
	f.t.Helper()
	pr, err := f.env.Runtime()
	if err != nil {
		f.t.Fatal(err)
	}
	return pr
}

func (f *fixture) chatRows(t *testing.T) []msgstore.Message {
	t.Helper()
	held, err := identity.Lock(identity.Dir(f.env.State.Dir))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Unlock()
	id, err := identity.Load(identity.Dir(f.env.State.Dir), f.instance)
	if err != nil {
		t.Fatal(err)
	}
	store, err := msgstore.Open(f.env.State.ChatStore())
	if err != nil {
		t.Fatal(err)
	}
	// The direct room's new id (design 4.2), never the 1.x key's.
	room := ids.Room(id.ID(), ids.DirectSlot("w1", "op@example.com"))
	if old, _, _ := store.Page(ids.Room(id.ID(), rooms.DirectKey("w1", "op@example.com")), 0, 0, 100); len(old) != 0 {
		t.Fatal("rows under the room's earlier id")
	}
	msgs, _, err := store.Page(room, 0, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	// The record the importer wrote: the local truth, cut and the spans of
	// the agent and the login at the oldest row, so each row lies inside
	// them (design 5.3).
	raw, err := os.ReadFile(filepath.Join(f.env.State.ChatRecords(), "own", room+".json"))
	if err != nil {
		t.Fatalf("no record of the imported room: %v", err)
	}
	rec, err := identity.VerifyRoom(raw, identity.Trust{Self: id.ID(), SelfKey: id.PublicKey()}, identity.VerifyCheck{Now: time.Now()})
	if err != nil {
		t.Fatalf("the importer's record: %v", err)
	}
	if len(msgs) > 0 && !rec.Cut.Equal(msgs[0].Time) {
		t.Fatalf("cut %v, oldest row %v", rec.Cut, msgs[0].Time)
	}
	for _, m := range msgs {
		from, _ := ids.ParseParty(m.From)
		if !m.Imported || !identity.VerifyImport(id.PublicKey(), identity.ImportFields{ID: m.ID, Room: m.Room, From: m.From, Time: m.Time, Text: m.Text}, m.Sig) {
			t.Fatalf("row %+v is not a signed imported row", m)
		}
		if !rec.PartyAt(from, m.Time) {
			t.Fatalf("row %+v is outside its sender's span", m)
		}
	}
	if b, err := os.ReadFile(f.env.State.ChatFormat()); err != nil || string(b) != "2\n" {
		t.Fatalf("format file %q %v", b, err)
	}
	return msgs
}

// Import moves the agents, writes the history, cleans the VM, releases the
// holds and marks the bundle; a run again changes nothing.
func TestImport(t *testing.T) {
	f := newFixture(t)
	f.export()
	write(t, filepath.Join(f.podDir, "ps"), "abcdef1234567890 exited w1\n")
	var out bytes.Buffer
	f.env.Out = &out
	if err := Import(context.Background(), f.env, ImportOpts{}); err != nil {
		t.Fatalf("import: %v\n%s", err, out.String())
	}
	pr := f.runtime()
	w1, ok, err := pr.Record("w1")
	if err != nil || !ok || w1.Kind != podmanrt.KindWorker || w1.Desired != podmanrt.DesiredSuspended || w1.NextStart != podmanrt.NextContinue {
		t.Fatalf("w1 record %+v %v %v", w1, ok, err)
	}
	mgr, ok, err := pr.Record("demo")
	if err != nil || !ok || mgr.Kind != podmanrt.KindManager || mgr.HubDeletePending || mgr.NextStart != podmanrt.NextContinue {
		t.Fatalf("manager record %+v %v %v", mgr, ok, err)
	}
	if _, ok, _ := pr.Record("ghost"); ok {
		t.Fatal("a record lever does not know was adopted")
	}
	if !strings.Contains(out.String(), "(ghost)") {
		t.Fatalf("the unknown record is not named:\n%s", out.String())
	}
	for _, a := range []string{"demo", "w1"} {
		h := pr.HomeDir(a)
		if b, err := os.ReadFile(filepath.Join(h, ".claude", "projects", "-workspace", "s.jsonl")); err != nil || !strings.Contains(string(b), a) {
			t.Fatalf("%s's home did not move: %q %v", a, b, err)
		}
		if ok, _ := exists(filepath.Join(h, ".scion")); ok {
			t.Fatalf("%s's moved home keeps .scion", a)
		}
	}
	if pending, err := pr.MigrationPending(); err != nil || pending {
		t.Fatalf("the gate is not done: %v %v", pending, err)
	}
	if rows := f.chatRows(t); len(rows) != 2 || rows[0].Text != "a question" || rows[1].Text != "an answer" {
		t.Fatalf("chat rows %+v", rows)
	}
	for _, s := range []struct{ dir, agent string }{
		{filepath.Join(f.env.State.AgentConversations(), "w1"), "w1"},
		{filepath.Join(f.env.State.Dir, convbackup.DirName), "demo"},
	} {
		list, err := (convbackup.Store{Dir: s.dir}).List()
		if err != nil || len(list) != 1 || list[0].Agent != s.agent || list[0].Reason != backupReason {
			t.Fatalf("%s backups %+v %v", s.agent, list, err)
		}
	}
	// The VM: scion's container removed, ~/.scion gone, the binary and
	// shared files removed as root.
	if b, _ := os.ReadFile(filepath.Join(f.podDir, "rm.log")); !strings.Contains(string(b), "abcdef1234567890") {
		t.Fatalf("scion's container was not removed: %q", b)
	}
	if ok, _ := exists(filepath.Join(f.home, ".scion")); ok {
		t.Fatal("~/.scion is still in the guest")
	}
	if !f.root.Called(proc.ArgvContains(opRemoveBinRoot)) || !f.root.Called(proc.ArgvContains("rm -rf -- /usr/local/share/scion")) {
		t.Fatalf("the root removal did not run: %+v", f.root.Calls)
	}
	for _, name := range hubStateFiles {
		if ok, _ := exists(filepath.Join(f.env.State.Dir, name)); ok {
			t.Errorf("%s is still in the state directory", name)
		}
	}
	if ok, _ := exists(filepath.Join(f.env.App.Tree, ".lever", "bootstrap.json")); ok {
		t.Fatal("scion's ticket is still in the tree")
	}
	if ok, _ := marked(f.bundle(), markImported); !ok {
		t.Fatal("the bundle is not marked imported")
	}
	if b, _ := os.ReadFile(filepath.Join(f.bundle(), "hub.db")); string(b) != "SQLite format 3\x00 the hub" {
		t.Fatal("the hub database copy is gone from the bundle")
	}

	n := len(*f.calls)
	if err := Import(context.Background(), f.env, ImportOpts{}); err != nil {
		t.Fatal(err)
	}
	if len(*f.calls) != n {
		t.Fatalf("a run again reached the guest: %v", (*f.calls)[n:])
	}
	if err := Export(context.Background(), f.env); err == nil || !strings.Contains(err.Error(), "upgraded already") {
		t.Fatalf("export after import: %v", err)
	}
}

// Import refuses with no bundle, an unfinished export, a bundle that does
// not match its manifest, and one of another instance; each changes
// nothing.
func TestImportRefusals(t *testing.T) {
	f := newFixture(t)
	if err := Import(context.Background(), f.env, ImportOpts{}); err == nil || !strings.Contains(err.Error(), "run `lever-upgrade-1x export` first") {
		t.Fatalf("no bundle: %v", err)
	}
	if err := os.MkdirAll(partialDir(f.env.State), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Import(context.Background(), f.env, ImportOpts{}); err == nil || !strings.Contains(err.Error(), "did not finish") {
		t.Fatalf("partial export: %v", err)
	}
	if err := os.RemoveAll(partialDir(f.env.State)); err != nil {
		t.Fatal(err)
	}
	f.export()
	chat := filepath.Join(f.bundle(), chatFile)
	good, err := os.ReadFile(chat)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(chat, append(good, ' '), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Import(context.Background(), f.env, ImportOpts{}); err == nil || !strings.Contains(err.Error(), "does not match its manifest") {
		t.Fatalf("tampered bundle: %v", err)
	}
	if err := os.WriteFile(chat, good, 0o600); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(f.bundle(), "extra.txt"), "x")
	if err := Import(context.Background(), f.env, ImportOpts{}); err == nil || !strings.Contains(err.Error(), "does not list") {
		t.Fatalf("an unlisted file: %v", err)
	}
	if err := os.Remove(filepath.Join(f.bundle(), "extra.txt")); err != nil {
		t.Fatal(err)
	}
	var m Manifest
	if err := readJSON(f.bundle(), manifestFile, &m); err != nil {
		t.Fatal(err)
	}
	m.InstanceID = "another"
	b, _ := json.Marshal(m)
	write(t, filepath.Join(f.bundle(), manifestFile), string(b))
	if err := Import(context.Background(), f.env, ImportOpts{}); err == nil || !strings.Contains(err.Error(), "another instance") {
		t.Fatalf("another instance: %v", err)
	}
	if ok, _ := exists(f.env.State.RuntimeAgents()); ok {
		t.Fatal("a refused import wrote agent records")
	}
	if len(*f.calls) == 0 {
		t.Fatal("the fixture never reached the guest")
	}
	for _, c := range *f.calls {
		if strings.HasPrefix(c, opMoveHome) || strings.HasPrefix(c, opRemoveScion) {
			t.Fatalf("a refused import ran %s", c)
		}
	}
}

// An import that stops at the VM step keeps what it did; a run again goes
// on from there, writing no chat row twice and moving no agent twice. A
// hub database that changed since export is copied again before the VM is
// cleaned.
func TestImportResumes(t *testing.T) {
	f := newFixture(t)
	f.export()
	broken := proc.NewFakeRunner()
	f.env.Root = broken // every root command fails
	if err := Import(context.Background(), f.env, ImportOpts{}); err == nil || !strings.Contains(err.Error(), "run `lever-upgrade-1x import` again") {
		t.Fatalf("broken root: %v", err)
	}
	if ok, _ := marked(f.bundle(), markAgents); !ok {
		t.Fatal("the agents step is not marked")
	}
	if ok, _ := marked(f.bundle(), markVM); ok {
		t.Fatal("a failed VM step was marked")
	}
	pr := f.runtime()
	if pending, _ := pr.MigrationPending(); !pending {
		t.Fatal("the holds were released before the VM was clean")
	}
	if mgr, _, _ := pr.Record("demo"); !mgr.HubDeletePending {
		t.Fatal("the manager's record is not held")
	}
	// ~/.scion went (the jail half ran), but the hub database copy stays.
	f.env.Root = f.root
	if err := Import(context.Background(), f.env, ImportOpts{}); err != nil {
		t.Fatal(err)
	}
	if rows := f.chatRows(t); len(rows) != 2 {
		t.Fatalf("chat rows after a run again: %d", len(rows))
	}
	moves := 0
	for _, c := range *f.calls {
		if strings.HasPrefix(c, opMoveHome) {
			moves++
		}
	}
	if moves != 2 {
		t.Fatalf("%d home moves; want 2 (one per agent)", moves)
	}
	if mgr, _, _ := f.runtime().Record("demo"); mgr.HubDeletePending {
		t.Fatal("the manager's hold was not released")
	}
}

// A hub database that changed after export is copied again, so the copy
// on the host is the last state before ~/.scion goes.
func TestImportRecopiesAChangedHubDB(t *testing.T) {
	f := newFixture(t)
	f.export()
	write(t, filepath.Join(f.home, ".scion", "hub.db"), "SQLite format 3\x00 later")
	if err := Import(context.Background(), f.env, ImportOpts{SkipChat: true}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(f.bundle(), "hub.db")); string(b) != "SQLite format 3\x00 later" {
		t.Fatalf("the copy is %q", b)
	}
	if _, err := verifyBundle(f.bundle(), f.instance); err != nil {
		t.Fatalf("the bundle after the copy: %v", err)
	}
	if ok, _ := exists(f.env.State.ChatStore()); ok {
		t.Fatal("--skip-chat wrote the chat store")
	}
}

// Import refuses while one of scion's agent containers runs.
func TestImportRefusesARunningScionAgent(t *testing.T) {
	f := newFixture(t)
	f.export()
	write(t, filepath.Join(f.podDir, "ps"), "abcdef1234567890 running w1\n")
	err := Import(context.Background(), f.env, ImportOpts{})
	if err == nil || !strings.Contains(err.Error(), "still runs") {
		t.Fatalf("a running scion agent: %v", err)
	}
	for _, c := range *f.calls {
		if strings.HasPrefix(c, opMoveHome) {
			t.Fatal("a home moved under a running agent")
		}
	}
}

// The move script, through a real shell: refusals leave scion's home.
func TestMoveHomeRefusals(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	dest := filepath.Join(f.home, ".lever", "agents", "lever", "w1", "home")
	if err := os.MkdirAll(dest, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := moveHome(ctx, f.env.Jail, jailMount, "w1", dest); !errors.Is(err, errHomeBothExist) {
		t.Fatalf("both exist: %v", err)
	}
	if err := os.RemoveAll(dest); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(f.home, ".scion", "project-configs", "old", ".scion")
	write(t, filepath.Join(other, "settings.yaml"), "workspace_path: "+jailMount+"\n")
	if _, err := moveHome(ctx, f.env.Jail, jailMount, "w1", dest); !errors.Is(err, errHomeAmbiguous) {
		t.Fatalf("two registrations: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(f.home, ".scion")); err != nil {
		t.Fatal(err)
	}
	if _, err := moveHome(ctx, f.env.Jail, jailMount, "w1", dest); !errors.Is(err, errNoRegistration) {
		t.Fatalf("no registration: %v", err)
	}
	if ok, _ := exists(dest); ok {
		t.Fatal("a failed lookup made a home")
	}
	for _, c := range []struct{ agent, dest string }{
		{"-w", "/home/u/.lever/agents/p/-w/home"},
		{"w", "/home/u/.lever/agents/p/x/home"},
		{"w", "/a/w/home"},
		{"w", "/home/u/.lever/agents/p/w/../w/home"},
	} {
		if _, err := moveHome(ctx, f.env.Jail, jailMount, c.agent, c.dest); err == nil {
			t.Errorf("%+v accepted", c)
		}
	}
}

// failOp fails one operation of the guest and runs every other.
type failOp struct {
	guestRunner
	op string
}

func (f failOp) Run(ctx context.Context, env map[string]string, name string, args ...string) (proc.Result, error) {
	if name == "sh" && len(args) > 2 && args[2] == f.op {
		return proc.Result{Code: 1}, errors.New("exit status 1")
	}
	return f.guestRunner.Run(ctx, env, name, args...)
}

// A removal of ~/.scion that stopped half way: the run again neither
// copies the half-removed database over the bundle's copy nor refuses for
// the files gone; it finishes the removal.
func TestImportFinishesAHalfRemovedScionDir(t *testing.T) {
	f := newFixture(t)
	write(t, filepath.Join(f.home, ".scion", "hub.db-wal"), "the wal")
	f.export()
	g := f.env.Jail.(guestRunner)
	f.env.Jail = failOp{g, opRemoveScion}
	if err := Import(context.Background(), f.env, ImportOpts{}); err == nil {
		t.Fatal("a failed removal did not fail the import")
	}
	if err := os.Remove(filepath.Join(f.home, ".scion", "hub.db-wal")); err != nil {
		t.Fatal(err)
	}
	f.env.Jail = g
	if err := Import(context.Background(), f.env, ImportOpts{}); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(f.bundle(), "hub.db-wal")); err != nil || string(b) != "the wal" {
		t.Fatalf("the bundle's wal copy: %q %v", b, err)
	}
	if _, err := verifyBundle(f.bundle(), f.instance); err != nil {
		t.Fatal(err)
	}
	if ok, _ := exists(filepath.Join(f.home, ".scion")); ok {
		t.Fatal("~/.scion is still there")
	}
}

// Export says which agents' web chat it leaves out (T2038).
func TestLeftOutChatsNote(t *testing.T) {
	hub := HubData{Agents: []HubAgent{{Name: "assistant", ID: "1"}, {Name: "worker", ID: "2"}, {Name: "s-aaaaaa", ID: "3"}, {Name: "s-bbbbbb", ID: "4"}}}
	read := map[string]string{"assistant": "1", "worker": "2"}
	got := leftOutChatsNote(hub, read)
	if !strings.Contains(got, "2 other agent(s)") || !strings.Contains(got, "s-aaaaaa, s-bbbbbb") || !strings.Contains(got, "hub.db") {
		t.Fatalf("%q", got)
	}
	if got := leftOutChatsNote(hub, map[string]string{"assistant": "1", "worker": "2", "s-aaaaaa": "3", "s-bbbbbb": "4"}); got != "" {
		t.Fatalf("every agent read: %q", got)
	}
	many := HubData{}
	for i := 0; i < 8; i++ {
		many.Agents = append(many.Agents, HubAgent{Name: fmt.Sprintf("s-%06d", i), ID: fmt.Sprint(i)})
	}
	if got := leftOutChatsNote(many, nil); !strings.Contains(got, "and 3 more") {
		t.Fatalf("%q", got)
	}
}

// Import refuses to write the history into a chat store an earlier 2.0
// pre-release left (an earlier build's import included), as lever up
// does, and writes no format file over it (design 5.3).
func TestImportRefusesAnEarlierChatStore(t *testing.T) {
	f := newFixture(t)
	f.export()
	if err := os.MkdirAll(f.env.State.ChatStore(), 0o700); err != nil {
		t.Fatal(err)
	}
	err := Import(context.Background(), f.env, ImportOpts{})
	if err == nil || !strings.Contains(err.Error(), "earlier 2.0 pre-release") {
		t.Fatalf("import: %v", err)
	}
	if ok, _ := exists(f.env.State.ChatFormat()); ok {
		t.Fatal("a format file was written over an earlier store")
	}
}
