package remoteproxy

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// questionEnv is a trigger env whose agents' and rooms' states the test sets.
type questionEnv struct {
	*triggerEnv
	recs map[string]AgentRecord
	err  error
	seen map[string]map[string]bool
}

const farInstance = "33333333-3333-4444-8555-666666666666"

const farRoom = farInstance + ".r00000000000000000000000000000001"

func newQuestionEnv(t *testing.T) *questionEnv {
	t.Helper()
	e := &questionEnv{recs: map[string]AgentRecord{}}
	e.triggerEnv = newTriggerEnv(t, func(c *Config) {
		c.AgentRecords = func(context.Context) (map[string]AgentRecord, error) { return e.recs, e.err }
	})
	e.p.store.Add(chatOp, sub("op"))
	e.p.store.Add("c@x", sub("contact"))
	return e
}

func (e *questionEnv) asks(agent string, on bool) {
	e.recs[agent] = AgentRecord{Phase: "running", Activity: "working", Question: on}
}

// pass is one read, a minute after the last.
func (e *questionEnv) pass() []string {
	e.now = e.now.Add(pushEvery + time.Second)
	return e.soon()
}

func (e *questionEnv) soon() []string {
	e.seen = e.p.questionPass(context.Background(), e.seen)
	e.fs.mu.Lock()
	defer e.fs.mu.Unlock()
	out := e.fs.sent
	e.fs.sent = nil
	return out
}

func wantPush(t *testing.T, what string, got []string, room, agent string) {
	t.Helper()
	wantPushKind(t, what, got, room, agent, "question")
}

func wantPushKind(t *testing.T, what string, got []string, room, agent, kind string) {
	t.Helper()
	want := fmt.Sprintf(`/op {"v":1,"room":"%s","agent":"%s","kind":"%s"}`, room, agent, kind)
	if len(got) != 1 || !strings.HasSuffix(got[0], want) {
		t.Fatalf("%s: sent %v", what, got)
	}
}

func wantNone(t *testing.T, what string, got []string) {
	t.Helper()
	if len(got) != 0 {
		t.Fatalf("%s: sent %v", what, got)
	}
}

// One push for each question, to operators only, that opens the chat with the
// agent; none for what waited before the proxy started.
func TestQuestionPush(t *testing.T) {
	e := newQuestionEnv(t)
	e.asks("w1", true)
	wantNone(t, "a question from before the start", e.pass())
	e.asks("w1", false)
	wantNone(t, "answered", e.pass())
	e.asks("w1", true)
	wantPush(t, "a new question", e.pass(), roomOpW1, "w1")
	wantNone(t, "the same question", e.pass())

	// A failed read of the states, or of the rooms, forgets nothing.
	e.err = errors.New("the broker restarts")
	wantNone(t, "no states", e.pass())
	e.err = nil
	e.chat.roomsErr = errors.New("the broker restarts")
	wantNone(t, "no rooms", e.pass())
	e.chat.roomsErr = nil
	wantNone(t, "after the failed reads", e.pass())
	current := e.g.cfg.LoginCurrent
	e.g.cfg.LoginCurrent = func(string) error { return errors.New("half-written") }
	wantNone(t, "no grants", e.pass())
	e.g.cfg.LoginCurrent = current
	wantNone(t, "after the failed read of the grants", e.pass())

	// A second question within the minute is told once the minute is over.
	e.asks("w1", false)
	e.pass()
	e.asks("w1", true)
	wantPush(t, "the next question", e.pass(), roomOpW1, "w1")
	e.asks("w1", false)
	e.soon()
	e.asks("w1", true)
	wantNone(t, "within the minute", e.soon())
	wantPush(t, "after the minute", e.pass(), roomOpW1, "w1")
}

// An agent of another instance, by the state that instance gives.
func TestQuestionPushOfAnotherInstance(t *testing.T) {
	e := newQuestionEnv(t)
	state := func(s string) {
		e.chat.mu.Lock()
		defer e.chat.mu.Unlock()
		e.chat.rooms[chatOp] = []ChatRoom{{ID: farRoom, Name: "hub-3333333333334444-00000000000000000000000000000001", Shape: "group", Source: "hub", CanPost: true,
			Members: []ChatMember{{Kind: "agent", Name: "builder", Instance: farInstance, State: s}, {Kind: "user", Handle: "op", Login: chatOp}}}}
	}
	state("idle")
	e.pass()
	state("question")
	// The list of foreign rooms (setForeign) does not hold it yet.
	wantNone(t, "a room the login never opened", e.pass())
	e.p.setForeign(chatOp, map[string]bool{farRoom: true})
	e.open(chatOp, farRoom)
	wantPush(t, "once opened", e.pass(), farRoom, "builder")
	state("unreachable")
	wantNone(t, "out of reach", e.pass())
	state("question")
	wantNone(t, "back with the same question", e.pass())
	state("working")
	e.pass()
	state("question")
	wantPush(t, "a new question", e.pass(), farRoom, "builder")

	// The proxy starts before the states are there.
	e.seen = nil
	state("")
	e.pass()
	state("question")
	wantNone(t, "a question from before the start", e.pass())
	state("idle")
	e.pass()
	state("unreachable")
	e.pass()
	state("question")
	wantPush(t, "one asked while out of reach", e.pass(), farRoom, "builder")
	state("refused")
	wantPushKind(t, "its credential is refused", e.pass(), farRoom, "builder", "refused")
	state("asleep")
	wantNone(t, "asleep", e.pass())
	state("refused")
	wantNone(t, "awake with the same refusal", e.pass())
}

