package guest

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/backend/types"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/scion/layout"
	"github.com/stevegeek/lever/internal/scion/projectmarker"
)

func TestParseScionStateMarkerAndEntries(t *testing.T) {
	out := "MARKER 1 c857bb16-0000-4000-8000-000000000000\nENTRY lever__c857bb16 /lever\nENTRY scratch__b3b56fb7 /lever/workers/scratch\nENTRY lever__d00dfeed\n"
	st := parseScionState(out)
	if !st.MarkerPresent || st.ProjectID != "c857bb16-0000-4000-8000-000000000000" {
		t.Fatalf("MARKER 1 <id> must parse as present with the ID: %+v", st)
	}
	if len(st.Entries) != 3 || st.Entries[2] != (types.ScionProjectEntry{Name: "lever__d00dfeed"}) {
		t.Fatalf("want 3 entries, got %d: %+v", len(st.Entries), st.Entries)
	}
	if st.Entries[0].Name != "lever__c857bb16" || st.Entries[0].WorkspacePath != "/lever" {
		t.Fatalf("entry 0 wrong: %+v", st.Entries[0])
	}
	if st.Entries[1].WorkspacePath != "/lever/workers/scratch" {
		t.Fatalf("entry 1 workspace wrong: %+v", st.Entries[1])
	}
}

func TestParseScionStateMarkerAbsent(t *testing.T) {
	// The bad-teardown signature: registered, but the in-tree marker is gone.
	st := parseScionState("MARKER 0\nENTRY lever__c857bb16 /lever\n")
	if st.MarkerPresent {
		t.Fatal("MARKER 0 must parse as absent")
	}
	if len(st.Entries) != 1 {
		t.Fatalf("want 1 entry, got %d", len(st.Entries))
	}
}

func TestParseScionStateNoEntries(t *testing.T) {
	st := parseScionState("MARKER 1 p1\n")
	if !st.MarkerPresent || len(st.Entries) != 0 {
		t.Fatalf("marker present, no entries; got present=%v entries=%d", st.MarkerPresent, len(st.Entries))
	}
}

func TestParseScionStateIgnoresJunk(t *testing.T) {
	// Malformed/short lines are skipped, not fatal (fail-safe: "nothing stale").
	st := parseScionState("\nENTRY\nENTRY a /x extra\ngarbage line here\nMARKER\nENTRY a /x\n")
	if len(st.Entries) != 1 || st.Entries[0].Name != "a" {
		t.Fatalf("only the well-formed ENTRY should survive; got %+v", st.Entries)
	}
	if st.MarkerPresent {
		t.Fatal("a bare MARKER line (no value) must not read as present")
	}
	for _, line := range []string{"MARKER 1", "MARKER 1 ../x", "MARKER 1 a b", "MARKER 0 p1"} {
		if st := parseScionState(line + "\n"); st.MarkerPresent || st.ProjectID != "" {
			t.Errorf("%q read as a marker: %+v", line, st)
		}
	}
}

// TestRemoveScionProjectConfigsIssuesThroughUserPrefix proves the removal
// script is emitted through the machine-only UserPrefix (mirroring
// ReadScionProjectState's transport) and that the script's rm loop targets the
// given workspace path.
func TestRemoveScionProjectConfigsIssuesThroughUserPrefix(t *testing.T) {
	for _, shape := range prefixShapes("lever-x") {
		t.Run(shape.name, func(t *testing.T) {
			f := proc.NewFakeRunner()
			f.Script(strings.Join(shape.userPrefix, " "), proc.Result{})
			g := Guest{Host: f, UserPrefix: shape.userPrefix}

			if err := g.RemoveScionProjectConfigs(context.Background(), "/lever/workers/scratch"); err != nil {
				t.Fatalf("RemoveScionProjectConfigs: %v", err)
			}
			if len(f.Calls) != 1 {
				t.Fatalf("expected 1 call, got %d: %+v", len(f.Calls), f.Calls)
			}
			call := f.Calls[0]
			wantPrefix := append(append([]string{}, shape.userPrefix[1:]...), "bash", "-lc")
			if call.Name != shape.userPrefix[0] || !equalPrefix(call.Args, wantPrefix) {
				t.Fatalf("call = %+v, want name %q then prefix %v", call, shape.userPrefix[0], wantPrefix)
			}
			script := call.Args[len(call.Args)-1]
			if !strings.Contains(script, "'/lever/workers/scratch'") {
				t.Errorf("script missing quoted target workspace path: %q", script)
			}
			if !strings.Contains(script, "project-configs") || !strings.Contains(script, "workspace_path:") {
				t.Errorf("script missing project-configs glob or workspace_path grep: %q", script)
			}
			if !strings.Contains(script, "rm -rf") {
				t.Errorf("script missing the rm -rf removal: %q", script)
			}
		})
	}
}

