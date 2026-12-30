package msgstore

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func file(name, digit string) File {
	return File{Name: name, Size: 10, SHA256: strings.Repeat(digit, 64)}
}

// TestPostFiles: a message keeps its files over a reload and a rotation,
// may then have no text, and is another message with other files.
func TestPostFiles(t *testing.T) {
	s := open(t)
	m := posted(1, "")
	hidden := file("b.html", "b")
	hidden.NoPreview = true
	m.Files = []File{file("a.pdf", "a"), hidden}
	first := post(t, s, m)
	first.Files[0].Name = "changed.pdf" // the caller's own copy
	if again := post(t, s, m); again.Seq != first.Seq || !slices.Equal(again.Files, m.Files) {
		t.Fatalf("replay = %+v", again)
	}
	for name, files := range map[string][]File{
		"none": nil, "one less": m.Files[:1], "order": {m.Files[1], m.Files[0]},
		"preview": {m.Files[0], file("b.html", "b")},
	} {
		c := m
		c.Text, c.Files = "x", files
		if _, err := s.Post(c); !errors.Is(err, ErrConflict) {
			t.Errorf("%s: %v, want ErrConflict", name, err)
		}
	}
	read := func() []File {
		t.Helper()
		s2, _ := Open(s.dir)
		got, ok, err := s2.Message(pRoom, m.ID)
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		return got.Files
	}
	if got := read(); !slices.Equal(got, m.Files) {
		t.Fatalf("read back %+v", got)
	}
	if s.Rotated(pRoom) {
		t.Fatal("rotated before any rotation")
	}
	smallCap(t, 1)
	post(t, s, posted(2, "past the cap"))
	if !s.Rotated(pRoom) || s.Rotated(pRoom) {
		t.Fatal("a rotation is told once")
	}
}

// TestPostRefusesFiles: every malformed list is ErrInvalid.
func TestPostRefusesFiles(t *testing.T) {
	s := open(t)
	good := file("a.pdf", "a")
	mod := func(fn func(*File)) []File { f := good; fn(&f); return []File{f} }
	nine := make([]File, 9)
	for i := range nine {
		nine[i] = file(string(rune('a'+i))+".txt", string("123456789"[i]))
	}
	if err := CheckFiles(nine[:8]); err != nil {
		t.Fatal(err)
	}
	for name, files := range map[string][]File{
		"nine":          nine,
		"no name":       mod(func(f *File) { f.Name = "" }),
		"a path":        mod(func(f *File) { f.Name = "x/a.pdf" }),
		"hidden":        mod(func(f *File) { f.Name = ".a" }),
		"newline":       mod(func(f *File) { f.Name = "a\n.pdf" }),
		"empty":         mod(func(f *File) { f.Size = 0 }),
		"negative":      mod(func(f *File) { f.Size = -1 }),
		"too large":     mod(func(f *File) { f.Size = MaxFile + 1 }),
		"short hash":    mod(func(f *File) { f.SHA256 = f.SHA256[1:] }),
		"upper hash":    mod(func(f *File) { f.SHA256 = strings.Repeat("A", 64) }),
		"hash, newline": mod(func(f *File) { f.SHA256 += "\n" }),
		"name twice":    {good, file("a.pdf", "b")},
		"hash twice":    {good, file("b.pdf", "a")},
	} {
		m := posted(1, "text")
		m.Files = files
		if _, err := s.Post(m); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	white := posted(1, " \n")
	white.Files = []File{good}
	system := posted(1, "started")
	system.Kind, system.Tier, system.Files = KindSystem, "", []File{good}
	imported := Message{ID: msgID(1), Room: pRoom, From: pOp, Text: "old", Time: t0, Sig: sig, Imported: true, Files: []File{good}}
	for name, m := range map[string]Message{"white space for a text": white, "a system message": system, "an imported row": imported} {
		if _, err := s.Post(m); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
}

// TestNamedFiles: each file a poster's messages name, at the newest of
// them, those before the cut left out.
func TestNamedFiles(t *testing.T) {
	s := open(t)
	at := func(n int) time.Time { return posted(n, "").Time }
	a, b := file("a.pdf", "a"), file("b.pdf", "b")
	for n, files := range [][]File{1: {a, b}, 2: {a}, 3: {b}} {
		if n == 0 {
			continue
		}
		m := posted(n, "")
		m.Files = files
		post(t, s, m)
	}
	got, err := s.NamedFiles(pRoom, time.Time{})
	if err != nil || len(got) != 2 || !got[NamedFile{inst, a.SHA256}].Equal(at(2)) || !got[NamedFile{inst, b.SHA256}].Equal(at(3)) {
		t.Fatalf("named = %v, %v", got, err)
	}
	if got, err = s.NamedFiles(pRoom, at(3)); err != nil || len(got) != 1 || !got[NamedFile{inst, b.SHA256}].Equal(at(3)) {
		t.Fatalf("named from the cut = %v, %v", got, err)
	}
}
