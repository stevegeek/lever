package chatserver

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/msgstore"
)

func shaOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func filePath(room, sha string) string { return "/v1/rooms/" + room + "/files/" + sha }

// ref is the file name whose bytes are b.
func ref(name string, b []byte) msgstore.File {
	return msgstore.File{Name: name, Size: int64(len(b)), SHA256: shaOf(b)}
}

func (f *rfix) putFile(by *identity.Identity, b []byte) answer {
	f.t.Helper()
	return do(f.t, f.s, who(by), "PUT", filePath(f.room, shaOf(b)), b)
}

func (f *rfix) mustPutFile(by *identity.Identity, b []byte) {
	f.t.Helper()
	if a := f.putFile(by, b); a.code != 200 {
		f.t.Fatalf("put = %d %s", a.code, a.body)
	}
}

func (f *rfix) getFile(by *identity.Identity, sha, message string) answer {
	f.t.Helper()
	return do(f.t, f.s, who(by), "GET", filePath(f.room, sha)+"?message="+message, nil)
}

// withFiles is a message of by with files, signed.
func (f *rfix) withFiles(by *identity.Identity, from, text string, files ...msgstore.File) msgstore.Message {
	m := f.msg(by, f.room, from, nil, nil)
	m.Text, m.Files = text, files
	return resign(by, m)
}

func resign(by *identity.Identity, m msgstore.Message) msgstore.Message {
	m.Sig = by.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind,
		Tier: m.Tier, Time: m.Time, Text: m.Text, Files: m.Files})
	return m
}

// onDisk is how many files owner's store holds, those being put included.
func (f *rfix) onDisk(owner *identity.Identity) int {
	n := 0
	_ = filepath.WalkDir(filepath.Join(f.dir, storeDir, owner.ID(), filesDir), func(_ string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			n++
		}
		return nil
	})
	return n
}

func (f *rfix) used(owner, by *identity.Identity) int64 {
	t := f.s.tenant(owner.ID())
	t.write.Lock()
	defer t.write.Unlock()
	return t.files.used[by.ID()]
}

// sharedRoom is f with the room of o and m.
func sharedRoom(t *testing.T, quotas func(f *rfix) map[string]Quota) *rfix {
	f := newRFix(t, nil)
	if quotas != nil {
		f.start(quotas(f))
	}
	f.mustPut(f.o, f.shared(1, rt0))
	f.clock = rt0.Add(time.Minute)
	return f
}

// TestFileRoundTrip: a member puts a file, posts a message with it and no
// text, and the owner reads the message and the bytes; a second put stores
// nothing more.
func TestFileRoundTrip(t *testing.T) {
	f := sharedRoom(t, nil)
	b := []byte("the bytes of a file")
	f.mustPutFile(f.m, b)
	f.mustPutFile(f.m, b)
	if n, u := f.onDisk(f.o), f.used(f.o, f.m); n != 1 || u != minCharge {
		t.Fatalf("%d files, %d counted", n, u)
	}
	m := f.withFiles(f.m, agentP(f.m, "beta"), "", ref("a.txt", b))
	f.mustPost(f.m, m)
	f.mustPost(f.m, m) // a retry
	for _, by := range []*identity.Identity{f.o, f.m} {
		if a := f.getFile(by, shaOf(b), m.ID); a.code != 200 || !bytes.Equal(a.body, b) {
			t.Fatalf("get = %d %q", a.code, a.body)
		}
	}
	a := do(t, f.s, who(f.o), "GET", postPath(f.room), nil)
	if !strings.Contains(string(a.body), `"files":[{"name":"a.txt","size":19,"sha256":"`+shaOf(b)+`"}]`) {
		t.Fatalf("history = %s", a.body)
	}
}

