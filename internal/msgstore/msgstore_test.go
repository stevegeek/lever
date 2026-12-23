package msgstore

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/hostledger"
)

const (
	roomA = "dm:api:op@x"
	roomB = "dm:web:op@x"
	op    = "user:op@x"
	api   = "agent:api"
)

var t0 = time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "msgstore"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// addN numbers addMsg's ids, apart from posted's.
var addN atomic.Uint64

// addMsg posts m with what Post needs filled in: an id, the kind, a
// signature of the right shape and the store's time.
func addMsg(s *Store, m Message) (Message, error) {
	if m.ID == "" {
		m.ID = msgID(1_000_000 + int(addN.Add(1)))
	}
	if m.Kind == "" {
		m.Kind = KindMsg
	}
	if m.Sig == "" {
		m.Sig = sig
	}
	if m.Time.IsZero() {
		m.Time = s.now()
	}
	return s.Post(m)
}

// importRow posts an imported row: no kind, a signature of the right
// shape.
func importRow(s *Store, room, from, text string, at time.Time) (Message, error) {
	return s.Post(Message{ID: msgID(2_000_000 + int(addN.Add(1))), Room: room, From: from, Text: text, Time: at,
		Sig: sig, Imported: true})
}

// historyOf is every row the room holds, unnumbered ones included, oldest
// first.
func historyOf(s *Store, room string) ([]Message, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rs, err := s.view(room)
	if err != nil {
		return nil, false, err
	}
	out := make([]Message, 0, len(rs.msgs))
	for _, m := range rs.msgs {
		out = append(out, m.clone())
	}
	return out, false, nil
}

