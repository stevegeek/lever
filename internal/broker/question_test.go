package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/jail"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/wire"
)

// asking makes the fake runtime refuse every paste as the real one does over
// a question, until the returned function answers it.
func (f queueFixture) asking(t *testing.T) (answer func()) {
	t.Helper()
	set := func(asks bool) {
		f.rt.mu.Lock()
		defer f.rt.mu.Unlock()
		f.rt.sendErr = nil
		if asks {
			f.rt.sendErr = fmt.Errorf("podmanrt: message to scratch: %w", agentrt.ErrQuestion)
		}
	}
	set(true)
	f.b.asksQuestion = func(context.Context, string) (bool, error) {
		f.rt.mu.Lock()
		defer f.rt.mu.Unlock()
		return f.rt.sendErr != nil, nil
	}
	return func() { set(false) }
}

func (f queueFixture) tries(slug string) int {
	f.rt.mu.Lock()
	defer f.rt.mu.Unlock()
	n := 0
	for _, m := range f.rt.sent {
		if m.To == "agent:"+slug {
			n++
		}
	}
	return n
}

// A message sent while a question is on the agent's screen waits, with every
// later one behind it, and goes out once the question is answered.
func TestQuestionHoldsMessages(t *testing.T) {
	f := queueBroker(t, "running")
	answer := f.asking(t)
	resp, _ := f.send(t, "manager", `{"to":"scratch","body":"one"}`)
	mustOK(t, resp, "send")
	settle(f.b)
	if got := f.queued(t, "scratch"); len(got) != 1 || got[0].Body != "one" {
		t.Fatalf("after the refused paste: queued %+v", got)
	}
	// The second is not tried at all.
	resp, res := f.send(t, "manager", `{"to":"scratch","body":"two","wake":true}`)
	mustOK(t, resp, "second")
	if !res.Queued || res.Phase != PhaseQuestionToken || res.Waking || res.Waiting != 2 {
		t.Fatalf("second answer %+v", res)
	}
	f.b.queuePass(context.Background())
	settle(f.b)
	if n := f.tries("scratch"); n != 1 || f.b.queue.count("scratch") != 2 {
		t.Fatalf("while the question waits: %d tries, %d queued", n, f.b.queue.count("scratch"))
	}
	rec := httpGet(t, http.HandlerFunc(f.b.handleOperatorAgentsState), PathOperatorAgentsState)
	var states []AgentState
	if err := json.Unmarshal(rec.Body.Bytes(), &states); err != nil {
		t.Fatal(err)
	}
	for _, s := range states {
		if s.Question != (s.Name == "scratch") {
			t.Fatalf("states %+v", states)
		}
	}

	answer()
	f.b.queuePass(context.Background())
	f.b.queueJobs.Wait()
	var got []string
	for _, m := range f.rt.sent[1:] {
		if m.To == "agent:scratch" {
			got = append(got, m.Body[strings.LastIndex(m.Body, "\n")+1:])
			if !strings.Contains(m.Body, "queued while you were at a question in your terminal") {
				t.Errorf("no word of the wait: %q", m.Body)
			}
		}
	}
	if fmt.Sprint(got) != "[one two]" || f.b.queue.count("scratch") != 0 || f.b.questions.has("scratch") {
		t.Fatalf("after the answer: %q, %d queued", got, f.b.queue.count("scratch"))
	}
}

// The queue's own send meets a question the broker did not know of (a
// restart): the message goes back to its place.
func TestQuestionAtAQueuedSend(t *testing.T) {
	f := queueBroker(t, "suspended")
	resp, _ := f.send(t, "manager", `{"to":"scratch","body":"x"}`)
	mustOK(t, resp, "send")
	f.setPhase("scratch", "running")
	answer := f.asking(t)
	for range 2 {
		f.b.queuePass(context.Background())
		if f.b.queue.count("scratch") != 1 || f.tries("scratch") != 1 {
			t.Fatalf("%d queued, %d tries", f.b.queue.count("scratch"), f.tries("scratch"))
		}
	}
	answer()
	f.b.queuePass(context.Background())
	if f.b.queue.count("scratch") != 0 || f.tries("scratch") != 2 {
		t.Fatalf("after the answer: %d queued, %d tries", f.b.queue.count("scratch"), f.tries("scratch"))
	}
}

