package msgstore

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A conversion reaches both files of a room, leaves every other line as it
// is, keeps a later read mark and copies the files first; a stop between
// the two files is finished by the next run.
func TestConvertImported(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "store"))
	if err != nil {
		t.Fatal(err)
	}
	const inst = "11111111-2222-4333-8444-555555555555"
	room, a, b := inst+".r00000000000000000000000000000001", "user:op", "agent:w"
	id := func(c string) string { return inst + ".0000000000000000000000000000000" + c }
	at := time.Now().UTC().Add(-time.Hour)
	post := func(m Message) {
		t.Helper()
		m.Room, m.Time, m.Sig = room, at, "c2ln"
		if _, err := s.Post(m); err != nil {
			t.Fatal(err)
		}
	}
	post(Message{ID: id("1"), From: a, Text: "one", Imported: true})
	d := s.roomDir(room)
	// The first row is in the rotated file, the rest in the log.
	if err := os.Rename(filepath.Join(d, logFile), filepath.Join(d, rotatedFile)); err != nil {
		t.Fatal(err)
	}
	post(Message{ID: id("2"), From: b, Text: "two", Imported: true})
	post(Message{ID: id("3"), From: b, Text: "three", Kind: KindMsg, States: map[string]string{b: StatePending}})
	if err := s.SetState(room, id("3"), b, StateDelivered); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkRead(room, a, id("3")); err != nil {
		t.Fatal(err)
	}
	conv := func(m Message) (Message, bool, error) {
		m.Imported, m.Kind, m.Sig = false, KindMsg, "bmV3"
		return m, true, nil
	}
	old, err := os.ReadFile(filepath.Join(d, rotatedFile))
	if err != nil {
		t.Fatal(err)
	}
	backup := t.TempDir()
	if n, err := s.ConvertImported(room, backup, []string{a, b}, conv); err != nil || n != 2 {
		t.Fatalf("converted %d %v", n, err)
	}
	check := func() {
		t.Helper()
		msgs, _, err := s.Page(room, 0, 0, 0)
		if err != nil || len(msgs) != 3 {
			t.Fatalf("page %+v %v", msgs, err)
		}
		for i, m := range msgs {
			if m.Imported || m.Kind != KindMsg || m.Seq != uint64(i+1) || (i < 2) != (m.Sig == "bmV3") {
				t.Fatalf("row %d: %+v", i, m)
			}
		}
		if msgs[2].States[b] != StateDelivered {
			t.Fatalf("state %+v", msgs[2].States)
		}
		if sum, err := s.Summary(room, a); err != nil || sum.Read != id("3") || sum.Unread != 0 {
			t.Fatalf("a's mark %+v %v", sum, err)
		}
		if sum, err := s.Summary(room, b); err != nil || sum.Read != id("2") {
			t.Fatalf("b's mark %+v %v", sum, err)
		}
	}
	check()
	if saved, err := os.ReadFile(filepath.Join(backup, filepath.Base(d), rotatedFile)); err != nil || string(saved) != string(old) {
		t.Fatalf("backup %q %v", saved, err)
	}
	// As a stop between the two files leaves it.
	if err := replaceFile(filepath.Join(d, rotatedFile), old); err != nil {
		t.Fatal(err)
	}
	if n, err := s.ConvertImported(room, t.TempDir(), []string{a, b}, conv); err != nil || n != 1 {
		t.Fatalf("again %d %v", n, err)
	}
	check()
	post(Message{ID: id("4"), From: b, Text: "four", Kind: KindMsg})
	if msgs, _, err := s.Page(room, 3, 0, 0); err != nil || len(msgs) != 2 {
		t.Fatalf("before 3: %+v %v", msgs, err)
	}
	if msgs, _, err := s.Page(room, 0, 3, 0); err != nil || len(msgs) != 1 || msgs[0].Seq != 4 {
		t.Fatalf("after 3: %+v %v", msgs, err)
	}
}