func add(t *testing.T, s *Store, room, from, text string) Message {
	t.Helper()
	m, err := addMsg(s, Message{Room: room, From: from, Text: text})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// smallCap makes the log rotate after a few hundred bytes.
func smallCap(t *testing.T, n int64) {
	t.Helper()
	old := rotateCap
	rotateCap = n
	t.Cleanup(func() { rotateCap = old })
}

func texts(ms []Message) []string {
	var out []string
	for _, m := range ms {
		out = append(out, m.Text)
	}
	return out
}

func hashDir(s *Store, room string) string {
	h := sha256.Sum256([]byte(room))
	return filepath.Join(s.dir, hex.EncodeToString(h[:])[:32])
}

// TestPagesAcrossFiles: pages reach from the log back through the rotation,
// oldest first, and more is false only at the start.
func TestPagesAcrossFiles(t *testing.T) {
	smallCap(t, 600)
	s := open(t)
	for i := range 12 {
		add(t, s, roomA, api, fmt.Sprintf("new %02d", i))
	}
	d := hashDir(s, roomA)
	if _, err := os.Stat(filepath.Join(d, rotatedFile)); err != nil {
		t.Fatalf("no rotation: %v", err)
	}
	var all []Message
	var before uint64
	for {
		page, more, err := s.Page(roomA, before, 0, 3)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 || len(page) > 3 {
			t.Fatalf("page of %d", len(page))
		}
		all = append(page, all...)
		if !more {
			break
		}
		before = page[0].Seq
	}
	got := texts(all)
	if got[len(got)-1] != "new 11" {
		t.Fatalf("pages = %q", got)
	}
	// The surviving new rows are contiguous and in order.
	for i := 1; i < len(got); i++ {
		if got[i-1] >= got[i] {
			t.Fatalf("out of order: %q", got)
		}
	}
}

// TestRotationKeepsNewestTwo: past the cap only the log and one rotation
// remain, and the oldest messages are gone.
func TestRotationKeepsNewestTwo(t *testing.T) {
	smallCap(t, 400)
	s := open(t)
	for i := range 40 {
		add(t, s, roomA, api, fmt.Sprintf("m%02d", i))
	}
	ents, err := os.ReadDir(hashDir(s, roomA))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	if strings.Join(names, ",") != ".lock,log.jsonl,log.jsonl.1,room" {
		t.Fatalf("files = %v", names)
	}
	ms, _, _ := historyOf(s, roomA)
	got := texts(ms)
	if got[0] == "m00" || got[len(got)-1] != "m39" || len(got) >= 40 {
		t.Fatalf("history = %q", got)
	}
	// A fresh store reads the same.
	s2, _ := Open(s.dir)
	ms2, _, _ := historyOf(s2, roomA)
	if strings.Join(texts(ms2), ",") != strings.Join(got, ",") {
		t.Fatalf("reopened = %q", texts(ms2))
	}
}

// TestRoomsAreSeparate: two rooms never see each other's messages, keys or
// marks.
func TestRoomsAreSeparate(t *testing.T) {
	s := open(t)
	a, err := addMsg(s, Message{Room: roomA, From: op, Text: "to api", Key: "k1", Tier: "operator"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := addMsg(s, Message{Room: roomB, From: op, Text: "to web", Key: "k1", Tier: "operator"})
	if err != nil {
		t.Fatalf("same key in another room: %v", err)
	}
	ha, _, _ := historyOf(s, roomA)
	hb, _, _ := historyOf(s, roomB)
	if len(ha) != 1 || ha[0].ID != a.ID || len(hb) != 1 || hb[0].ID != b.ID {
		t.Fatalf("a = %v, b = %v", ha, hb)
	}
	if err := s.MarkRead(roomA, api, b.ID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("mark with another room's id = %v", err)
	}
	if err := s.SetState(roomA, b.ID, api, StateDelivered); !errors.Is(err, ErrInvalid) {
		t.Fatalf("delivery of another room's id = %v", err)
	}
	if err := s.MarkRead(roomA, api, a.ID); err != nil {
		t.Fatal(err)
	}
	if sum, _ := s.Summary(roomB, api); sum.Read != "" || sum.Unread != 1 {
		t.Fatalf("b summary = %+v", sum)
	}
	if hashDir(s, roomA) == hashDir(s, roomB) {
		t.Fatal("one directory for two rooms")
	}
}

// TestDirIsHashAndRoomFileChecked: the directory is named by the hash and
// holds the id; a directory whose room file names another id is refused.
func TestDirIsHashAndRoomFileChecked(t *testing.T) {
	s := open(t)
	add(t, s, roomA, op, "hi")
	d := hashDir(s, roomA)
	if len(filepath.Base(d)) != 32 {
		t.Fatalf("dir = %s", d)
	}
	b, err := os.ReadFile(filepath.Join(d, roomFile))
	if err != nil || string(b) != roomA+"\n" {
		t.Fatalf("room file = %q, %v", b, err)
	}
	if err := os.WriteFile(filepath.Join(d, roomFile), []byte("dm:api:other@x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s2, _ := Open(s.dir)
	if _, _, err := historyOf(s2, roomA); err == nil {
		t.Fatal("history of a directory owned by another room")
	}
	if _, err := addMsg(s2, Message{Room: roomA, From: op, Text: "x"}); err == nil {
		t.Fatal("add to a directory owned by another room")
	}
	// The first store's cache does not hide the change.
	if _, _, err := historyOf(s, roomA); err == nil {
		t.Fatal("cached history of a directory owned by another room")
	}
	// Logs without a room file name no room.
	if err := os.Remove(filepath.Join(d, roomFile)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := historyOf(s2, roomA); err == nil {
		t.Fatal("history of logs with no room file")
	}
	if _, err := addMsg(s2, Message{Room: roomA, From: op, Text: "x"}); err == nil {
		t.Fatal("add to logs with no room file")
	}
}

// TestReadsCreateNothing: reads of a room with no directory answer empty.
func TestReadsCreateNothing(t *testing.T) {
	s := open(t)
	if ms, more, err := historyOf(s, roomA); err != nil || more || len(ms) != 0 {
		t.Fatalf("history = %v, %v, %v", ms, more, err)
	}
	if sum, err := s.Summary(roomA, op); err != nil || sum.Unread != 0 || sum.LastOther != nil {
		t.Fatalf("summary = %+v, %v", sum, err)
	}
	ents, _ := os.ReadDir(s.dir)
	if len(ents) != 0 {
		t.Fatalf("created %v", ents)
	}
}

// TestUnread: counts with no mark, a mark, a mark on an imported row, a
// mark that rotated away, and the cap.
func TestUnread(t *testing.T) {
	smallCap(t, 1500)
	s := open(t)
	if _, err := importRow(s, roomA, api, "old", t0); err != nil {
		t.Fatal(err)
	}
	old, _, _ := historyOf(s, roomA)
	a1 := add(t, s, roomA, api, "a1")
	add(t, s, roomA, op, "o1")
	a2 := add(t, s, roomA, api, "a2")
	add(t, s, roomA, api, "a3")

	sum, err := s.Summary(roomA, op)
	if err != nil || sum.Unread != 3 {
		t.Fatalf("no mark: %+v, %v", sum, err)
	}
	if sum.LastOwn == nil || sum.LastOther == nil || sum.LastOther.ID == a2.ID || len(sum.OtherSinceOwn) != 2 {
		t.Fatalf("summary = %+v", sum)
	}
	if err := s.MarkRead(roomA, op, old[0].ID); err != nil {
		t.Fatal(err)
	}
	if sum, _ = s.Summary(roomA, op); sum.Unread != 3 || sum.Read != old[0].ID {
		t.Fatalf("mark on imported row: %+v", sum)
	}
	if err := s.MarkRead(roomA, op, a2.ID); err != nil {
		t.Fatal(err)
	}
	if sum, _ = s.Summary(roomA, op); sum.Unread != 1 {
		t.Fatalf("mark: %+v", sum)
	}
	// Rotate a1..a3 away with 120 more; op's own row stays.
	for i := range 120 {
		add(t, s, roomA, api, fmt.Sprintf("flood %03d", i))
	}
	if ms, _, _ := historyOf(s, roomA); ms[1].ID == a1.ID {
		t.Fatal("did not rotate")
	}
	ms, _, _ := historyOf(s, roomA)
	others := 0
	for _, m := range ms {
		if m.From != op && !m.Imported {
			others++
		}
	}
	sum, _ = s.Summary(roomA, op)
	if sum.Unread != others || others == 0 || sum.LastOwn == nil || len(sum.OtherSinceOwn) != others {
		t.Fatalf("rotated mark: unread %d of %d, %+v", sum.Unread, others, sum.LastOwn)
	}
}

// TestUnreadCap: the count stops at 99.
func TestUnreadCap(t *testing.T) {
	s := open(t)
	for i := range MaxUnread + 21 {
		add(t, s, roomA, api, fmt.Sprintf("m%d", i))
	}
	if sum, _ := s.Summary(roomA, op); sum.Unread != MaxUnread || len(sum.OtherSinceOwn) != MaxUnread+21 {
		t.Fatalf("unread = %d, since own %d", sum.Unread, len(sum.OtherSinceOwn))
	}
}

// TestTwoReaders: each reader keeps its own mark.
func TestTwoReaders(t *testing.T) {
	s := open(t)
	m1 := add(t, s, roomA, api, "one")
	m2 := add(t, s, roomA, api, "two")
	if err := s.MarkRead(roomA, op, m2.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkRead(roomA, "user:con@x", m1.ID); err != nil {
		t.Fatal(err)
	}
	s2, _ := Open(s.dir)
	a, _ := s2.Summary(roomA, op)
	b, _ := s2.Summary(roomA, "user:con@x")
	if a.Read != m2.ID || a.Unread != 0 || b.Read != m1.ID || b.Unread != 1 {
		t.Fatalf("op = %+v, con = %+v", a, b)
	}
}

// TestMarkReadRefuses: an unknown id and a move back are refused; a mark
// already there is left alone.
func TestMarkReadRefuses(t *testing.T) {
	s := open(t)
	m1 := add(t, s, roomA, api, "one")
	m2 := add(t, s, roomA, api, "two")
	unknown := msgID(999_999)
	if err := s.MarkRead(roomA, op, unknown); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown id = %v", err)
	}
	if err := s.MarkRead(roomA, op, m2.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkRead(roomA, op, m1.ID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("backwards = %v", err)
	}
	if err := s.MarkRead(roomA, op, m2.ID); err != nil {
		t.Fatalf("same mark = %v", err)
	}
	if err := s.MarkRead(roomA, "bad\nreader", m2.ID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad reader = %v", err)
	}
	if sum, _ := s.Summary(roomA, op); sum.Read != m2.ID {
		t.Fatalf("mark = %q", sum.Read)
	}
}

// TestTornLine: a torn last line is skipped and the next append is kept.
func TestTornLine(t *testing.T) {
	s := open(t)
	add(t, s, roomA, api, "before")
	p := filepath.Join(hashDir(s, roomA), logFile)
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"k":"msg","room":"dm:api:op@x","id":"`); err != nil {
		t.Fatal(err)
	}
	f.Close()
	add(t, s, roomA, api, "after")
	for _, st := range []*Store{s, must(Open(s.dir))} {
		ms, _, err := historyOf(st, roomA)
		if err != nil || strings.Join(texts(ms), ",") != "before,after" {
			t.Fatalf("history = %q, %v", texts(ms), err)
		}
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// TestConcurrentAdd: 50 concurrent adds all land, with distinct ids.
func TestConcurrentAdd(t *testing.T) {
	s := open(t)
	var wg sync.WaitGroup
	errs := make(chan error, 50)
	for i := range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := addMsg(s, Message{Room: roomA, From: op, Text: fmt.Sprintf("m%d", i), Key: fmt.Sprintf("k%d", i)})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, st := range []*Store{s, must(Open(s.dir))} {
		ms, _, err := historyOf(st, roomA)
		if err != nil || len(ms) != 50 {
			t.Fatalf("history = %d, %v", len(ms), err)
		}
		ids := map[string]bool{}
		for _, m := range ms {
			ids[m.ID] = true
		}
		if len(ids) != 50 {
			t.Fatalf("%d distinct ids", len(ids))
		}
	}
}

// TestPostImported: an imported row is posted and numbered like any row,
// keeps its signature, carries nothing an import may not, survives a
// reload, and a retry of the same row answers it again.
func TestPostImported(t *testing.T) {
	s := open(t)
	add(t, s, roomA, op, "live")
	m := Message{ID: msgID(7), Room: roomA, From: api, Text: "old answer", Time: t0.Add(-time.Hour), Sig: sig, Imported: true}
	got, err := s.Post(m)
	if err != nil || got.Seq != 2 || !got.Imported || got.States != nil || got.Sig != sig {
		t.Fatalf("post = %+v, %v", got, err)
	}
	if again, err := s.Post(m); err != nil || again.Seq != 2 {
		t.Fatalf("retry = %+v, %v", again, err)
	}
	changed := m
	changed.Text = "another text"
	if _, err := s.Post(changed); !errors.Is(err, ErrConflict) {
		t.Fatalf("other content = %v", err)
	}
	// The same id posted as a message is other content.
	live := m
	live.Imported, live.Kind = false, KindMsg
	if _, err := s.Post(live); !errors.Is(err, ErrConflict) {
		t.Fatalf("as a message = %v", err)
	}
	ms, more, err := must(Open(s.dir)).Page(roomA, 0, 0, 0)
	if err != nil || more || len(ms) != 2 || !ms[1].Imported || ms[1].Seq != 2 || ms[1].Sig != sig || ms[1].Kind != "" {
		t.Fatalf("page after reload = %+v, %v", ms, err)
	}
	// It counts for no unread and no last message.
	if sum, _ := s.Summary(roomA, op); sum.Unread != 0 || sum.LastOther != nil {
		t.Fatalf("summary = %+v", sum)
	}
	for name, change := range map[string]func(*Message){
		"kind":   func(m *Message) { m.Kind = KindMsg },
		"tier":   func(m *Message) { m.Tier = "operator" },
		"key":    func(m *Message) { m.Key = "k1" },
		"to":     func(m *Message) { m.To = []string{op} },
		"states": func(m *Message) { m.States = map[string]string{api: StatePending} },
		"no sig": func(m *Message) { m.Sig = "" },
		"seq":    func(m *Message) { m.Seq = 5 },
	} {
		bad := m
		bad.ID = msgID(8)
		change(&bad)
		if _, err := s.Post(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
}

// TestUnsafe: group-writable directories and files, and a symlinked log,
// are refused.
func TestUnsafe(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "msgstore")
	if err := os.Mkdir(dir, 0o770); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o770); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); !errors.Is(err, hostledger.ErrUnsafe) {
		t.Fatalf("group-writable store = %v", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	add(t, s, roomA, op, "hi")
	if err := os.Chmod(dir, 0o770); err != nil {
		t.Fatal(err)
	}
	if _, _, err := historyOf(s, roomA); !errors.Is(err, hostledger.ErrUnsafe) {
		t.Fatalf("store made group-writable after open = %v", err)
	}
	_ = os.Chmod(dir, 0o700)

	d := hashDir(s, roomA)
	if err := os.Chmod(d, 0o770); err != nil {
		t.Fatal(err)
	}
	if _, _, err := historyOf(s, roomA); !errors.Is(err, hostledger.ErrUnsafe) {
		t.Fatalf("group-writable room dir = %v", err)
	}
	if _, err := addMsg(s, Message{Room: roomA, From: op, Text: "x"}); !errors.Is(err, hostledger.ErrUnsafe) {
		t.Fatalf("add to group-writable room dir = %v", err)
	}
	_ = os.Chmod(d, 0o700)

	log := filepath.Join(d, logFile)
	if err := os.Chmod(log, 0o660); err != nil {
		t.Fatal(err)
	}
	if _, _, err := historyOf(s, roomA); !errors.Is(err, hostledger.ErrUnsafe) {
		t.Fatalf("group-writable log = %v", err)
	}
	_ = os.Chmod(log, 0o600)

	// A symlinked log, pointing at a file the host user owns.
	other := filepath.Join(base, "other.jsonl")
	if err := os.Rename(log, other); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, log); err != nil {
		t.Fatal(err)
	}
	if _, _, err := historyOf(s, roomA); !errors.Is(err, hostledger.ErrUnsafe) {
		t.Fatalf("symlinked log = %v", err)
	}
	if _, err := addMsg(s, Message{Room: roomA, From: op, Text: "x"}); err == nil {
		t.Fatal("add through a symlinked log")
	}
}

// TestText: control characters, too long and blank text are refused; the
// limit itself, newlines and tabs are kept.
func TestText(t *testing.T) {
	s := open(t)
	for _, bad := range []string{"", "   \n\t ", "a\x00b", "a\x1b[31mb", "a\rb", "a\u0085b", "a\u202Eb", "a\u2028b", "a\u200Bb", "\uFEFFa", "a\u2067b",
		// Every other format character, the tag characters, the invisible
		// operators, the soft hyphen and the Hangul fillers (security check 4).
		"a\u00ADb", "a\u2060b", "a\u2061b", "a\u2064b", "a\u180Eb", "a\U000E0041b", "a\U000E007Fb", "a\U000E0001b",
		"a\u115Fb", "a\u1160b", "a\u3164b", "a\uFFA0b", "a\u206Ab", "a\U0001D173b",
		// An invisible first character, after any white space (mention.Invisible).
		"\uFE0F@ci-fixr go", "\u034F@ci-fixr go", " \u200D@a go", "\n\u200Cx", "\u0301x", "\u20DDx", "\uFE00x",
		"flag \U0001F3F4\U000E0067\U000E0062\U000E0073\U000E0063\U000E0074\U000E007F", strings.Repeat("é", MaxText+1), "\xff"} {
		if _, err := addMsg(s, Message{Room: roomA, From: op, Text: bad}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("text %q = %v", bad[:min(len(bad), 10)], err)
		}
	}
	for _, good := range []string{strings.Repeat("é", MaxText), "line\n\tindented", "family \U0001F468\u200D\U0001F469", "non\u200Cjoiner", "emoji \u2764\uFE0F", "\u2764\uFE0F @a", " e\u0301"} {
		m, err := addMsg(s, Message{Room: roomA, From: op, Text: good})
		if err != nil || m.Text != good {
			t.Fatalf("good text = %v", err)
		}
	}
	if err := CheckText("hi", 0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("limit 0 = %v", err)
	}
	if err := CheckText("hello", 4); !errors.Is(err, ErrInvalid) {
		t.Fatalf("over a smaller limit = %v", err)
	}
	if _, err := addMsg(s, Message{Room: roomA, From: "", Text: "x"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no sender = %v", err)
	}
	if _, err := addMsg(s, Message{Room: roomA, From: op, Text: "x", Imported: true}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("imported add = %v", err)
	}
	if _, err := addMsg(s, Message{Room: roomA, From: op, Text: "x", Tier: "Op erator"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad tier = %v", err)
	}
}

// TestRoomIDs: bad room ids are refused and create nothing.
func TestRoomIDs(t *testing.T) {
	s := open(t)
	for _, bad := range []string{"", "dm:a\u202E:b", "dm:a\x00:b", "dm:a:b\n", strings.Repeat("r", 401), " dm:a:b", "dm:a:b ", "\xff"} {
		if ValidRoom(bad) {
			t.Fatalf("ValidRoom(%q)", bad)
		}
		if _, err := addMsg(s, Message{Room: bad, From: op, Text: "x"}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("add to %q = %v", bad, err)
		}
		if _, _, err := historyOf(s, bad); !errors.Is(err, ErrInvalid) {
			t.Fatalf("history of %q = %v", bad, err)
		}
	}
	if ents, _ := os.ReadDir(s.dir); len(ents) != 0 {
		t.Fatalf("created %v", ents)
	}
	long := strings.Repeat("r", 400)
	if _, err := addMsg(s, Message{Room: long, From: op, Text: "x"}); err != nil {
		t.Fatalf("400-byte room = %v", err)
	}
	if !ValidRoom("dm:api:a:b:c@x") {
		t.Fatal("a login with colons")
	}
}

// TestCacheReloads: a store sees what another store on the same directory
// appended (a second broker during a restart handoff).
func TestCacheReloads(t *testing.T) {
	s1 := open(t)
	s2, err := Open(s1.dir)
	if err != nil {
		t.Fatal(err)
	}
	m1 := add(t, s1, roomA, op, "from s1")
	if ms, _, _ := historyOf(s1, roomA); len(ms) != 1 {
		t.Fatalf("s1 = %d", len(ms))
	}
	add(t, s2, roomA, api, "from s2")
	ms, _, err := historyOf(s1, roomA)
	if err != nil || strings.Join(texts(ms), ",") != "from s1,from s2" {
		t.Fatalf("s1 after s2 = %q, %v", texts(ms), err)
	}
	if err := s2.MarkRead(roomA, op, m1.ID); err != nil {
		t.Fatal(err)
	}
	if sum, _ := s1.Summary(roomA, op); sum.Read != m1.ID || sum.Unread != 1 {
		t.Fatalf("s1 summary = %+v", sum)
	}
	// A key one store took is taken for the other too.
	if _, err := addMsg(s2, Message{Room: roomA, From: op, Text: "k", Key: "shared"}); err != nil {
		t.Fatal(err)
	}
	if _, err := addMsg(s1, Message{Room: roomA, From: op, Text: "k", Key: "shared"}); !errors.Is(err, ErrKeyReused) {
		t.Fatalf("key across stores = %v", err)
	}
}

// TestBadLinesSkipped: a line naming another room, a malformed message or
// an unsigned or unnumbered imported row in the log is not shown.
func TestBadLinesSkipped(t *testing.T) {
	s := open(t)
	add(t, s, roomA, op, "good")
	p := filepath.Join(hashDir(s, roomA), logFile)
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	id := msgID(999_998)
	ts := t0.Format(time.RFC3339)
	for _, l := range []string{
		`{"k":"msg","room":"dm:web:op@x","id":"` + id + `","from":"user:op@x","text":"other room","time":"` + ts + `"}`,
		`{"k":"msg","room":"dm:api:op@x","id":"` + id + `","from":"user:op@x","text":"bell\u0007","time":"` + ts + `"}`,
		`{"k":"msg","room":"dm:api:op@x","id":"` + id + `","from":"user:op@x","text":"fake import","time":"` + ts + `","imported":true}`,
		`{"k":"msg","room":"dm:api:op@x","id":"` + id + `","seq":5,"from":"user:op@x","text":"unsigned import","time":"` + ts + `","imported":true}`,
		`{"k":"msg","room":"dm:api:op@x","id":"` + id + `","seq":6,"kind":"msg","from":"user:op@x","text":"import with a kind","time":"` + ts + `","imported":true,"sig":"` + sig + `"}`,
		`{"k":"msg","room":"dm:api:op@x","id":"` + id + `","from":"user:op@x","text":"no time"}`,
	} {
		if _, err := f.WriteString(l + "\n"); err != nil {
			t.Fatal(err)
		}
	}
	f.Close()
	ms, _, err := historyOf(s, roomA)
	if err != nil || strings.Join(texts(ms), ",") != "good" {
		t.Fatalf("history = %q, %v", texts(ms), err)
	}
}

// TestRefusedWritesCreateNothing: a read mark or a delivery result for a
// room with no directory is refused and leaves nothing on disk.
func TestRefusedWritesCreateNothing(t *testing.T) {
	s := open(t)
	id := msgID(999_998)
	if err := s.MarkRead(roomA, op, id); !errors.Is(err, ErrInvalid) {
		t.Fatalf("mark = %v", err)
	}
	if err := s.SetState(roomA, id, api, StateFailed); !errors.Is(err, ErrInvalid) {
		t.Fatalf("delivery = %v", err)
	}
	if ents, _ := os.ReadDir(s.dir); len(ents) != 0 {
		t.Fatalf("created %v", ents)
	}
}

// TestUnsafeOtherFiles: a symlinked room file or rotation,
// and a symlinked room directory, are refused.
func TestUnsafeOtherFiles(t *testing.T) {
	smallCap(t, 300)
	for _, name := range []string{roomFile, rotatedFile} {
		t.Run(name, func(t *testing.T) {
			s := open(t)
			for i := range 10 {
				add(t, s, roomA, op, fmt.Sprintf("m%d", i))
			}
			p := filepath.Join(hashDir(s, roomA), name)
			other := filepath.Join(t.TempDir(), "other")
			if err := os.Rename(p, other); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(other, p); err != nil {
				t.Fatal(err)
			}
			if _, _, err := historyOf(must(Open(s.dir)), roomA); !errors.Is(err, hostledger.ErrUnsafe) {
				t.Fatalf("history = %v", err)
			}
		})
	}
	s := open(t)
	real := filepath.Join(t.TempDir(), "room")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, hashDir(s, roomA)); err != nil {
		t.Fatal(err)
	}
	if _, err := addMsg(s, Message{Room: roomA, From: op, Text: "x"}); !errors.Is(err, hostledger.ErrUnsafe) {
		t.Fatalf("add through a symlinked room dir = %v", err)
	}
	if _, _, err := historyOf(s, roomA); !errors.Is(err, hostledger.ErrUnsafe) {
		t.Fatalf("history through a symlinked room dir = %v", err)
	}
}

// TestTwoStoresRotate: two stores adding past the cap at once lose nothing
// the cap keeps: every message in the newest file and its rotation is read.
func TestTwoStoresRotate(t *testing.T) {
	smallCap(t, 2000)
	s1 := open(t)
	s2 := must(Open(s1.dir))
	var wg sync.WaitGroup
	for _, s := range []*Store{s1, s2} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 100 {
				if _, err := addMsg(s, Message{Room: roomA, From: op, Text: fmt.Sprintf("m%03d", i)}); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	d := hashDir(s1, roomA)
	lines := 0
	for _, n := range []string{rotatedFile, logFile} {
		b, err := os.ReadFile(filepath.Join(d, n))
		if err != nil {
			t.Fatal(err)
		}
		lines += strings.Count(string(b), `"k":"msg"`)
	}
	for _, s := range []*Store{s1, s2} {
		ms, _, err := historyOf(s, roomA)
		if err != nil || len(ms) != lines {
			t.Fatalf("history = %d, files hold %d, %v", len(ms), lines, err)
		}
	}
}