// TestRemoveScionProjectConfigsErrorsOnGuestFailure proves it surfaces (not
// swallows) a failure of the guest command itself, mirroring
// ReadScionProjectState's error handling.
func TestRemoveScionProjectConfigsErrorsOnGuestFailure(t *testing.T) {
	f := proc.NewFakeRunner() // no Script registered ⇒ unscripted-command error
	g := Guest{Host: f, UserPrefix: []string{"orb", "-m", "lever-x"}}

	if err := g.RemoveScionProjectConfigs(context.Background(), "/lever"); err == nil {
		t.Fatal("expected an error when the guest command fails, got nil")
	}
}

// writeProjectConfig creates $HOME/.scion/project-configs/<name>/.scion/settings.yaml
// with the given workspace_path (empty ⇒ no workspace_path line at all).
func writeProjectConfig(t *testing.T, home, name, workspacePath string) string {
	t.Helper()
	dir := filepath.Join(home, ".scion", "project-configs", name, ".scion")
	body := "project_id: " + name + "\n"
	if workspacePath != "" {
		body += "workspace_path: " + workspacePath + "\n"
	}
	write(t, filepath.Join(dir, "settings.yaml"), body)
	return filepath.Join(home, ".scion", "project-configs", name)
}

// TestScionConfigRemoveScriptDeletesOnlyMatches runs the ACTUAL bash body
// against a real temp filesystem, because substring assertions cannot prove a
// destructive `rm -rf` deletes the right dirs and only those.
func TestScionConfigRemoveScriptDeletesOnlyMatches(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	home := t.TempDir()

	// Two entries claim /lever, one claims the worker path, one has no
	// workspace_path line at all.
	mgr1 := writeProjectConfig(t, home, "lever__aaaa1111", "/lever")
	mgr2 := writeProjectConfig(t, home, "old__bbbb2222", "/lever")
	worker := writeProjectConfig(t, home, "worker__cccc3333", "/lever/workers/worker")
	noWP := writeProjectConfig(t, home, "legacy__dddd4444", "")
	// A scion with the directory marker records no workspace_path: the entry
	// named for the workspace's slug is its registration.
	newLayout := writeProjectConfig(t, home, "lever__eeee5555", "")
	likeSlug := writeProjectConfig(t, home, "lever-two__ffff6666", "")
	// An entry that is a link: the link goes, never what it points at.
	outside := writeProjectConfig(t, t.TempDir(), "x__99999999", "")
	linked := filepath.Join(home, ".scion", "project-configs", "lever__77777777")
	if err := os.Symlink(outside, linked); err != nil {
		t.Fatal(err)
	}

	run := func() {
		t.Helper()
		cmd := exec.Command("bash", "-lc", scionConfigRemoveScript("/lever"))
		cmd.Env = append(os.Environ(), "HOME="+home)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("script failed: %v\n%s", err, out)
		}
	}

	run()

	exists := func(p string) bool { _, err := os.Stat(p); return err == nil }
	if exists(mgr1) {
		t.Errorf("mgr1 (%s) should have been removed", mgr1)
	}
	if exists(mgr2) {
		t.Errorf("mgr2 (%s) should have been removed", mgr2)
	}
	if !exists(worker) {
		t.Errorf("worker (%s, workspace_path /lever/workers/worker) must survive an exact-match /lever removal", worker)
	}
	if !exists(noWP) {
		t.Errorf("no-workspace_path entry (%s) must survive", noWP)
	}
	if exists(newLayout) {
		t.Errorf("the entry named for the slug (%s) should have been removed", newLayout)
	}
	if !exists(likeSlug) {
		t.Errorf("an entry for another slug (%s) must survive", likeSlug)
	}
	if _, err := os.Lstat(linked); !os.IsNotExist(err) {
		t.Errorf("the linked entry should have been removed: %v", err)
	}
	if !exists(filepath.Join(outside, ".scion", "settings.yaml")) {
		t.Errorf("what a linked entry points at must survive")
	}

	// Idempotent: a second run removes nothing more and doesn't error.
	run()
	if exists(mgr1) || exists(mgr2) {
		t.Error("second run should keep the /lever entries removed")
	}
	if !exists(worker) || !exists(noWP) {
		t.Error("second run must not touch the surviving entries")
	}
}

