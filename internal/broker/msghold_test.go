package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/wire"
)

var errHeldForTest = fmt.Errorf("scion message agent:scratch: %w", agentrt.ErrMessageHeld)

// A send the hub held (the recipient was suspended between the phase read and
// the paste) is the hub's to deliver: it is marked delivered, is not put in
// the broker's queue as well, and stays verifiable.
func TestMsgSendHeldByTheHub(t *testing.T) {
	f := queueBroker(t, "running")
	f.rt.sendErr = errHeldForTest
	resp, res := f.send(t, "manager", `{"to":"scratch","body":"go"}`)
	mustOK(t, resp, "send")
	settle(f.b)
	if !res.OK || res.Queued {
		t.Fatalf("answer %+v; want ok", res)
	}
	if n := f.b.queue.count("scratch"); n != 0 {
		t.Fatalf("%d queued: a held message queued here too would be delivered twice", n)
	}
	if len(f.rt.sent) != 1 {
		t.Fatalf("sends %d, want 1", len(f.rt.sent))
	}
	ref := refOf(t, f.rt.sent[0].Body)
	if s := recorded(t, f.sentDir, "scratch", ref); !s.OK {
		t.Fatalf("record %+v; a held send is recorded as made, so it verifies when it arrives", s)
	}
	if !strings.Contains(f.audit.String(), "allow") {
		t.Fatalf("audit: %s", f.audit)
	}
}

// Any other send error fails the recipient, and the sender is told.
func TestMsgSendErrorIsNotHeld(t *testing.T) {
	f := queueBroker(t, "running")
	f.rt.sendErr = fmt.Errorf("scion message: %w", errHeldLookalike)
	rec := callWorker(t, f.b, wire.PathMsgSend, `{"to":"scratch","body":"go"}`, "manager")
	settle(f.b)
	if rec.Code != 200 || !strings.Contains(f.audit.String(), "delivery=failed") {
		t.Fatalf("%d %s, audit %s", rec.Code, rec.Body, f.audit)
	}
}

var errHeldLookalike = fmt.Errorf("%s", agentrt.ErrMessageHeld.Error())

func TestOperatorNoteHeldByTheHub(t *testing.T) {
	b, rt, _ := sentBroker(t, false)
	rt.sendErr = errHeldForTest
	rec := postNote(t, b, `{"to":"scratch","body":"check in"}`)
	var res wire.OperatorNoteResponse
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &res) != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if !res.Queued || !res.Held || res.ID == "" || res.Note == "" {
		t.Fatalf("answer %+v; want queued and held, with the ref and the note", res)
	}
}

// heldMsgRuntime has the hub hold every message to holdTo and suspends the
// recipient, as a suspend that lands between the drain's phase read and its
// send does.
type heldMsgRuntime struct {
	*fakeMsgRuntime
	holdTo string
	after  func()
}

func (f *heldMsgRuntime) Message(ctx context.Context, o agentrt.MsgOpts) error {
	if o.To != f.holdTo {
		return f.fakeMsgRuntime.Message(ctx, o)
	}
	f.fakeMsgRuntime.mu.Lock()
	f.fakeMsgRuntime.sent = append(f.fakeMsgRuntime.sent, o)
	f.fakeMsgRuntime.mu.Unlock()
	f.after()
	return errHeldForTest
}

// A queued message the hub held is out of the broker's queue (the hub
// delivers it), is not reported as lost, and the drain stops: the messages
// behind it wait here for the next run.
func TestQueueDrainHeldByTheHub(t *testing.T) {
	f := queueBroker(t, "suspended")
	for _, body := range []string{"a", "b"} {
		resp, _ := f.send(t, "manager", `{"to":"scratch","body":"`+body+`"}`)
		mustOK(t, resp, body)
	}
	f.setPhase("scratch", "running")
	f.b.runtime = &heldMsgRuntime{fakeMsgRuntime: f.rt, holdTo: "agent:scratch", after: func() { f.setPhase("scratch", "suspended") }}
	f.b.deliverQueued(context.Background(), "scratch")
	f.b.queueJobs.Wait()
	got := f.queued(t, "scratch")
	if len(got) != 1 || got[0].Body != "b" {
		t.Fatalf("queued %+v, want only b", got)
	}
	tries := 0
	for _, m := range f.rt.sent {
		if m.To == "agent:scratch" {
			tries++
		}
		if strings.Contains(m.Body, "may or may not have arrived") {
			t.Fatalf("the sender was told a held message may be lost: %q", m.Body)
		}
	}
	if tries != 1 {
		t.Fatalf("%d sends to scratch, want 1", tries)
	}
	if !strings.Contains(f.audit.String(), "held (the recipient stopped running)") {
		t.Fatalf("audit lacks the hold: %s", f.audit)
	}
}
