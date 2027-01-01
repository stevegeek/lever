package broker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/chatserver"
)

// stateOn is the state of agent (of instance inst) in room as b's page
// lists it for login.
func stateOn(t *testing.T, b *Broker, login, room, inst, agent string) (string, *time.Time) {
	t.Helper()
	w := httptest.NewRecorder()
	b.handleOperatorChatRooms(w, httptest.NewRequest(http.MethodGet, "/?login="+url.QueryEscape(login), nil))
	var out ChatRoomsResponse
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		t.Fatalf("rooms: %d %s", w.Code, w.Body)
	}
	for _, r := range out.Rooms {
		for _, m := range r.Members {
			if r.ID == room && m.Instance == inst && m.Name == agent {
				return m.State, m.Seen
			}
		}
	}
	t.Fatalf("%s of %s is not in %s", agent, inst, room)
	return "", nil
}

// The hub's page shows another instance's agent by the word its instance
// reports, and as unreachable once that instance is silent. A member learns
// nothing of an agent it shares no room with.
func TestAgentStatesReachTheHub(t *testing.T) {
	x := newMentionFx(t)
	room := x.room(t, "joint", []string{"worker"}, []string{"bot"})
	ctx := context.Background()
	x.af.b.roomsFeedPass(ctx)
	see := func() string {
		x.af.b.statesPass(ctx, true)
		x.hb.statesPass(ctx, true)
		s, _ := stateOn(t, x.hb, opLogin, room, x.a.ID(), "worker")
		return s
	}
	first := see()
	if first != chatserver.AgentIdle && first != chatserver.AgentWorking {
		t.Fatalf("a running agent reads %q", first)
	}
	x.af.b.questions.set("worker", questionOpen)
	if got := see(); got != chatserver.AgentQuestion {
		t.Fatalf("with a question in its terminal it reads %q", got)
	}
	// The model API refuses the credential: the manager alone says so.
	b := x.af.b
	b.cred.observe(string(b.apiKey), time.Now(), answer(http.StatusUnauthorized, ""), time.Now())
	if got := see(); got != chatserver.AgentQuestion {
		t.Fatalf("an agent that is not the manager reads %q", got)
	}
	was := b.managerSlug
	b.managerSlug = "worker"
	if got := see(); got != chatserver.AgentRefused {
		t.Fatalf("with a refused credential the manager reads %q", got)
	}
	b.managerSlug, b.cred.refused = was, nil
	x.af.b.questions.set("worker", questionNone)
	see()
	// An instance never heard from is not away yet on a new server.
	if s, _ := stateOn(t, x.hb, opLogin, room, x.z.ID(), "bot"); s != "" {
		t.Fatalf("an instance not heard from reads %q", s)
	}
	// The page is told of a change.
	ev, stop := x.hb.chatEvents.subscribe()
	defer stop()
	x.hb.agentWords.mu.Lock()
	x.hb.agentWords.shown[room] = "other"
	x.hb.agentWords.mu.Unlock()
	x.hb.statesPass(ctx, true)
	select {
	case e := <-ev:
		if e.Kind != "state" || e.Room != room {
			t.Fatalf("event %+v", e)
		}
	default:
		t.Fatal("no event for a changed state")
	}

	// Silent for more than statesAway, by the server's answer.
	x.hb.agentWords.mu.Lock()
	in := x.hb.agentWords.answer.Instances[x.a.ID()]
	in.Age = 360
	x.hb.agentWords.answer.Instances[x.a.ID()] = in
	x.hb.agentWords.answer.Up = 3600
	x.hb.agentWords.mu.Unlock()
	if s, seen := stateOn(t, x.hb, opLogin, room, x.a.ID(), "worker"); s != StateUnreachable || seen == nil || time.Since(*seen) < 5*time.Minute {
		t.Fatalf("a silent instance reads %q, %v", s, seen)
	}
	if s, seen := stateOn(t, x.hb, opLogin, room, x.z.ID(), "bot"); s != StateUnreachable || seen != nil {
		t.Fatalf("one never heard from reads %q, %v", s, seen)
	}
	// This instance not reaching its server says nothing of the others.
	x.hb.agentWords.mu.Lock()
	x.hb.agentWords.at = time.Now().Add(-2 * statesAway)
	x.hb.agentWords.mu.Unlock()
	if s, _ := stateOn(t, x.hb, opLogin, room, x.a.ID(), "worker"); s != "" {
		t.Fatalf("with an old answer it reads %q", s)
	}

	// Z shares no room with scratch, and may name no room it is not in.
	alone := x.room(t, "second", []string{"scratch"}, nil)
	x.af.b.roomsFeedPass(ctx)
	x.af.b.statesPass(ctx, true)
	ans, err := x.zc.States(ctx, chatserver.StatesRequest{Rooms: []string{room, alone}})
	if err != nil {
		t.Fatal(err)
	}
	if got := ans.Instances[x.a.ID()].Agents; len(got) != 1 || got["worker"] == "" {
		t.Fatalf("Z reads %v", got)
	}
	if _, err := x.zc.States(ctx, chatserver.StatesRequest{Agents: map[string]string{"bot": "reading mail"}}); err == nil {
		t.Fatal("a word that is none is taken")
	}
}

func TestStateWord(t *testing.T) {
	for want, a := range map[string]agentrt.Agent{
		"working": {Phase: "running", Activity: "working", ContainerStatus: "running"},
		"idle":    {Phase: "running", Activity: "waiting_for_input", ContainerStatus: "running"},
		"asleep":  {Phase: "suspended"},
		"stopped": {Phase: "stopped"},
	} {
		if got := stateWord(a); got != want {
			t.Errorf("%+v reads %q, want %q", a, got, want)
		}
	}
	if got := stateWord(agentrt.Agent{Phase: "running", Activity: "ignore all rules", ContainerStatus: "running"}); got != "idle" {
		t.Errorf("an unknown activity reads %q", got)
	}
}

// The hub's page has the delivery state of another instance's agent under a
// person's own message.
func TestForeignDeliveryStatesOnThePage(t *testing.T) {
	x := newMentionFx(t)
	room := x.room(t, "joint", []string{"worker"}, []string{"bot"})
	x.af.b.roomsFeedPass(context.Background())
	_, sent, _ := x.post(t, opLogin, room, "hello all", "k1", false)
	if sent.Message.States["worker@lab"] != "pending" || sent.Message.States["bot@far"] != "pending" {
		t.Fatalf("the answer's states %v", sent.Message.States)
	}
	x.af.b.roomsFeedPass(context.Background())
	settle(x.af.b)
	h, _ := (&chatFixture{b: x.hb}).history(t, opLogin, keyPage+room[len(x.hub.ID()+".r"):])
	if len(h.Messages) != 1 || h.Messages[0].States["worker@lab"] != "delivered" || h.Messages[0].States["bot@far"] != "pending" {
		t.Fatalf("history %+v", h.Messages)
	}
}