// The four scenarios below pin scionProjectRegistered: registered requires
// BOTH exactly one matching entry AND the in-tree marker.

func TestScionProjectRegisteredOneMatchingEntryPlusMarker(t *testing.T) {
	st := types.ScionProjectState{
		MarkerPresent: true, ProjectID: testProjectID,
		Entries: []types.ScionProjectEntry{{Name: "lever__aaaa1111", WorkspacePath: "/lever"}},
	}
	if !scionProjectRegistered(st, "/lever") {
		t.Fatal("exactly one matching entry + marker present must be registered")
	}
}

const testProjectID = "aaaa1111-0000-4000-8000-000000000000"

// A scion with the directory marker writes no workspace_path: the entry is
// found by the name scion gives it, from the workspace's slug and the
// marker's ID, and only the entry the marker names is a sound registration.
func TestScionProjectRegisteredByEntryName(t *testing.T) {
	one := func(name string) types.ScionProjectState {
		return types.ScionProjectState{MarkerPresent: true, ProjectID: testProjectID,
			Entries: []types.ScionProjectEntry{{Name: name}, {Name: "other__aaaa1111"}, {Name: "lever-x__aaaa1111"}}}
	}
	if !scionProjectRegistered(one("lever__aaaa1111"), "/lever") {
		t.Fatal("the entry the marker names must be registered")
	}
	if scionProjectRegistered(one("lever__bbbb2222"), "/lever") {
		t.Fatal("an entry the marker does not name must not be registered")
	}
	st := one("lever__aaaa1111")
	st.Entries = append(st.Entries, types.ScionProjectEntry{Name: "lever__cccc3333"})
	if scionProjectRegistered(st, "/lever") {
		t.Fatal("two entries for the workspace's slug must not be registered")
	}
	st = one("lever__aaaa1111")
	st.Entries = append(st.Entries, types.ScionProjectEntry{Name: "old__dddd4444", WorkspacePath: "/lever"})
	if scionProjectRegistered(st, "/lever") {
		t.Fatal("a second, older entry recording the workspace must not be registered")
	}
	if scionProjectRegistered(one("lever__aaaa1111"), "/Lever Tree") {
		t.Fatal("a workspace whose slug lever cannot derive matches by workspace_path only")
	}
}

func TestScionProjectRegisteredZeroEntries(t *testing.T) {
	st := types.ScionProjectState{MarkerPresent: true}
	if scionProjectRegistered(st, "/lever") {
		t.Fatal("zero entries must not be registered")
	}
}

