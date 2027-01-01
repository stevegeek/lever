package sentledger

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/config"
)

var t0 = time.Date(2026, 9, 29, 10, 0, 0, 400_000_000, time.UTC)

func open(t *testing.T) *Ledger {
	t.Helper()
	l, err := Open(filepath.Join(t.TempDir(), "sent-ledger"), t0)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func send(t *testing.T, l *Ledger, cn, kind, body string, before time.Time, took time.Duration) Sent {
	t.Helper()
	id, err := NewID()
	if err != nil {
		t.Fatal(err)
	}
	e := Sent{ID: id, Recipient: cn, Slug: cn + "-slug", Kind: kind, Body: body, Before: before}
	if err := l.Begin(e); err != nil {
		t.Fatal(err)
	}
	if took >= 0 {
		if err := l.Done(e, before.Add(took), true); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

// TestModes: the directory is 0700 and each file 0600.
func TestModes(t *testing.T) {
	l := open(t)
	e := send(t, l, "manager", KindOperatorNote, "hi", t0, time.Second)
	fi, err := os.Stat(l.Dir())
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode = %v, %v", fi.Mode().Perm(), err)
	}
	fi, err = os.Stat(filepath.Join(l.Dir(), FileFor(e.Recipient, e.Kind)))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode = %v, %v", fi.Mode().Perm(), err)
	}
}

// TestBeginDoneMergeAcrossRestart: a reopened ledger (a broker restart) holds
// the send with its end, and the exact body.
func TestBeginDoneMergeAcrossRestart(t *testing.T) {
	l := open(t)
	body := "[lever: operator note] ref=x\nline two\n\ttabs and ünïcode"
	e := send(t, l, "manager", KindOperatorNote, body, t0, 3*time.Second)
	l2, err := Open(l.Dir(), t0.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	got, ok, err := l2.ByRef("manager", e.ID)
	if err != nil || !ok {
		t.Fatalf("ByRef = %v %v", ok, err)
	}
	if got.Body != body || got.Kind != KindOperatorNote || !got.Done() || !got.OK ||
		!got.Before.Equal(t0) || !got.After.Equal(t0.Add(3*time.Second)) || got.Slug != "manager-slug" {
		t.Fatalf("got %+v", got)
	}
}

// TestByRefIsBoundToTheRecipient: an id recorded for another recipient is a
// miss, so a ref one agent saw is worthless to another.
func TestByRefIsBoundToTheRecipient(t *testing.T) {
	l := open(t)
	e := send(t, l, "worker-a", KindManager, "for a", t0, time.Second)
	if _, ok, err := l.ByRef("manager", e.ID); ok || err != nil {
		t.Fatalf("another recipient's send matched: %v %v", ok, err)
	}
	if _, ok, _ := l.ByRef("worker-a", strings.Repeat("0", 32)); ok {
		t.Fatal("an unknown id matched")
	}
	if _, ok, _ := l.ByRef("worker-a", "not-an-id"); ok {
		t.Fatal("a malformed id matched")
	}
	if _, ok, _ := l.ByRef("worker-a", e.ID); !ok {
		t.Fatal("the recipient's own send did not match")
	}
}

// TestSameSecondSendsAreTwo: two identical bodies in one second are two
// entries, each with its own id.
func TestSameSecondSendsAreTwo(t *testing.T) {
	l := open(t)
	a := send(t, l, "manager", KindWorkerPrefix+"alpha", "same", t0, 0)
	b := send(t, l, "manager", KindWorkerPrefix+"alpha", "same", t0.Add(100*time.Millisecond), 0)
	if a.ID == b.ID {
		t.Fatal("two sends share an id")
	}
	for _, e := range []Sent{a, b} {
		if got, ok, err := l.ByRef("manager", e.ID); err != nil || !ok || got.Body != "same" {
			t.Fatalf("%s: %+v %v %v", e.ID, got, ok, err)
		}
	}
}

// TestUnknownKindIsDropped: a line with a kind lever never writes is not a
// record, and Begin refuses to write one.
func TestUnknownKindIsDropped(t *testing.T) {
	l := open(t)
	id, _ := NewID()
	if err := l.Begin(Sent{ID: id, Recipient: "manager", Kind: "operator", Before: t0}); err == nil {
		t.Fatal("Begin wrote an unknown kind")
	}
	if err := l.Begin(Sent{ID: id, Recipient: "manager", Kind: "worker:", Before: t0}); err == nil {
		t.Fatal("Begin wrote an empty worker slug")
	}
	// Planted by hand in the manager's operator-note file.
	p := filepath.Join(l.Dir(), FileFor("manager", KindOperatorNote))
	line := `{"v":1,"op":"send","id":"` + id + `","recipient":"manager","kind":"owner","body":"x","before":"2026-09-29T10:00:00Z"}` + "\n"
	if err := os.WriteFile(p, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	l2, err := Open(l.Dir(), t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := l2.ByRef("manager", id); ok {
		t.Fatal("a line with an unknown kind was read")
	}
}

// TestFloodDoesNotRotateOutAnotherKind: a worker's flood of relays rotates
// only its own file; the operator note stays verifiable.
func TestFloodDoesNotRotateOutAnotherKind(t *testing.T) {
	l := open(t)
	note := send(t, l, "manager", KindOperatorNote, "keep me", t0, 0)
	big := strings.Repeat("x", 64<<10)
	for i := 0; i < 3*RotateCap/len(big); i++ {
		send(t, l, "manager", KindWorkerPrefix+"flood", big, t0, 0)
	}
	l2, err := Open(l.Dir(), t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := l2.ByRef("manager", note.ID); !ok || err != nil {
		t.Fatalf("the operator note was rotated out: %v %v", ok, err)
	}
	fi, err := os.Stat(filepath.Join(l.Dir(), FileFor("manager", KindWorkerPrefix+"flood")+".1"))
	if err != nil || fi.Size() > 2*RotateCap {
		t.Fatalf("the flooded file did not rotate: %v %v", fi, err)
	}
}

// TestRotationKeepsTheIndexInStep: after a rotation the index holds what the
// two files hold, no more (memory is bounded by the files).
func TestRotationKeepsTheIndexInStep(t *testing.T) {
	l := open(t)
	big := strings.Repeat("y", 256<<10)
	var ids []string
	for i := 0; i < 16; i++ {
		ids = append(ids, send(t, l, "manager", KindManager, big, t0, 0).ID)
	}
	if _, ok, _ := l.ByRef("manager", ids[0]); ok {
		t.Fatal("an entry rotated off disk is still indexed")
	}
	if _, ok, _ := l.ByRef("manager", ids[len(ids)-1]); !ok {
		t.Fatal("the newest entry is missing")
	}
	if len(l.index) > 12 {
		t.Fatalf("index holds %d entries, more than the files", len(l.index))
	}
}

// TestHandoffWritesAreSeen: a second process (a broker restart handoff)
// appending to the same directory is found on a lookup miss.
func TestHandoffWritesAreSeen(t *testing.T) {
	l := open(t)
	send(t, l, "manager", KindManager, "first", t0, 0)
	other, err := Open(l.Dir(), t0)
	if err != nil {
		t.Fatal(err)
	}
	e := send(t, other, "manager", KindManager, "from the other broker", t0, 0)
	got, ok, err := l.ByRef("manager", e.ID)
	if err != nil || !ok || got.Body != "from the other broker" {
		t.Fatalf("handoff write not seen: %+v %v %v", got, ok, err)
	}
	// The other process's lines in between our own appends are not lost.
	e2 := send(t, other, "manager", KindManager, "second", t0, 0)
	send(t, l, "manager", KindManager, "ours", t0, 0)
	if _, ok, _ := l.ByRef("manager", e2.ID); !ok {
		t.Fatal("a line the other broker wrote before our append was lost")
	}
}

// TestConcurrentWritersDuringRotation: two ledgers on one directory append
// concurrently across several rotations, and every entry still in the files
// is readable (no rotation drops a newer .1).
func TestConcurrentWritersDuringRotation(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sent-ledger")
	a, err := Open(dir, t0)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Open(dir, t0)
	if err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("z", 100<<10)
	var mu sync.Mutex
	var ids []string
	var wg sync.WaitGroup
	for _, l := range []*Ledger{a, b} {
		wg.Add(1)
		go func(l *Ledger) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				id, _ := NewID()
				e := Sent{ID: id, Recipient: "manager", Kind: KindManager, Body: big, Before: t0}
				if err := l.Begin(e); err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				ids = append(ids, id)
				mu.Unlock()
			}
		}(l)
	}
	wg.Wait()
	c, err := Open(dir, t0)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, id := range ids {
		if _, ok, _ := c.ByRef("manager", id); ok {
			found++
		}
	}
	// Two files of at least RotateCap each hold at least 10 bodies of 100 KiB.
	if found < 10 {
		t.Fatalf("only %d of %d entries readable after concurrent rotation", found, len(ids))
	}
}

// TestUnsafeFilesAreRefused: a group-writable file, a symlinked file, and a
// group-writable directory are errors on lookup, never read.
func TestUnsafeFilesAreRefused(t *testing.T) {
	l := open(t)
	e := send(t, l, "manager", KindOperatorNote, "x", t0, 0)
	p := filepath.Join(l.Dir(), FileFor("manager", KindOperatorNote))
	if err := os.Chmod(p, 0o620); err != nil {
		t.Fatal(err)
	}
	l2, err := Open(l.Dir(), t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := l2.ByRef("manager", e.ID); err == nil {
		t.Fatal("a group-writable file was read")
	}
	if err := os.Chmod(p, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(l.Dir(), 0o770); err != nil {
		t.Fatal(err)
	}
	if _, _, err := l2.ByRef("manager", e.ID); err == nil {
		t.Fatal("a group-writable directory was used")
	}
	if err := l2.Begin(Sent{ID: e.ID, Recipient: "manager", Kind: KindManager, Before: t0}); err == nil {
		t.Fatal("Begin wrote into a group-writable directory")
	}
	_ = os.Chmod(l.Dir(), 0o700)

	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	q := filepath.Join(l.Dir(), FileFor("worker-a", KindManager))
	if err := os.Symlink(target, q); err != nil {
		t.Skip(err)
	}
	if _, _, err := l2.ByRef("worker-a", e.ID); err == nil {
		t.Fatal("a symlinked file was read")
	}
}

// TestOldFilesAreRemovedAtOpen: a file untouched for more than twice the
// window is deleted with its rotated copy; a recent one stays.
func TestOldFilesAreRemovedAtOpen(t *testing.T) {
	l := open(t)
	send(t, l, "worker-gone", KindManager, "old", t0, 0)
	keep := send(t, l, "manager", KindManager, "new", t0, 0)
	old := filepath.Join(l.Dir(), FileFor("worker-gone", KindManager))
	past := t0.Add(-3 * Window)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(l.Dir(), FileFor("manager", KindManager)), t0, t0); err != nil {
		t.Fatal(err)
	}
	l2, err := Open(l.Dir(), t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("the old file is still there: %v", err)
	}
	if _, ok, _ := l2.ByRef("manager", keep.ID); !ok {
		t.Fatal("a recent file was removed")
	}
}

// TestTornLineIsSkipped: a crash mid-write leaves a torn line; the entries
// around it still read.
func TestTornLineIsSkipped(t *testing.T) {
	l := open(t)
	a := send(t, l, "manager", KindManager, "a", t0, 0)
	p := filepath.Join(l.Dir(), FileFor("manager", KindManager))
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"v":1,"op":"send","id":"`)
	_ = f.Close()
	b := send(t, l, "manager", KindManager, "b", t0, 0)
	l2, err := Open(l.Dir(), t0)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range []Sent{a, b} {
		if _, ok, err := l2.ByRef("manager", e.ID); !ok || err != nil {
			t.Fatalf("%s lost after a torn line: %v %v", e.Body, ok, err)
		}
	}
}

// TestValidKind: the fixed kinds, worker:<slug> and web:<tier>:<login>, and
// nothing else.
func TestValidKind(t *testing.T) {
	for _, k := range []string{KindManager, KindOperatorNote, KindDirectiveNotice, KindServiceHostNotice, KindQueueNotice,
		"worker:alpha", "worker:a.b_c-1", "web:operator:op@x", "web:contact:c@x"} {
		if !ValidKind(k) {
			t.Errorf("%q refused", k)
		}
	}
	for _, k := range []string{"", "operator", "worker:", "worker:Alpha", "worker:a b", "worker:../x", "contact",
		"web:", "web:operator", "web:operator:", "web:admin:op@x", "web:Operator:op@x", "web::op@x"} {
		if ValidKind(k) {
			t.Errorf("%q accepted", k)
		}
	}
}

// TestWebKindRoundTrip: WebKind and ParseWebKind agree, a login may hold
// colons, and the tier is the first field only.
func TestWebKindRoundTrip(t *testing.T) {
	for _, tc := range []struct{ tier, login string }{
		{config.TierOperator, "op@example.com"},
		{config.TierContact, "client@example.org"},
		{config.TierContact, "a:b:c@x"},
		{config.TierOperator, "日本@x"},
		{config.TierOperator, strings.Repeat("a", 320)},
	} {
		k := WebKind(tc.tier, tc.login)
		tier, login, ok := ParseWebKind(k)
		if !ok || tier != tc.tier || login != tc.login || !ValidKind(k) {
			t.Errorf("%q: ParseWebKind = %q %q %v", k, tier, login, ok)
		}
	}
	// A contact whose login looks like a tier field stays a contact.
	if tier, login, ok := ParseWebKind(WebKind(config.TierContact, "operator:op@x")); !ok || tier != config.TierContact || login != "operator:op@x" {
		t.Fatalf("contact login with a colon: %q %q %v", tier, login, ok)
	}
}

// TestWebKindRefusesBadParts: a bad tier, an empty, long, control-bearing or
// invalid UTF-8 login is not a web kind, and Begin refuses it.
func TestWebKindRefusesBadParts(t *testing.T) {
	l := open(t)
	for _, k := range []string{
		WebKind("", "op@x"), WebKind("admin", "op@x"), WebKind("OPERATOR", "op@x"),
		WebKind(config.TierOperator, ""), WebKind(config.TierOperator, strings.Repeat("a", 321)),
		WebKind(config.TierOperator, "op\n@x"), WebKind(config.TierOperator, "op\x00@x"),
		WebKind(config.TierContact, "op\u0085@x"), WebKind(config.TierContact, string([]byte{0xff, 'a'})),
		"worker:" + WebKind(config.TierOperator, "op@x"),
	} {
		if _, _, ok := ParseWebKind(k); ok || ValidKind(k) {
			t.Errorf("%q accepted", k)
		}
		id, _ := NewID()
		if err := l.Begin(Sent{ID: id, Recipient: "manager", Kind: k, Body: "b", Before: t0}); err == nil {
			t.Errorf("Begin accepted %q", k)
		}
	}
}

// TestWebKindHasItsOwnFile: each login's posts are in their own file, apart
// from the recipient's other kinds, and found by ref.
func TestWebKindHasItsOwnFile(t *testing.T) {
	l := open(t)
	a := send(t, l, "manager", WebKind(config.TierOperator, "op@x"), "[lever: web chat] ref=x\nhi", t0, time.Second)
	b := send(t, l, "manager", WebKind(config.TierContact, "c@x"), "yo", t0, time.Second)
	if FileFor("manager", a.Kind) == FileFor("manager", b.Kind) || FileFor("manager", a.Kind) == FileFor("manager", KindManager) {
		t.Fatal("web kinds share a file")
	}
	got, ok, err := l.ByRef("manager", a.ID)
	if err != nil || !ok || got.Kind != a.Kind || got.Body != a.Body {
		t.Fatalf("ByRef = %+v %v %v", got, ok, err)
	}
	// Reopened from disk, the web line is kept.
	l2, err := Open(l.Dir(), t0)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok, err := l2.ByRef("manager", b.ID); err != nil || !ok || got.Kind != b.Kind {
		t.Fatalf("after reopen: %+v %v %v", got, ok, err)
	}
}

// A send that delivers a room post records the post's message id, room,
// addressees and contact mark, read back after a restart; a malformed post
// is refused and writes nothing.
func TestPostRoundTrip(t *testing.T) {
	l := open(t)
	id, _ := NewID()
	post := &Post{MsgID: "8c1f0a52-3b7e-4c19-9a55-0d2f6b7e41aa." + strings.Repeat("ab", 16), Room: "core", To: []string{"scratch"}, Contacts: true,
		RoomID: "8c1f0a52-3b7e-4c19-9a55-0d2f6b7e41aa.r" + strings.Repeat("cd", 16)}
	e := Sent{ID: id, Recipient: "scratch", Slug: "scratch", Kind: KindManager, Body: "x", Before: t0, Post: post}
	if err := l.Begin(e); err != nil {
		t.Fatal(err)
	}
	again, err := Open(l.Dir(), t0)
	if err != nil {
		t.Fatal(err)
	}
	got, ok, err := again.ByRef("scratch", id)
	if err != nil || !ok || got.Post == nil || got.Post.MsgID != post.MsgID || got.Post.Room != "core" || !got.Post.Contacts || len(got.Post.To) != 1 || got.Post.RoomID != post.RoomID {
		t.Fatalf("read back %+v %v %v", got.Post, ok, err)
	}
	for name, bad := range map[string]*Post{
		"a bad message id":    {MsgID: "nope", Room: "core"},
		"no room":             {MsgID: post.MsgID},
		"a control character": {MsgID: post.MsgID, Room: "co\x1bre"},
		"an empty handle":     {MsgID: post.MsgID, Room: "core", To: []string{""}},
		"over 64 addressees":  {MsgID: post.MsgID, Room: "core", To: make([]string, 65)},
		"a bad room id":       {MsgID: post.MsgID, Room: "core", RoomID: "core"},
	} {
		id, _ := NewID()
		if err := l.Begin(Sent{ID: id, Recipient: "scratch", Kind: KindManager, Body: "x", Before: t0, Post: bad}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestRemotePersonKinds(t *testing.T) {
	const inst = "11111111-2222-4333-8444-555555555555"
	for _, op := range []bool{false, true} {
		k := RemotePersonKind(inst, "Boss@x.org", op)
		if k == "" || !ValidKind(k) {
			t.Fatalf("kind %q", k)
		}
		i, l, gotOp, ok := ParseRemotePersonKind(k)
		if !ok || i != inst || l != "boss@x.org" || gotOp != op {
			t.Fatalf("parse %q: %q %q %v %v", k, i, l, gotOp, ok)
		}
		// Neither is an agent's kind, a web kind or a worker's.
		if _, _, ok := ParseRemoteKind(k); ok {
			t.Errorf("%q parses as an agent's remote kind", k)
		}
		if _, _, ok := ParseWebKind(k); ok {
			t.Errorf("%q parses as a web kind", k)
		}
	}
	if RemotePersonKind(inst, "has space", false) != "" || RemotePersonKind("nope", "a@x", false) != "" {
		t.Error("a bad login or instance made a kind")
	}
	for _, bad := range []string{"remoteperson:", "remoteop:" + inst, "remoteop:" + inst + "/", "remoteperson:" + inst + "/A@X", "remoteop:x/a@x"} {
		if ValidKind(bad) {
			t.Errorf("%q is a valid kind", bad)
		}
	}
	// An agent's kind is never read as a person's.
	if _, _, _, ok := ParseRemotePersonKind(RemoteKind(inst, "planner")); ok {
		t.Error("an agent's kind parsed as a person's")
	}
}

// A ledger that stays open removes the files past retention at a later
// send, with their index entries; a file with a recent .1 stays.
func TestOldFilesAreRemovedWhileOpen(t *testing.T) {
	l := open(t)
	const inst = "11111111-1111-4111-8111-111111111111"
	old := send(t, l, "worker", RemotePersonKind(inst, "a@x.org", false), "old", t0, time.Second)
	kept := send(t, l, "worker", RemotePersonKind(inst, "b@x.org", false), "kept", t0, time.Second)
	for _, e := range []Sent{old, kept} {
		p := filepath.Join(l.Dir(), FileFor(e.Recipient, e.Kind))
		if err := os.Chtimes(p, t0, t0); err != nil {
			t.Fatal(err)
		}
	}
	later := t0.Add(retention + time.Minute)
	keptPath := filepath.Join(l.Dir(), FileFor(kept.Recipient, kept.Kind))
	if err := os.WriteFile(keptPath+".1", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(keptPath+".1", later, later); err != nil {
		t.Fatal(err)
	}
	send(t, l, "manager", KindManager, "new", later, time.Second)
	if _, err := os.Stat(filepath.Join(l.Dir(), FileFor(old.Recipient, old.Kind))); !os.IsNotExist(err) {
		t.Fatalf("the file past retention is still there: %v", err)
	}
	if _, ok := l.Held("worker", old.ID); ok {
		t.Fatal("the removed file's send is still in the index")
	}
	if _, ok := l.Held("worker", kept.ID); !ok {
		t.Fatal("a file with a recent .1 was removed")
	}
	// A login that returns gets a new file.
	again := send(t, l, "worker", RemotePersonKind(inst, "a@x.org", false), "again", later, time.Second)
	if _, ok, err := l.ByRef("worker", again.ID); !ok || err != nil {
		t.Fatalf("a send after the removal: %v %v", ok, err)
	}
}

// Held reads no file: a send another process recorded is a miss for it, and
// one for another recipient always is.
func TestHeldReadsNoFile(t *testing.T) {
	l := open(t)
	mine := send(t, l, "manager", KindOperatorNote, "mine", t0, time.Second)
	other, err := Open(l.Dir(), t0)
	if err != nil {
		t.Fatal(err)
	}
	theirs := send(t, other, "manager", KindOperatorNote, "theirs", t0, time.Second)
	if s, ok := l.Held("manager", mine.ID); !ok || s.Body != "mine" {
		t.Fatalf("own send: %+v %v", s, ok)
	}
	if _, ok := l.Held("worker", mine.ID); ok {
		t.Fatal("another recipient's send")
	}
	if _, ok := l.Held("manager", theirs.ID); ok {
		t.Fatal("Held read the file")
	}
	if _, ok, _ := l.ByRef("manager", theirs.ID); !ok {
		t.Fatal("ByRef does not read the file")
	}
}
