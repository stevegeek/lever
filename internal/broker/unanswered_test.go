package broker

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
)

// An agent at its prompt that reports nothing after a delivery is named
// once in the audit log and to doctor, until it reports or stops.
func TestUnansweredDelivery(t *testing.T) {
	b, _, buf, now := statusBroker(t)
	agent := agentrt.Agent{Slug: "worker", Phase: "running", Activity: agentrt.ActivityWaitingForInput, ContainerStatus: "running", StartedAt: now.Add(-time.Hour)}
	pass := func(after time.Duration) int {
		*now = now.Add(after)
		b.checkUnanswered([]agentrt.Agent{agent})
		return len(b.pastes.list())
	}
	paste := func() {
		t.Helper()
		if err := b.paste(context.Background(), "worker", agentrt.MsgOpts{To: "agent:worker", Body: "hi"}); err != nil {
			t.Fatal(err)
		}
	}
	report := func(body string) {
		t.Helper()
		if rec := postStatus(t, b, body, "worker"); rec.Code != 204 {
			t.Fatalf("%s: %d", body, rec.Code)
		}
	}
	said := func() int { return strings.Count(buf.String(), "shown no reaction") }

	first := *now
	paste()
	if pass(2*time.Minute) != 0 {
		t.Fatal("named too soon")
	}
	paste() // a second message does not start the wait again
	if pass(time.Minute) != 1 || said() != 1 || !b.pastes.list()[0].Since.Equal(first) {
		t.Fatalf("after 3 minutes: %+v, said %d times", b.pastes.list(), said())
	}
	if pass(time.Hour) != 1 || said() != 1 {
		t.Fatalf("an hour on: %+v, said %d times", b.pastes.list(), said())
	}
	// Claude's notice that it waits is no reaction, nor is the start of the
	// session the message is for; a prompt is.
	for _, event := range []string{"notification", "session_start"} {
		report(`{"event":"` + event + `"}`)
		if pass(0) != 1 {
			t.Fatalf("%s counts as a reaction", event)
		}
	}
	for _, event := range []string{"prompt", "tool", "stop"} {
		report(`{"event":"` + event + `"}`)
		if len(b.pastes.list()) != 0 || pass(time.Hour) != 0 {
			t.Fatalf("%s does not count as a reaction", event)
		}
		paste()
		if pass(4*time.Minute) != 1 {
			t.Fatalf("after %s the next delivery is not watched", event)
		}
	}
	// A working agent is given its time; a stopped or restarted one is done.
	agent.Activity = agentrt.ActivityWorking
	if pass(time.Hour) != 0 {
		t.Fatal("a working agent is named")
	}
	agent.Activity = agentrt.ActivityIdle
	if pass(0) != 1 {
		t.Fatal("idle again, and not named")
	}
	agent.Activity = agentrt.ActivityBlocked
	if pass(0) != 1 {
		t.Fatal("an agent that waits for an answer is not named")
	}
	agent.StartedAt = *now
	if pass(time.Hour) != 0 {
		t.Fatal("a restarted agent is named")
	}
	paste()
	agent.Phase = "stopped"
	if pass(time.Hour) != 0 {
		t.Fatal("a stopped agent is named")
	}
}

// pasteFails fails every message with err.
type pasteFails struct {
	WorkerRuntime
	err error
}

func (f pasteFails) Message(context.Context, agentrt.MsgOpts) error { return f.err }

// A delivery that pasted nothing is not watched, and leaves an earlier one
// watched; one that may have pasted is.
func TestUnansweredFailedDelivery(t *testing.T) {
	b, _, _, now := statusBroker(t)
	real := b.runtime
	paste := func(err error) {
		b.runtime = real
		if err != nil {
			b.runtime = pasteFails{real, err}
		}
		_ = b.paste(context.Background(), "worker", agentrt.MsgOpts{To: "agent:worker", Body: "hi"})
	}
	watched := func() int {
		*now = now.Add(time.Hour)
		b.checkUnanswered([]agentrt.Agent{{Slug: "worker", Phase: "running", Activity: agentrt.ActivityIdle, ContainerStatus: "running"}})
		return len(b.pastes.list())
	}
	paste(agentrt.ErrNotDelivered)
	if watched() != 0 {
		t.Fatal("a message that was not pasted is watched")
	}
	paste(fmt.Errorf("x: %w", agentrt.ErrDeliveryUnknown))
	if watched() != 1 {
		t.Fatal("a message that may be in the input box is not watched")
	}
	b.pastes.answered("worker")
	paste(nil)
	paste(agentrt.ErrNotReady)
	if watched() != 1 {
		t.Fatal("a later failure forgot the first message")
	}
}
