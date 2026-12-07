//go:build unix

package host

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/backend/types"
	"github.com/stevegeek/lever/internal/proc"
)

// These tests run the marker scripts under the machine's sh and GNU
// coreutils (timeout, mv -T), as the jail does.

const pmID = "0f1e2d3c-4b5a-4968-8776-655443322110"

func needMarkerTools(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	for _, tool := range []string{"mv", "dd"} {
		if out, err := exec.Command(tool, "--version").Output(); err != nil || !strings.Contains(string(out), "GNU") {
			t.Skip("needs GNU coreutils")
		}
	}
	if _, err := exec.LookPath("timeout"); err != nil {
		t.Skip("no timeout(1)")
	}
}

// pmTree returns a tree named like lever's mount point, so its slug is lever.
func pmTree(t *testing.T) string {
	t.Helper()
	needMarkerTools(t)
	jp := filepath.Join(t.TempDir(), "lever")
	if err := os.Mkdir(jp, 0o755); err != nil {
		t.Fatal(err)
	}
	return jp
}

func pmWrite(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func pmLink(t *testing.T, target, p string) {
	t.Helper()
	if err := os.Symlink(target, p); err != nil {
		t.Fatal(err)
	}
}

func pmMkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

func pmRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func pmGone(t *testing.T, p string) {
	t.Helper()
	if _, err := os.Lstat(p); !os.IsNotExist(err) {
		t.Fatalf("%s still exists (lstat err %v)", p, err)
	}
}

func pmKept(t *testing.T, p string) {
	t.Helper()
	if _, err := os.Lstat(p); err != nil {
		t.Fatalf("%s was removed: %v", p, err)
	}
}

func legacyMarker(id, slug string) string {
	return "project-id: " + id + "\nproject-name: " + slug + "\nproject-slug: " + slug + "\n"
}

func TestReadProjectMarkerReadsTheDirectory(t *testing.T) {
	jp := pmTree(t)
	pmWrite(t, filepath.Join(jp, ".scion", "project-id"), pmID+"\n")
	pmMkdir(t, filepath.Join(jp, ".scion", "agents"))
	id, slug, err := readProjectMarker(context.Background(), proc.RealRunner{}, jp)
	if err != nil || id != pmID || slug != "lever" {
		t.Fatalf("readProjectMarker = %q, %q, %v; want %q, lever", id, slug, err, pmID)
	}
}

// Anything but a real directory holding a regular file with one valid ID is
// no marker: the tree is the manager's workspace.
func TestReadProjectMarkerRefusesHostileShapes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, jp, outside string)
	}{
		{"absent", func(*testing.T, string, string) {}},
		{"one-file marker", func(t *testing.T, jp, _ string) {
			pmWrite(t, filepath.Join(jp, ".scion"), legacyMarker(pmID, "lever"))
		}},
		{"directory without project-id", func(t *testing.T, jp, _ string) { pmMkdir(t, filepath.Join(jp, ".scion")) }},
		{".scion links to a directory", func(t *testing.T, jp, outside string) {
			pmWrite(t, filepath.Join(outside, "project-id"), pmID+"\n")
			pmLink(t, outside, filepath.Join(jp, ".scion"))
		}},
		{"project-id links to a file", func(t *testing.T, jp, outside string) {
			pmWrite(t, filepath.Join(outside, "id"), pmID+"\n")
			pmMkdir(t, filepath.Join(jp, ".scion"))
			pmLink(t, filepath.Join(outside, "id"), filepath.Join(jp, ".scion", "project-id"))
		}},
		{"project-id is a directory", func(t *testing.T, jp, _ string) { pmMkdir(t, filepath.Join(jp, ".scion", "project-id")) }},
		{"two lines", func(t *testing.T, jp, _ string) {
			pmWrite(t, filepath.Join(jp, ".scion", "project-id"), pmID+"\n"+pmID+"\n")
		}},
		{"oversized", func(t *testing.T, jp, _ string) {
			pmWrite(t, filepath.Join(jp, ".scion", "project-id"), strings.Repeat("a", 129)+"\n")
		}},
		{"a path", func(t *testing.T, jp, _ string) { pmWrite(t, filepath.Join(jp, ".scion", "project-id"), "../x\n") }},
		{"leading dash", func(t *testing.T, jp, _ string) { pmWrite(t, filepath.Join(jp, ".scion", "project-id"), "-x\n") }},
		{"empty", func(t *testing.T, jp, _ string) { pmWrite(t, filepath.Join(jp, ".scion", "project-id"), "") }},
		{"a NUL", func(t *testing.T, jp, _ string) { pmWrite(t, filepath.Join(jp, ".scion", "project-id"), "ab\x00cd\n") }},
		{"a CR", func(t *testing.T, jp, _ string) { pmWrite(t, filepath.Join(jp, ".scion", "project-id"), pmID+"\r\n") }},
		{"padded with newlines", func(t *testing.T, jp, _ string) {
			pmWrite(t, filepath.Join(jp, ".scion", "project-id"), pmID+strings.Repeat("\n", 300)+"junk")
		}},
		{"a FIFO", func(t *testing.T, jp, _ string) {
			pmMkdir(t, filepath.Join(jp, ".scion"))
			if err := exec.Command("mkfifo", filepath.Join(jp, ".scion", "project-id")).Run(); err != nil {
				t.Skip("no mkfifo")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			jp := pmTree(t)
			tc.setup(t, jp, t.TempDir())
			if id, _, err := readProjectMarker(context.Background(), proc.RealRunner{}, jp); err == nil {
				t.Fatalf("readProjectMarker accepted it: id %q", id)
			}
		})
	}
}

