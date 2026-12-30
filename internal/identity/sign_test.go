package identity

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

const testRoom = testUUID + ".r91b2c3d4e5f60718293a4b5c6d7e8f90"

func testMessage() MessageFields {
	return MessageFields{
		ID:   testUUID + ".5f0e1d2c3b4a59687766554433221100",
		Room: testRoom,
		From: "user:" + testUUID + "/op@example.com",
		To:   []string{"agent:" + testUUID + "/scheduler", "agent:" + testUUID + "/ci-fixer"},
		Kind: "msg",
		Tier: "operator",
		Time: time.Date(2026, 12, 13, 10, 20, 30, 123456789, time.UTC),
		Text: "hello\nworld",
		Files: []File{{Name: "report.pdf", Size: 4096, SHA256: strings.Repeat("ab", 32)},
			{Name: "page.html", Size: 12, SHA256: strings.Repeat("cd", 32), NoPreview: true}},
	}
}

func testImport() ImportFields {
	m := testMessage()
	return ImportFields{ID: m.ID, Room: m.Room, From: m.From, Time: m.Time, Text: m.Text}
}

func TestSignedBytesGolden(t *testing.T) {
	golden(t, "message.golden", MessageBytes(testMessage()))
	golden(t, "import.golden", ImportBytes(testImport()))
	m := testMessage()
	sum := sha256.Sum256([]byte(m.Text))
	files := sha256.Sum256([]byte("2\n10:report.pdf\n4096\n64:" + strings.Repeat("ab", 32) + "\n0\n" +
		"9:page.html\n12\n64:" + strings.Repeat("cd", 32) + "\n1\n"))
	want := "lever-msg-v2\n" + m.ID + "\n" + m.Room + "\n" + m.From + "\n" + m.To[0] + "," + m.To[1] +
		"\nmsg\noperator\n2026-12-13T10:20:30.123456789Z\n" + hex.EncodeToString(sum[:]) + "\n" + hex.EncodeToString(files[:])
	if got := string(MessageBytes(m)); got != want {
		t.Fatalf("MessageBytes = %q, want %q", got, want)
	}
	wantImp := "lever-import-v1\n" + m.ID + "\n" + m.Room + "\n" + m.From + "\n2026-12-13T10:20:30.123456789Z\n" + hex.EncodeToString(sum[:])
	if got := string(ImportBytes(testImport())); got != wantImp {
		t.Fatalf("ImportBytes = %q, want %q", got, wantImp)
	}
}

// TestMessageWithoutFilesKeepsItsForm: a message without files is signed as
// it was before messages carried files, so a room's history still verifies,
// and files can be neither taken from a signed message nor added to one.
func TestMessageWithoutFilesKeepsItsForm(t *testing.T) {
	with := testMessage()
	without := testMessage()
	without.Files = nil
	sum := sha256.Sum256([]byte(without.Text))
	want := "lever-msg-v1\n" + without.ID + "\n" + without.Room + "\n" + without.From + "\n" + strings.Join(without.To, ",") +
		"\nmsg\noperator\n2026-12-13T10:20:30.123456789Z\n" + hex.EncodeToString(sum[:])
	if got := string(MessageBytes(without)); got != want {
		t.Fatalf("MessageBytes = %q, want %q", got, want)
	}
	empty := without
	empty.Files = []File{}
	if string(MessageBytes(empty)) != want {
		t.Fatal("an empty list and no list have two forms")
	}
	id := fixedIdentity(t, 1, testUUID)
	if VerifyMessage(id.PublicKey(), without, id.SignMessage(with)) {
		t.Error("a message verifies with its files taken away")
	}
	if VerifyMessage(id.PublicKey(), with, id.SignMessage(without)) {
		t.Error("a message verifies with files added")
	}
}

func TestSignedTime(t *testing.T) {
	m := testMessage()
	z := m
	z.Time = m.Time.In(time.FixedZone("x", 5*3600))
	if string(MessageBytes(m)) != string(MessageBytes(z)) {
		t.Fatal("one instant in two zones gives two byte strings")
	}
	w := m
	w.Time = time.Date(2026, 12, 13, 10, 20, 30, 0, time.UTC)
	if !strings.Contains(string(MessageBytes(w)), "\n2026-12-13T10:20:30.000000000Z\n") {
		t.Fatalf("the time is not fixed width: %q", MessageBytes(w))
	}
	n := m
	n.Time = m.Time.Add(time.Nanosecond)
	if string(MessageBytes(m)) == string(MessageBytes(n)) {
		t.Fatal("the time lost its nanoseconds")
	}
}

