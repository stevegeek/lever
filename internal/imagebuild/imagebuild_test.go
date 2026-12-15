package imagebuild

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, dir, rel, body string, mode os.FileMode) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

func recipe(t *testing.T) string {
	dir := t.TempDir()
	write(t, dir, "Containerfile", "ARG BASE\nFROM ${BASE}\nCOPY tools/ /opt/tools/\n", 0o644)
	write(t, dir, "tools/run.sh", "#!/bin/sh\n", 0o755)
	write(t, dir, "tools/data.txt", "x", 0o600)
	return dir
}

// The same files are the same tar and the same digest, whatever their
// times, owner or exact mode bits; a change to content, a name or the
// executable bit is another.
func TestDigestIsStableAndSensitive(t *testing.T) {
	dir := recipe(t)
	d1, err := Digest(dir)
	if err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(48 * time.Hour)
	for _, p := range []string{"Containerfile", "tools/run.sh", "tools/data.txt"} {
		if err := os.Chtimes(filepath.Join(dir, p), later, later); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(dir, "tools/data.txt"), 0o640); err != nil {
		t.Fatal(err)
	}
	if d2, _ := Digest(dir); d2 != d1 {
		t.Fatal("times or a mode bit that is not the executable bit changed the digest")
	}
	write(t, dir, "tools/data.txt", "y", 0o600)
	d3, _ := Digest(dir)
	if d3 == d1 {
		t.Fatal("a content change kept the digest")
	}
	if err := os.Chmod(filepath.Join(dir, "tools/data.txt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if d4, _ := Digest(dir); d4 == d3 {
		t.Fatal("the executable bit kept the digest")
	}
	if err := os.Rename(filepath.Join(dir, "tools/data.txt"), filepath.Join(dir, "tools/other.txt")); err != nil {
		t.Fatal(err)
	}
	if d5, _ := Digest(dir); d5 == d3 {
		t.Fatal("a rename kept the digest")
	}
}

func TestPackWritesPlainEntries(t *testing.T) {
	dir := recipe(t)
	var buf bytes.Buffer
	if _, err := Pack(dir, &buf); err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(&buf)
	var names []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
		if h.Uid != 0 || h.Gid != 0 || !h.ModTime.IsZero() && h.ModTime.Unix() != 0 || h.Uname != "" {
			t.Fatalf("%s carries an owner or a time: %+v", h.Name, h)
		}
	}
	if got := strings.Join(names, " "); got != "Containerfile tools/ tools/data.txt tools/run.sh" {
		t.Fatalf("entries %q", got)
	}
}

func TestPackRefusals(t *testing.T) {
	t.Run("link", func(t *testing.T) {
		dir := recipe(t)
		if err := os.Symlink("/etc/passwd", filepath.Join(dir, "tools", "p")); err != nil {
			t.Fatal(err)
		}
		if _, err := Pack(dir, io.Discard); err == nil || !strings.Contains(err.Error(), "regular files and directories only") {
			t.Fatalf("%v", err)
		}
	})
	t.Run("a link as the context", func(t *testing.T) {
		dir := recipe(t)
		l := filepath.Join(t.TempDir(), "ctx")
		if err := os.Symlink(dir, l); err != nil {
			t.Fatal(err)
		}
		if _, err := Pack(l, io.Discard); err == nil {
			t.Fatal("a linked context was packed")
		}
	})
	t.Run("too large", func(t *testing.T) {
		dir := recipe(t)
		f, err := os.Create(filepath.Join(dir, "big"))
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(MaxContextBytes + 1); err != nil {
			t.Fatal(err)
		}
		f.Close()
		if _, err := Pack(dir, io.Discard); err == nil || !strings.Contains(err.Error(), "MiB") {
			t.Fatalf("%v", err)
		}
	})
	t.Run("too deep", func(t *testing.T) {
		dir := recipe(t)
		write(t, dir, strings.Repeat("d/", MaxContextDepth)+"f", "x", 0o644)
		if _, err := Pack(dir, io.Discard); err == nil || !strings.Contains(err.Error(), "levels") {
			t.Fatalf("%v", err)
		}
	})
	t.Run("a name with a control character", func(t *testing.T) {
		dir := recipe(t)
		write(t, dir, "bad\nname", "x", 0o644)
		if _, err := Pack(dir, io.Discard); err == nil || !strings.Contains(err.Error(), "plain") {
			t.Fatalf("%v", err)
		}
	})
}