// TestFilePostRefusals: a post names files its poster put in that room, in
// a well-formed list its signature covers.
func TestFilePostRefusals(t *testing.T) {
	f := sharedRoom(t, nil)
	b, other := []byte("mine"), []byte("the owner's")
	f.mustPutFile(f.m, b)
	f.mustPutFile(f.o, other)
	good := ref("a.txt", b)
	mod := func(fn func(*msgstore.File)) msgstore.File { x := good; fn(&x); return x }
	nine := make([]msgstore.File, 9)
	for i := range nine {
		nine[i] = ref(fmt.Sprintf("f%d.txt", i), []byte{byte(i)})
	}
	for _, c := range []struct {
		name  string
		files []msgstore.File
		code  int
		word  string
	}{
		{"never put", []msgstore.File{ref("a.txt", []byte("never"))}, 409, WordNoFile},
		{"put by another instance", []msgstore.File{ref("a.txt", other)}, 409, WordNoFile},
		{"another size", []msgstore.File{mod(func(x *msgstore.File) { x.Size++ })}, 409, WordNoFile},
		{"one of two missing", []msgstore.File{good, ref("b.txt", []byte("never"))}, 409, WordNoFile},
		{"a path for a name", []msgstore.File{mod(func(x *msgstore.File) { x.Name = "../a.txt" })}, 400, WordBadRequest},
		{"no name", []msgstore.File{mod(func(x *msgstore.File) { x.Name = "" })}, 400, WordBadRequest},
		{"a path for a hash", []msgstore.File{mod(func(x *msgstore.File) { x.SHA256 = "../../" + x.SHA256[6:] })}, 400, WordBadRequest},
		{"an upper-case hash", []msgstore.File{mod(func(x *msgstore.File) { x.SHA256 = strings.ToUpper(x.SHA256) })}, 400, WordBadRequest},
		{"size 0", []msgstore.File{mod(func(x *msgstore.File) { x.Size = 0 })}, 400, WordBadRequest},
		{"too large", []msgstore.File{mod(func(x *msgstore.File) { x.Size = msgstore.MaxFile + 1 })}, 400, WordBadRequest},
		{"one hash twice", []msgstore.File{good, mod(func(x *msgstore.File) { x.Name = "b.txt" })}, 400, WordBadRequest},
		{"nine", nine, 400, WordBadRequest},
		{"no files and no text", nil, 400, WordBadRequest},
	} {
		if a := f.post(f.m, f.withFiles(f.m, agentP(f.m, "beta"), "", c.files...)); a.code != c.code || a.word() != c.word {
			t.Errorf("%s = %d %s", c.name, a.code, a.body)
		}
	}
	m := f.withFiles(f.m, agentP(f.m, "beta"), "", good)
	m.Files[0].NoPreview = true
	if a := f.post(f.m, m); a.code != 403 {
		t.Errorf("a list changed after the signature = %d %s", a.code, a.body)
	}
	imp := msgstore.Message{ID: msgID(f.o.ID(), 900), Room: f.room, From: agentP(f.o, "alpha"), Text: "old", Time: f.clock, Imported: true,
		Files: []msgstore.File{ref("a.txt", other)}}
	imp.Sig = f.o.SignImport(identity.ImportFields{ID: imp.ID, Room: imp.Room, From: imp.From, Time: imp.Time, Text: imp.Text})
	if a := f.post(f.o, imp); a.code != 400 {
		t.Errorf("an imported row with files = %d %s", a.code, a.body)
	}
	if texts, _ := f.history(f.o, f.room); len(texts) != 0 {
		t.Fatalf("a refused post was stored: %q", texts)
	}
}

