package msgstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	inst  = "8c1f0a52-3b7e-4c19-9a55-0d2f6b7e41aa"
	pRoom = inst + ".r0123456789abcdef0123456789abcdef"
	pOp   = "user:" + inst + "/op@example.com"
	pA    = "agent:" + inst + "/alpha"
	pB    = "agent:" + inst + "/beta"
	sig   = "c2lnbmF0dXJl" // the store checks the shape only
)

func msgID(n int) string { return fmt.Sprintf("%s.%032x", inst, n) }

func posted(n int, text string) Message {
	return Message{ID: msgID(n), Room: pRoom, From: pOp, To: []string{pA}, Kind: KindMsg, Text: text,
		Time: t0.Add(time.Duration(n) * time.Second), Tier: "operator", Sig: sig,
		States: map[string]string{pA: StatePending, pB: StateQueued}}
}

func post(t *testing.T, s *Store, m Message) Message {
	t.Helper()
	got, err := s.Post(m)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// TestPostNumbersAndStates: posts are numbered 1, 2, 3, carry their first
// states, and read back the same from a fresh store.
func TestPostNumbersAndStates(t *testing.T) {
	s := open(t)
	for i := 1; i <= 3; i++ {
		if m := post(t, s, posted(i, fmt.Sprintf("m%d", i))); m.Seq != uint64(i) {
			t.Fatalf("seq = %d, want %d", m.Seq, i)
		}
	}
	// Add numbers too, after the posts.
	if m := add(t, s, pRoom, pB, "from add"); m.Seq != 4 {
		t.Fatalf("add seq = %d", m.Seq)
	}
	s2, _ := Open(s.dir)
	for _, st := range []*Store{s, s2} {
		ms, more, err := st.Page(pRoom, 0, 0, 0)
		if err != nil || more || len(ms) != 4 {
			t.Fatalf("page = %d, %v, %v", len(ms), more, err)
		}
		m := ms[0]
		if m.Seq != 1 || m.Kind != KindMsg || m.Sig != sig || len(m.To) != 1 || m.To[0] != pA ||
			m.States[pA] != StatePending || m.States[pB] != StateQueued {
			t.Fatalf("read back %+v", m)
		}
	}
}

// TestPostIdempotent: the same id with the same content answers the first
// number and writes nothing; other content is ErrConflict; a key on
// another id is ErrKeyReused with the message that holds it.
func TestPostIdempotent(t *testing.T) {
	s := open(t)
	m := posted(1, "hello")
	m.Key = "k1"
	first := post(t, s, m)
	post(t, s, posted(2, "second"))
	// A retry may carry other first states: they are the store's, not
	// part of the content.
	retry := m
	retry.States = map[string]string{pA: StateFailed}
	again, err := s.Post(retry)
	if err != nil || again.Seq != first.Seq || again.States[pA] != StatePending {
		t.Fatalf("replay = %+v, %v", again, err)
	}
	for name, change := range map[string]func(*Message){
		"text": func(m *Message) { m.Text = "other" },
		"to":   func(m *Message) { m.To = []string{pB} },
		"time": func(m *Message) { m.Time = m.Time.Add(time.Nanosecond) },
		"tier": func(m *Message) { m.Tier = "contact" },
		"sig":  func(m *Message) { m.Sig = "b3RoZXI=" },
		"from": func(m *Message) { m.From = pA },
		"kind": func(m *Message) { m.Kind = KindSystem },
		"key":  func(m *Message) { m.Key = "k2" },
	} {
		c := m
		change(&c)
		if _, err := s.Post(c); !errors.Is(err, ErrConflict) {
			t.Errorf("%s changed: %v, want ErrConflict", name, err)
		}
	}
	other := posted(3, "hello")
	other.Key = "k1"
	held, err := s.Post(other)
	if !errors.Is(err, ErrKeyReused) || held.ID != first.ID || held.Seq != first.Seq {
		t.Fatalf("key reused = %+v, %v", held, err)
	}
	if ms, _, _ := s.Page(pRoom, 0, 0, 0); len(ms) != 2 {
		t.Fatalf("%d messages stored, want 2", len(ms))
	}
}

// TestPostRefuses: every malformed post is ErrInvalid and writes nothing.
func TestPostRefuses(t *testing.T) {
	s := open(t)
	many := make([]string, MaxParties+1)
	manyStates := map[string]string{}
	for i := range many {
		many[i] = fmt.Sprintf("agent:%s/a%d", inst, i)
		manyStates[many[i]] = StatePending
	}
	for name, change := range map[string]func(*Message){
		"no kind":         func(m *Message) { m.Kind = "" },
		"bad kind":        func(m *Message) { m.Kind = "note" },
		"no sig":          func(m *Message) { m.Sig = "" },
		"bad sig":         func(m *Message) { m.Sig = "not base64!" },
		"long sig":        func(m *Message) { m.Sig = strings.Repeat("A", maxSig+1) },
		"to over 64":      func(m *Message) { m.To = many },
		"to twice":        func(m *Message) { m.To = []string{pA, pA} },
		"to comma":        func(m *Message) { m.To = []string{pA + "," + pB} },
		"states over 64":  func(m *Message) { m.States = manyStates },
		"bad state":       func(m *Message) { m.States = map[string]string{pA: "ok"} },
		"seq set":         func(m *Message) { m.Seq = 9 },
		"zero time":       func(m *Message) { m.Time = time.Time{} },
		"imported":        func(m *Message) { m.Imported = true },
		"bad id":          func(m *Message) { m.ID = "x" },
		"empty text":      func(m *Message) { m.Text = " " },
		"control in text": func(m *Message) { m.Text = "a\x1b[201~b" },
		"bad key":         func(m *Message) { m.Key = "a b" },
		"bad tier":        func(m *Message) { m.Tier = "Root" },
		"bad room":        func(m *Message) { m.Room = "" },
	} {
		m := posted(1, "hi")
		change(&m)
		if _, err := s.Post(m); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	if ents, _ := os.ReadDir(s.dir); len(ents) != 0 {
		t.Fatalf("a refused post wrote %d entries", len(ents))
	}
}

// TestSetState: pending and queued move; final states never do; only a
// recipient has a state; the result survives a reload.
func TestSetState(t *testing.T) {
	s := open(t)
	m := post(t, s, posted(1, "hi"))
	if err := s.SetState(pRoom, m.ID, pA, StateDelivered); err != nil {
		t.Fatal(err)
	}
	if err := s.SetState(pRoom, m.ID, pA, StateDelivered); err != nil {
		t.Fatalf("same state again = %v", err)
	}
	if err := s.SetState(pRoom, m.ID, pA, StateFailed); !errors.Is(err, ErrState) {
		t.Fatalf("out of delivered = %v", err)
	}
	if err := s.SetState(pRoom, m.ID, pB, StateExpired); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"non-recipient": s.SetState(pRoom, m.ID, "agent:"+inst+"/gamma", StateDelivered),
		"bad state":     s.SetState(pRoom, m.ID, pA, "ok"),
		"unknown id":    s.SetState(pRoom, msgID(9), pA, StateDelivered),
		"bad id":        s.SetState(pRoom, "nope", pA, StateDelivered),
		"empty room":    s.SetState(inst+".r"+strings.Repeat("f", 32), m.ID, pA, StateDelivered),
	} {
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	s2, _ := Open(s.dir)
	ms, _, _ := s2.Page(pRoom, 0, 0, 0)
	if ms[0].States[pA] != StateDelivered || ms[0].States[pB] != StateExpired {
		t.Fatalf("states = %v", ms[0].States)
	}
}

// TestStateLinesChecked: a delivery line for a non-recipient, or one out
// of a final state, written to the log by hand, is skipped on load.
func TestStateLinesChecked(t *testing.T) {
	s := open(t)
	m := post(t, s, posted(1, "hi"))
	if err := s.SetState(pRoom, m.ID, pA, StateSkipped); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(hashDir(s, pRoom), logFile)
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range []line{
		{K: "delivery", Room: pRoom, ID: m.ID, Party: pA, State: StateDelivered},
		{K: "delivery", Room: pRoom, ID: m.ID, Party: "agent:" + inst + "/gamma", State: StateDelivered},
		{K: "delivery", Room: pRoom, ID: m.ID, Party: pB, State: "ok"},
	} {
		b, _ := json.Marshal(l)
		f.Write(append(b, '\n'))
	}
	f.Close()
	s2, _ := Open(s.dir)
	ms, _, _ := s2.Page(pRoom, 0, 0, 0)
	if len(ms[0].States) != 2 || ms[0].States[pA] != StateSkipped || ms[0].States[pB] != StateQueued {
		t.Fatalf("states = %v", ms[0].States)
	}
}

// TestSeqAcrossRotation: numbers keep growing across rotations, including
// one that leaves only delivery and read lines in both files.
func TestSeqAcrossRotation(t *testing.T) {
	smallCap(t, 1500)
	s := open(t)
	var last Message
	for i := 1; i <= 30; i++ {
		last = post(t, s, posted(i, fmt.Sprintf("message %02d", i)))
	}
	if last.Seq != 30 {
		t.Fatalf("seq = %d", last.Seq)
	}
	// Push every msg line out of both files with read lines: the mark that
	// rotates the last msg line away is the last one the store takes.
	for i := 0; ; i++ {
		other := fmt.Sprintf("user:%s/r%d@example.com", inst, i)
		err := s.MarkRead(pRoom, other, last.ID)
		if errors.Is(err, ErrInvalid) {
			break
		}
		if err != nil || i > 1000 {
			t.Fatalf("mark %d: %v", i, err)
		}
	}
	s2, _ := Open(s.dir)
	if ms, _, _ := s2.Page(pRoom, 0, 0, 0); len(ms) != 0 {
		t.Fatalf("%d messages left; the test needs none", len(ms))
	}
	if m := post(t, s2, posted(31, "after")); m.Seq != 31 {
		t.Fatalf("seq after rotation = %d, want 31", m.Seq)
	}
}

// TestPage: reading back, forward and in a range, with more set right, and
// across a rotation.
func TestPage(t *testing.T) {
	smallCap(t, 5000)
	s := open(t)
	for i := 1; i <= 25; i++ {
		post(t, s, posted(i, fmt.Sprintf("m%02d", i)))
	}
	if _, err := os.Stat(filepath.Join(hashDir(s, pRoom), rotatedFile)); err != nil {
		t.Fatalf("no rotation: %v", err)
	}
	all, _, _ := s.Page(pRoom, 0, 0, 0)
	lo := all[0].Seq
	if lo < 2 || lo > 15 {
		t.Fatalf("the oldest kept is %d; the cases need 2 to 15", lo)
	}
	seqs := func(ms []Message) string {
		var b strings.Builder
		for _, m := range ms {
			fmt.Fprintf(&b, "%d,", m.Seq)
		}
		return b.String()
	}
	for i := 1; i < len(all); i++ {
		if all[i].Seq != all[i-1].Seq+1 {
			t.Fatalf("not contiguous: %s", seqs(all))
		}
	}
	cases := []struct {
		before, after uint64
		limit         int
		first, n      uint64
		more          bool
	}{
		{0, 0, 3, 23, 3, true},        // the newest three
		{23, 0, 3, 20, 3, true},       // back from 23
		{0, 20, 3, 21, 3, true},       // forward from 20
		{0, 23, 5, 24, 2, false},      // forward to the end
		{0, 25, 5, 0, 0, false},       // nothing newer
		{20, 15, 10, 16, 4, false},    // a range, all of it
		{20, 10, 3, 17, 3, true},      // a range, its newest
		{6, 5, 3, 0, 0, false},        // an empty range
		{lo + 1, 0, 10, lo, 1, false}, // back to the oldest kept
	}
	for _, c := range cases {
		ms, more, err := s.Page(pRoom, c.before, c.after, c.limit)
		if err != nil {
			t.Fatal(err)
		}
		if uint64(len(ms)) != c.n || more != c.more || (c.n > 0 && ms[0].Seq != c.first) {
			t.Errorf("Page(before %d, after %d, limit %d) = %s more %v", c.before, c.after, c.limit, seqs(ms), more)
		}
	}
	// A returned message is a copy: changing it changes neither the cache
	// nor the next read.
	ms, _, _ := s.Page(pRoom, 0, 0, 1)
	ms[0].States[pA] = StateDelivered
	ms[0].To[0] = "x"
	again, _, _ := s.Page(pRoom, 0, 0, 1)
	if again[0].States[pA] != StatePending || again[0].To[0] != pA {
		t.Fatalf("the cache changed: %+v", again[0])
	}
	// A later state does not change a message already returned.
	if err := s.SetState(pRoom, again[0].ID, pB, StateDelivered); err != nil {
		t.Fatal(err)
	}
	if again[0].States[pB] != StateQueued {
		t.Fatal("a returned message changed under its caller")
	}
}

// TestSeqLinesChecked: a msg line whose number does not grow, or a posted
// line with no number, is skipped on load.
func TestSeqLinesChecked(t *testing.T) {
	s := open(t)
	post(t, s, posted(1, "one"))
	post(t, s, posted(2, "two"))
	p := filepath.Join(hashDir(s, pRoom), logFile)
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	tm := t0
	for _, l := range []line{
		{K: "msg", Room: pRoom, ID: msgID(3), From: pOp, Seq: 2, Kind: KindMsg, Text: "replayed number", Time: &tm, Sig: sig},
		{K: "msg", Room: pRoom, ID: msgID(4), From: pOp, Kind: KindMsg, Text: "no number", Time: &tm, Sig: sig},
		{K: "msg", Room: pRoom, ID: msgID(5), From: pOp, Seq: 3, Kind: KindMsg, Text: "no sig", Time: &tm},
		{K: "msg", Room: pRoom, ID: msgID(6), From: pOp, Seq: 4, Kind: KindMsg, Text: "good", Time: &tm, Sig: sig},
	} {
		b, _ := json.Marshal(l)
		f.Write(append(b, '\n'))
	}
	f.Close()
	s2, _ := Open(s.dir)
	ms, _, _ := s2.Page(pRoom, 0, 0, 0)
	if got := texts(ms); strings.Join(got, ",") != "one,two,good" {
		t.Fatalf("texts = %q", got)
	}
}

// TestQueuedNeverPending: a queued recipient does not move back to
// pending.
func TestQueuedNeverPending(t *testing.T) {
	s := open(t)
	m := post(t, s, posted(1, "hi"))
	if err := s.SetState(pRoom, m.ID, pB, StatePending); !errors.Is(err, ErrState) {
		t.Fatalf("queued to pending = %v", err)
	}
	if err := s.SetState(pRoom, m.ID, pA, StateQueued); err != nil {
		t.Fatal(err)
	}
}

// TestPageSkipsUnnumbered: stage 1 rows have no number and are not paged,
// so no page reports more it cannot reach; a numbered page after them is
// whole.
func TestPageSkipsUnnumbered(t *testing.T) {
	s := open(t)
	if err := os.MkdirAll(hashDir(s, pRoom), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hashDir(s, pRoom), roomFile), []byte(pRoom+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tm := t0
	b, _ := json.Marshal(line{K: "msg", Room: pRoom, ID: msgID(900), From: pOp, Text: "old", Time: &tm})
	if err := os.WriteFile(filepath.Join(hashDir(s, pRoom), logFile), append(b, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	post(t, s, posted(1, "one"))
	post(t, s, posted(2, "two"))
	for _, c := range []struct{ before, after uint64 }{{0, 0}, {3, 0}, {0, 0}} {
		ms, more, err := s.Page(pRoom, c.before, c.after, 2)
		if err != nil || more || strings.Join(texts(ms), ",") != "one,two" {
			t.Fatalf("Page(%d, %d) = %q, %v, %v", c.before, c.after, texts(ms), more, err)
		}
	}
	if ms, _, _ := historyOf(s, pRoom); len(ms) != 3 {
		t.Fatalf("History lost the stage 1 row: %d", len(ms))
	}
}

// TestUnnumberedAfterNumberedSkipped: an unnumbered log row after a
// numbered one is not the store's, and is skipped on load.
func TestUnnumberedAfterNumberedSkipped(t *testing.T) {
	s := open(t)
	post(t, s, posted(1, "one"))
	p := filepath.Join(hashDir(s, pRoom), logFile)
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	tm := t0
	b, _ := json.Marshal(line{K: "msg", Room: pRoom, ID: msgID(2), From: pOp, Text: "late", Time: &tm})
	f.Write(append(b, '\n'))
	f.Close()
	s2, _ := Open(s.dir)
	if ms, _, _ := historyOf(s2, pRoom); strings.Join(texts(ms), ",") != "one" {
		t.Fatalf("texts = %q", texts(ms))
	}
}

// TestSkippedLineNumberNotReused: a numbered msg line skipped on load (here
// one with no signature) still raises the room's top, so its number is
// never handed to a new message.
func TestSkippedLineNumberNotReused(t *testing.T) {
	s := open(t)
	post(t, s, posted(1, "one"))
	p := filepath.Join(hashDir(s, pRoom), logFile)
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	tm := t0
	b, _ := json.Marshal(line{K: "msg", Room: pRoom, ID: msgID(2), From: pOp, Seq: 7, Kind: KindMsg, Text: "no sig", Time: &tm})
	f.Write(append(b, '\n'))
	f.Close()
	s2, _ := Open(s.dir)
	if ms, _, _ := s2.Page(pRoom, 0, 0, 0); strings.Join(texts(ms), ",") != "one" {
		t.Fatalf("texts = %q", texts(ms))
	}
	if m := post(t, s2, posted(3, "three")); m.Seq != 8 {
		t.Fatalf("seq = %d, want 8 (past the skipped line's 7)", m.Seq)
	}
}

// TestPostKeyPerSender: a key is per sender. Another sender's post with
// the same key is stored as its own message, and never answers with the
// first sender's; the same sender's reuse still does.
func TestPostKeyPerSender(t *testing.T) {
	s := open(t)
	op2 := "user:" + inst + "/other@example.com"
	a := posted(1, "from op")
	a.Key = "k1"
	first := post(t, s, a)
	b := posted(2, "from op2")
	b.From, b.Key = op2, "k1"
	second, err := s.Post(b)
	if err != nil || second.ID != b.ID || second.Seq != 2 {
		t.Fatalf("other sender, same key = %+v, %v", second, err)
	}
	c := posted(3, "op again")
	c.Key = "k1"
	if held, err := s.Post(c); !errors.Is(err, ErrKeyReused) || held.ID != first.ID {
		t.Fatalf("same sender reuse = %+v, %v", held, err)
	}
	d := posted(4, "op2 again")
	d.From, d.Key = op2, "k1"
	if held, err := s.Post(d); !errors.Is(err, ErrKeyReused) || held.ID != second.ID {
		t.Fatalf("op2 reuse = %+v, %v", held, err)
	}
	// The index survives a reload.
	s2, _ := Open(s.dir)
	if held, err := s2.Post(d); !errors.Is(err, ErrKeyReused) || held.ID != second.ID {
		t.Fatalf("op2 reuse after reload = %+v, %v", held, err)
	}
}

// TestPostTimeYearRange: a time whose UTC year is outside 1 to 9999 (JSON
// cannot hold it) is ErrInvalid before any write: no room directory is
// left behind.
func TestPostTimeYearRange(t *testing.T) {
	s := open(t)
	for name, tm := range map[string]time.Time{
		"year 10000":            time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC),
		"UTC year 0":            time.Date(1, 1, 1, 0, 30, 0, 0, time.FixedZone("east", 3600)),
		"local 9999, UTC 10000": time.Date(9999, 12, 31, 23, 30, 0, 0, time.FixedZone("west", -3600)),
	} {
		m := posted(1, "hi")
		m.Time = tm
		if _, err := s.Post(m); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	if ents, _ := os.ReadDir(s.dir); len(ents) != 0 {
		t.Fatalf("a refused post left %d entries", len(ents))
	}
}

// TestSeqUsedUp: a damaged line holding the largest sequence number makes
// the room refuse further posts instead of wrapping to 0.
func TestSeqUsedUp(t *testing.T) {
	s := open(t)
	post(t, s, posted(1, "one"))
	p := filepath.Join(hashDir(s, pRoom), logFile)
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	tm := t0
	b, _ := json.Marshal(line{K: "msg", Room: pRoom, ID: msgID(2), From: pOp, Seq: math.MaxUint64, Kind: KindMsg, Text: "top", Time: &tm})
	f.Write(append(b, '\n'))
	f.Close()
	s2, _ := Open(s.dir)
	if _, err := s2.Post(posted(3, "three")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Post after the largest number: %v", err)
	}
}

// TestCacheEvicts: past maxCached rooms the least recently used is dropped
// from memory, and reads it again from its files, whole.
func TestCacheEvicts(t *testing.T) {
	old := maxCached
	maxCached = 2
	t.Cleanup(func() { maxCached = old })
	s := open(t)
	room := func(i int) string { return fmt.Sprintf("%s.r%032x", inst, i) }
	for i := 1; i <= 4; i++ {
		m := posted(i, fmt.Sprintf("in room %d", i))
		m.Room = room(i)
		post(t, s, m)
		if len(s.rooms) > 2 {
			t.Fatalf("%d rooms cached", len(s.rooms))
		}
	}
	for i := 1; i <= 4; i++ {
		ms, _, err := s.Page(room(i), 0, 0, 0)
		if err != nil || len(ms) != 1 || ms[0].Text != fmt.Sprintf("in room %d", i) {
			t.Fatalf("room %d: %v %v", i, ms, err)
		}
	}
	if len(s.rooms) > 2 {
		t.Fatalf("%d rooms cached", len(s.rooms))
	}
	if has, err := s.HasRoom(room(1)); !has || err != nil {
		t.Fatalf("HasRoom = %v %v", has, err)
	}
	if has, _ := s.HasRoom(room(9)); has {
		t.Fatal("HasRoom of an empty room")
	}
	if has, _ := s.HasRoom("../x"); has {
		t.Fatal("HasRoom of a bad id")
	}
	n, bytes, err := s.Usage()
	if err != nil || n != 4 || bytes <= 0 {
		t.Fatalf("Usage = %d %d %v", n, bytes, err)
	}
}
