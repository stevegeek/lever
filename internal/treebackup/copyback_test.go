//go:build linux || darwin

package treebackup

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/fsutil"
)

// copyBackCommand is the rsync command the restore warning tells the
// operator to copy back with.
func copyBackCommand(t *testing.T) []string {
	t.Helper()
	m := regexp.MustCompile("`(rsync [^`]+)`").FindStringSubmatch(RestoreWarning)
	if m == nil {
		t.Fatalf("no rsync command in the restore warning: %s", RestoreWarning)
	}
	return strings.Fields(m[1])
}

// An agent that corrupts a file but keeps its size and modification time
// must not survive the documented copy-back: restore gives the good copy
// the recorded mtime, so rsync's default quick check (size and mtime)
// would see nothing to do.
func TestDocumentedCopyBackRevertsSameSizeSameMtimeDamage(t *testing.T) {
	if _, err := exec.LookPath("rsync"); err != nil {
		t.Skip("no rsync")
	}
	e := newSnapEnv(t)
	good := []byte("deploy_key = AAAA-good\n")
	bad := []byte("deploy_key = EVIL-bad!\n")
	f := filepath.Join(e.tree, "config.txt")
	mt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.WriteFile(f, good, 0o600); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(f, mt, mt)
	h1 := e.snap(t)
	os.WriteFile(f, bad, 0o600)
	os.Chtimes(f, mt, mt)
	e.snap(t)

	s := e.store(t)
	target := filepath.Join(filepath.Dir(e.tree), "restored")
	rep, err := Restore(context.Background(), RestoreOptions{
		Target: target, Manifest: s.Open(h1.ID), Blobs: s,
		Forbidden: []string{e.tree, e.state}, InsideFD: fsutil.InsideByIdentityFD,
	})
	if err != nil || !rep.OK() {
		t.Fatalf("restore: %v %+v", err, rep)
	}
	argv := append(copyBackCommand(t), target+"/", e.tree+"/")
	if out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", strings.Join(argv, " "), err, out)
	}
	if got, _ := os.ReadFile(f); string(got) != string(good) {
		t.Fatalf("after %q the tree still holds %q", strings.Join(argv[:len(argv)-2], " "), got)
	}
}

// The operations guide gives the same command as the warning.
func TestCopyBackCommandMatchesTheGuide(t *testing.T) {
	guide, err := os.ReadFile("../../docs-site/_guides/operations.md")
	if err != nil {
		t.Skip(err)
	}
	cmd := strings.Join(copyBackCommand(t), " ")
	if !strings.Contains(string(guide), "`"+cmd+" ") && !strings.Contains(string(guide), "`"+cmd+"`") {
		t.Fatalf("the operations guide does not give %q", cmd)
	}
}

// A file the agent replaced by a link to one of the operator's own files
// must not be written through by the documented copy-back.
func TestDocumentedCopyBackDoesNotWriteThroughALink(t *testing.T) {
	if _, err := exec.LookPath("rsync"); err != nil {
		t.Skip("no rsync")
	}
	e := newSnapEnv(t)
	writeFile(t, filepath.Join(e.tree, "build.sh"), "echo planted\n")
	h1 := e.snap(t)
	victim := filepath.Join(filepath.Dir(e.tree), "victim")
	writeFile(t, victim, "operator's own\n")
	os.Remove(filepath.Join(e.tree, "build.sh"))
	if err := os.Symlink(victim, filepath.Join(e.tree, "build.sh")); err != nil {
		t.Fatal(err)
	}
	s := e.store(t)
	target := filepath.Join(filepath.Dir(e.tree), "restored")
	if _, err := Restore(context.Background(), RestoreOptions{
		Target: target, Manifest: s.Open(h1.ID), Blobs: s,
		Forbidden: []string{e.tree, e.state}, InsideFD: fsutil.InsideByIdentityFD,
	}); err != nil {
		t.Fatal(err)
	}
	argv := append(copyBackCommand(t), target+"/", e.tree+"/")
	if out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := readFile(t, victim); got != "operator's own\n" {
		t.Fatalf("the copy-back wrote through the link: victim holds %q", got)
	}
}

func TestGuideNeverOffersCpForTheCopyBack(t *testing.T) {
	guide, err := os.ReadFile("../../docs-site/_guides/operations.md")
	if err != nil {
		t.Skip(err)
	}
	if strings.Contains(string(guide), "cp -RP") || strings.Contains(string(guide), "`cp -P`") {
		t.Fatal("the operations guide offers cp for the copy-back")
	}
}
