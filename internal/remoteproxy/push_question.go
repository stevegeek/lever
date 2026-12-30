package remoteproxy

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/ids"
)

// The question push: when an agent starts to wait for an answer in its
// terminal, every operator login with a push subscription that is a member of
// a room with it gets one push, which names the room and the agent and holds
// nothing of the question. The agent may be another instance's: its state is
// that instance's word, so its pushes are bounded as messages are
// (takeRoomSlot), and a room of another owner that the login has not opened
// gives none.

// pushQuestionEvery is how often the states are read with no event.
const pushQuestionEvery = 30 * time.Second

const pushKindQuestion = "question"

// asking is an agent that waits, and the room its push opens.
type asking struct {
	name, room string
	rank       int // the best room has the lowest
}

func (p *Push) watchQuestions(ctx context.Context) {
	t := time.NewTicker(pushQuestionEvery)
	defer t.Stop()
	seen := map[string]map[string]bool{}
	for {
		seen = p.questionPass(ctx, seen)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			continue
		case <-p.asks:
		}
		select { // several states change at once
		case <-ctx.Done():
			return
		case <-time.After(p.debounce):
		}
	}
}

// questionPass is one read for each login. seen holds, by login, the agents
// whose question it was told of; the first read of a login only learns what
// already waits, so a proxy that starts again pushes nothing twice.
func (p *Push) questionPass(ctx context.Context, seen map[string]map[string]bool) map[string]map[string]bool {
	next := map[string]map[string]bool{}
	var recs map[string]AgentRecord
	recsRead := p.g.isHub() // a hub has no agent of its own
	for _, login := range p.store.Logins() {
		was, had := seen[login]
		if p.g.tierFor(login) != config.TierOperator || len(p.store.Subs(login)) == 0 {
			continue
		}
		if had {
			next[login] = was // until this read says otherwise
		}
		if !recsRead {
			var err error
			if recs, err = p.g.records(ctx); err != nil {
				return keepSeen(next, seen)
			}
			recsRead = true
		}
		list, err := p.g.pushRooms(ctx, login)
		if err != nil {
			continue
		}
		open, unknown := p.askingAgents(login, list, recs)
		now := map[string]bool{}
		for k := range was {
			// An instance out of reach says nothing of its agents.
			if unknown[k] {
				now[k] = true
			}
		}
		for _, k := range slices.Sorted(maps.Keys(open)) {
			a := open[k]
			if had && !was[k] {
				if wait, _ := p.takeRoomSlot(login, "question\x00"+k); wait > 0 {
					continue // a later pass tells it
				}
				p.notifyQuestion(context.WithoutCancel(ctx), login, a)
			}
			now[k] = true
		}
		next[login] = now
	}
	return next
}

// keepSeen is next with every login of seen it lacks.
func keepSeen(next, seen map[string]map[string]bool) map[string]map[string]bool {
	for l, s := range seen {
		if _, ok := next[l]; !ok {
			next[l] = s
		}
	}
	return next
}

// askingAgents is, by instance and name, the agents of login's own rooms that
// wait for an answer, and those whose state is not known.
func (p *Push) askingAgents(login string, list []ChatRoom, recs map[string]AgentRecord) (open map[string]asking, unknown map[string]bool) {
	open, unknown = map[string]asking{}, map[string]bool{}
	for _, r := range list {
		if !r.CanPost || !ids.ValidRoom(r.ID) || p.unopened(login, r.ID) {
			continue
		}
		// A chat with the agent alone first, then the smallest room.
		rank := len(r.Members)
		if r.Shape == "direct" {
			rank = 0
		}
		for _, m := range r.Members {
			if m.Kind != "agent" || !agentNameRE.MatchString(m.Name) {
				continue
			}
			k := m.Instance + "/" + m.Name
			if m.Instance == "" {
				rec, ok := recs[m.Name]
				if _, activity := agentState(rec, ok, false); activity != "question" {
					continue
				}
			} else {
				if m.State == "" || m.State == "unreachable" {
					unknown[k] = true
				}
				if m.State != "question" {
					continue
				}
			}
			if had, ok := open[k]; !ok || rank < had.rank || rank == had.rank && strings.Compare(r.ID, had.room) < 0 {
				open[k] = asking{name: m.Name, room: r.ID, rank: rank}
			}
		}
	}
	return open, unknown
}

func (p *Push) notifyQuestion(ctx context.Context, login string, a asking) {
	payload, _ := json.Marshal(struct {
		V     int    `json:"v"`
		Room  string `json:"room"`
		Agent string `json:"agent"`
		Kind  string `json:"kind"`
	}{1, a.room, a.name, pushKindQuestion})
	p.sendAll(ctx, login, a.room, payload)
}