// TestRemoveProjectMarkerScript: the stale project-id goes, so scion init
// records a new ID, while the directory and its contents stay; a link at
// either name is removed, never followed.
func TestRemoveProjectMarkerScript(t *testing.T) {
	run := func(t *testing.T, jp string) error {
		t.Helper()
		return removeProjectMarker(context.Background(), proc.RealRunner{}, jp)
	}
	t.Run("directory marker", func(t *testing.T) {
		jp := pmTree(t)
		pmWrite(t, filepath.Join(jp, ".scion", "project-id"), pmID+"\n")
		pmWrite(t, filepath.Join(jp, ".scion", "templates", "t", "x"), "x")
		if err := run(t, jp); err != nil {
			t.Fatal(err)
		}
		pmGone(t, filepath.Join(jp, ".scion", "project-id"))
		pmKept(t, filepath.Join(jp, ".scion", "templates", "t", "x"))
	})
	t.Run("dangling project-id link", func(t *testing.T) {
		jp := pmTree(t)
		target := filepath.Join(t.TempDir(), "planted")
		pmMkdir(t, filepath.Join(jp, ".scion"))
		pmLink(t, target, filepath.Join(jp, ".scion", "project-id"))
		if err := run(t, jp); err != nil {
			t.Fatal(err)
		}
		pmGone(t, filepath.Join(jp, ".scion", "project-id"))
		pmGone(t, target)
	})
	t.Run(".scion links to a directory", func(t *testing.T) {
		jp := pmTree(t)
		outside := t.TempDir()
		pmWrite(t, filepath.Join(outside, "project-id"), pmID+"\n")
		pmLink(t, outside, filepath.Join(jp, ".scion"))
		if err := run(t, jp); err != nil {
			t.Fatal(err)
		}
		pmGone(t, filepath.Join(jp, ".scion"))
		pmKept(t, filepath.Join(outside, "project-id"))
	})
	t.Run("dangling .scion link", func(t *testing.T) {
		jp := pmTree(t)
		target := filepath.Join(t.TempDir(), "planted")
		pmLink(t, target, filepath.Join(jp, ".scion"))
		if err := run(t, jp); err != nil {
			t.Fatal(err)
		}
		pmGone(t, filepath.Join(jp, ".scion"))
		pmGone(t, target)
	})
	t.Run("one-file marker", func(t *testing.T) {
		jp := pmTree(t)
		pmWrite(t, filepath.Join(jp, ".scion"), legacyMarker(pmID, "lever"))
		if err := run(t, jp); err != nil {
			t.Fatal(err)
		}
		pmGone(t, filepath.Join(jp, ".scion"))
	})
	t.Run("project-id is a directory", func(t *testing.T) {
		jp := pmTree(t)
		pmWrite(t, filepath.Join(jp, ".scion", "project-id", "keep"), "x")
		if err := run(t, jp); err == nil {
			t.Fatal("a project-id directory was accepted")
		}
		pmKept(t, filepath.Join(jp, ".scion", "project-id", "keep"))
	})
	t.Run("absent", func(t *testing.T) {
		jp := pmTree(t)
		if err := run(t, jp); err != nil {
			t.Fatal(err)
		}
		pmGone(t, filepath.Join(jp, ".scion"))
	})
}