func TestScionProjectRegisteredDuplicateEntries(t *testing.T) {
	st := types.ScionProjectState{
		MarkerPresent: true, ProjectID: testProjectID,
		Entries: []types.ScionProjectEntry{
			{Name: "lever__aaaa1111", WorkspacePath: "/lever"},
			{Name: "x__bbbb2222", WorkspacePath: "/lever"},
		},
	}
	if scionProjectRegistered(st, "/lever") {
		t.Fatal("two entries claiming the same workspace path must not be registered")
	}
}

func TestScionProjectRegisteredEntryWithoutMarker(t *testing.T) {
	// The bad-teardown signature: one entry claims the workspace, but the
	// in-tree marker is gone.
	st := types.ScionProjectState{
		MarkerPresent: false,
		Entries:       []types.ScionProjectEntry{{Name: "lever__aaaa1111", WorkspacePath: "/lever"}},
	}
	if scionProjectRegistered(st, "/lever") {
		t.Fatal("an entry without the in-tree marker must not be registered")
	}
}

// TestScionProjectRegisteredIgnoresOtherWorkspacePaths proves an entry for a
// DIFFERENT workspace (e.g. a worker's registration) doesn't count toward this
// workspace's check.
func TestScionProjectRegisteredIgnoresOtherWorkspacePaths(t *testing.T) {
	st := types.ScionProjectState{
		MarkerPresent: true, ProjectID: testProjectID, // this workspace's own marker
		Entries: []types.ScionProjectEntry{{Name: "worker__cccc3333", WorkspacePath: "/lever/workers/worker"}},
	}
	if scionProjectRegistered(st, "/lever") {
		t.Fatal("an entry for a different workspace path must not count as this one's registration")
	}
}

// TestScionProjectRegisteredIssuesThroughUserPrefix proves ScionProjectRegistered
// reuses ReadScionProjectState's transport (same script, same UserPrefix, one
// call) rather than duplicating it, and resolves the predicate correctly over
// a live (fake) report.
func TestScionProjectRegisteredIssuesThroughUserPrefix(t *testing.T) {
	for _, shape := range prefixShapes("lever-x") {
		t.Run(shape.name, func(t *testing.T) {
			f := proc.NewFakeRunner()
			f.Script(strings.Join(shape.userPrefix, " "), proc.Result{Stdout: "MARKER 1 aaaa1111-0000-4000-8000-000000000000\nENTRY lever__aaaa1111 /lever\n"})
			g := Guest{Host: f, UserPrefix: shape.userPrefix}

			ok, err := g.ScionProjectRegistered(context.Background(), "/lever")
			if err != nil {
				t.Fatalf("ScionProjectRegistered: %v", err)
			}
			if !ok {
				t.Fatal("expected registered=true for one matching entry + marker present")
			}
			if len(f.Calls) != 1 {
				t.Fatalf("expected 1 call (shared transport with ReadScionProjectState), got %d: %+v", len(f.Calls), f.Calls)
			}
		})
	}
}

// TestScionProjectRegisteredNotRegisteredOverTransport is the same transport
// proof for the negative case (no entries at all).
func TestScionProjectRegisteredNotRegisteredOverTransport(t *testing.T) {
	f := proc.NewFakeRunner()
	g := Guest{Host: f, UserPrefix: []string{"orb", "-m", "lever-x"}}
	f.Script(strings.Join(g.UserPrefix, " "), proc.Result{Stdout: "MARKER 1 aaaa1111-0000-4000-8000-000000000000\n"})

	ok, err := g.ScionProjectRegistered(context.Background(), "/lever")
	if err != nil {
		t.Fatalf("ScionProjectRegistered: %v", err)
	}
	if ok {
		t.Fatal("expected registered=false with zero entries")
	}
}