// TestFilePutRefusals: what a put is refused for, and nothing is left of it.
func TestFilePutRefusals(t *testing.T) {
	f := newRFix(t, nil)
	matrix(t, f) // p's span is closed, x was never a member
	b := []byte("bytes")
	for _, c := range []struct {
		name string
		by   *identity.Identity
		path string
		body []byte
		code int
	}{
		{"a stranger", f.x, filePath(f.room, shaOf(b)), b, 404},
		{"a past member", f.p, filePath(f.room, shaOf(b)), b, 403},
		{"other bytes", f.m, filePath(f.room, shaOf([]byte("other"))), b, 400},
		{"no bytes", f.m, filePath(f.room, shaOf(nil)), []byte{}, 400},
		{"not a hash", f.m, filePath(f.room, "abc"), b, 400},
		{"an encoded path for a hash", f.m, filePath(f.room, "..%2f..%2fx"), b, 400},
		{"not a room", f.m, filePath("plans", shaOf(b)), b, 400},
		{"a query", f.m, filePath(f.room, shaOf(b)) + "?message=1", b, 400},
	} {
		if a := do(t, f.s, who(c.by), "PUT", c.path, c.body); a.code != c.code {
			t.Errorf("%s = %d %s", c.name, a.code, a.body)
		}
	}
	if n, u := f.onDisk(f.o), f.used(f.o, f.m); n != 0 || u != 0 {
		t.Fatalf("%d files, %d counted after refused puts", n, u)
	}
	// The size is refused by the header, before a byte is read.
	req := httptest.NewRequest("PUT", filePath(f.room, shaOf(b)), io.MultiReader())
	req.Header.Set(ProtocolHeader, "3")
	for size, code := range map[int64]int{msgstore.MaxFile + 1: 413, -1: 400} {
		req.ContentLength = size
		rec := httptest.NewRecorder()
		f.s.Handler().ServeHTTP(rec, req.WithContext(context.WithValue(req.Context(), callerKey{}, *who(f.m))))
		if rec.Code != code {
			t.Errorf("a size of %d = %d %s", size, rec.Code, rec.Body)
		}
	}
}

// TestFileReaders: who gets a file follows who reads its message. Every
// refusal is one and the same answer, whatever is stored.
func TestFileReaders(t *testing.T) {
	f := newRFix(t, nil)
	b, late, staged := []byte("early file"), []byte("late file"), []byte("not posted")
	at := func(min int) { f.clock = rt0.Add(time.Duration(min) * time.Minute) }
	oe := ent(f.o, rt0, time.Time{}, "alpha")
	f.mustPut(f.o, sign(t, f.o, f.room, 1, rt0, rt0, oe, ent(f.m, rt0, time.Time{}, "beta"), ent(f.p, rt0, time.Time{}, "gamma")))
	at(1)
	f.mustPutFile(f.m, b)
	f.mustPutFile(f.m, staged)
	early := f.withFiles(f.m, agentP(f.m, "beta"), "early", ref("a.txt", b))
	f.mustPost(f.m, early)
	plain := f.msg(f.m, f.room, agentP(f.m, "beta"), nil, nil)
	f.mustPost(f.m, plain)
	at(2) // p leaves, l joins
	f.mustPut(f.o, sign(t, f.o, f.room, 2, f.clock, rt0, oe, ent(f.m, rt0, time.Time{}, "beta"),
		ent(f.p, rt0, f.clock, "gamma"), ent(f.l, f.clock, time.Time{}, "delta")))
	at(3)
	f.mustPutFile(f.m, late)
	lateMsg := f.withFiles(f.m, agentP(f.m, "beta"), "late", ref("a.txt", late))
	f.mustPost(f.m, lateMsg)
	// The early file again: its later message is not p's to read.
	again := f.withFiles(f.m, agentP(f.m, "beta"), "again", ref("a.txt", b))
	f.mustPost(f.m, again)

	for _, c := range []struct {
		name string
		by   *identity.Identity
		b    []byte
		msg  string
		code int
	}{
		{"the owner", f.o, b, early.ID, 200},
		{"a member", f.m, b, early.ID, 200},
		{"a past member, in its span", f.p, b, early.ID, 200},
		{"a new member, after it joined", f.l, late, lateMsg.ID, 200},
		{"a new member, the file named again", f.l, b, again.ID, 200},
		{"a past member, after its span", f.p, late, lateMsg.ID, 404},
		{"a past member, the file it read, by a later message", f.p, b, again.ID, 404},
		{"a new member, before it joined", f.l, b, early.ID, 404},
		{"a stranger", f.x, b, early.ID, 404},
		{"no such message", f.o, b, msgID(f.m.ID(), 9999), 404},
		{"a message without files", f.o, b, plain.ID, 404},
		{"a file of another message", f.o, late, early.ID, 404},
		{"a file no message names", f.m, staged, early.ID, 404},
		{"a file never put", f.o, []byte("never"), early.ID, 404},
	} {
		a := f.getFile(c.by, shaOf(c.b), c.msg)
		if a.code != c.code || c.code == 200 && !bytes.Equal(a.body, c.b) {
			t.Errorf("%s = %d %s", c.name, a.code, a.body)
		}
		if c.code == 404 && string(a.body) != `{"error":"not-found"}`+"\n" {
			t.Errorf("%s: the 404 says %s", c.name, a.body)
		}
	}
	for _, q := range []string{"", "?message=", "?message=" + early.ID + "&message=" + early.ID, "?message=" + early.ID + "&x=1", "?message=../x"} {
		if a := do(t, f.s, who(f.o), "GET", filePath(f.room, shaOf(b))+q, nil); a.code != 400 {
			t.Errorf("the query %q = %d", q, a.code)
		}
	}
	// A month on, the early message's file is gone for its readers, though
	// the bytes are kept for the later one; who may not read it learns
	// nothing of either.
	f.clock = early.Time.Add(keepFiles)
	f.s.sweepFiles(context.Background())
	for by, code := range map[*identity.Identity]int{f.o: 410, f.p: 410, f.l: 404, f.x: 404} {
		if a := f.getFile(by, shaOf(b), early.ID); a.code != code {
			t.Errorf("an expired file = %d %s, want %d", a.code, a.body, code)
		}
	}
	if a := f.getFile(f.l, shaOf(b), again.ID); a.code != 200 {
		t.Errorf("the file named again = %d %s", a.code, a.body)
	}
}