func noneLive(context.Context) ([]string, error) { return nil, nil }

func migrate(t *testing.T, jp string) ([]string, error) {
	t.Helper()
	var logged []string
	err := migrateProjectMarker(context.Background(), proc.RealRunner{}, jp, noneLive, func(f string, a ...any) {
		logged = append(logged, f)
	})
	return logged, err
}

// TestMigrateProjectMarkerKeepsTheID: the one-file marker becomes the marker
// directory with the same ID, in the form scion writes (the ID and a
// newline), and a second run changes nothing.
func TestMigrateProjectMarkerKeepsTheID(t *testing.T) {
	for _, tc := range []struct{ name, content string }{
		{"scion's form", legacyMarker(pmID, "lever")},
		{"quoted", "project-id: \"" + pmID + "\"\nproject-slug: 'lever'\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			jp := pmTree(t)
			pmWrite(t, filepath.Join(jp, ".scion"), tc.content)
			logged, err := migrate(t, jp)
			if err != nil {
				t.Fatal(err)
			}
			if len(logged) != 1 {
				t.Fatalf("logged %q, want one line", logged)
			}
			fi, err := os.Lstat(filepath.Join(jp, ".scion"))
			if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o755 {
				t.Fatalf(".scion after the conversion: %v, %v", fi, err)
			}
			if got := pmRead(t, filepath.Join(jp, ".scion", "project-id")); got != pmID+"\n" {
				t.Fatalf("project-id = %q", got)
			}
			if id, _, err := readProjectMarker(context.Background(), proc.RealRunner{}, jp); err != nil || id != pmID {
				t.Fatalf("readProjectMarker = %q, %v", id, err)
			}
			entries, _ := os.ReadDir(jp)
			if len(entries) != 1 {
				t.Fatalf("the tree holds %v, want only .scion", entries)
			}
			if logged, err := migrate(t, jp); err != nil || len(logged) != 0 {
				t.Fatalf("second run: %q, %v", logged, err)
			}
		})
	}
}

// A marker whose slug is not the one scion now derives would move the
// project's registration: it is refused and left as it is, and so is one that
// does not parse or names an ID scion refuses.
func TestMigrateProjectMarkerRefuses(t *testing.T) {
	for _, tc := range []struct{ name, content, want string }{
		{"another slug", legacyMarker(pmID, "other"), `records project slug "other"`},
		{"a hostile slug", legacyMarker(pmID, "x\x1b[2J"), `records project slug "x\x1b[2J"`},
		{"no id", "project-slug: lever\n", "cannot be converted"},
		{"an id scion refuses", legacyMarker("../../x", "lever"), "cannot be converted"},
		{"oversized", legacyMarker(pmID, "lever") + "#" + strings.Repeat("x", 5000) + "\n", "not one scion wrote"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			jp := pmTree(t)
			m := filepath.Join(jp, ".scion")
			pmWrite(t, m, tc.content)
			_, err := migrate(t, jp)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "--reset-hub-identity") {
				t.Fatalf("err = %v, want %q and the fix", err, tc.want)
			}
			if strings.Contains(err.Error(), "\x1b") {
				t.Fatalf("the error carries the marker's escape: %q", err)
			}
			if got := pmRead(t, m); got != tc.content {
				t.Fatalf("the marker changed: %q", got)
			}
		})
	}
}

// Anything but a regular file at .scion is not the one-file marker, and is
// left for the readers to refuse: a link is never followed.
func TestMigrateProjectMarkerLeavesOtherShapes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, jp, outside string)
	}{
		{"absent", func(*testing.T, string, string) {}},
		{"directory marker", func(t *testing.T, jp, _ string) {
			pmWrite(t, filepath.Join(jp, ".scion", "project-id"), pmID+"\n")
		}},
		{"link to a one-file marker", func(t *testing.T, jp, outside string) {
			pmWrite(t, filepath.Join(outside, "m"), legacyMarker(pmID, "lever"))
			pmLink(t, filepath.Join(outside, "m"), filepath.Join(jp, ".scion"))
		}},
		{"dangling link", func(t *testing.T, jp, outside string) {
			pmLink(t, filepath.Join(outside, "nowhere"), filepath.Join(jp, ".scion"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			jp := pmTree(t)
			outside := t.TempDir()
			tc.setup(t, jp, outside)
			before, _ := os.Readlink(filepath.Join(jp, ".scion"))
			if logged, err := migrate(t, jp); err != nil || len(logged) != 0 {
				t.Fatalf("migrate = %q, %v", logged, err)
			}
			after, _ := os.Readlink(filepath.Join(jp, ".scion"))
			if before != after {
				t.Fatalf("link changed: %q -> %q", before, after)
			}
			if _, err := os.Lstat(filepath.Join(outside, "nowhere")); !os.IsNotExist(err) {
				t.Fatal("something was written through the dangling link")
			}
		})
	}
}

// The conversion re-checks the file it read: one changed in between is left.
func TestConvertMarkerScriptRefusesAChangedFile(t *testing.T) {
	jp := pmTree(t)
	m := filepath.Join(jp, ".scion")
	pmWrite(t, m, legacyMarker(pmID, "lever"))
	out, err := exec.Command("sh", "-c", convertMarkerScript, "_", jp, pmID, "project-id: something else").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "changed") {
		t.Fatalf("script = %v: %s", err, out)
	}
	if got := pmRead(t, m); got != legacyMarker(pmID, "lever") {
		t.Fatalf("the marker changed: %q", got)
	}
	entries, _ := os.ReadDir(jp)
	if len(entries) != 1 {
		t.Fatalf("the tree holds %v, want only the marker", entries)
	}
}

