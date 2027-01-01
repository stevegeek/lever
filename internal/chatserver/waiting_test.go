package chatserver

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/msgstore"
)

// A stored message to another instance's agent waits until that instance
// reads the room; the status tells the supervising instance, with when the
// instance last called.
func TestStatusWaiting(t *testing.T) {
	f := newRFixProd(t, nil)
	f.mustPut(f.o, f.shared(1, rt0))
	waiting := func() map[string]Waiting {
		t.Helper()
		a := do(t, f.s, who(f.h), "GET", "/v1/status", nil)
		var st Status
		if a.code != 200 || json.Unmarshal(a.body, &st) != nil {
			t.Fatalf("status = %d %s", a.code, a.body)
		}
		return st.Waiting
	}
	f.s.started = rt0 // the server's own clock starts before the test's
	f.clock = rt0.Add(time.Minute)
	alpha, beta := agentP(f.o, "alpha"), agentP(f.m, "beta")
	f.mustPost(f.o, f.msg(f.o, f.room, alpha, nil, nil))
	if w := waiting(); len(w) != 0 {
		t.Fatalf("a message to no agent waits: %+v", w)
	}
	to := func() msgstore.Message {
		return f.msg(f.o, f.room, alpha, []string{beta}, map[string]string{beta: msgstore.StatePending})
	}
	f.mustPost(f.o, to())
	f.clock = f.clock.Add(20 * time.Second)
	f.mustPost(f.o, to())
	f.clock = f.clock.Add(5 * time.Second)
	if w := waiting(); len(w) != 1 || w[f.m.ID()] != (Waiting{First: 25, Last: 5, Seen: 85}) {
		t.Fatalf("waiting: %+v", w)
	}
	// A hello is a call and reads nothing.
	if a := do(t, f.s, who(f.m), "GET", "/v1/hello", nil); a.code != 200 {
		t.Fatal(a.code)
	}
	f.clock = f.clock.Add(3 * time.Second)
	if w := waiting(); w[f.m.ID()] != (Waiting{First: 28, Last: 8, Seen: 3}) {
		t.Fatalf("after a hello: %+v", w)
	}
	// Reading the room ends it, and a refused post starts none.
	if _, a := f.history(f.m, f.room); a.code != 200 {
		t.Fatal(a.code)
	}
	bad := to()
	bad.Sig = "AAAA"
	if a := f.post(f.o, bad); a.code == 200 {
		t.Fatal("a bad signature was taken")
	}
	if w := waiting(); len(w) != 0 {
		t.Fatalf("after a call: %+v", w)
	}
	// Its own message to its own agent is no reason.
	f.mustPost(f.m, f.msg(f.m, f.room, beta, []string{alpha}, map[string]string{alpha: msgstore.StatePending}))
	w := waiting()
	if _, ok := w[f.o.ID()]; len(w) != 1 || !ok {
		t.Fatalf("the other way: %+v", w)
	}
	// Too old to deliver: it waits no more, nor when it is sent again.
	last := to()
	f.mustPost(f.o, last)
	f.clock = f.clock.Add(WaitKeep + time.Second)
	if w := waiting(); len(w) != 0 {
		t.Fatalf("after WaitKeep: %+v", w)
	}
	f.s.noteWaiting(*who(f.o), last)
	if w := waiting(); len(w) != 0 {
		t.Fatalf("an old row counts again: %+v", w)
	}
}