// TestScionProjectRegisteredErrorsOnGuestFailure proves it surfaces (not
// swallows) a failure of the guest command itself, mirroring
// ReadScionProjectState's error handling — the register apply step relies on
// seeing a non-nil error to fail OPEN to the destructive path.
func TestScionProjectRegisteredErrorsOnGuestFailure(t *testing.T) {
	f := proc.NewFakeRunner() // no Script registered ⇒ unscripted-command error
	g := Guest{Host: f, UserPrefix: []string{"orb", "-m", "lever-x"}}

	if _, err := g.ScionProjectRegistered(context.Background(), "/lever"); err == nil {
		t.Fatal("expected an error when the guest command fails, got nil")
	}
}

// writeHubProjectConfig writes a project settings.yaml shaped like scion's own:
// a `hub:` block with an indented endpoint, plus a workspace_path.
func writeHubProjectConfig(t *testing.T, home, name, workspacePath, endpoint string) string {
	t.Helper()
	dir := filepath.Join(home, ".scion", "project-configs", name, ".scion")
	body := "schema_version: \"1\"\nhub:\n    enabled: true\n    linked: true\n"
	if endpoint != "" {
		body += "    endpoint: " + endpoint + "\n"
	}
	body += "    project_id: 9514fed3\ncli:\n    autohelp: true\n"
	if workspacePath != "" {
		body += "workspace_path: " + workspacePath + "\n"
	}
	p := filepath.Join(dir, "settings.yaml")
	write(t, p, body)
	return p
}

func readFileString(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestScionHubEndpointRepairScript runs the ACTUAL bash body against a real
// filesystem.
func TestScionHubEndpointRepairScript(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	home := t.TempDir()
	const real = "http://127.0.0.1:8080"

	stale := writeHubProjectConfig(t, home, "lever__aaaa1111", "/lever", "http://127.0.0.1:48080")
	already := writeHubProjectConfig(t, home, "lever__bbbb2222", "/lever", real)
	otherWP := writeHubProjectConfig(t, home, "worker__cccc3333", "/lever/workers/worker", "http://127.0.0.1:48080")
	noEndpoint := writeHubProjectConfig(t, home, "legacy__dddd4444", "/lever", "")
	newLayout := writeHubProjectConfig(t, home, "lever__eeee5555", "", "http://127.0.0.1:48080")
	otherSlug := writeHubProjectConfig(t, home, "leverage__ffff6666", "", "http://127.0.0.1:48080")

	run := func() string {
		t.Helper()
		cmd := exec.Command("bash", "-lc", scionHubEndpointRepairScript("/lever", real))
		cmd.Env = append(os.Environ(), "HOME="+home)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("script failed: %v\n%s", err, out)
		}
		return string(out)
	}

	out := run()

	if got := readFileString(t, stale); !strings.Contains(got, "    endpoint: "+real) {
		t.Errorf("stale endpoint not repaired:\n%s", got)
	}
	if got := readFileString(t, stale); strings.Contains(got, "48080") {
		t.Errorf("throwaway endpoint still present:\n%s", got)
	}
	// Indentation must survive: scion re-reads this as YAML.
	if got := readFileString(t, stale); !strings.Contains(got, "hub:\n    enabled: true") {
		t.Errorf("hub block shape broken:\n%s", got)
	}
	if !strings.Contains(out, "REPAIRED") {
		t.Errorf("a repair should be reported, got %q", out)
	}
	if got := readFileString(t, newLayout); !strings.Contains(got, "    endpoint: "+real) {
		t.Errorf("the entry named for the slug was not repaired:\n%s", got)
	}
	if got := readFileString(t, otherSlug); !strings.Contains(got, "48080") {
		t.Errorf("an entry for another slug must be left alone:\n%s", got)
	}
	// A different workspace_path is not ours to touch.
	if got := readFileString(t, otherWP); !strings.Contains(got, "48080") {
		t.Errorf("an entry for another workspace must be left alone:\n%s", got)
	}
	// Already-correct and endpoint-less entries are untouched.
	if got := readFileString(t, already); strings.Count(got, "endpoint:") != 1 {
		t.Errorf("already-correct entry was rewritten:\n%s", got)
	}
	if got := readFileString(t, noEndpoint); strings.Contains(got, "endpoint:") {
		t.Errorf("an entry with no endpoint must not gain one:\n%s", got)
	}

	// Idempotent: a second run changes nothing and reports nothing.
	before := readFileString(t, stale)
	if out2 := run(); strings.Contains(out2, "REPAIRED") {
		t.Errorf("second run should be a no-op, got %q", out2)
	}
	if readFileString(t, stale) != before {
		t.Error("second run modified the file")
	}
}