// One push when the model API starts to refuse the credential, and none for
// a question it hid that was told of before.
func TestRefusedPush(t *testing.T) {
	e := newQuestionEnv(t)
	is := func(question, refused bool) {
		e.recs["w1"] = AgentRecord{Phase: "running", Question: question, Refused: refused}
	}
	is(false, false)
	e.pass()
	is(false, true)
	wantPushKind(t, "refused", e.pass(), roomOpW1, "w1", "refused")
	wantNone(t, "still refused", e.pass())
	is(false, false)
	wantNone(t, "works again", e.pass())
	is(true, false)
	wantPush(t, "a question", e.pass(), roomOpW1, "w1")
	is(true, true)
	wantPushKind(t, "refused with a question open", e.pass(), roomOpW1, "w1", "refused")
	is(true, false)
	wantNone(t, "the same question again", e.pass())

	// A manager that starts again with the same refusal is not told of again.
	is(false, true)
	wantPushKind(t, "refused again", e.pass(), roomOpW1, "w1", "refused")
	for _, phase := range []string{"suspended", "stopped", "starting", "error"} {
		e.recs["w1"] = AgentRecord{Phase: phase}
		wantNone(t, phase, e.pass())
	}
	is(false, true)
	wantNone(t, "started again", e.pass())
	e.seen = nil
	e.recs["w1"] = AgentRecord{Phase: "suspended"}
	wantNone(t, "first seen asleep", e.pass())
	is(false, true)
	wantPushKind(t, "refused after its start", e.pass(), roomOpW1, "w1", "refused")

	e.seen = nil
	wantNone(t, "a refusal from before the start", e.pass())
}

// A spawned agent with a question gets that push, not the "waiting" one too.
func TestQuestionPushReplacesTheWaitingPush(t *testing.T) {
	e := newWaitingEnv(t)
	e.g.cfg.AgentRecords = func(context.Context) (map[string]AgentRecord, error) {
		return map[string]AgentRecord{"s-abc234": {Phase: "running", Question: true}}, nil
	}
	seen := e.p.waitingPass(context.Background(), nil)
	e.set(spawnedAt("s-abc234", t0))
	seen = e.p.waitingPass(context.Background(), seen)
	if s := e.sent(); len(s) != 0 || seen["s-abc234"].IsZero() {
		t.Fatalf("sent %v, seen %v", s, seen)
	}
}

// A contact is not told that the credential is refused: neither by a push,
// nor by the agent list, nor by another instance's agent in its rooms.
func TestContactsAreNotToldOfARefusal(t *testing.T) {
	e := newQuestionEnv(t)
	far := []ChatRoom{{ID: farRoom, Name: "joint", Shape: "group", Source: "hub", CanPost: true,
		Members: []ChatMember{{Kind: "agent", Name: "builder", Instance: farInstance, State: "refused"}}}}
	e.chat.rooms["c@x"], e.chat.rooms[chatOp] = far, far
	for _, a := range []string{"boss", "w1", "w2"} {
		e.recs[a] = AgentRecord{Phase: "running", Refused: true}
	}
	for login, told := range map[string]bool{chatOp: true, "c@x": false} {
		for _, path := range []string{"/lever/api/agents", "/lever/api/rooms"} {
			rw := chatDo(e.g, login, "GET", path)
			if rw.Code != 200 || strings.Contains(rw.Body.String(), `"refused"`) != told {
				t.Errorf("%s of %s: %d %s", path, login, rw.Code, rw.Body)
			}
		}
	}
	e.open("c@x", farRoom)
	e.seen = map[string]map[string]bool{"c@x": {}, chatOp: {}}
	for _, s := range e.pass() {
		if strings.HasPrefix(s, "/contact ") {
			t.Errorf("a contact's device got %s", s)
		}
	}
}
