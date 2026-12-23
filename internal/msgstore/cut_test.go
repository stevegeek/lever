package msgstore

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestDeleteBefore: the rows dated before cut leave both files with their
// delivery lines; the top is kept, so the next post is numbered after every
// row ever posted; read marks stay; a fresh store reads the same.
func TestDeleteBefore(t *testing.T) {
	s := open(t)
	post(t, s, posted(1, "row"))
	fi, err := os.Stat(filepath.Join(hashDir(s, pRoom), logFile))
	if err != nil {
		t.Fatal(err)
	}
	smallCap(t, 4*fi.Size()+64) // the rows lie in both files
	if err := s.SetState(pRoom, msgID(1), pA, StateDelivered); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkRead(pRoom, pB, msgID(1)); err != nil {
		t.Fatal(err)
	}
	for i := 2; i <= 6; i++ {
		post(t, s, posted(i, "row"))
	}
	if _, err := os.Lstat(filepath.Join(hashDir(s, pRoom), rotatedFile)); err != nil {
		t.Fatal("the test needs a rotated file: ", err)
	}
	if ms, _, _ := s.Page(pRoom, 0, 0, 0); len(ms) != 6 {
		t.Fatalf("the test needs every row: %d", len(ms))
	}
	// Every row: the top survives with no msg line left to carry it.
	n, err := s.DeleteBefore(pRoom, t0.Add(10*time.Second))
	if err != nil || n != 6 {
		t.Fatalf("deleted %d, %v", n, err)
	}
	if sum, _ := s.Summary(pRoom, pB); sum.Read != msgID(1) {
		t.Fatalf("the read mark went: %+v", sum)
	}
	s2, _ := Open(s.dir)
	for _, st := range []*Store{s, s2} {
		ms, _, err := st.Page(pRoom, 0, 0, 0)
		if err != nil || len(ms) != 0 {
			t.Fatalf("left %d rows, %v", len(ms), err)
		}
		if top, _ := st.Top(pRoom); top != 6 {
			t.Fatalf("top = %d", top)
		}
	}
	if m := post(t, s, posted(7, "after")); m.Seq != 7 {
		t.Fatalf("the next post is numbered %d", m.Seq)
	}
	// Into the rows: the older ones go, the newer stay.
	for i := 8; i <= 10; i++ {
		post(t, s, posted(i, "row"))
	}
	if n, err := s.DeleteBefore(pRoom, t0.Add(9*time.Second)); err != nil || n != 2 {
		t.Fatalf("deleted %d, %v", n, err)
	}
	ms, _, _ := s.Page(pRoom, 0, 0, 0)
	if len(ms) != 2 || ms[0].Seq != 9 || ms[1].Seq != 10 {
		t.Fatalf("left %+v", ms)
	}
	if _, ok, _ := s.Message(pRoom, msgID(8)); ok {
		t.Fatal("a removed row is still found by id")
	}
	if m, ok, _ := s.Message(pRoom, msgID(9)); !ok || m.Seq != 9 {
		t.Fatal("a kept row is not found by id")
	}
	if n, err := s.DeleteBefore(pRoom, t0.Add(9*time.Second)); err != nil || n != 0 {
		t.Fatalf("again: deleted %d, %v", n, err)
	}
	if n, err := s.DeleteBefore(inst+".r00000000000000000000000000000000", t0); err != nil || n != 0 {
		t.Fatalf("a room with no directory: %d, %v", n, err)
	}
}

// TestPartyBytes: every line counts to the party it names, marks too.
func TestPartyBytes(t *testing.T) {
	s := open(t)
	post(t, s, posted(1, "hello"))
	before, err := s.PartyBytes(pRoom)
	if err != nil || before[pOp] == 0 || before[pA] != 0 {
		t.Fatalf("after a post %v, %v", before, err)
	}
	if err := s.SetState(pRoom, msgID(1), pA, StateQueued); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkRead(pRoom, pB, msgID(1)); err != nil {
		t.Fatal(err)
	}
	after, _ := s.PartyBytes(pRoom)
	if after[pOp] != before[pOp] || after[pA] == 0 || after[pB] == 0 {
		t.Fatalf("after marks %v", after)
	}
	var sum int64
	for _, n := range after {
		sum += n
	}
	_, used, _ := s.Usage()
	if sum > used {
		t.Fatalf("counted %d of %d bytes", sum, used)
	}
}

// TestSummaryWhere: a message keep refuses counts for nothing.
func TestSummaryWhere(t *testing.T) {
	s := open(t)
	for i := 1; i <= 4; i++ {
		post(t, s, posted(i, "row"))
	}
	sum, err := s.SummaryWhere(pRoom, pB, func(m Message) bool { return m.Seq > 2 })
	if err != nil || sum.Unread != 2 || len(sum.OtherSinceOwn) != 2 || sum.LastOther.ID != msgID(4) {
		t.Fatalf("summary %+v, %v", sum, err)
	}
	if all, _ := s.Summary(pRoom, pB); all.Unread != 4 {
		t.Fatalf("summary of all %+v", all)
	}
}

// TestUsageCountsRoomsOnly: a directory that is not a room's counts its
// bytes, not as a room.
func TestUsageCountsRoomsOnly(t *testing.T) {
	s := open(t)
	post(t, s, posted(1, "row"))
	if err := os.Mkdir(filepath.Join(s.dir, "records"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.dir, "records", "x.json"), make([]byte, 1000), 0o600); err != nil {
		t.Fatal(err)
	}
	rooms, bytes, err := s.Usage()
	if err != nil || rooms != 1 || bytes < 1000 {
		t.Fatalf("usage %d rooms, %d bytes, %v", rooms, bytes, err)
	}
}