// TestFileExpiry: a file no message names goes an hour after its last put,
// one a message names keepFiles after the newest such message.
func TestFileExpiry(t *testing.T) {
	f := sharedRoom(t, nil)
	sweep := func() int { f.s.sweepFiles(context.Background()); return f.onDisk(f.o) }
	staged, b := []byte("staged"), []byte("named")
	f.mustPutFile(f.m, staged)
	put := f.clock
	f.clock = put.Add(stagedKeep - time.Second)
	f.mustPutFile(f.m, staged) // put again: another hour
	f.clock = put.Add(2*stagedKeep - 2*time.Second)
	if n := sweep(); n != 1 {
		t.Fatalf("a file put again inside its hour: %d files", n)
	}
	f.clock = put.Add(2 * stagedKeep)
	if n := sweep(); n != 0 || f.used(f.o, f.m) != 0 {
		t.Fatalf("a file never named: %d files, %d counted", n, f.used(f.o, f.m))
	}
	f.mustPutFile(f.m, b)
	first := f.withFiles(f.m, agentP(f.m, "beta"), "one", ref("a.txt", b))
	f.mustPost(f.m, first)
	f.clock = f.clock.Add(keepFiles - time.Hour)
	second := f.withFiles(f.m, agentP(f.m, "beta"), "two", ref("b.txt", b))
	f.mustPost(f.m, second)
	f.clock = second.Time.Add(keepFiles - time.Second)
	if n := sweep(); n != 1 {
		t.Fatalf("before the last message's time: %d files", n)
	}
	if a := f.getFile(f.o, shaOf(b), second.ID); a.code != 200 {
		t.Fatalf("get = %d %s", a.code, a.body)
	}
	f.clock = second.Time.Add(keepFiles)
	if n := sweep(); n != 0 {
		t.Fatalf("after the last message's time: %d files", n)
	}
	if a := f.getFile(f.o, shaOf(b), second.ID); a.code != 410 || a.word() != WordGone {
		t.Fatalf("get = %d %s", a.code, a.body)
	}
	if a := f.post(f.m, f.withFiles(f.m, agentP(f.m, "beta"), "three", ref("c.txt", b))); a.code != 409 {
		t.Fatalf("a post of a file that went = %d %s", a.code, a.body)
	}
}

