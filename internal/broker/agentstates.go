package broker

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/rooms"
)

// The states of agents in the rooms with other instances. Every
// statesEvery, and at once when an agent here reports another activity,
// this broker tells the chat server one fixed word for each of its agents in
// such a room and learns the others'. The words are the other instance's and
// the server's: the page shows them, and nothing here decides by them.

const (
	statesEvery = 5 * time.Second
	// statesGap is the least time between two passes that a report asks
	// for.
	statesGap = 2 * time.Second
	// statesAway is how long an instance may be silent before it reads as
	// unreachable, and how long an answer is shown when none follows.
	statesAway = time.Minute
	// statesEvents bounds the events of one change: each makes a page read
	// its whole list, and a full stream (chatFanoutBuffer) is dropped.
	statesEvents = 16
	// statesRetry is the wait after a chat server that has no such route.
	statesRetry = 5 * time.Minute
)

// StateUnreachable is the state of an agent whose instance the chat server
// has not heard from for statesAway.
const StateUnreachable = "unreachable"

// statesClient is a chat client that reads the states (a test fake may
// not).
type statesClient interface {
	States(ctx context.Context, req chatserver.StatesRequest) (chatserver.StatesAnswer, error)
}

// agentStates is the last answer of the chat server, and what the page was
// last told of.
type agentStates struct {
	nudge chan struct{}

	mu     sync.Mutex
	at     time.Time // when the answer came
	answer chatserver.StatesAnswer
	hold   time.Time // no call before this
	shown  map[string]string
}

// stateWord is an agent of this instance in one of the fixed words.
func stateWord(a agentrt.Agent) string {
	s := agentStateOf(a)
	switch s.Phase {
	case agentrt.PhaseRunning:
		if s.ContainerDown || s.ContainerCreated {
			return chatserver.AgentStopped
		}
		switch s.Activity {
		case agentrt.ActivityWorking, "thinking", "executing":
			return chatserver.AgentWorking
		}
		return chatserver.AgentIdle
	case agentrt.PhaseSuspended:
		return chatserver.AgentAsleep
	}
	return chatserver.AgentStopped
}

// agentReported runs a pass soon, and tells the page of the rooms the agent
// is in: its activity changed.
func (b *Broker) agentReported(name string) {
	if b.rooms == nil || b.chatID == nil {
		return
	}
	select {
	case b.agentWords.nudge <- struct{}{}:
	default:
	}
	keys := b.roomq().Rooms(rooms.Agent(name))
	for _, key := range keys[:min(len(keys), statesEvents)] {
		b.publishChat(ChatEvent{Kind: "state", Room: b.roomID(key)})
	}
}

// runAgentStates makes the passes until the broker's shutdown.
func (b *Broker) runAgentStates() {
	defer b.recJob.Done()
	t := time.NewTicker(statesEvery)
	defer t.Stop()
	ask := true
	var offered time.Time
	for {
		if b.chatOn() == nil {
			b.statesPass(b.background(), ask)
			if now := time.Now(); now.Sub(offered) >= offersEvery {
				offered = now
				b.offersPass(b.background())
			}
		}
		select {
		case <-b.recStop:
			return
		case <-b.background().Done():
			return
		case <-time.After(statesGap):
		}
		select {
		case <-b.recStop:
			return
		case <-b.background().Done():
			return
		case <-t.C:
			ask = true
		case <-b.agentWords.nudge:
			ask = false
		}
	}
}

// statesPass reports the states of the agents here once and, with ask,
// reads the others' (a read of each room at the server) and tells the page
// of each room whose members' states changed.
func (b *Broker) statesPass(ctx context.Context, ask bool) {
	sc, ok := b.chat.(statesClient)
	if !ok {
		return
	}
	s, r := &b.agentWords, b.recRooms
	feed := r.feedRooms()
	s.mu.Lock()
	held := b.now().Before(s.hold)
	s.mu.Unlock()
	if len(feed) > 0 && !held {
		req := chatserver.StatesRequest{Agents: b.ownStates(ctx, feed)}
		for _, fr := range feed[:min(len(feed), chatserver.MaxSummaryRooms)] {
			if ask {
				req.Rooms = append(req.Rooms, fr.id)
			}
		}
		cctx, cancel := context.WithTimeout(ctx, chatCallTimeout)
		ans, err := sc.States(cctx, req)
		cancel()
		s.mu.Lock()
		var ce *chatclient.Error
		switch {
		case err == nil && !ask: // it answers for no room
		case err == nil:
			s.at, s.answer = b.now(), ans
		case errors.As(err, &ce) && ce.Status == http.StatusNotFound:
			s.hold = b.now().Add(statesRetry) // a server from before this route
		}
		s.mu.Unlock()
	}
	if !ask {
		return
	}
	shown := map[string]string{}
	for _, fr := range feed {
		var sb strings.Builder
		for _, m := range r.otherMembers(fr.key) {
			sb.WriteString(m.Instance + "/" + m.Name + "=" + m.State + "\n")
		}
		shown[fr.id] = sb.String()
	}
	s.mu.Lock()
	was := s.shown
	s.shown = shown
	s.mu.Unlock()
	n := 0
	for _, id := range slices.Sorted(maps.Keys(shown)) {
		if was != nil && was[id] != shown[id] && n < statesEvents {
			n++
			b.publishChat(ChatEvent{Kind: "state", Room: id})
		}
	}
}

// ownStates is the word of each agent of this instance with an open span in
// one of feed's rooms; nil while the agents cannot be read.
func (b *Broker) ownStates(ctx context.Context, feed []feedRoom) map[string]string {
	out := map[string]string{}
	for _, fr := range feed {
		if m, ok := fr.rec.Entry(b.recRooms.cfg.Self); ok && m.Open() {
			for _, a := range m.Agents {
				if a.Open() && len(out) < chatserver.MaxStateAgents {
					out[a.Name] = chatserver.AgentStopped
				}
			}
		}
	}
	if len(out) == 0 || b.runtime == nil {
		return nil
	}
	lctx, cancel := context.WithTimeout(ctx, msgPhaseTimeoutDefault)
	defer cancel()
	agents, err := b.runtime.List(lctx, b.instanceProject)
	if err != nil {
		return nil
	}
	for _, a := range agents {
		if _, in := out[a.Slug]; in {
			w := stateWord(a)
			if (w == chatserver.AgentWorking || w == chatserver.AgentIdle) && b.questions.state(a.Slug) == questionOpen {
				w = chatserver.AgentQuestion
			}
			out[a.Slug] = w
		}
	}
	return out
}

// peerState is the state of agent of another instance as the page shows it:
// a fixed word, StateUnreachable with when its instance was last heard from
// (zero when it never was), or "" when it is not known.
func (b *Broker) peerState(inst, agent string) (string, time.Time) {
	s := &b.agentWords
	s.mu.Lock()
	defer s.mu.Unlock()
	late := b.now().Sub(s.at)
	if s.at.IsZero() || late > statesAway {
		return "", time.Time{} // this instance does not reach the server
	}
	st, ok := s.answer.Instances[inst]
	switch {
	case !ok:
		return "", time.Time{}
	case st.Age < 0:
		if time.Duration(s.answer.Up)*time.Second > statesAway {
			return StateUnreachable, time.Time{}
		}
		return "", time.Time{}
	case time.Duration(st.Age)*time.Second > statesAway:
		return StateUnreachable, s.at.Add(-time.Duration(st.Age) * time.Second).UTC()
	}
	if w := st.Agents[agent]; chatserver.ValidAgentState(w) {
		return w, time.Time{}
	}
	return "", time.Time{}
}
