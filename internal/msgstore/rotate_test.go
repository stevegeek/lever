package msgstore

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Three more instances.
const (
	inst2 = "11111111-3b7e-4c19-9a55-0d2f6b7e41aa"
	inst3 = "22222222-3b7e-4c19-9a55-0d2f6b7e41aa"
	inst4 = "33333333-3b7e-4c19-9a55-0d2f6b7e41aa"
)

func agentOf(instance, name string) string { return "agent:" + instance + "/" + name }

// row posts a message numbered n of from.
func row(t *testing.T, s *Store, n int, from, text string) Message {
	t.Helper()
	m := posted(n, text)
	m.From = from
	return post(t, s, m)
}

func roomBytes(t *testing.T, s *Store) (n int64) {
	t.Helper()
	for _, f := range []string{logFile, rotatedFile} {
		fi, err := os.Stat(filepath.Join(hashDir(s, pRoom), f))
		if err != nil {
			t.Fatal(err)
		}
		n += fi.Size()
	}
	return n
}

// countOf is how many rows of the room each instance holds.
func countOf(t *testing.T, s *Store) map[string]int {
	t.Helper()
	ms, _, err := historyOf(s, pRoom)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for _, m := range ms {
		out[poster(m.From)]++
	}
	return out
}

// TestRotateKeepsOthersRows: however much one instance posts, through as
// many agents as it likes, it pushes out only its own rows. The others'
// rows, their states and the read marks stand, and the room stays bounded.
func TestRotateKeepsOthersRows(t *testing.T) {
	smallCap(t, 20_000)
	s := open(t)
	reader := agentOf(inst3, "reader")
	n := 0
	for range 10 {
		n++
		row(t, s, n, pOp, "from the owner")
	}
	n++
	row(t, s, n, agentOf(inst2, "f0"), "the first of the flood")
	if err := s.SetState(pRoom, msgID(3), pA, StateDelivered); err != nil {
		t.Fatal(err)
	}
	// The reader has read everything so far, a row of the flood last.
	if err := s.MarkRead(pRoom, reader, msgID(n)); err != nil {
		t.Fatal(err)
	}
	n++
	row(t, s, n, pOp, "unread")
	for range 400 {
		n++
		row(t, s, n, agentOf(inst2, fmt.Sprintf("f%d", n%7)), "flood")
	}
	fresh, err := Open(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range []*Store{s, fresh} {
		if c := countOf(t, st); c[inst] != 11 || c[inst2] == 0 || c[inst2] >= 400 {
			t.Fatalf("rows left: %v", c)
		}
		if _, ok, _ := st.Message(pRoom, msgID(11)); ok {
			t.Fatal("the marked row is left; the test needs it gone")
		}
		if m, ok, _ := st.Message(pRoom, msgID(3)); !ok || m.States[pA] != StateDelivered || m.States[pB] != StateQueued {
			t.Fatalf("the owner's row: %v %+v", ok, m)
		}
		sum, err := st.SummaryWhere(pRoom, reader, func(m Message) bool { return m.From == pOp })
		if err != nil || sum.Unread != 1 {
			t.Fatalf("unread of the owner's rows after the marked row went: %+v, %v", sum, err)
		}
		if sum.Read == msgID(11) || sum.Read == "" {
			t.Fatalf("the summary names %q as read, want a row that is left", sum.Read)
		}
		markNow := func() mark {
			rs, err := st.view(pRoom)
			if err != nil {
				t.Fatal(err)
			}
			return rs.marks[reader]
		}
		before := markNow()
		if err := st.MarkRead(pRoom, reader, sum.Read); err != nil {
			t.Fatal(err)
		}
		if after := markNow(); after != before {
			t.Fatalf("the mark moved back past the row that went: %+v, was %+v", after, before)
		}
		if top, _ := st.Top(pRoom); top != uint64(n) {
			t.Fatalf("top = %d, want %d", top, n)
		}
	}
	if b := roomBytes(t, s); b > 2*rotateCap+2000 {
		t.Fatalf("the room takes %d bytes", b)
	}
}

// TestRotateSeveralPosters: instances that flood together each hold an
// equal share, and one that holds less than that keeps every row.
func TestRotateSeveralPosters(t *testing.T) {
	smallCap(t, 20_000) // about 40 rows; an equal share of four is 10
	s := open(t)
	n := 0
	for range 8 {
		n++
		row(t, s, n, pOp, "from the owner")
	}
	for range 200 {
		for _, i := range []string{inst2, inst3, inst4} {
			n++
			row(t, s, n, agentOf(i, "flood"), "flood")
		}
	}
	c := countOf(t, s)
	if c[inst] != 8 || c[inst2] < 8 || c[inst3] < 8 || c[inst4] < 8 {
		t.Fatalf("rows left: %v", c)
	}
}

// TestRotateMarksPushNothingOut: read marks and states fill the log and
// push out no row.
func TestRotateMarksPushNothingOut(t *testing.T) {
	smallCap(t, 6_000)
	s := open(t)
	for i := 1; i <= 8; i++ {
		row(t, s, i, pOp, "row")
	}
	// Each reader moves its mark forward, one row at a time.
	for r := range 60 {
		for i := 1; i <= 8; i++ {
			if err := s.MarkRead(pRoom, agentOf(inst2, fmt.Sprintf("r%d", r)), msgID(i)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(hashDir(s, pRoom), rotatedFile)); err != nil {
		t.Fatal("no rotation: ", err)
	}
	if c := countOf(t, s); c[inst] != 8 {
		t.Fatalf("rows left: %v", c)
	}
}

// TestRotateCrash: a stop between the write of the rotated file and the
// removal of the log leaves the same room, and the next post goes on.
func TestRotateCrash(t *testing.T) {
	smallCap(t, 6_000)
	s := open(t)
	d := hashDir(s, pRoom)
	n := 0
	for {
		n++
		row(t, s, n, []string{pOp, agentOf(inst2, "f")}[n%2], "row")
		if n == 6 {
			if err := s.MarkRead(pRoom, pB, msgID(2)); err != nil {
				t.Fatal(err)
			}
			if err := s.MarkRead(pRoom, pB, msgID(6)); err != nil {
				t.Fatal(err)
			}
			if err := s.SetState(pRoom, msgID(6), pB, StateDelivered); err != nil {
				t.Fatal(err)
			}
		}
		// The second full log: the two files hold more than one keeps.
		_, rotated := os.Stat(filepath.Join(d, rotatedFile))
		if fi, err := os.Stat(filepath.Join(d, logFile)); rotated == nil && err == nil && fi.Size() > rotateCap {
			break
		}
	}
	log, err := os.ReadFile(filepath.Join(d, logFile))
	if err != nil {
		t.Fatal(err)
	}
	rs, err := s.view(pRoom)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.rotate(pRoom, d, rs); err != nil {
		t.Fatal(err)
	}
	read := func() ([]Message, Summary) {
		st, err := Open(s.dir)
		if err != nil {
			t.Fatal(err)
		}
		ms, _, err := historyOf(st, pRoom)
		if err != nil {
			t.Fatal(err)
		}
		sum, err := st.Summary(pRoom, pB)
		if err != nil {
			t.Fatal(err)
		}
		return ms, sum
	}
	ms, sum := read()
	if len(ms) == 0 || len(ms) >= n {
		t.Fatalf("%d of %d rows left; the test needs some gone", len(ms), n)
	}
	if err := os.WriteFile(filepath.Join(d, logFile), log, 0o600); err != nil {
		t.Fatal(err)
	}
	ms2, sum2 := read()
	if !reflect.DeepEqual(ms, ms2) || !reflect.DeepEqual(sum, sum2) {
		t.Fatalf("after the crash: %d rows %+v, want %d rows %+v", len(ms2), sum2, len(ms), sum)
	}
	if m := row(t, s, n+1, pOp, "after"); m.Seq != uint64(n+1) {
		t.Fatalf("the next post is numbered %d", m.Seq)
	}
}

func TestFairShare(t *testing.T) {
	for _, c := range []struct {
		held   []int64
		budget int64
		want   int64
	}{
		{[]int64{500}, 100, 100},
		{[]int64{10, 500}, 100, 90},
		{[]int64{10, 20, 500, 500}, 100, 35},
		{[]int64{50, 50}, 100, 50},
		{[]int64{60, 60}, 100, 50},
	} {
		held := map[string]int64{}
		for i, n := range c.held {
			held[fmt.Sprint(i)] = n
		}
		if got := fairShare(held, c.budget); got != c.want {
			t.Errorf("fairShare(%v, %d) = %d, want %d", c.held, c.budget, got, c.want)
		}
	}
	if got := fairShare(map[string]int64{"a": 10, "b": 20}, 100); got < 20 {
		t.Errorf("a share of %d where everything fits", got)
	}
	if got := fairShare(nil, 100); got < 0 {
		t.Errorf("no holder: %d", got)
	}
}

// fillRoom writes room's two files whole: n rows of about 500 bytes in
// each, posted by from.
func fillRoom(t *testing.T, s *Store, room, from string, n int, text string) {
	t.Helper()
	m := posted(1, text)
	m.Room, m.From = room, from
	post(t, s, m) // makes the room
	d := s.roomDir(room)
	seq := 1
	for _, name := range []string{rotatedFile, logFile} {
		var b strings.Builder
		for range n {
			seq++
			m := posted(seq, text)
			m.Room, m.From, m.Seq = room, from, uint64(seq)
			m.Time = t0.Add(time.Duration(seq) * time.Millisecond)
			b.Write(mustJSON(t, msgLine(m)))
			b.WriteByte('\n')
		}
		if err := os.WriteFile(filepath.Join(d, name), []byte(b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