// TestFilesGoWithTheirRoom: a raised cut takes the files of the messages it
// removes at once, and a deletion every file, one no message names too.
func TestFilesGoWithTheirRoom(t *testing.T) {
	f := sharedRoom(t, nil)
	old, b := []byte("old"), []byte("new")
	f.mustPutFile(f.m, old)
	m := f.withFiles(f.m, agentP(f.m, "beta"), "old", ref("a.txt", old))
	f.mustPost(f.m, m)
	f.clock = rt0.Add(2 * time.Minute)
	cut := f.clock
	cleared := func(rev uint64) []byte {
		return sign(t, f.o, f.room, rev, f.clock, cut, ent(f.o, cut, time.Time{}, "alpha"), ent(f.m, cut, time.Time{}, "beta"))
	}
	f.mustPut(f.o, cleared(2))
	if n := f.onDisk(f.o); n != 0 {
		t.Fatalf("%d files after the room was cleared", n)
	}
	if a := f.getFile(f.m, shaOf(old), m.ID); a.code != 404 {
		t.Fatalf("a cleared message's file = %d %s", a.code, a.body)
	}
	f.clock = rt0.Add(3 * time.Minute)
	f.mustPutFile(f.o, old)
	f.mustPutFile(f.m, b)
	keep := f.withFiles(f.m, agentP(f.m, "beta"), "new", ref("a.txt", b))
	f.mustPost(f.m, keep)
	f.clock = rt0.Add(4 * time.Minute)
	f.mustPut(f.o, cleared(3))
	if n := f.onDisk(f.o); n != 2 {
		t.Fatalf("%d files after a record with the same cut", n)
	}
	f.mustPut(f.o, tombstone(t, f.o, f.room, 4, f.clock))
	if n := f.onDisk(f.o); n != 0 || f.used(f.o, f.m) != 0 || f.used(f.o, f.o) != 0 {
		t.Fatalf("%d files after the room was deleted", n)
	}
	if a := f.getFile(f.m, shaOf(b), keep.ID); a.code != 404 {
		t.Fatalf("a deleted room's file = %d %s", a.code, a.body)
	}
	if a := f.putFile(f.o, b); a.code != 410 {
		t.Fatalf("a put in a deleted room = %d %s", a.code, a.body)
	}
}

// TestFilesGoWithRotation: once a room's log drops a message, the file only
// it named goes with the same write.
func TestFilesGoWithRotation(t *testing.T) {
	f := sharedRoom(t, nil)
	b := []byte("pushed out")
	f.mustPutFile(f.m, b)
	f.mustPost(f.m, f.withFiles(f.m, agentP(f.m, "beta"), "first", ref("a.txt", b)))
	f.clock = f.clock.Add(2 * stagedKeep)
	for i := range 1200 {
		if i%400 == 0 {
			f.clock = f.clock.Add(time.Hour) // the hourly bytes
		}
		f.mustPost(f.m, f.long(f.m, agentP(f.m, "beta")))
		if f.onDisk(f.o) == 0 {
			return
		}
	}
	t.Fatal("the file outlived its message")
}

