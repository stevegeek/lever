package broker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/ids"
)

// seenAt opens the operator record at path as a broker started at now does.
func seenAt(path string, now time.Time) *operatorSeen {
	s := &operatorSeen{}
	s.use(path, now)
	return s
}

func seenAdd(t *testing.T, s *operatorSeen, at time.Time) string {
	t.Helper()
	id, err := ids.NewMessage(testID.ID())
	if err != nil {
		t.Fatal(err)
	}
	s.ids[id] = at
	if err := s.write(id, at); err != nil {
		t.Fatal(err)
	}
	return id
}

// The operator record is appended to, one line a message, and a restart
// reads every line back.
func TestOperatorRecordAppends(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seen")
	now := time.Now()
	s := seenAt(path, now)
	first := seenAdd(t, s, now)
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", fi, err)
	}
	second := seenAdd(t, s, now)
	fi2, err := os.Stat(path)
	if err != nil || !os.SameFile(fi, fi2) {
		t.Fatalf("the second message replaced the file (%v)", err)
	}
	r := seenAt(path, now)
	if r.bad != nil || len(r.ids) != 2 || r.ids[first].IsZero() || r.ids[second].IsZero() {
		t.Fatalf("read back %v, %v", r.ids, r.bad)
	}
	// The file gone, a message is still recorded.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	seenAdd(t, s, now)
	if r := seenAt(path, now); r.bad != nil || len(r.ids) != 3 {
		t.Fatalf("after the file went: %v, %v", r.ids, r.bad)
	}
}

// Lines past the window do not pile up: the file is written whole once they
// are most of it.
func TestOperatorRecordCompacts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seen")
	now := time.Now()
	s := seenAt(path, now)
	seenAdd(t, s, now)
	s.lines = 2*2 + operatorSeenSlack // as if that many lines were in it
	seenAdd(t, s, now)
	if s.lines != 2 {
		t.Fatalf("%d lines after the rewrite, want 2", s.lines)
	}
	raw, err := os.ReadFile(path)
	if err != nil || strings.Count(string(raw), "\n") != 2 {
		t.Fatalf("%q %v", raw, err)
	}
}

// A last line cut short by a crash is left out and the record stays in use;
// a bad line anywhere else, or a whole one, is refused.
func TestOperatorRecordTornLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seen")
	now := time.Now()
	id := seenAdd(t, seenAt(path, now), now)
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	plant := func(tail string) *operatorSeen {
		if err := os.WriteFile(path, append(append([]byte{}, good...), tail...), 0o600); err != nil {
			t.Fatal(err)
		}
		return seenAt(path, now)
	}
	for _, tail := range []string{id[:20], id, id + " 17"} {
		s := plant(tail)
		if s.bad != nil {
			t.Fatalf("torn %q: %v", tail, s.bad)
		}
		next := seenAdd(t, s, now)
		if r := seenAt(path, now); r.bad != nil || r.ids[next].IsZero() {
			t.Fatalf("torn %q, then a message: %v %v", tail, r.ids, r.bad)
		}
	}
	for _, tail := range []string{"junk\n", "junk\n" + string(good), "junk\njunk"} {
		if s := plant(tail); s.bad == nil {
			t.Errorf("a bad line was taken: %q", tail)
		}
	}
}

// A login keeps no character that draws as nothing or as a blank; the marks
// of a written name stay.
func TestBoundedLoginBlanks(t *testing.T) {
	for in, want := range map[string]string{
		"a\u2800b@x": "a_b@x", "a\u3164b@x": "a_b@x", "a\u115F\uFFA0b@x": "a__b@x", "a\u200Db\uFE0F@x": "a_b_@x",
		"e\u0301@x": "e\u0301@x",
	} {
		if got := boundedLogin(in); got != want {
			t.Errorf("boundedLogin(%q) = %q, want %q", in, got, want)
		}
	}
	if got := markerLogin("a\u2800[b]"); got != "a__b_" {
		t.Errorf("markerLogin = %q", got)
	}
}