// An empty directory an agent makes at .scion while the file is gone is
// replaced; anything else there makes the conversion fail without writing
// through it, and the new directory is cleaned up.
func TestConvertMarkerScriptRenameTarget(t *testing.T) {
	// The script's own rm -f is skipped by pointing the check at a file the
	// test then swaps: run the tail of the script (from the rename) directly.
	tail := convertMarkerScript[strings.Index(convertMarkerScript, "t=$(mktemp"):]
	tail = strings.Replace(tail, `rm -f -- "$m" || { rm -rf -- "$t"; exit 2; }`, `:`, 1)
	script := convertMarkerScript[:strings.Index(convertMarkerScript, `[ -f "$m" ]`)] + tail
	t.Run("empty directory", func(t *testing.T) {
		jp := pmTree(t)
		pmMkdir(t, filepath.Join(jp, ".scion"))
		if out, err := exec.Command("sh", "-c", script, "_", jp, pmID, "").CombinedOutput(); err != nil {
			t.Fatalf("script = %v: %s", err, out)
		}
		if got := pmRead(t, filepath.Join(jp, ".scion", "project-id")); got != pmID+"\n" {
			t.Fatalf("project-id = %q", got)
		}
	})
	t.Run("link to a directory", func(t *testing.T) {
		jp := pmTree(t)
		outside := t.TempDir()
		pmLink(t, outside, filepath.Join(jp, ".scion"))
		if out, err := exec.Command("sh", "-c", script, "_", jp, pmID, "").CombinedOutput(); err == nil {
			t.Fatalf("script accepted a link: %s", out)
		}
		pmGone(t, filepath.Join(outside, "project-id"))
		if entries, _ := os.ReadDir(outside); len(entries) != 0 {
			t.Fatalf("written through the link: %v", entries)
		}
		if entries, _ := os.ReadDir(jp); len(entries) != 1 {
			t.Fatalf("the new directory was left behind: %v", entries)
		}
	})
	t.Run("non-empty directory", func(t *testing.T) {
		jp := pmTree(t)
		pmWrite(t, filepath.Join(jp, ".scion", "project-id"), "agent-chosen\n")
		if out, err := exec.Command("sh", "-c", script, "_", jp, pmID, "").CombinedOutput(); err == nil {
			t.Fatalf("script replaced a non-empty directory: %s", out)
		}
		if got := pmRead(t, filepath.Join(jp, ".scion", "project-id")); got != "agent-chosen\n" {
			t.Fatalf("project-id = %q", got)
		}
	})
}

// A running container could reach into the directory being made: the
// conversion is refused, and so it is when podman cannot say, and nothing in
// the tree changes.
func TestMigrateProjectMarkerRefusesWhileAContainerRuns(t *testing.T) {
	for _, tc := range []struct {
		name string
		live func(context.Context) ([]string, error)
		want string
	}{
		{"manager running", func(context.Context) ([]string, error) { return []string{"lever--lever\x1b[2J"}, nil }, "still running: lever--lever"},
		{"podman unreadable", func(context.Context) ([]string, error) { return nil, errors.New("cannot connect to podman") }, "cannot connect to podman"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			jp := pmTree(t)
			m := filepath.Join(jp, ".scion")
			pmWrite(t, m, legacyMarker(pmID, "lever"))
			err := migrateProjectMarker(context.Background(), proc.RealRunner{}, jp, tc.live, func(string, ...any) {})
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "no container runs") {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "\x1b") {
				t.Fatalf("the error carries a container name's escape: %q", err)
			}
			if got := pmRead(t, m); got != legacyMarker(pmID, "lever") {
				t.Fatalf("the marker changed: %q", got)
			}
			if entries, _ := os.ReadDir(jp); len(entries) != 1 {
				t.Fatalf("the tree holds %v, want only the marker", entries)
			}
		})
	}
}