func TestCheckArgs(t *testing.T) {
	if err := CheckArgs(map[string]string{"MISE_VERSION": "2026.11.7", "A1": "x-y_z:1/2", "EMPTY": ""}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []map[string]string{
		{"lower": "x"}, {"1A": "x"}, {BaseArg: "evil"}, {"A": "line\nbreak"}, {"A": "a b"}, {"A": "$(id)"}, {"A": "a;b"}, {"A": "'x'"}, {"A": "`id`"}, {"A": strings.Repeat("x", MaxArgValueBytes+1)}, {"A-B": "x"},
	} {
		if err := CheckArgs(bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

// Every input is in the tag, and the tag is a plain name.
func TestRefChangesWithEveryInput(t *testing.T) {
	base := Inputs{Template: "web", ContextDigest: "aa", Containerfile: "Containerfile", Args: map[string]string{"A": "1"},
		Base: "lever.local/lever-claude:amd64", BaseIdentity: "10:1", Version: "2.0.0", JailABI: 30}
	ref := Ref(base)
	if !strings.HasPrefix(ref, "lever.local/build-web:") || len(ref) != len("lever.local/build-web:")+16 {
		t.Fatalf("%q", ref)
	}
	if Ref(base) != ref {
		t.Fatal("the tag is not stable")
	}
	for name, mod := range map[string]func(*Inputs){
		"template":      func(i *Inputs) { i.Template = "web2" },
		"context":       func(i *Inputs) { i.ContextDigest = "ab" },
		"containerfile": func(i *Inputs) { i.Containerfile = "Other" },
		"arg value":     func(i *Inputs) { i.Args = map[string]string{"A": "2"} },
		"arg name":      func(i *Inputs) { i.Args = map[string]string{"B": "1"} },
		"extra arg":     func(i *Inputs) { i.Args = map[string]string{"A": "1", "B": "2"} },
		"base":          func(i *Inputs) { i.Base = "lever.local/lever-claude:arm64" },
		"base identity": func(i *Inputs) { i.BaseIdentity = "10:2" },
		"version":       func(i *Inputs) { i.Version = "2.0.1" },
		"jail abi":      func(i *Inputs) { i.JailABI = 31 },
	} {
		in := base
		in.Args = map[string]string{"A": "1"}
		mod(&in)
		if Ref(in) == ref {
			t.Errorf("%s did not change the tag", name)
		}
	}
	// A value cannot be moved across a field boundary.
	a, b := base, base
	a.Containerfile, a.Base = "x", "y"
	b.Containerfile, b.Base = "xy", ""
	if Ref(a) == Ref(b) {
		t.Fatal("fields run together")
	}
}

func TestCheckContainerfile(t *testing.T) {
	dir := recipe(t)
	if err := CheckContainerfile(dir, "Containerfile"); err != nil {
		t.Fatal(err)
	}
	if err := CheckContainerfile(dir, "nope"); err == nil {
		t.Fatal("a missing Containerfile was accepted")
	}
	if err := CheckContainerfile(dir, "tools"); err == nil {
		t.Fatal("a directory was accepted as the Containerfile")
	}
}

func TestPlainName(t *testing.T) {
	for _, ok := range []string{"Containerfile", "a/b.c-d_e", "docker/Containerfile.prod"} {
		if !PlainName(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "-f", "a b", "a;b", "$x", "a\nb", "~x", "/abs"} {
		if PlainName(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}