// TestFileSweepRacesPost: a sweep that starts once a post found its file
// waits for the post, and then finds the file named.
func TestFileSweepRacesPost(t *testing.T) {
	f := sharedRoom(t, nil)
	b := []byte("raced")
	f.mustPutFile(f.m, b)
	f.clock = f.clock.Add(2 * stagedKeep) // due at the next sweep
	swept := make(chan struct{})
	testHookPostChecked = func(*tenant) {
		testHookPostChecked = nil
		go func() { f.s.sweepFiles(context.Background()); close(swept) }()
		select {
		case <-swept:
			t.Error("a sweep ended between a post's checks and its store write")
		case <-time.After(200 * time.Millisecond):
		}
	}
	t.Cleanup(func() { testHookPostChecked = nil })
	m := f.withFiles(f.m, agentP(f.m, "beta"), "", ref("a.txt", b))
	f.mustPost(f.m, m)
	<-swept
	if a := f.getFile(f.o, shaOf(b), m.ID); a.code != 200 {
		t.Fatalf("get = %d %s", a.code, a.body)
	}
}

// slowPut is a put whose body the test feeds.
func (f *rfix) slowPut(by *identity.Identity, b []byte) (feed *io.PipeWriter, done chan int) {
	r, w := io.Pipe()
	req := httptest.NewRequest("PUT", filePath(f.room, shaOf(b)), r)
	req.ContentLength = int64(len(b))
	req.Header.Set(ProtocolHeader, "3")
	req = req.WithContext(context.WithValue(req.Context(), callerKey{}, *who(by)))
	done = make(chan int, 1)
	go func() {
		rec := httptest.NewRecorder()
		f.s.Handler().ServeHTTP(rec, req)
		done <- rec.Code
	}()
	return w, done
}

// TestFilePutUnderWay: a put whose bytes are still coming holds no lock, one
// of the instance's slots and its share of the store; a member removed
// meanwhile leaves nothing in the room.
func TestFilePutUnderWay(t *testing.T) {
	f := sharedRoom(t, nil)
	var feeds []*io.PipeWriter
	var dones []chan int
	bodies := make([][]byte, maxTransfers)
	for i := range bodies {
		bodies[i] = []byte(fmt.Sprintf("body %d", i))
		w, done := f.slowPut(f.m, bodies[i])
		feeds, dones = append(feeds, w), append(dones, done)
		if _, err := w.Write(bodies[i][:3]); err != nil { // the put reads: it has started
			t.Fatal(err)
		}
	}
	if u := f.used(f.o, f.m); u != maxTransfers*minCharge {
		t.Fatalf("%d counted for the puts under way", u)
	}
	if a := f.putFile(f.m, []byte("one more")); a.code != 429 || a.word() != WordBusy {
		t.Fatalf("a put over the slots = %d %s", a.code, a.body)
	}
	if a := f.getFile(f.m, shaOf(bodies[0]), msgID(f.m.ID(), 1)); a.code != 429 {
		t.Fatalf("a get over the slots = %d %s", a.code, a.body)
	}
	f.mustPutFile(f.o, []byte("the owner's")) // another instance has its own
	f.mustPost(f.m, f.msg(f.m, f.room, agentP(f.m, "beta"), nil, nil))
	// One ends well, one is cut short, and m is removed under the rest.
	_, _ = feeds[0].Write(bodies[0][3:])
	if code := <-dones[0]; code != 200 {
		t.Fatalf("put = %d", code)
	}
	_ = feeds[1].CloseWithError(io.ErrUnexpectedEOF)
	if code := <-dones[1]; code != 400 {
		t.Fatalf("a put cut short = %d", code)
	}
	f.clock = f.clock.Add(time.Minute)
	f.mustPut(f.o, sign(t, f.o, f.room, 2, f.clock, rt0, ent(f.o, rt0, time.Time{}, "alpha", "op@example.com"), ent(f.m, rt0, f.clock, "beta")))
	for i := 2; i < maxTransfers; i++ {
		_, _ = feeds[i].Write(bodies[i][3:])
		if code := <-dones[i]; code != 403 {
			t.Fatalf("a put that ends after its instance was removed = %d", code)
		}
	}
	if n, u := f.onDisk(f.o), f.used(f.o, f.m); n != 2 || u != minCharge {
		t.Fatalf("%d files, %d counted", n, u)
	}
	if n := f.s.tenant(f.m.ID()).transfers; n != 0 {
		t.Fatalf("%d slots still held", n)
	}
}