// The new directory must hold exactly the project-id lever wrote, before
// the rename and after it: anything planted, a link, or another ID is left
// as it is for the operator, and the one-file marker stays when the surprise
// comes before the rename.
func TestConvertMarkerScriptRefusesAnUnexpectedDirectory(t *testing.T) {
	const before = `(only "$t" "$2")`
	const after = `(only "$m" "$2")`
	for _, tc := range []struct {
		name, at, plant string
		code            int
		legacyKept      bool
		kept            string
	}{
		{"extra file staged", before, `: > "$t/settings.yaml"`, 5, true, ""},
		{"extra directory staged", before, `mkdir "$t/templates"`, 5, true, ""},
		{"hidden file staged", before, `: > "$t/.x"`, 5, true, ""},
		{"project-id a link", before, `rm "$t/$f" && ln -s /etc/hostname "$t/$f"`, 5, true, ""},
		{"project-id rewritten", before, `printf 'other\n' > "$t/$f"`, 5, true, ""},
		{"extra file after the rename", after, `: > "$m/settings.yaml"`, 6, false, "settings.yaml"},
		{"project-id rewritten after the rename", after, `printf 'other\n' > "$m/$f"`, 6, false, "project-id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			jp := pmTree(t)
			m := filepath.Join(jp, ".scion")
			content := legacyMarker(pmID, "lever")
			pmWrite(t, m, content)
			if !strings.Contains(convertMarkerScript, tc.at) {
				t.Fatalf("the script has no %s", tc.at)
			}
			script := strings.Replace(convertMarkerScript, tc.at, tc.plant+"\n"+tc.at, 1)
			out, err := exec.Command("sh", "-c", script, "_", jp, pmID, strings.TrimRight(content, "\n")).CombinedOutput()
			var ee *exec.ExitError
			if !errors.As(err, &ee) || ee.ExitCode() != tc.code {
				t.Fatalf("script = %v, want exit %d: %s", err, tc.code, out)
			}
			if !strings.Contains(string(out), "left") {
				t.Fatalf("output names no refusal: %s", out)
			}
			if tc.legacyKept {
				if got := pmRead(t, m); got != content {
					t.Fatalf("the marker changed: %q", got)
				}
				if entries, _ := os.ReadDir(jp); len(entries) != 2 {
					t.Fatalf("the tree holds %v, want the marker and the staged directory left for the operator", entries)
				}
			} else {
				pmKept(t, filepath.Join(m, tc.kept))
			}
		})
	}
}

// The script's refusal reaches the operator with the way out.
func TestMigrateProjectMarkerReportsAnUnexpectedDirectory(t *testing.T) {
	jp := pmTree(t)
	pmWrite(t, filepath.Join(jp, ".scion"), legacyMarker(pmID, "lever"))
	orig := convertMarkerScript
	t.Cleanup(func() { convertMarkerScript = orig })
	convertMarkerScript = strings.Replace(orig, `(only "$t" "$2")`, `: > "$t/settings.yaml"`+"\n"+`(only "$t" "$2")`, 1)
	_, err := migrate(t, jp)
	if err == nil || !strings.Contains(err.Error(), "holds something other than its project-id") || !strings.Contains(err.Error(), ".lever-new.* directory") {
		t.Fatalf("err = %v", err)
	}
}