func TestQuestionHoldsAnOperatorNote(t *testing.T) {
	f := queueBroker(t, "running")
	f.asking(t)
	for i := range 2 { // found at the paste, then known
		rec := postNote(t, f.b, `{"to":"scratch","body":"n"}`)
		var res wire.OperatorNoteResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || !res.Queued || res.Phase != PhaseQuestionToken || res.Waiting != i+1 {
			t.Fatalf("note %d: %d %s", i, rec.Code, rec.Body)
		}
	}
	if f.tries("scratch") != 1 {
		t.Fatalf("%d tries", f.tries("scratch"))
	}
}

// Without a queue nothing can wait: the send fails, and no state is kept
// that no pass would end.
func TestQuestionWithNoQueue(t *testing.T) {
	f := queueBroker(t, "running", func(c *Config) { c.MessageQueue = MessageQueueConfig{} })
	f.asking(t)
	rec := postNote(t, f.b, `{"to":"scratch","body":"n"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "a question waits") || f.b.questions.has("scratch") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

// A room post is queued, its state saying so; a contact's is not, by the
// rule that a contact's post never waits.
func TestQuestionHoldsARoomPost(t *testing.T) {
	f := roomBroker(t, "running")
	f.asking(t)
	code, ans := f.postAs(t, "op@x", "room:core", "@scratch hello", "k1", false)
	if code != http.StatusCreated {
		t.Fatalf("post: %d", code)
	}
	settle(f.b)
	if st := f.stored(t, "room:core", ans.Message.ID); st["scratch"] != msgstore.StateQueued || f.b.queue.count("scratch") != 1 {
		t.Fatalf("states %v, %d queued", st, f.b.queue.count("scratch"))
	}
}

func TestCheckQuestionsWhenTheScreenCannotBeRead(t *testing.T) {
	f := queueBroker(t, "running")
	f.b.setQuestion("scratch", true)
	for _, c := range []struct {
		err  error
		kept bool
	}{{errors.New("timed out"), true}, {fmt.Errorf("x: %w", jail.ErrNotRunning), false}} {
		f.b.asksQuestion = func(context.Context, string) (bool, error) { return false, c.err }
		f.b.checkQuestions(context.Background())
		if f.b.questions.has("scratch") != c.kept {
			t.Fatalf("%v: kept %v", c.err, !c.kept)
		}
	}
}

// A pinned operator's message from another instance waits as a local
// operator's does.
func TestQuestionHoldsARemoteOperator(t *testing.T) {
	x := newJoinFx(t, JoinPolicy{Agents: []string{"worker"}, Operators: []string{opLogin}, MaxRooms: 16})
	ctx := context.Background()
	a := x.start()
	remote := x.remoteRoom(t, a)
	a.b.recRooms.joinPass(ctx)
	a.b.roomsFeedPass(ctx)
	a.rt.hook = func(context.Context, agentrt.MsgOpts) error { return agentrt.ErrQuestion }
	x.post(t, opLogin, remote, "are you there?", "k1")
	a.b.roomsFeedPass(ctx)
	settle(a.b)
	if st := x.workerState(t, remote, "are you there?"); st != msgstore.StateQueued || a.b.queue.count("worker") != 1 {
		t.Fatalf("state %q, %d queued", st, a.b.queue.count("worker"))
	}
}

// A contact's post meets the question at the paste: skipped, never queued.
func TestQuestionSkipsAContactsPost(t *testing.T) {
	f := roomBroker(t, "running", func(c *Config) { c.Chat.ContactSession = func(string) error { return nil } })
	f.asking(t)
	code, ans := f.postAs(t, "c@x", "room:club", "@scratch hello", "k1", false)
	if code != http.StatusCreated {
		t.Fatalf("post: %d", code)
	}
	if st := f.stored(t, "room:club", ans.Message.ID); st["scratch"] != msgstore.StateSkipped || f.b.queue.count("scratch") != 0 {
		t.Fatalf("states %v, %d queued", st, f.b.queue.count("scratch"))
	}
}