// TestMarkerStateScript runs the marker check under bash: only a directory
// holding a regular project-id with one valid ID is a marker. Links, a
// one-file marker and malformed content are not.
func TestMarkerStateScript(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	if _, err := exec.LookPath("timeout"); err != nil {
		t.Skip("no timeout(1)")
	}
	idFile := func(content string) func(t *testing.T, dir, m string) {
		return func(t *testing.T, _, m string) { write(t, filepath.Join(m, projectmarker.ProjectIDFile), content) }
	}
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, dir, m string)
		want  string
	}{
		{"directory marker", idFile(testProjectID + "\n"), "MARKER 1 " + testProjectID},
		{"no trailing newline", idFile(testProjectID), "MARKER 1 " + testProjectID},
		{"absent", func(*testing.T, string, string) {}, "MARKER 0"},
		{"one-file marker", func(t *testing.T, _, m string) { mustWrite(t, m) }, "MARKER 0"},
		{"empty directory", func(t *testing.T, _, m string) {
			if err := os.Mkdir(m, 0o700); err != nil {
				t.Fatal(err)
			}
		}, "MARKER 0"},
		{"dangling symlink", func(t *testing.T, dir, m string) { mustLink(t, filepath.Join(dir, "nowhere"), m) }, "MARKER 0"},
		{".scion links to a marker directory", func(t *testing.T, dir, m string) {
			write(t, filepath.Join(dir, "d", projectmarker.ProjectIDFile), testProjectID+"\n")
			mustLink(t, filepath.Join(dir, "d"), m)
		}, "MARKER 0"},
		{"project-id is a link", func(t *testing.T, dir, m string) {
			write(t, filepath.Join(dir, "id"), testProjectID+"\n")
			if err := os.Mkdir(m, 0o700); err != nil {
				t.Fatal(err)
			}
			mustLink(t, filepath.Join(dir, "id"), filepath.Join(m, projectmarker.ProjectIDFile))
		}, "MARKER 0"},
		{"two lines", idFile(testProjectID + "\nx\n"), "MARKER 0"},
		{"oversized", idFile(strings.Repeat("a", 129) + "\n"), "MARKER 0"},
		{"a space", idFile("a b\n"), "MARKER 0"},
		{"a path", idFile("../a\n"), "MARKER 0"},
		{"non-ASCII letter", idFile("caf\u00e9\n"), "MARKER 0"},
		{"a NUL", idFile("ab\x00cd\n"), "MARKER 0"},
		{"a CR", idFile(testProjectID + "\r\n"), "MARKER 0"},
		{"two trailing newlines", idFile(testProjectID + "\n\n"), "MARKER 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			ws := filepath.Join(dir, "ws")
			if err := os.Mkdir(ws, 0o700); err != nil {
				t.Fatal(err)
			}
			tc.setup(t, dir, filepath.Join(ws, layout.ProjectMarker))
			cmd := exec.Command("bash", "-c", markerStateScript(ws))
			cmd.Env = append(os.Environ(), "LC_ALL=C.UTF-8")
			out, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.TrimSpace(string(out)); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func mustWrite(t *testing.T, p string) {
	t.Helper()
	if err := os.WriteFile(p, []byte("project-id: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func mustLink(t *testing.T, target, p string) {
	t.Helper()
	if err := os.Symlink(target, p); err != nil {
		t.Fatal(err)
	}
}
