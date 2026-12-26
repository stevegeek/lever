package chatserver

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/msgstore"
)

// A stored message to another instance's agent waits until that instance
// calls; the status tells the supervising instance.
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
	if w := waiting(); len(w) != 1 || w[f.m.ID()] != (Waiting{First: 25, Last: 5}) {
		t.Fatalf("waiting: %+v", w)
	}
	// Any call of the instance ends it, and a refused post starts none.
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
	if w := waiting(); len(w) != 1 || w[f.o.ID()] != (Waiting{}) {
		t.Fatalf("the other way: %+v", w)
	}
}
