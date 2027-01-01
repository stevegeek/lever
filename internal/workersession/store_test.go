package workersession

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/convbackup"
)

// capture makes an archive like convbackup.Guest.Capture's: names under
// "projects/", one transcript per file given.
func capture(t *testing.T, files map[string]string, mod time.Time) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	tw.WriteHeader(&tar.Header{Name: "projects/", Typeflag: tar.TypeDir, Mode: 0o700, ModTime: mod})
	tw.WriteHeader(&tar.Header{Name: "projects/-workspace/", Typeflag: tar.TypeDir, Mode: 0o700, ModTime: mod})
	i := 0
	for name, body := range files {
		i++
		if err := tw.WriteHeader(&tar.Header{Name: "projects/" + name, Typeflag: tar.TypeReg, Mode: 0o600, Size: int64(len(body)), ModTime: mod.Add(time.Duration(i) * time.Second)}); err != nil {
			t.Fatal(err)
		}
		io.WriteString(tw, body)
	}
	tw.Close()
	zw.Close()
	return buf.Bytes()
}

func exported(t *testing.T, s Store, worker, name string) string {
	t.Helper()
	var out bytes.Buffer
	if _, err := Export(context.Background(), &out, func() (io.ReadCloser, error) { rc, _, err := s.Open(worker, name); return rc, err }); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestSaveSwitchListExportDelete(t *testing.T) {
	s := Store{Dir: filepath.Join(t.TempDir(), "worker-sessions")}
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	if a, err := s.Active("regs"); err != nil || a != DefaultSession {
		t.Fatalf("active %q %v", a, err)
	}
	if ok, err := s.Has("regs", "default"); ok || err != nil {
		t.Fatalf("has %v %v", ok, err)
	}
	m, err := s.Save("regs", DefaultSession, bytes.NewReader(capture(t, map[string]string{"-workspace/a.jsonl": "{\"a\":1}\n"}, now)), convbackup.Meta{Created: now})
	if err != nil || m.Files != 1 {
		t.Fatalf("save %+v %v", m, err)
	}
	if err := s.SetActive("regs", "search-1", now); err != nil {
		t.Fatal(err)
	}
	if a, _ := s.Active("regs"); a != "search-1" {
		t.Fatalf("active %q", a)
	}
	// Three saves of search-1: only the two newest are kept.
	for i := range 3 {
		body := map[string]string{"-workspace/s1.jsonl": strings.Repeat("{\"turn\":1}\n", i+1),
			"-workspace/s1/subagents/x.jsonl": "{\"sub\":1}\n"}
		if _, err := s.Save("regs", "search-1", bytes.NewReader(capture(t, body, now)), convbackup.Meta{Created: now.Add(time.Duration(i) * time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.List("regs")
	if err != nil || len(list) != 2 || list[0].Name != "search-1" || !list[0].Active || list[0].Saves != 2 || list[1].Name != DefaultSession {
		t.Fatalf("list %+v %v", list, err)
	}
	if got := exported(t, s, "regs", "search-1"); got != strings.Repeat("{\"turn\":1}\n", 3) {
		t.Fatalf("export %q", got)
	}
	if got := exported(t, s, "regs", DefaultSession); got != "{\"a\":1}\n" {
		t.Fatalf("export default %q", got)
	}
	if err := s.Delete("regs", "search-1"); err == nil {
		t.Fatal("deleted the active session")
	}
	if err := s.Delete("regs", DefaultSession); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete("regs", DefaultSession); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete %v", err)
	}
	for _, p := range []string{s.Dir, s.workerDir("regs"), s.sessionsDir("regs"), filepath.Join(s.workerDir("regs"), "active.json")} {
		fi, err := os.Lstat(p)
		if err != nil || fi.Mode().Perm()&0o077 != 0 {
			t.Fatalf("%s: %v %v", p, fi.Mode(), err)
		}
	}
}

func TestExpireKeepsActiveAndProtected(t *testing.T) {
	s := Store{Dir: filepath.Join(t.TempDir(), "ws")}
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	for _, n := range []string{"old-a", "old-b", "old-c", "fresh"} {
		at := now.Add(-40 * 24 * time.Hour)
		if n == "fresh" {
			at = now.Add(-time.Hour)
		}
		if _, err := s.Save("w1", n, bytes.NewReader(capture(t, map[string]string{"-workspace/x.jsonl": "x\n"}, at)), convbackup.Meta{Created: at}); err != nil {
			t.Fatal(err)
		}
	}
	s.SetActive("w1", "old-a", now)
	gone, err := s.Expire("w1", now, 30*24*time.Hour, "old-b")
	if err != nil || len(gone) != 1 || gone[0] != "old-c" {
		t.Fatalf("expired %v %v", gone, err)
	}
}

func TestRefusesUnsafeAndBadNames(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ws")
	s := Store{Dir: dir}
	if err := s.SetActive("w1", "a", time.Now()); err != nil {
		t.Fatal(err)
	}
	os.Chmod(s.workerDir("w1"), 0o755)
	if _, err := s.Active("w1"); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("group-readable worker dir: %v", err)
	}
	os.Chmod(s.workerDir("w1"), 0o700)
	target := t.TempDir()
	os.RemoveAll(s.sessionsDir("w1"))
	if err := os.Symlink(target, s.sessionsDir("w1")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save("w1", "x", bytes.NewReader(nil), convbackup.Meta{}); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("linked sessions dir: %v", err)
	}
	for _, bad := range []string{"", ".", "..", "-x", "a/b", "a..b", strings.Repeat("a", 65), "a b", "S9", "Foo"} {
		if ValidName(bad) {
			t.Errorf("%q valid", bad)
		}
	}
	for _, good := range []string{"default", "search-123", "a.b_c", "s9"} {
		if !ValidName(good) {
			t.Errorf("%q invalid", good)
		}
	}
}

func TestHomeResetAndBeginSwitch(t *testing.T) {
	s := Store{Dir: filepath.Join(t.TempDir(), "ws")}
	now := time.Date(2026, 11, 30, 15, 4, 5, 0, time.UTC)
	if err := s.HomeReset("w1", now); err != nil {
		t.Fatal(err)
	}
	if a, _ := s.Active("w1"); a != DefaultSession {
		t.Fatalf("a worker with no store keeps default: %q", a)
	}
	if err := s.BeginSwitch("w1", "a", "b", now); err != nil {
		t.Fatal(err)
	}
	if cur, sw, err := s.State("w1"); cur != "a" || sw != "b" || err != nil {
		t.Fatalf("%q %q %v", cur, sw, err)
	}
	if err := s.HomeReset("w1", now); err != nil {
		t.Fatal(err)
	}
	if cur, sw, _ := s.State("w1"); cur != "recycled-20261130t150405z" || sw != "" {
		t.Fatalf("after reset %q %q", cur, sw)
	}
}

func TestRemoveAndWorkers(t *testing.T) {
	s := Store{Dir: filepath.Join(t.TempDir(), "worker-sessions")}
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	for _, w := range []string{"alpha", "beta"} {
		if _, err := s.Save(w, DefaultSession, bytes.NewReader(capture(t, map[string]string{"-workspace/a.jsonl": "{\"a\":1}\n"}, now)), convbackup.Meta{Created: now}); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.Workers(); err != nil || len(got) != 2 || got[0] != "alpha" || got[1] != "beta" {
		t.Fatalf("workers %v %v", got, err)
	}
	// A dry run counts and deletes nothing.
	n, err := s.Remove("alpha", true)
	if err != nil || n == 0 {
		t.Fatalf("dry run: %d %v", n, err)
	}
	if ok, _ := s.Has("alpha", DefaultSession); !ok {
		t.Fatal("a dry run deleted the store")
	}
	if m, err := s.Remove("alpha", false); err != nil || m != n {
		t.Fatalf("remove: %d %v (dry run said %d)", m, err, n)
	}
	if got, _ := s.Workers(); len(got) != 1 || got[0] != "beta" {
		t.Fatalf("workers after %v", got)
	}
	// Removing what is not there is not an error; a bad name is refused.
	if n, err := s.Remove("alpha", false); err != nil || n != 0 {
		t.Fatalf("again: %d %v", n, err)
	}
	for _, bad := range []string{"", "..", "a/b", "Alpha", "../beta"} {
		if _, err := s.Remove(bad, false); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	// A link in the store is never followed or deleted through.
	elsewhere := t.TempDir()
	os.WriteFile(filepath.Join(elsewhere, "keep"), []byte("x"), 0o600)
	if err := os.Symlink(elsewhere, filepath.Join(s.Dir, "gamma")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Remove("gamma", false); err == nil {
		t.Fatal("a linked worker directory was removed")
	}
	if _, err := os.Stat(filepath.Join(elsewhere, "keep")); err != nil {
		t.Fatal("a file behind a link was deleted")
	}
}

// Usage counts every save of every session; UsageOnSave leaves out the one
// that another save of a session would drop.
func TestUsage(t *testing.T) {
	s := Store{Dir: filepath.Join(t.TempDir(), "worker-sessions")}
	now := time.Now()
	usage := func() int64 {
		t.Helper()
		n, err := s.Usage("w")
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	onSave := func(name string) int64 {
		t.Helper()
		n, err := s.UsageOnSave("w", name)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if usage() != 0 || onSave("a") != 0 {
		t.Fatal("a worker with no store uses space")
	}
	save := func(name string, at time.Time) {
		t.Helper()
		raw := capture(t, map[string]string{"-workspace/a.jsonl": name + at.String()}, at)
		if _, err := s.Save("w", name, bytes.NewReader(raw), convbackup.Meta{Created: at}); err != nil {
			t.Fatal(err)
		}
	}
	save("recovered-1", now)
	one := usage()
	if one == 0 || onSave("recovered-1") != one || onSave("other") != one {
		t.Fatalf("one save: %d, on save %d, %d", one, onSave("recovered-1"), onSave("other"))
	}
	save("recovered-1", now.Add(time.Minute))
	save("a", now)
	two := usage()
	if two <= one || onSave("a") != two {
		t.Fatalf("three saves: %d after %d", two, one)
	}
	if n := onSave("recovered-1"); n >= two || n <= 0 {
		t.Fatalf("the older save still counts: %d of %d", n, two)
	}
}

// What a save cut short left is swept once it is old, with a session that
// holds nothing else; a session with no save that reads can be deleted.
func TestSweepAndDeleteLeftovers(t *testing.T) {
	s := Store{Dir: filepath.Join(t.TempDir(), "worker-sessions")}
	if err := s.Sweep("w"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	raw := capture(t, map[string]string{"-workspace/a.jsonl": "x"}, now)
	if _, err := s.Save("w", "a", bytes.NewReader(raw), convbackup.Meta{Created: now}); err != nil {
		t.Fatal(err)
	}
	want, _ := s.Usage("w")
	left := func(session, name string, at time.Time) string {
		t.Helper()
		dir := filepath.Join(s.sessionsDir("w"), session, name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "archive"), []byte("part"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(dir, at, at); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(s.sessionsDir("w"), session)
	}
	const tmp = ".tmp-20260101T000000Z-0123456789ab"
	left("a", tmp, now.Add(-2*time.Hour))
	gone := left("recovered-1", tmp, now.Add(-2*time.Hour))
	if err := s.Sweep("w"); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.Usage("w"); n != want {
		t.Fatalf("usage %d after the sweep, want %d", n, want)
	}
	if _, err := os.Lstat(gone); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the empty session stays: %v", err)
	}
	broken := left("broken", "20260101T000000Z", now)
	if err := s.Delete("w", "broken"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(broken); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("not deleted: %v", err)
	}
	if err := s.Delete("w", "never"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no such session: %v", err)
	}
}