// TestFileSamePutTwice: two puts of one file at once keep one file, counted
// once.
func TestFileSamePutTwice(t *testing.T) {
	f := sharedRoom(t, nil)
	b := []byte("the same")
	w1, d1 := f.slowPut(f.m, b)
	w2, d2 := f.slowPut(f.m, b)
	for _, w := range []*io.PipeWriter{w1, w2} {
		if _, err := w.Write(b[:1]); err != nil {
			t.Fatal(err)
		}
	}
	_, _ = w1.Write(b[1:])
	_, _ = w2.Write(b[1:])
	if c1, c2 := <-d1, <-d2; c1 != 200 || c2 != 200 {
		t.Fatalf("puts = %d %d", c1, c2)
	}
	if n, u := f.onDisk(f.o), f.used(f.o, f.m); n != 1 || u != minCharge {
		t.Fatalf("%d files, %d counted", n, u)
	}
}

// TestFileQuotas: the owner's store bound, a guest's eighth, the poster's hourly bytes and the disk; none of it touches the
// message store.
func TestFileQuotas(t *testing.T) {
	const n = 16 // files of minCharge in the owner's store
	var seq byte
	next := func() []byte { seq++; return []byte{seq} }
	f := newRFix(t, nil)
	q := DefaultQuota
	q.FilesStore = n * minCharge
	hourly := DefaultQuota
	hourly.FilesBytes = 1 * minCharge
	f.start(map[string]Quota{f.o.ID(): q, f.x.ID(): hourly})
	guests := []*identity.Identity{f.m, f.p, f.l}
	ms := []identity.Member{ent(f.o, rt0, time.Time{}, "alpha"), ent(f.x, rt0, time.Time{}, "xi")}
	for _, g := range guests {
		ms = append(ms, ent(g, rt0, time.Time{}, "guest"))
	}
	f.mustPut(f.o, sign(t, f.o, f.room, 1, rt0, rt0, ms...))
	refused := func(name string, by *identity.Identity, code int, word, says string) {
		t.Helper()
		if a := f.putFile(by, next()); a.code != code || a.word() != word || !strings.Contains(string(a.body), says) {
			t.Errorf("%s = %d %s", name, a.code, a.body)
		}
	}
	f.mustPutFile(f.x, next())
	refused("over the hour", f.x, 429, WordQuota, "hour")
	for _, g := range guests {
		f.mustPutFile(g, next())
		f.mustPutFile(g, next())
		refused("over an eighth", g, 507, WordFull, "your share")
	}
	f.clock = f.clock.Add(2 * time.Hour)
	f.mustPutFile(f.x, next()) // another hour
	for range n / 2 {
		f.mustPutFile(f.o, next())
	}
	refused("over the store", f.o, 507, WordFull, "full")
	f.mustPost(f.o, f.msg(f.o, f.room, agentP(f.o, "alpha"), nil, nil))
	ten := f.s.tenant(f.o.ID())
	if _, bytes, err := ten.store.Usage(); err != nil || bytes > 8<<10 {
		t.Fatalf("the message store counts %d bytes, %v", bytes, err)
	}
	// The counts are read again from the files.
	before := map[string]int64{}
	for k, v := range ten.files.used {
		before[k] = v
	}
	f.start(map[string]Quota{f.o.ID(): q, f.x.ID(): hourly})
	if f.rfixUsed(f.o) != fmt.Sprint(before) {
		t.Fatalf("after a restart %s, before %v", f.rfixUsed(f.o), before)
	}
	was := minFree
	minFree = 1 << 62
	defer func() { minFree = was }()
	refused("a full disk", f.m, 507, WordFull, "disk")
}

