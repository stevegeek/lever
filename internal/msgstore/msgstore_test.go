package msgstore

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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

func add(t *testing.T, s *Store, room, from, text string) Message {
	t.Helper()
	m, err := s.Add(Message{Room: room, From: from, Text: text})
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

// TestHistoryPagesAcrossFiles: a page reaches from the log back through the
// rotation into the imported rows, oldest first, and more is false only at
// the start.
func TestHistoryPagesAcrossFiles(t *testing.T) {
	smallCap(t, 600)
	s := open(t)
	if err := s.Import(roomA, []Message{
		{From: op, Text: "old 1", Time: t0.Add(-2 * time.Hour)},
		{From: api, Text: "old 2", Time: t0.Add(-time.Hour)},
	}); err != nil {
		t.Fatal(err)
	}
	for i := range 12 {
		add(t, s, roomA, api, fmt.Sprintf("new %02d", i))
	}
	d := hashDir(s, roomA)
	if _, err := os.Stat(filepath.Join(d, rotatedFile)); err != nil {
		t.Fatalf("no rotation: %v", err)
	}
	var all []Message
	before := ""
	for {
		page, more, err := s.History(roomA, before, 3)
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
		before = page[0].ID
	}
	got := texts(all)
	if got[0] != "old 1" || got[1] != "old 2" || !all[0].Imported || got[len(got)-1] != "new 11" {
		t.Fatalf("history = %q", got)
	}
	// The surviving new rows are contiguous and in order.
	for i := 3; i < len(got); i++ {
		if got[i-1] >= got[i] {
			t.Fatalf("out of order: %q", got)
		}
	}
	full, more, err := s.History(roomA, "", 0)
	if err != nil || more || len(full) != len(all) {
		t.Fatalf("full = %d, %v, %v; paged = %d", len(full), more, err, len(all))
	}
	if page, more, err := s.History(roomA, strings.Repeat("0", 32), 10); err != nil || more || page != nil {
		t.Fatalf("unknown before = %v, %v, %v", page, more, err)
	}
	if _, _, err := s.History(roomA, "nope", 10); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad before = %v", err)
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
	ms, _, _ := s.History(roomA, "", 0)
	got := texts(ms)
	if got[0] == "m00" || got[len(got)-1] != "m39" || len(got) >= 40 {
		t.Fatalf("history = %q", got)
	}
	// A fresh store reads the same.
	s2, _ := Open(s.dir)
	ms2, _, _ := s2.History(roomA, "", 0)
	if strings.Join(texts(ms2), ",") != strings.Join(got, ",") {
		t.Fatalf("reopened = %q", texts(ms2))
	}
}

// TestRoomsAreSeparate: two rooms never see each other's messages, keys or
// marks.
func TestRoomsAreSeparate(t *testing.T) {
	s := open(t)
	a, err := s.Add(Message{Room: roomA, From: op, Text: "to api", Key: "k1", Tier: "operator"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Add(Message{Room: roomB, From: op, Text: "to web", Key: "k1", Tier: "operator"})
	if err != nil {
		t.Fatalf("same key in another room: %v", err)
	}
	ha, _, _ := s.History(roomA, "", 0)
	hb, _, _ := s.History(roomB, "", 0)
	if len(ha) != 1 || ha[0].ID != a.ID || len(hb) != 1 || hb[0].ID != b.ID {
		t.Fatalf("a = %v, b = %v", ha, hb)
	}
	if m, ok, _ := s.ByKey(roomB, "k1"); !ok || m.ID != b.ID {
		t.Fatalf("ByKey b = %v, %v", m, ok)
	}
	if err := s.MarkRead(roomA, api, b.ID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("mark with another room's id = %v", err)
	}
	if err := s.SetDelivery(roomA, b.ID, DeliveryOK); !errors.Is(err, ErrInvalid) {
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
	if _, _, err := s2.History(roomA, "", 0); err == nil {
		t.Fatal("history of a directory owned by another room")
	}
	if _, err := s2.Add(Message{Room: roomA, From: op, Text: "x"}); err == nil {
		t.Fatal("add to a directory owned by another room")
	}
	// The first store's cache does not hide the change.
	if _, _, err := s.History(roomA, "", 0); err == nil {
		t.Fatal("cached history of a directory owned by another room")
	}
	// Logs without a room file name no room.
	if err := os.Remove(filepath.Join(d, roomFile)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s2.History(roomA, "", 0); err == nil {
		t.Fatal("history of logs with no room file")
	}
	if _, err := s2.Add(Message{Room: roomA, From: op, Text: "x"}); err == nil {
		t.Fatal("add to logs with no room file")
	}
}

// TestReadsCreateNothing: reads of a room with no directory answer empty.
func TestReadsCreateNothing(t *testing.T) {
	s := open(t)
	if ms, more, err := s.History(roomA, "", 0); err != nil || more || len(ms) != 0 {
		t.Fatalf("history = %v, %v, %v", ms, more, err)
	}
	if sum, err := s.Summary(roomA, op); err != nil || sum.Unread != 0 || sum.LastOther != nil {
		t.Fatalf("summary = %+v, %v", sum, err)
	}
	if _, ok, err := s.ByKey(roomA, "k"); ok || err != nil {
		t.Fatalf("ByKey = %v, %v", ok, err)
	}
	if ok, err := s.Imported(roomA); ok || err != nil {
		t.Fatalf("imported = %v, %v", ok, err)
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
	if err := s.Import(roomA, []Message{{From: api, Text: "old", Time: t0}}); err != nil {
		t.Fatal(err)
	}
	old, _, _ := s.History(roomA, "", 0)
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
	// The same rule by id: only a3 is from the agent, after the mark, and
	// not imported; an id the room does not hold is left out.
	all, _, _ := s.History(roomA, "", 0)
	ids := []string{strings.Repeat("f", 32)}
	for _, m := range all {
		ids = append(ids, m.ID)
	}
	if u, err := s.Unread(roomA, op, ids); err != nil || len(u) != 1 || !u[all[len(all)-1].ID] {
		t.Fatalf("unread ids = %v, %v", u, err)
	}
	if _, err := s.Unread(roomA, "", ids); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no reader: %v", err)
	}
	// Rotate a1..a3 and the mark away, then add 120 more.
	for i := range 120 {
		add(t, s, roomA, api, fmt.Sprintf("flood %03d", i))
	}
	if ms, _, _ := s.History(roomA, "", 0); ms[1].ID == a1.ID {
		t.Fatal("did not rotate")
	}
	ms, _, _ := s.History(roomA, "", 0)
	others := 0
	for _, m := range ms {
		if m.From != op && !m.Imported {
			others++
		}
	}
	sum, _ = s.Summary(roomA, op)
	if sum.Unread != others || others == 0 || sum.LastOwn != nil || len(sum.OtherSinceOwn) != others {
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
	unknown, _ := NewID()
	if err := s.MarkRead(roomA, op, unknown); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown id = %v", err)
	}
	if err := s.MarkRead(roomA, op, m2.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkRead(roomA, op, m1.ID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("backwards = %v", err)
	}
	events, cancel := s.Subscribe()
	defer cancel()
	if err := s.MarkRead(roomA, op, m2.ID); err != nil {
		t.Fatalf("same mark = %v", err)
	}
	select {
	case e := <-events:
		t.Fatalf("event for a mark that did not move: %+v", e)
	default:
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
		ms, _, err := st.History(roomA, "", 0)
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
			_, err := s.Add(Message{Room: roomA, From: op, Text: fmt.Sprintf("m%d", i), Key: fmt.Sprintf("k%d", i)})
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
		ms, _, err := st.History(roomA, "", 0)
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

// TestKeys: a post with a key is pending, found by key after a reopen, and
// its key cannot be used again.
func TestKeys(t *testing.T) {
	s := open(t)
	m, err := s.Add(Message{Room: roomA, From: op, Text: "hello", Key: "abc-1", Tier: "contact", Delivery: DeliveryOK})
	if err != nil {
		t.Fatal(err)
	}
	if m.Delivery != DeliveryPending {
		t.Fatalf("delivery = %q", m.Delivery)
	}
	if _, err := s.Add(Message{Room: roomA, From: op, Text: "hello", Key: "abc-1"}); !errors.Is(err, ErrKeyReused) {
		t.Fatalf("same key = %v", err)
	}
	s2, _ := Open(s.dir)
	got, ok, err := s2.ByKey(roomA, "abc-1")
	if err != nil || !ok || got.ID != m.ID || got.Text != "hello" || got.Tier != "contact" || got.Delivery != DeliveryPending {
		t.Fatalf("ByKey = %+v, %v, %v", got, ok, err)
	}
	if _, err := s2.Add(Message{Room: roomA, From: op, Text: "other", Key: "abc-1"}); !errors.Is(err, ErrKeyReused) {
		t.Fatalf("same key after reopen = %v", err)
	}
	if _, err := s2.Add(Message{Room: roomA, From: op, Text: "dup id", ID: m.ID}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("same id = %v", err)
	}
	for _, k := range []string{"", strings.Repeat("a", 65), "a b", "ä", "a_b"} {
		if _, err := s.Add(Message{Room: roomA, From: op, Text: "x", Key: k}); k != "" && !errors.Is(err, ErrInvalid) {
			t.Fatalf("key %q = %v", k, err)
		}
	}
	if !ValidKey(strings.Repeat("a", 64)) || !ValidKey("Ab-9") {
		t.Fatal("good key refused")
	}
}

// TestDelivery: the result of a post is recorded and read back; a message
// with no key has none.
func TestDelivery(t *testing.T) {
	s := open(t)
	post, _ := s.Add(Message{Room: roomA, From: op, Text: "post", Key: "k"})
	reply := add(t, s, roomA, api, "reply")
	if err := s.SetDelivery(roomA, reply.ID, DeliveryOK); !errors.Is(err, ErrInvalid) {
		t.Fatalf("delivery of a reply = %v", err)
	}
	if err := s.SetDelivery(roomA, post.ID, DeliveryPending); !errors.Is(err, ErrInvalid) {
		t.Fatalf("pending = %v", err)
	}
	if err := s.SetDelivery(roomA, post.ID, DeliveryFailed); err != nil {
		t.Fatal(err)
	}
	ms, _, _ := must(Open(s.dir)).History(roomA, "", 0)
	if ms[0].Delivery != DeliveryFailed || ms[1].Delivery != "" {
		t.Fatalf("deliveries = %q, %q", ms[0].Delivery, ms[1].Delivery)
	}
}

// TestImport: a second import is refused, an empty import marks done, and
// rows are imported, time ordered and stripped of keys.
func TestImport(t *testing.T) {
	s := open(t)
	if err := s.Import(roomA, nil); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Imported(roomA); !ok || err != nil {
		t.Fatalf("imported = %v, %v", ok, err)
	}
	if err := s.Import(roomA, nil); !errors.Is(err, ErrImported) {
		t.Fatalf("second import = %v", err)
	}
	if err := s.Import(roomB, []Message{
		{From: api, Text: "later", Time: t0.Add(time.Minute), Key: "k"},
		{From: op, Text: "earlier", Time: t0, Delivery: DeliveryOK},
	}); err != nil {
		t.Fatal(err)
	}
	if err := must(Open(s.dir)).Import(roomB, []Message{{From: op, Text: "x", Time: t0}}); !errors.Is(err, ErrImported) {
		t.Fatalf("second import from another store = %v", err)
	}
	ms, _, _ := s.History(roomB, "", 0)
	if strings.Join(texts(ms), ",") != "earlier,later" || !ms[0].Imported || ms[1].Key != "" || ms[0].Delivery != "" {
		t.Fatalf("imported = %+v", ms)
	}
	if _, ok, _ := s.ByKey(roomB, "k"); ok {
		t.Fatal("an imported row holds a key")
	}
	// Bad rows refuse the whole import and write nothing.
	for _, bad := range [][]Message{
		{{From: op, Text: "no time"}},
		{{From: op, Text: "", Time: t0}},
		{{From: op, Text: "x", Time: t0, Room: roomB}},
		{{From: op, Text: "x", Time: t0, ID: "x"}},
	} {
		if err := s.Import("dm:c:op@x", bad); !errors.Is(err, ErrInvalid) {
			t.Fatalf("import %+v = %v", bad, err)
		}
	}
	if ok, _ := s.Imported("dm:c:op@x"); ok {
		t.Fatal("a refused import marked the room")
	}
}

// TestSubscribers: events carry ids only, and a subscriber that falls
// behind is closed while others are not.
func TestSubscribers(t *testing.T) {
	s := open(t)
	slow, cancelSlow := s.Subscribe()
	defer cancelSlow()
	fast, cancelFast := s.Subscribe()
	defer cancelFast()
	m, _ := s.Add(Message{Room: roomA, From: op, Text: "secret text", Key: "k"})
	e := <-fast
	if e != (Event{Kind: "message", Room: roomA, ID: m.ID, From: op}) {
		t.Fatalf("event = %+v", e)
	}
	if err := s.SetDelivery(roomA, m.ID, DeliveryOK); err != nil {
		t.Fatal(err)
	}
	if e := <-fast; e != (Event{Kind: "delivery", Room: roomA, ID: m.ID}) {
		t.Fatalf("event = %+v", e)
	}
	if err := s.MarkRead(roomA, api, m.ID); err != nil {
		t.Fatal(err)
	}
	if e := <-fast; e != (Event{Kind: "read", Room: roomA, ID: m.ID, From: api}) {
		t.Fatalf("event = %+v", e)
	}
	// An import tells an open page to read the room again; a refused one
	// says nothing.
	if err := s.Import(roomB, []Message{{From: op, Text: "old", Time: t0}}); err != nil {
		t.Fatal(err)
	}
	if e := <-fast; e != (Event{Kind: "import", Room: roomB}) {
		t.Fatalf("event = %+v", e)
	}
	if err := s.Import(roomB, nil); !errors.Is(err, ErrImported) {
		t.Fatal(err)
	}
	for i := range subBuffer {
		add(t, s, roomA, api, fmt.Sprintf("m%d", i))
		<-fast
	}
	n := 0
	for range slow {
		n++
	}
	if n != subBuffer {
		t.Fatalf("slow got %d events before close", n)
	}
	add(t, s, roomA, api, "still")
	if e, ok := <-fast; !ok || e.Kind != "message" {
		t.Fatalf("fast = %+v, %v", e, ok)
	}
	cancelSlow() // after the store closed it: no double close
	cancelFast()
	if _, ok := <-fast; ok {
		t.Fatal("cancel did not close")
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
	if _, _, err := s.History(roomA, "", 0); !errors.Is(err, hostledger.ErrUnsafe) {
		t.Fatalf("store made group-writable after open = %v", err)
	}
	_ = os.Chmod(dir, 0o700)

	d := hashDir(s, roomA)
	if err := os.Chmod(d, 0o770); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.History(roomA, "", 0); !errors.Is(err, hostledger.ErrUnsafe) {
		t.Fatalf("group-writable room dir = %v", err)
	}
	if _, err := s.Add(Message{Room: roomA, From: op, Text: "x"}); !errors.Is(err, hostledger.ErrUnsafe) {
		t.Fatalf("add to group-writable room dir = %v", err)
	}
	_ = os.Chmod(d, 0o700)

	log := filepath.Join(d, logFile)
	if err := os.Chmod(log, 0o660); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.History(roomA, "", 0); !errors.Is(err, hostledger.ErrUnsafe) {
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
	if _, _, err := s.History(roomA, "", 0); !errors.Is(err, hostledger.ErrUnsafe) {
		t.Fatalf("symlinked log = %v", err)
	}
	if _, err := s.Add(Message{Room: roomA, From: op, Text: "x"}); err == nil {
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
		if _, err := s.Add(Message{Room: roomA, From: op, Text: bad}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("text %q = %v", bad[:min(len(bad), 10)], err)
		}
	}
	for _, good := range []string{strings.Repeat("é", MaxText), "line\n\tindented", "family \U0001F468\u200D\U0001F469", "non\u200Cjoiner", "emoji \u2764\uFE0F", "\u2764\uFE0F @a", " e\u0301"} {
		m, err := s.Add(Message{Room: roomA, From: op, Text: good})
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
	if _, err := s.Add(Message{Room: roomA, From: "", Text: "x"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no sender = %v", err)
	}
	if _, err := s.Add(Message{Room: roomA, From: op, Text: "x", Imported: true}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("imported add = %v", err)
	}
	if _, err := s.Add(Message{Room: roomA, From: op, Text: "x", Tier: "Op erator"}); !errors.Is(err, ErrInvalid) {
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
		if _, err := s.Add(Message{Room: bad, From: op, Text: "x"}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("add to %q = %v", bad, err)
		}
		if _, _, err := s.History(bad, "", 0); !errors.Is(err, ErrInvalid) {
			t.Fatalf("history of %q = %v", bad, err)
		}
	}
	if ents, _ := os.ReadDir(s.dir); len(ents) != 0 {
		t.Fatalf("created %v", ents)
	}
	long := strings.Repeat("r", 400)
	if _, err := s.Add(Message{Room: long, From: op, Text: "x"}); err != nil {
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
	if ms, _, _ := s1.History(roomA, "", 0); len(ms) != 1 {
		t.Fatalf("s1 = %d", len(ms))
	}
	add(t, s2, roomA, api, "from s2")
	ms, _, err := s1.History(roomA, "", 0)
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
	if _, err := s2.Add(Message{Room: roomA, From: op, Text: "k", Key: "shared"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s1.Add(Message{Room: roomA, From: op, Text: "k", Key: "shared"}); !errors.Is(err, ErrKeyReused) {
		t.Fatalf("key across stores = %v", err)
	}
}

// TestBadLinesSkipped: a line naming another room, a malformed message or
// an imported row in the log is not shown.
func TestBadLinesSkipped(t *testing.T) {
	s := open(t)
	add(t, s, roomA, op, "good")
	p := filepath.Join(hashDir(s, roomA), logFile)
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := NewID()
	ts := t0.Format(time.RFC3339)
	for _, l := range []string{
		`{"k":"msg","room":"dm:web:op@x","id":"` + id + `","from":"user:op@x","text":"other room","time":"` + ts + `"}`,
		`{"k":"msg","room":"dm:api:op@x","id":"` + id + `","from":"user:op@x","text":"bell\u0007","time":"` + ts + `"}`,
		`{"k":"msg","room":"dm:api:op@x","id":"` + id + `","from":"user:op@x","text":"fake import","time":"` + ts + `","imported":true}`,
		`{"k":"msg","room":"dm:api:op@x","id":"` + id + `","from":"user:op@x","text":"no time"}`,
	} {
		if _, err := f.WriteString(l + "\n"); err != nil {
			t.Fatal(err)
		}
	}
	f.Close()
	ms, _, err := s.History(roomA, "", 0)
	if err != nil || strings.Join(texts(ms), ",") != "good" {
		t.Fatalf("history = %q, %v", texts(ms), err)
	}
}

// TestRefusedWritesCreateNothing: a read mark or a delivery result for a
// room with no directory is refused and leaves nothing on disk.
func TestRefusedWritesCreateNothing(t *testing.T) {
	s := open(t)
	id, _ := NewID()
	if err := s.MarkRead(roomA, op, id); !errors.Is(err, ErrInvalid) {
		t.Fatalf("mark = %v", err)
	}
	if err := s.SetDelivery(roomA, id, DeliveryOK); !errors.Is(err, ErrInvalid) {
		t.Fatalf("delivery = %v", err)
	}
	if ents, _ := os.ReadDir(s.dir); len(ents) != 0 {
		t.Fatalf("created %v", ents)
	}
}

// TestUnsafeOtherFiles: a symlinked room file, imported file or rotation,
// and a symlinked room directory, are refused.
func TestUnsafeOtherFiles(t *testing.T) {
	smallCap(t, 300)
	for _, name := range []string{roomFile, importedFile, rotatedFile} {
		t.Run(name, func(t *testing.T) {
			s := open(t)
			if err := s.Import(roomA, nil); err != nil {
				t.Fatal(err)
			}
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
			if _, _, err := must(Open(s.dir)).History(roomA, "", 0); !errors.Is(err, hostledger.ErrUnsafe) {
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
	if _, err := s.Add(Message{Room: roomA, From: op, Text: "x"}); !errors.Is(err, hostledger.ErrUnsafe) {
		t.Fatalf("add through a symlinked room dir = %v", err)
	}
	if _, _, err := s.History(roomA, "", 0); !errors.Is(err, hostledger.ErrUnsafe) {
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
				if _, err := s.Add(Message{Room: roomA, From: op, Text: fmt.Sprintf("m%03d", i)}); err != nil {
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
		lines += strings.Count(string(b), "\n")
	}
	for _, s := range []*Store{s1, s2} {
		ms, _, err := s.History(roomA, "", 0)
		if err != nil || len(ms) != lines {
			t.Fatalf("history = %d, files hold %d, %v", len(ms), lines, err)
		}
	}
}

// TestFailPending: a post left pending before the cutoff is marked failed
// in every room; one written after it, one already delivered and a reply
// are left as they are, and a second sweep marks nothing.
func TestFailPending(t *testing.T) {
	s := open(t)
	s.now = func() time.Time { return t0 }
	oldA, _ := s.Add(Message{Room: roomA, From: op, Text: "old a", Key: "a1"})
	oldB, _ := s.Add(Message{Room: roomB, From: op, Text: "old b", Key: "b1"})
	okA, _ := s.Add(Message{Room: roomA, From: op, Text: "delivered", Key: "a2"})
	if err := s.SetDelivery(roomA, okA.ID, DeliveryOK); err != nil {
		t.Fatal(err)
	}
	add(t, s, roomA, api, "reply")
	s.now = func() time.Time { return t0.Add(time.Hour) }
	newA, _ := s.Add(Message{Room: roomA, From: op, Text: "new", Key: "a3"})
	// A directory with no room file yet is skipped.
	if err := os.Mkdir(filepath.Join(s.dir, strings.Repeat("0", 32)), 0o700); err != nil {
		t.Fatal(err)
	}
	n, failed, err := must(Open(s.dir)).FailPending(t0.Add(time.Minute), nil)
	if err != nil || n != 2 || failed != nil {
		t.Fatalf("FailPending = %d, %v, %v", n, failed, err)
	}
	r := must(Open(s.dir))
	want := map[string]string{oldA.ID: DeliveryFailed, oldB.ID: DeliveryFailed, okA.ID: DeliveryOK, newA.ID: DeliveryPending}
	for _, room := range []string{roomA, roomB} {
		ms, _, _ := r.History(room, "", 0)
		for _, m := range ms {
			if w, ok := want[m.ID]; ok && m.Delivery != w {
				t.Errorf("%q: delivery %q, want %q", m.Text, m.Delivery, w)
			}
		}
	}
	if n, _, err := r.FailPending(t0.Add(time.Minute), nil); err != nil || n != 0 {
		t.Fatalf("second sweep = %d, %v", n, err)
	}
	// A room file that names another room is an error, and the rest are
	// still swept.
	if err := os.WriteFile(filepath.Join(s.dir, strings.Repeat("0", 32), "room"), []byte(roomA+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bad := strings.Repeat("0", 32)
	_, failed, err = r.FailPending(t0.Add(2*time.Hour), nil)
	if err == nil || !slices.Equal(failed, []string{bad}) {
		t.Fatalf("a misplaced room file was not reported: %v, %v", failed, err)
	}
	if ms, _, _ := r.History(roomA, "", 0); ms[len(ms)-1].Delivery != DeliveryFailed {
		t.Fatalf("the sweep stopped at the bad room: %+v", ms[len(ms)-1])
	}
	// A retry sweeps only the rooms that failed: a post pending elsewhere
	// is not touched, and a fixed room finishes.
	r.now = func() time.Time { return t0.Add(time.Hour) }
	other, _ := r.Add(Message{Room: roomB, From: op, Text: "after", Key: "b2"})
	if err := os.RemoveAll(filepath.Join(s.dir, bad)); err != nil {
		t.Fatal(err)
	}
	if n, failed, err := r.FailPending(t0.Add(2*time.Hour), failed); err != nil || n != 0 || failed != nil {
		t.Fatalf("retry = %d, %v, %v", n, failed, err)
	}
	if m, _, _ := r.ByKey(roomB, "b2"); m.ID != other.ID || m.Delivery != DeliveryPending {
		t.Fatalf("the retry swept a room that had not failed: %+v", m)
	}
}
