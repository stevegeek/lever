package chatfiles

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/fsutil"
)

func TestContainerWorkspaceIsTheRuntimes(t *testing.T) {
	if ContainerWorkspace != agentrt.ContainerWorkspace {
		t.Fatalf("%q != %q", ContainerWorkspace, agentrt.ContainerWorkspace)
	}
}

func TestSanitizeName(t *testing.T) {
	long := strings.Repeat("a", 300) + ".pdf"
	for in, want := range map[string]string{
		"Report (final).pdf":     "Report _final_.pdf",
		"../../etc/passwd.pdf":   "passwd.pdf",
		`a\b.pdf`:                "b.pdf",
		".bashrc.pdf":            "_bashrc.pdf",
		"  ..x.pdf. ":            "_.x.pdf",
		"-rf.pdf":                "_rf.pdf",
		" -x.pdf":                "_x.pdf",
		"CON.pdf":                "_CON.pdf",
		"nul":                    "_nul",
		"com1 .tar.zip":          "_com1 .tar.zip",
		"Lpt9.xlsx":              "_Lpt9.xlsx",
		"COM10.pdf":              "COM10.pdf",
		"console.pdf":            "console.pdf",
		".":                      "file",
		"-":                      "_",
		"x\u202e.pdf":            "x___.pdf",
		"Fattura è.pdf":          "Fattura __.pdf",
		"":                       "file",
		"...":                    "file",
		"a\x00b.pdf":             "a_b.pdf",
		long:                     strings.Repeat("a", 116) + ".pdf",
		strings.Repeat("b", 130): strings.Repeat("b", 120),
		"con" + strings.Repeat(" ", 200) + "x.pdf": "_con.pdf",
	} {
		if got := SanitizeName(in); got != want {
			t.Errorf("SanitizeName(%q) = %q, want %q", in, got, want)
		}
		if got := SanitizeName(in); len(got) > MaxNameLen || SanitizeName(got) != got {
			t.Errorf("SanitizeName(%q) = %q is not stable or too long", in, got)
		}
	}
}

func TestExtAllowed(t *testing.T) {
	for name, want := range map[string]bool{"a.pdf": true, "a.PDF": true, "a.xlsm": true, "a.exe": false, "a": false, "a.pdf.exe": false, ".pdf": false} {
		if got := ExtAllowed(name, DefaultExtensions); got != want {
			t.Errorf("%q: %v, want %v", name, got, want)
		}
	}
}

func body(s string) (*strings.Reader, string, int64) {
	h := sha256.Sum256([]byte(s))
	return strings.NewReader(s), hex.EncodeToString(h[:]), int64(len(s))
}

func TestStoreIsPrivateAndNeverReplaces(t *testing.T) {
	tree := t.TempDir()
	dir := InDir("workers/w1", "m1")
	r, sha, n := body("one")
	rel, err := Store(tree, dir, "a.pdf", r, sha, n)
	if err != nil || rel != dir+"/a.pdf" {
		t.Fatal(rel, err)
	}
	if fi, _ := os.Lstat(filepath.Join(tree, rel)); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
	if fi, _ := os.Lstat(filepath.Join(tree, dir)); fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", fi.Mode())
	}
	// The same bytes again are the same file; others get another name.
	r, sha, n = body("one")
	if again, err := Store(tree, dir, "a.pdf", r, sha, n); err != nil || again != rel {
		t.Fatal(again, err)
	}
	r, sha, n = body("two")
	other, err := Store(tree, dir, "a.pdf", r, sha, n)
	if err != nil || other != dir+"/a-2.pdf" {
		t.Fatal(other, err)
	}
	if b, _ := os.ReadFile(filepath.Join(tree, rel)); string(b) != "one" {
		t.Fatalf("the first file changed: %q", b)
	}
}