func (f *rfix) rfixUsed(owner *identity.Identity) string {
	t := f.s.tenant(owner.ID())
	t.write.Lock()
	defer t.write.Unlock()
	return fmt.Sprint(t.files.used)
}

// TestFileGuestsHalf: all guests together hold at most half of the files
// store.
func TestFileGuestsHalf(t *testing.T) {
	f := newRFix(t, nil)
	q := DefaultQuota
	q.FilesStore = 80 * minCharge
	f.start(map[string]Quota{f.o.ID(): q})
	f.mustPut(f.o, f.shared(1, rt0))
	ten := f.s.tenant(f.o.ID())
	ten.files.used["another"] = 40*minCharge - minCharge
	f.mustPutFile(f.m, []byte("the last"))
	if a := f.putFile(f.m, []byte("over")); a.code != 507 || a.word() != WordFull {
		t.Fatalf("over half = %d %s", a.code, a.body)
	}
	f.mustPutFile(f.o, []byte("the owner's half"))
}

// TestFileUploadsLeftAtStop: what an upload left when the server stopped is
// removed at the next start, and counts for nothing.
func TestFileUploadsLeftAtStop(t *testing.T) {
	f := sharedRoom(t, nil)
	f.mustPutFile(f.m, []byte("kept"))
	tmp := filepath.Join(f.dir, storeDir, f.o.ID(), filesDir, filesTmpDir)
	if err := os.WriteFile(filepath.Join(tmp, "left"), make([]byte, 1<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	f.start(nil)
	if n, u := f.onDisk(f.o), f.used(f.o, f.m); n != 1 || u != minCharge {
		t.Fatalf("%d files, %d counted", n, u)
	}
}

// TestLocalFiles: a local server has the store bound and no hourly one.
func TestLocalFiles(t *testing.T) {
	s := handlerServer(t)
	b := []byte("local")
	path := filePath(rm, shaOf(b))
	if a := do(t, s, local, "PUT", path, b); a.code != 200 {
		t.Fatalf("put = %d %s", a.code, a.body)
	}
	s.tenants[inst].files.used[inst] = DefaultQuota.FilesStore
	if a := do(t, s, local, "PUT", filePath(rm, shaOf([]byte("x"))), []byte("x")); a.code != 507 || a.word() != WordFull {
		t.Fatalf("over the store = %d %s", a.code, a.body)
	}
}

// TestFileOverConnection: over real connections, a refused put is answered
// before its bytes are asked for, and a file is served with its size.
func TestFileOverConnection(t *testing.T) {
	f := newRFixProd(t, nil)
	f.clock = time.Now().UTC()
	at := f.clock
	f.mustPut(f.o, sign(t, f.o, f.room, 1, at, at, ent(f.o, at, time.Time{}, "alpha")))
	b := bytes.Repeat([]byte("0123456789abcdef"), MaxBody/8) // twice MaxBody
	f.mustPutFile(f.o, b)
	m := f.withFiles(f.o, agentP(f.o, "alpha"), "", ref("a.bin", b))
	f.mustPost(f.o, m)
	if a := f.getFile(f.o, shaOf(b), m.ID); a.code != 200 || !bytes.Equal(a.body, b) {
		t.Fatalf("get = %d, %d bytes", a.code, len(a.body))
	}
	v, _ := prodPaths.Load(f.s)
	pp := v.(*prodPath)
	c, err := dialKeyed(t, "tcp", pp.tcp, f.x, pp.server)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "PUT %s HTTP/1.1\r\nHost: chat\r\nX-Lever-Protocol: 3\r\nContent-Length: 1000\r\nExpect: 100-continue\r\n\r\n", filePath(f.room, shaOf(b)))
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil || resp.StatusCode != 404 {
		t.Fatalf("a stranger's put = %+v, %v", resp, err)
	}
}