func TestSignMessage(t *testing.T) {
	id := fixedIdentity(t, 1, testUUID)
	m := testMessage()
	sig := id.SignMessage(m)
	if !VerifyMessage(id.PublicKey(), m, sig) {
		t.Fatal("a signed message does not verify")
	}
	changes := map[string]func(*MessageFields){
		"id":       func(m *MessageFields) { m.ID = testUUID + ".00000000000000000000000000000000" },
		"room":     func(m *MessageFields) { m.Room = testUUID + ".r00000000000000000000000000000000" },
		"from":     func(m *MessageFields) { m.From = "agent:" + testUUID + "/scheduler" },
		"to":       func(m *MessageFields) { m.To = m.To[:1] },
		"to order": func(m *MessageFields) { m.To = []string{m.To[1], m.To[0]} },
		"to empty": func(m *MessageFields) { m.To = nil },
		"to joined": func(m *MessageFields) {
			m.To = []string{m.To[0] + "," + m.To[1]} // the same joined bytes, refused before verify
		},
		"kind":     func(m *MessageFields) { m.Kind = "system" },
		"tier":     func(m *MessageFields) { m.Tier = "contact" },
		"time":     func(m *MessageFields) { m.Time = m.Time.Add(time.Nanosecond) },
		"text":     func(m *MessageFields) { m.Text = "hello world" },
		"no files": func(m *MessageFields) { m.Files = nil },
		"one file": func(m *MessageFields) { m.Files = m.Files[:1] },
		"file order": func(m *MessageFields) {
			m.Files = []File{m.Files[1], m.Files[0]}
		},
		"file name": func(m *MessageFields) { m.Files = []File{m.Files[0], m.Files[1]}; m.Files[0].Name = "report.exe" },
		"file size": func(m *MessageFields) { m.Files = []File{m.Files[0], m.Files[1]}; m.Files[0].Size++ },
		"file sha256": func(m *MessageFields) {
			m.Files = []File{m.Files[0], m.Files[1]}
			m.Files[0].SHA256 = m.Files[1].SHA256
		},
		"file preview": func(m *MessageFields) { m.Files = []File{m.Files[0], m.Files[1]}; m.Files[1].NoPreview = false },
		"newline in from": func(m *MessageFields) {
			m.From = m.From + "\n" + m.To[0]
		},
	}
	for what, change := range changes {
		c := testMessage()
		change(&c)
		if VerifyMessage(id.PublicKey(), c, sig) {
			t.Errorf("changed %s still verifies", what)
		}
	}
	other := fixedIdentity(t, 2, testUUID)
	if VerifyMessage(other.PublicKey(), m, sig) {
		t.Error("verified with another key")
	}
	raw, _ := base64.StdEncoding.DecodeString(sig)
	for what, s := range map[string]string{
		"no padding": base64.RawStdEncoding.EncodeToString(raw),
		"short":      base64.StdEncoding.EncodeToString(raw[:63]),
		"empty":      "",
		"newline":    sig[:10] + "\n" + sig[10:],
	} {
		if VerifyMessage(id.PublicKey(), m, s) {
			t.Errorf("signature %s verified", what)
		}
	}
	if Verify(id.PublicKey()[:31], MessageBytes(m), sig) {
		t.Error("a short key verified")
	}
}

// One key signs cards, messages and imported rows; no signature passes for
// another use.
func TestDomainSeparation(t *testing.T) {
	id := fixedIdentity(t, 1, testUUID)
	m := testMessage()
	im := testImport()
	msgSig := id.SignMessage(m)
	impSig := id.SignImport(im)
	if !VerifyImport(id.PublicKey(), im, impSig) {
		t.Fatal("a signed import does not verify")
	}
	if VerifyImport(id.PublicKey(), im, msgSig) {
		t.Error("a message signature verified as an import")
	}
	if VerifyMessage(id.PublicKey(), m, impSig) {
		t.Error("an import signature verified as a message")
	}
	c := id.Card(KindInstance, "home-lab", "")
	if Verify(id.PublicKey(), MessageBytes(m), c.Sig) || Verify(id.PublicKey(), c.canonical(), msgSig) {
		t.Error("a card signature and a message signature are interchangeable")
	}
	for _, b := range [][]byte{MessageBytes(m), ImportBytes(im), c.canonical()} {
		if !strings.HasPrefix(string(b), "lever-") {
			t.Errorf("signed bytes %q do not start with their own line", b)
		}
	}
	changed := im
	changed.Text = "other"
	if VerifyImport(id.PublicKey(), changed, impSig) {
		t.Error("a changed import verifies")
	}
	changed = im
	changed.Room = changed.Room + "\nx"
	if VerifyImport(id.PublicKey(), changed, impSig) {
		t.Error("an import with a newline verifies")
	}
}

// TestFilesBytesUnambiguous: no two different lists of files have one
// encoding, names that imitate the encoding's own marks included, and the
// encoding of one list is never the start of another's.
func TestFilesBytesUnambiguous(t *testing.T) {
	sha := strings.Repeat("ab", 32)
	names := []string{"", "a", "a\n1\n64:" + sha + "\n0\n1:b", "a\n1", "1:a", "10:a", ":", "\n", "b", "a\xff", "a\ufffd"}
	var one []File
	for _, n := range names {
		for _, size := range []int64{0, 1, 11, -1} {
			for _, s := range []string{sha, "", sha + "\n0"} {
				one = append(one, File{Name: n, Size: size, SHA256: s}, File{Name: n, Size: size, SHA256: s, NoPreview: true})
			}
		}
	}
	lists := [][]File{nil}
	for i, f := range one {
		lists = append(lists, []File{f}, []File{f, one[(i*7+3)%len(one)]}, []File{f, f}, []File{f, f, one[(i*11+5)%len(one)]})
	}
	seen := map[string][]File{}
	for _, l := range lists {
		k := string(FilesBytes(l))
		if prev, dup := seen[k]; dup && !slices.Equal(prev, l) {
			t.Fatalf("%+v and %+v have one encoding", prev, l)
		}
		seen[k] = l
	}
	keys := slices.Sorted(maps.Keys(seen))
	for i := 1; i < len(keys); i++ {
		if strings.HasPrefix(keys[i], keys[i-1]) {
			t.Fatalf("%q starts with %q", keys[i], keys[i-1])
		}
	}
}
