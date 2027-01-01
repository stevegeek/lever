package chatserver

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/state"
)

// rotatable is an identity, and a function that gives it a new key under
// the same instance id, as lever identity rotate does: the server pins it
// again under the new key at its next start.
func rotatable(t *testing.T) (*identity.Identity, func() *identity.Identity) {
	t.Helper()
	dir := t.TempDir()
	iid, err := state.State{Dir: dir}.EnsureInstanceID()
	if err != nil {
		t.Fatal(err)
	}
	held, err := identity.Lock(identity.Dir(dir))
	if err != nil {
		t.Fatal(err)
	}
	id, err := identity.Create(held, iid)
	held.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	return id, func() *identity.Identity {
		t.Helper()
		nk, err := identity.Rotate(identity.Dir(dir), iid)
		if err != nil {
			t.Fatal(err)
		}
		return nk
	}
}

// TestRePinnedMember: a member whose instance id the server pins again
// under a new key has no view of a room whose record lists the old key:
// it does not list, get, read, post, mark or summarise it, even with a
// valid signature of the new key. Once the owner signs a record with the
// new key it does again.
func TestRePinnedMember(t *testing.T) {
	f := newRFix(t, nil)
	var rotate func() *identity.Identity
	f.m, rotate = rotatable(t)
	f.start(nil)
	oe := ent(f.o, rt0, time.Time{}, "alpha")
	f.mustPut(f.o, sign(t, f.o, f.room, 1, rt0, rt0, oe, ent(f.m, rt0, time.Time{}, "beta")))
	f.clock = rt0.Add(time.Minute)
	f.mustPost(f.m, f.text(f.m, "before", agentP(f.m, "beta"), nil))

	m2 := rotate()
	if m2.ID() != f.m.ID() || m2.PublicKey().Equal(f.m.PublicKey()) {
		t.Fatal("the rotation kept the key or changed the id")
	}
	// The member's own store is bound to its old key: its operator moves it
	// away (the server's refusal says so). The owner's store keeps the
	// record that lists the old key.
	own := filepath.Join(f.dir, storeDir, f.m.ID())
	if err := errors.Join(os.RemoveAll(own), os.Remove(own+".key")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	f.pins = []identity.Pin{f.o.Pin(), m2.Pin(), f.p.Pin(), f.l.Pin(), f.x.Pin()}
	f.start(nil)
	f.clock = rt0.Add(2 * time.Minute)

	mark := func() answer {
		return do(t, f.s, who(m2), "POST", "/v1/rooms/"+f.room+"/marks",
			Mark{Kind: MarkRead, Reader: agentP(m2, "beta"), Upto: msgID(f.m.ID(), 1)})
	}
	summary := func() map[string]Summary {
		a := do(t, f.s, who(m2), "POST", "/v1/summary", SummaryRequest{Reader: agentP(m2, "beta"), Rooms: []string{f.room}})
		var s SummaryAnswer
		if a.code != 200 || json.Unmarshal(a.body, &s) != nil {
			t.Fatalf("summary = %d %s", a.code, a.body)
		}
		return s.Rooms
	}

	if l, a := f.list(m2, f.o, ""); a.code != 200 || len(l.Rooms) != 0 {
		t.Fatalf("list = %d %s, want no room", a.code, a.body)
	}
	if a := do(t, f.s, who(m2), "GET", "/v1/rooms/"+f.room, nil); a.code != 404 {
		t.Fatalf("get = %d %s, want 404", a.code, a.body)
	}
	if _, a := f.history(m2, f.room); a.code != 404 {
		t.Fatalf("history = %d %s, want 404", a.code, a.body)
	}
	if a := f.post(m2, f.text(m2, "after", agentP(m2, "beta"), nil)); a.code != 404 {
		t.Fatalf("post = %d %s, want 404", a.code, a.body)
	}
	if a := mark(); a.code != 404 {
		t.Fatalf("mark = %d %s, want 404", a.code, a.body)
	}
	if s := summary(); len(s) != 0 {
		t.Fatalf("summary = %+v, want none", s)
	}

	// The owner signs the new key: the old key's span closes, the new one
	// opens.
	t3 := rt0.Add(3 * time.Minute)
	f.clock = t3
	me := ent(f.m, rt0, time.Time{}, "beta")
	me.Keys = []identity.KeySpan{
		{Key: f.m.PublicKey(), Span: identity.Span{Since: rt0, Until: t3}},
		{Key: m2.PublicKey(), Span: identity.Span{Since: t3}},
	}
	f.mustPut(f.o, sign(t, f.o, f.room, 2, t3, rt0, oe, me))
	f.clock = rt0.Add(4 * time.Minute)

	if l, a := f.list(m2, f.o, ""); a.code != 200 || len(l.Rooms) != 1 {
		t.Fatalf("list = %d %s, want the room", a.code, a.body)
	}
	if a := f.post(m2, f.text(m2, "after", agentP(m2, "beta"), nil)); a.code != 200 {
		t.Fatalf("post = %d %s", a.code, a.body)
	}
	got, a := f.history(m2, f.room)
	if a.code != 200 || len(got) != 2 || got[0] != "before" || got[1] != "after" {
		t.Fatalf("history = %d %q", a.code, got)
	}
	if a := mark(); a.code != 200 {
		t.Fatalf("mark = %d %s", a.code, a.body)
	}
	if s := summary(); len(s) != 1 {
		t.Fatalf("summary = %+v, want the room", s)
	}
}