func TestStoreRefusesPlantedLinks(t *testing.T) {
	tree, outside := t.TempDir(), t.TempDir()
	dir := InDir("w", "m1")
	// A link at the file's own name is passed over, never written through.
	if err := os.MkdirAll(filepath.Join(tree, dir), 0o755); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(outside, "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(tree, dir, "a.pdf")); err != nil {
		t.Fatal(err)
	}
	r, sha, n := body("new")
	if rel, err := Store(tree, dir, "a.pdf", r, sha, n); err != nil || rel != dir+"/a-2.pdf" {
		t.Fatal(rel, err)
	}
	// A link on the way refuses the file.
	if err := os.Symlink(outside, filepath.Join(tree, "w", Dir, "in", "x")); err != nil {
		t.Fatal(err)
	}
	if _, err := Store(tree, "w/"+Dir+"/in/x", "a.pdf", r, sha, n); !errors.Is(err, fsutil.ErrSymlink) {
		t.Fatalf("err = %v", err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Fatalf("written through the link: %q", b)
	}
	if ents, _ := os.ReadDir(outside); len(ents) != 1 {
		t.Fatalf("written through the link: %v", ents)
	}
}

func TestUnique(t *testing.T) {
	long := strings.Repeat("a", MaxNameLen-4) + ".pdf"
	got := Unique([]string{"a.png", "A.PNG", "a.png", "a-2.png", "b", long, long})
	seen := map[string]bool{}
	for _, n := range got {
		if seen[strings.ToLower(n)] || SanitizeName(n) != n {
			t.Fatalf("%q", got)
		}
		seen[strings.ToLower(n)] = true
	}
	if got[0] != "a.png" || got[1] != "A-2.PNG" || got[4] != "b" {
		t.Fatalf("%q", got)
	}
}

func TestSweepRemovesOldMessagesOnly(t *testing.T) {
	tree, outside := t.TempDir(), t.TempDir()
	now := time.Now()
	old, fresh := InDir("w", "old"), InDir("w", "fresh")
	for _, d := range []string{old, fresh} {
		r, sha, n := body("x")
		if _, err := Store(tree, d, "a.txt", r, sha, n); err != nil {
			t.Fatal(err)
		}
	}
	in := filepath.Join(tree, "w", Dir, "in")
	for _, d := range []string{filepath.Join(tree, "w", Dir, "github"), filepath.Join(in, "mine")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "keep"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(in, strings.Repeat("a", 24))); err != nil {
		t.Fatal(err)
	}
	past := now.Add(-Keep - time.Hour)
	for _, d := range []string{filepath.Join(tree, old), filepath.Join(tree, "w", Dir, "github"), filepath.Join(in, "mine"), outside} {
		if err := os.Chtimes(d, past, past); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := Sweep(tree, "w", now.Add(-Keep)); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if _, err := os.Stat(filepath.Join(tree, old)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the old message's files are still there: %v", err)
	}
	for _, p := range []string{filepath.Join(tree, fresh, "a.txt"), filepath.Join(tree, "w", Dir, "github"), filepath.Join(in, "mine"), filepath.Join(outside, "keep")} {
		if _, err := os.Stat(p); err != nil {
			t.Error(err)
		}
	}
	if n, err := Sweep(tree, "none", now); n != 0 || err != nil {
		t.Fatal(n, err)
	}
}

func TestOpenOut(t *testing.T) {
	tree := t.TempDir()
	ws := filepath.Join(tree, "workers", "w1")
	for p, b := range map[string]string{"out/r.csv": "a,b", "empty.txt": "", "big.txt": "0123456789", ".lever/ticket": "secret"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(ws, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws, p), []byte(b), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(tree, "secret.txt"), []byte("s"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(tree, "secret.txt"), filepath.Join(ws, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(tree, "secret.txt"), filepath.Join(ws, "hard.txt")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"out/r.csv", "/workspace/out/r.csv", "./out/r.csv"} {
		f, name, sha, size, err := OpenOut("", tree, "workers/w1", p, 8)
		if err != nil || name != "r.csv" || size != 3 || len(sha) != 64 {
			t.Fatal(p, name, size, err)
		}
		// What is sent is the copy, whatever the agent writes meanwhile.
		if err := os.WriteFile(filepath.Join(ws, "out/r.csv"), []byte("x,y"), 0o600); err != nil {
			t.Fatal(err)
		}
		if b, _ := io.ReadAll(f); string(b) != "a,b" {
			t.Fatalf("%q", b)
		}
		f.Close()
		if err := os.WriteFile(filepath.Join(ws, "out/r.csv"), []byte("a,b"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for p, want := range map[string]error{
		"../secret.txt": ErrBadPath, "/etc/passwd": ErrBadPath, "": ErrBadPath, "/workspace/../secret.txt": ErrBadPath,
		".lever/ticket": ErrBadPath, `a\b`: ErrBadPath, "link.txt": fsutil.ErrSymlink, "hard.txt": fsutil.ErrHardLink,
		"out": fsutil.ErrNotRegularFile, "none": os.ErrNotExist, "empty.txt": ErrEmpty, "big.txt": fsutil.ErrFileTooLarge,
	} {
		if f, _, _, _, err := OpenOut("", tree, "workers/w1", p, 8); f != nil || !errors.Is(err, want) {
			t.Errorf("%q: %v, want %v", p, err, want)
		}
	}
}

func TestKind(t *testing.T) {
	for n, want := range map[string]string{"a.PNG": KindImage, "a.jpeg": KindImage, "a.svg": KindOther, "a.html": KindPage, "a.htm": KindPage,
		"a.md": KindMarkdown, "a.csv": KindCSV, "a.pdf": KindPDF, "a.json": KindText, "a.html.zip": KindOther, "a": KindOther} {
		if got := Kind(n); got != want {
			t.Errorf("%s: %s, want %s", n, got, want)
		}
	}
}

func TestNeedsOutside(t *testing.T) {
	for h, want := range map[string]bool{
		`<img src="chart.png">`:                               true,
		`<script src='https://cdn.example/x.js'></script>`:    true,
		`<link rel="stylesheet" href="style.css">`:            true,
		`<style>@import "a.css";</style>`:                     true,
		`<style>b{background:url(bg.png)}</style>`:            true,
		`<img src="data:image/png;base64,AAAA"><a href="#x">`: false,
		`<a href="https://example.com">a link</a>`:            false,
		`<style>b{fill:url(#g)}</style><script>1</script>`:    false,
	} {
		if got := NeedsOutside([]byte(h)); got != want {
			t.Errorf("%s: %v, want %v", h, got, want)
		}
	}
}

func TestContainerPath(t *testing.T) {
	if got := ContainerPath("workers/w1", "workers/w1/.lever-files/in/k/a.pdf"); got != "/workspace/.lever-files/in/k/a.pdf" {
		t.Fatal(got)
	}
	if got := ContainerPath(".", ".lever-files/in/k/a.pdf"); got != "/workspace/.lever-files/in/k/a.pdf" {
		t.Fatal(got)
	}
}

func TestStageIsPrivateAndBounded(t *testing.T) {
	f, sha, n, err := Stage("", strings.NewReader("hello"), 10)
	if err != nil || n != 5 || len(sha) != 64 {
		t.Fatal(sha, n, err)
	}
	defer f.Close()
	if _, err := os.Stat(f.Name()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the staged file is still named on disk: %v", err)
	}
	if b, _ := io.ReadAll(f); string(b) != "hello" {
		t.Fatalf("%q", b)
	}
	if _, _, _, err := Stage("", strings.NewReader("12345"), 4); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v", err)
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("client went away") }

func TestStageTellsABodyErrorFromAHostFault(t *testing.T) {
	if _, _, _, err := Stage("", failingReader{}, 10); err == nil || errors.Is(err, ErrStage) {
		t.Fatalf("a body error is not a host fault: %v", err)
	}
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	if _, _, _, err := Stage("", strings.NewReader("x"), 10); !errors.Is(err, ErrStage) {
		t.Fatalf("no temp dir: %v", err)
	}
}
