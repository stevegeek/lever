package convbackup

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/proc"
)

// These tests run the guest scripts with the machine's real bash, GNU tar
// and coreutils in a fake HOME laid out like scion's. They are what shows the
// scripts never follow a link the agent planted.

func needGNU(t *testing.T) {
	t.Helper()
	out, err := exec.Command("tar", "--version").Output()
	if err != nil || !strings.Contains(string(out), "GNU tar") {
		t.Skip("needs GNU tar")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("needs bash")
	}
	if out, err := exec.Command("du", "--version").Output(); err != nil || !strings.Contains(string(out), "GNU") {
		t.Skip("needs GNU coreutils")
	}
}

// fakeJail makes HOME with one scion registration for /lever and the agent
// home of "mgr", and returns HOME and the agent home.
func fakeJail(t *testing.T) (home, agentHome string) {
	t.Helper()
	needGNU(t)
	home = t.TempDir()
	t.Setenv("HOME", home)
	entry := filepath.Join(home, ".scion", "project-configs", "lever__abc", ".scion")
	agentHome = filepath.Join(entry, "agents", "mgr", "home")
	if err := os.MkdirAll(agentHome, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(entry, "settings.yaml"), "workspace_path: /lever\n")
	return home, agentHome
}

func writeFile(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

func guest() Guest { return Guest{R: proc.RealRunner{}, Workspace: "/lever", Agent: "mgr"} }

// TestCaptureAndInstallRoundTrip: what is captured from one home comes back
// in another with its times, the transcripts there are moved aside, and a
// link inside the projects never carries what it points at.
func TestCaptureAndInstallRoundTrip(t *testing.T) {
	home, ah := fakeJail(t)
	secret := filepath.Join(home, "secret")
	writeFile(t, secret, "SECRET")
	old := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	tr := filepath.Join(ah, ".claude", "projects", "-workspace", "old-session.jsonl")
	writeFile(t, tr, "{\"old\":true}\n")
	if err := os.Chtimes(tr, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(ah, ".claude", "projects", "-workspace", "link.jsonl")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(ah, ".claude", ".credentials.json"), "TOKEN")
	writeFile(t, filepath.Join(ah, ".claude.json"), "{}")

	raw, found, _, err := guest().Capture(context.Background())
	if err != nil || !found {
		t.Fatalf("capture: found=%v err=%v", found, err)
	}
	var stored bytes.Buffer
	st, err := Copy(&stored, strings.NewReader(raw), "projects", DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	if st.Files != 1 || st.Skipped != 1 || st.Newest != "-workspace/old-session.jsonl" {
		t.Fatalf("stats = %+v", st)
	}
	for name := range readTar(t, stored.Bytes()) {
		if strings.Contains(name, "credentials") || strings.Contains(name, "claude.json") {
			t.Fatalf("captured %s", name)
		}
	}

	// The fresh record's home: a new session, and the agent planted a link
	// named like the restore's own directory.
	if err := os.RemoveAll(filepath.Join(ah, ".claude", "projects")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(ah, ".claude", "projects", "-workspace", "fresh.jsonl"), "fresh\n")
	parked, err := guest().Install(context.Background(), bytes.NewReader(stored.Bytes()), "20261012T100000Z")
	if err != nil {
		t.Fatal(err)
	}
	if parked != ".claude/projects.lever-replaced-20261012T100000Z" {
		t.Fatalf("parked = %q", parked)
	}
	if b, err := os.ReadFile(filepath.Join(ah, parked, "-workspace", "fresh.jsonl")); err != nil || string(b) != "fresh\n" {
		t.Fatalf("parked session: %q %v", b, err)
	}
	fi, err := os.Stat(tr)
	if err != nil || !fi.ModTime().Equal(old) {
		t.Fatalf("restored transcript: %v %v", fi, err)
	}
	if _, err := os.Lstat(filepath.Join(ah, ".claude", "projects", "-workspace", "link.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("the link came back: %v", err)
	}
	ents, _ := os.ReadDir(filepath.Join(ah, ".claude"))
	for _, e := range ents {
		if strings.Contains(e.Name(), "restoring") {
			t.Fatalf("left %s", e.Name())
		}
	}
}

// TestCaptureNothingToBackUp: no .claude or no projects is "not found";
// no registration or no home is ErrNoHome (lever cannot tell).
func TestCaptureNothingToBackUp(t *testing.T) {
	_, ah := fakeJail(t)
	if _, found, _, err := guest().Capture(context.Background()); err != nil || found {
		t.Fatalf("no .claude: found=%v err=%v", found, err)
	}
	if err := os.Mkdir(filepath.Join(ah, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, found, _, err := guest().Capture(context.Background()); err != nil || found {
		t.Fatalf("no projects: found=%v err=%v", found, err)
	}
	g := guest()
	g.Agent = "other"
	if _, _, _, err := g.Capture(context.Background()); !errors.Is(err, ErrNoHome) || errors.Is(err, ErrNoRegistration) {
		t.Fatalf("no home: %v", err)
	}
	// No registration is told apart: lever cannot tell whether scion keeps
	// a home it did not find.
	g = guest()
	g.Workspace = "/elsewhere"
	if _, _, _, err := g.Capture(context.Background()); !errors.Is(err, ErrNoRegistration) || !errors.Is(err, ErrNoHome) {
		t.Fatalf("no registration: %v", err)
	}
}

// TestCaptureRefusesTwoRegistrations: two registrations for the workspace
// leave the home ambiguous, and the capture fails rather than guess.
func TestCaptureRefusesTwoRegistrations(t *testing.T) {
	home, ah := fakeJail(t)
	writeFile(t, filepath.Join(ah, ".claude", "projects", "-workspace", "a.jsonl"), "x\n")
	writeFile(t, filepath.Join(home, ".scion", "project-configs", "lever__dup", ".scion", "settings.yaml"), "workspace_path: /lever\n")
	if _, _, _, err := guest().Capture(context.Background()); err == nil || !strings.Contains(err.Error(), "registrations") {
		t.Fatalf("err = %v", err)
	}
}

// TestCaptureFindsTheHomeByEntryName: a scion with the directory marker
// records no workspace_path, and the registration is the entry named for the
// workspace's slug. One for another slug is not the workspace's, and a second
// entry for the slug leaves the home ambiguous.
func TestCaptureFindsTheHomeByEntryName(t *testing.T) {
	needGNU(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfgs := filepath.Join(home, ".scion", "project-configs")
	ah := filepath.Join(cfgs, "lever__0f1e2d3c", ".scion", "agents", "mgr", "home")
	writeFile(t, filepath.Join(cfgs, "lever__0f1e2d3c", ".scion", "settings.yaml"), "schema_version: \"1\"\n")
	writeFile(t, filepath.Join(ah, ".claude", "projects", "-workspace", "a.jsonl"), "x\n")
	writeFile(t, filepath.Join(cfgs, "leverage__11111111", ".scion", "settings.yaml"), "schema_version: \"1\"\n")
	writeFile(t, filepath.Join(cfgs, "leverage__11111111", ".scion", "agents", "mgr", "home", ".claude", "projects", "-workspace", "b.jsonl"), "y\n")
	if _, found, _, err := guest().Capture(context.Background()); err != nil || !found {
		t.Fatalf("capture: found=%v err=%v", found, err)
	}
	writeFile(t, filepath.Join(cfgs, "lever__22222222", ".scion", "settings.yaml"), "schema_version: \"1\"\n")
	if _, _, _, err := guest().Capture(context.Background()); err == nil || !strings.Contains(err.Error(), "registrations") {
		t.Fatalf("two entries for the slug: err = %v", err)
	}
}

// TestCaptureRefusesLinkedDirs: a .claude or a projects the agent replaced
// with a link to a directory outside its home is never read.
func TestCaptureRefusesLinkedDirs(t *testing.T) {
	home, ah := fakeJail(t)
	outside := filepath.Join(home, "outside")
	writeFile(t, filepath.Join(outside, "projects", "x.jsonl"), "guest secret\n")
	if err := os.Symlink(outside, filepath.Join(ah, ".claude")); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := guest().Capture(context.Background()); !errors.Is(err, ErrNotPlainDir) {
		t.Fatalf(".claude link: %v", err)
	}
	if err := os.Remove(filepath.Join(ah, ".claude")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(ah, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "projects"), filepath.Join(ah, ".claude", "projects")); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := guest().Capture(context.Background()); !errors.Is(err, ErrNotPlainDir) {
		t.Fatalf("projects link: %v", err)
	}
}

// TestInstallNeverWritesThroughALink: a .claude linked out of the home is
// refused and the directory it points at is untouched; a projects link is
// moved aside as a link, and its target keeps its files.
func TestInstallNeverWritesThroughALink(t *testing.T) {
	home, ah := fakeJail(t)
	stored := mkTar(t, entry{name: "-workspace/a.jsonl", typ: '0', body: "restored\n"})
	outside := filepath.Join(home, "outside")
	writeFile(t, filepath.Join(outside, "keep"), "k")
	if err := os.Symlink(outside, filepath.Join(ah, ".claude")); err != nil {
		t.Fatal(err)
	}
	if _, err := guest().Install(context.Background(), bytes.NewReader(stored), "s1"); !errors.Is(err, ErrNotPlainDir) {
		t.Fatalf(".claude link: %v", err)
	}
	if ents, _ := os.ReadDir(outside); len(ents) != 1 {
		t.Fatalf("wrote through the link: %v", ents)
	}

	if err := os.Remove(filepath.Join(ah, ".claude")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(ah, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(ah, ".claude", "projects")); err != nil {
		t.Fatal(err)
	}
	parked, err := guest().Install(context.Background(), bytes.NewReader(stored), "s2")
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(filepath.Join(ah, parked)); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("parked link: %v %v", fi, err)
	}
	if ents, _ := os.ReadDir(outside); len(ents) != 1 {
		t.Fatalf("the link's target changed: %v", ents)
	}
	if b, err := os.ReadFile(filepath.Join(ah, ".claude", "projects", "-workspace", "a.jsonl")); err != nil || string(b) != "restored\n" {
		t.Fatalf("restored: %q %v", b, err)
	}
}

// TestInstallBadArchiveKeepsCurrent: an archive that does not unpack leaves
// the current projects in place and no half-written directory.
func TestInstallBadArchiveKeepsCurrent(t *testing.T) {
	_, ah := fakeJail(t)
	writeFile(t, filepath.Join(ah, ".claude", "projects", "-workspace", "cur.jsonl"), "cur\n")
	if _, err := guest().Install(context.Background(), strings.NewReader("garbage"), "s3"); !errors.Is(err, ErrNotSwapped) {
		t.Fatalf("want ErrNotSwapped, got %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(ah, ".claude", "projects", "-workspace", "cur.jsonl")); err != nil || string(b) != "cur\n" {
		t.Fatalf("current: %q %v", b, err)
	}
	ents, _ := os.ReadDir(filepath.Join(ah, ".claude"))
	if len(ents) != 1 {
		t.Fatalf(".claude holds %v", ents)
	}
	if _, err := guest().Install(context.Background(), strings.NewReader(""), "../x"); err == nil {
		t.Fatal("a bad stamp was accepted")
	}
}

// TestInstallUnknownFailureIsNotNotSwapped: a failure the script did not
// report as "nothing changed" (a timeout, a lost transport) is never
// ErrNotSwapped: the swap may have happened.
func TestInstallUnknownFailureIsNotNotSwapped(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("bash", proc.Result{Code: 255})
	g := Guest{R: f, Workspace: "/lever", Agent: "mgr"}
	_, err := g.Install(context.Background(), strings.NewReader("x"), "s4")
	if err == nil || errors.Is(err, ErrNotSwapped) {
		t.Fatalf("err = %v", err)
	}
}

// TestTranscripts: only a home with no transcript content proves there is
// no conversation; content, a link, a special file, a parked projects
// directory or an unreadable directory never does.
func TestTranscripts(t *testing.T) {
	home, ah := fakeJail(t)
	cl := filepath.Join(ah, ".claude")
	want := func(name string, w Transcripts) {
		t.Helper()
		got, err := guest().Transcripts(context.Background())
		if err != nil || got != w {
			t.Fatalf("%s: got %v, %v; want %v", name, got, err, w)
		}
	}
	want("no .claude", TranscriptsNone)
	if err := os.Mkdir(cl, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(cl, "settings.json"), "{}")
	want("no projects", TranscriptsNone)
	if err := os.MkdirAll(filepath.Join(cl, "projects", "-workspace", "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(cl, "projects", "-workspace", "empty.jsonl"), "")
	want("empty directories and an empty file", TranscriptsNone)

	writeFile(t, filepath.Join(cl, "projects", "-workspace", "sub", "s.jsonl"), "{}\n")
	want("a transcript", TranscriptsSome)
	if err := os.Remove(filepath.Join(cl, "projects", "-workspace", "sub", "s.jsonl")); err != nil {
		t.Fatal(err)
	}

	secret := filepath.Join(home, "secret")
	writeFile(t, secret, "SECRET")
	link := filepath.Join(cl, "projects", "-workspace", "l.jsonl")
	if err := os.Symlink(secret, link); err != nil {
		t.Fatal(err)
	}
	want("a link", TranscriptsOther)
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("mkfifo", filepath.Join(cl, "projects", "fifo")).Run(); err == nil {
		want("a fifo", TranscriptsOther)
		if err := os.Remove(filepath.Join(cl, "projects", "fifo")); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(cl, "projects.lever-replaced-20261012T100000Z"), 0o700); err != nil {
		t.Fatal(err)
	}
	want("parked transcripts", TranscriptsOther)
	if err := os.Remove(filepath.Join(cl, "projects.lever-replaced-20261012T100000Z")); err != nil {
		t.Fatal(err)
	}
	want("back to empty", TranscriptsNone)

	if os.Geteuid() != 0 {
		locked := filepath.Join(cl, "projects", "-workspace", "sub")
		if err := os.Chmod(locked, 0); err != nil {
			t.Fatal(err)
		}
		_, err := guest().Transcripts(context.Background())
		_ = os.Chmod(locked, 0o700)
		if err == nil {
			t.Fatal("an unreadable directory proved nothing is there")
		}
	}

	if err := os.RemoveAll(filepath.Join(cl, "projects")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "elsewhere"), filepath.Join(cl, "projects")); err != nil {
		t.Fatal(err)
	}
	if _, err := guest().Transcripts(context.Background()); !errors.Is(err, ErrNotPlainDir) {
		t.Fatalf("projects link: %v", err)
	}
	if err := os.Remove(filepath.Join(cl, "projects")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(cl); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "elsewhere"), cl); err != nil {
		t.Fatal(err)
	}
	if _, err := guest().Transcripts(context.Background()); !errors.Is(err, ErrNotPlainDir) {
		t.Fatalf(".claude link: %v", err)
	}
	g := guest()
	g.Agent = "other"
	if _, err := g.Transcripts(context.Background()); !errors.Is(err, ErrNoHome) {
		t.Fatalf("no home: %v", err)
	}
}

// TestReplaceLeavesOnlyTheSession: Replace installs one session's
// transcripts, or none, and deletes everything the home held of any other:
// the projects it replaced, an earlier parked copy, and Claude's per-session
// state beside them. Credentials and settings stay.
func TestReplaceLeavesOnlyTheSession(t *testing.T) {
	home, ah := fakeJail(t)
	claude := filepath.Join(ah, ".claude")
	writeFile(t, filepath.Join(claude, "projects", "-workspace", "other.jsonl"), "other session\n")
	writeFile(t, filepath.Join(claude, "projects.lever-replaced-old", "-workspace", "older.jsonl"), "older\n")
	for _, d := range []string{"sessions/123.json", "todos/x.json", "file-history/x/1", "session-env/x", "history.jsonl", "plans/p.md", "paste-cache/1"} {
		writeFile(t, filepath.Join(claude, d), "state")
	}
	// The agent locked one away from deletion.
	writeFile(t, filepath.Join(claude, "plans", "locked", "f"), "x")
	if err := os.Chmod(filepath.Join(claude, "plans", "locked"), 0o500); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(claude, ".credentials.json"), "TOKEN")
	writeFile(t, filepath.Join(claude, "settings.json"), "{}")
	outside := filepath.Join(home, "outside")
	writeFile(t, filepath.Join(outside, "keep"), "k")
	if err := os.Symlink(outside, filepath.Join(claude, "todos-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(claude, "file-history", "x", "1")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(claude, "file-history", "x", "1")); err != nil {
		t.Fatal(err)
	}

	stored := mkTar(t, entry{name: "-workspace/mine.jsonl", typ: '0', body: "my session\n"})
	if err := guest().Replace(context.Background(), bytes.NewReader(stored), "20261130T100000Z"); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	ents, _ := os.ReadDir(claude)
	for _, e := range ents {
		got[e.Name()] = true
	}
	for _, want := range []string{"projects", ".credentials.json", "settings.json", "todos-link"} {
		if !got[want] {
			t.Errorf("%s gone: %v", want, got)
		}
	}
	for _, gone := range []string{"projects.lever-replaced-old", "sessions", "todos", "file-history", "session-env", "history.jsonl", "plans", "paste-cache"} {
		if got[gone] {
			t.Errorf("%s left in the home", gone)
		}
	}
	files, _ := filepath.Glob(filepath.Join(claude, "projects", "*", "*"))
	if len(files) != 1 || filepath.Base(files[0]) != "mine.jsonl" {
		t.Fatalf("projects holds %v", files)
	}
	if ents, _ := os.ReadDir(outside); len(ents) != 1 {
		t.Fatalf("deleted through a link: %v", ents)
	}

	// A new session: projects is emptied.
	if err := guest().Replace(context.Background(), nil, "20261130T100001Z"); err != nil {
		t.Fatal(err)
	}
	if ents, err := os.ReadDir(filepath.Join(claude, "projects")); err != nil || len(ents) != 0 {
		t.Fatalf("empty session: %v %v", ents, err)
	}
}

// TestReplaceRefusesLinksAndBadArchives: a .claude link is never entered,
// and an archive that does not unpack changes nothing.
func TestReplaceRefusesLinksAndBadArchives(t *testing.T) {
	home, ah := fakeJail(t)
	outside := filepath.Join(home, "outside")
	writeFile(t, filepath.Join(outside, "keep"), "k")
	if err := os.Symlink(outside, filepath.Join(ah, ".claude")); err != nil {
		t.Fatal(err)
	}
	if err := guest().Replace(context.Background(), nil, "s1"); !errors.Is(err, ErrNotSwapped) || !errors.Is(err, ErrNotPlainDir) {
		t.Fatalf(".claude link: %v", err)
	}
	if ents, _ := os.ReadDir(outside); len(ents) != 1 {
		t.Fatalf("wrote through the link: %v", ents)
	}
	if err := os.Remove(filepath.Join(ah, ".claude")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(ah, ".claude", "projects", "-workspace", "cur.jsonl"), "cur\n")
	if err := guest().Replace(context.Background(), strings.NewReader("garbage"), "s2"); !errors.Is(err, ErrNotSwapped) {
		t.Fatalf("bad archive: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(ah, ".claude", "projects", "-workspace", "cur.jsonl")); err != nil || string(b) != "cur\n" {
		t.Fatalf("current changed: %q %v", b, err)
	}
	if m, _ := filepath.Glob(filepath.Join(ah, ".claude", "projects.lever-*")); len(m) != 0 {
		t.Fatalf("left %v", m)
	}
	if err := guest().Replace(context.Background(), nil, "bad stamp!"); err == nil {
		t.Fatal("bad stamp accepted")
	}
}

// podmanHome makes a podman agent's home (no scion registration at all) and
// returns it with a Guest that names it directly.
func podmanHome(t *testing.T) (string, Guest) {
	t.Helper()
	needGNU(t)
	base := t.TempDir()
	t.Setenv("HOME", base)
	h := filepath.Join(base, ".lever", "agents", "lever", "w1", "home")
	if err := os.MkdirAll(h, 0o700); err != nil {
		t.Fatal(err)
	}
	return h, Guest{R: proc.RealRunner{}, Agent: "w1", Home: h}
}

// TestHomeSetCaptureInstallReplace: with Home set the scripts work in that
// directory, with no scion registration to find.
func TestHomeSetCaptureInstallReplace(t *testing.T) {
	h, g := podmanHome(t)
	ctx := context.Background()
	if _, found, _, err := g.Capture(ctx); err != nil || found {
		t.Fatalf("empty home: found=%v err=%v", found, err)
	}
	writeFile(t, filepath.Join(h, ".claude", "projects", "-workspace", "s.jsonl"), "session\n")
	if tr, err := g.Transcripts(ctx); err != nil || tr != TranscriptsSome {
		t.Fatalf("transcripts: %v %v", tr, err)
	}
	arch, found, _, err := g.Capture(ctx)
	if err != nil || !found || arch == "" {
		t.Fatalf("capture: found=%v err=%v", found, err)
	}
	stored := mkTar(t, entry{name: "-workspace/new.jsonl", typ: '0', body: "new\n"})
	parked, err := g.Install(ctx, bytes.NewReader(stored), "20261212T000000Z")
	if err != nil || parked == "" {
		t.Fatalf("install: parked=%q err=%v", parked, err)
	}
	if b, err := os.ReadFile(filepath.Join(h, ".claude", "projects", "-workspace", "new.jsonl")); err != nil || string(b) != "new\n" {
		t.Fatalf("installed: %q %v", b, err)
	}
	if err := g.Replace(ctx, nil, "20261212T000001Z"); err != nil {
		t.Fatalf("replace: %v", err)
	}
	if tr, err := g.Transcripts(ctx); err != nil || tr != TranscriptsNone {
		t.Fatalf("after replace: %v %v", tr, err)
	}
}

// TestHomeSetRefusesLinkAndBadPaths: a Home that is a link, missing, or not
// a clean absolute path is refused and nothing is read or written.
func TestHomeSetRefusesLinkAndBadPaths(t *testing.T) {
	h, g := podmanHome(t)
	ctx := context.Background()
	other := filepath.Join(filepath.Dir(h), "other")
	writeFile(t, filepath.Join(other, ".claude", "projects", "-workspace", "x.jsonl"), "secret\n")
	if err := os.RemoveAll(h); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, h); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := g.Capture(ctx); !errors.Is(err, ErrNoHome) {
		t.Fatalf("linked home capture: %v", err)
	}
	if _, err := g.Install(ctx, strings.NewReader(""), "20261212T000000Z"); !errors.Is(err, ErrNoHome) || !errors.Is(err, ErrNotSwapped) {
		t.Fatalf("linked home install: %v", err)
	}
	if err := g.Replace(ctx, nil, "20261212T000000Z"); !errors.Is(err, ErrNoHome) {
		t.Fatalf("linked home replace: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(other, ".claude", "projects", "-workspace", "x.jsonl")); err != nil || string(b) != "secret\n" {
		t.Fatalf("the link's target changed: %q %v", b, err)
	}
	g.Home = filepath.Join(filepath.Dir(h), "missing")
	if _, err := g.Transcripts(ctx); !errors.Is(err, ErrNoHome) {
		t.Fatalf("missing home: %v", err)
	}
	for _, bad := range []string{"relative/home", "/a/../b", "/", "/a\nb"} {
		g.Home = bad
		if _, _, _, err := g.Capture(ctx); err == nil || errors.Is(err, ErrNoHome) {
			t.Fatalf("home %q: %v", bad, err)
		}
	}
}