// With a hub project recorded before the run, the one registration is never
// removed because the marker stopped naming it: an agent can write the
// marker, and the registration holds the manager's home.
func TestRefuseReregister(t *testing.T) {
	const prev = pmID
	const other = "11111111-2222-4333-8444-555555555555"
	entry := "lever__" + strings.ReplaceAll(prev, "-", "")[:8]
	one := []types.ScionProjectEntry{{Name: entry}}
	state := func(st types.ScionProjectState, err error) func(context.Context) (types.ScionProjectState, error) {
		return func(context.Context) (types.ScionProjectState, error) { return st, err }
	}
	for _, tc := range []struct {
		name    string
		prev    string
		prevErr error
		read    func(context.Context) (types.ScionProjectState, error)
		want    string // "" = allowed
	}{
		{"marker names another project", prev, nil, state(types.ScionProjectState{MarkerPresent: true, ProjectID: other, Entries: one}, nil), "names project " + other},
		{"marker unreadable", prev, nil, state(types.ScionProjectState{Entries: one}, nil), "cannot be read"},
		{"state unreadable", prev, nil, state(types.ScionProjectState{}, errors.New("guest unreachable")), "could not read"},
		{"record unreadable", "", errors.New("bad json"), state(types.ScionProjectState{Entries: one}, nil), "cannot read its hub identity record"},
		{"hostile entry name", prev, nil, state(types.ScionProjectState{Entries: []types.ScionProjectEntry{{Name: "lever__x\x1b[2J"}}}, nil), "lever__x"},
		// A fresh bootstrap keeps the old behaviour.
		{"no prior record", "", nil, state(types.ScionProjectState{MarkerPresent: true, ProjectID: other, Entries: one}, nil), ""},
		{"no registration", prev, nil, state(types.ScionProjectState{MarkerPresent: true, ProjectID: other}, nil), ""},
		// Several registrations: the destructive path would remove them all.
		{"duplicates, one the recorded project's", prev, nil, state(types.ScionProjectState{MarkerPresent: true, ProjectID: prev, Entries: []types.ScionProjectEntry{{Name: entry}, {Name: "lever__abcdef01"}}}, nil), "~/.scion/project-configs/" + entry + " is named for hub project " + prev},
		{"duplicates, none the recorded project's", prev, nil, state(types.ScionProjectState{Entries: []types.ScionProjectEntry{{Name: "lever__11111111"}, {Name: "lever__abcdef01"}}}, nil), "none of them is named"},
		{"duplicates, one by workspace path", prev, nil, state(types.ScionProjectState{Entries: []types.ScionProjectEntry{{Name: "other__x", WorkspacePath: "/lever"}, {Name: entry}}}, nil), "2 scion registrations"},
		{"duplicates, hostile names", prev, nil, state(types.ScionProjectState{Entries: []types.ScionProjectEntry{{Name: "lever__x\x1b]0;t\x07"}, {Name: entry}}}, nil), "lever__x"},
		{"duplicates, no prior record", "", nil, state(types.ScionProjectState{Entries: []types.ScionProjectEntry{{Name: entry}, {Name: "lever__abcdef01"}}}, nil), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := refuseReregister(context.Background(), tc.prev, tc.prevErr, "/lever", tc.read)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("err = %v, want none", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "\x1b") {
				t.Fatalf("the error carries an escape: %q", err)
			}
		})
	}
	// The way out names the ID to restore when the registration is prev's.
	err := refuseReregister(context.Background(), prev, nil, "/lever", state(types.ScionProjectState{MarkerPresent: true, ProjectID: other, Entries: one}, nil))
	if err == nil || !strings.Contains(err.Error(), "with the line "+prev) || !strings.Contains(err.Error(), "--reset-hub-identity") || !strings.Contains(err.Error(), entry) {
		t.Fatalf("err = %v, want the way out", err)
	}
}

// A container that appears while the marker is converted, or a podman that
// cannot be asked afterwards, fails the step: the next apply would find a
// directory and convert nothing.
func TestMigrateProjectMarkerRefusesWhenAContainerStartedMeanwhile(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after func() ([]string, error)
		want  string
	}{
		{"manager started", func() ([]string, error) { return []string{"lever--lever\x1b[2J"}, nil }, "now running: lever--lever"},
		{"podman unreadable", func() ([]string, error) { return nil, errors.New("cannot connect to podman") }, "cannot connect to podman"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			jp := pmTree(t)
			pmWrite(t, filepath.Join(jp, ".scion"), legacyMarker(pmID, "lever"))
			calls := 0
			live := func(context.Context) ([]string, error) {
				calls++
				if calls == 1 {
					return nil, nil
				}
				return tc.after()
			}
			var logged []string
			err := migrateProjectMarker(context.Background(), proc.RealRunner{}, jp, live, func(f string, a ...any) { logged = append(logged, f) })
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "lever stop") {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "\x1b") {
				t.Fatalf("the error carries a container name's escape: %q", err)
			}
			if calls != 2 || len(logged) != 0 {
				t.Fatalf("live asked %d times, logged %q", calls, logged)
			}
		})
	}
}
