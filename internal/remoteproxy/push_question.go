package remoteproxy

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/rooms"
)

// The question push and the refusal push: when an agent starts to wait for an
// answer in its terminal, or the model API starts to refuse the credential of
// its instance (its manager stands for it), every operator login with a push subscription that is a member of
// a room with it gets one push, which names the room and the agent and holds
// nothing else. The agent may be another instance's: its state is
// that instance's word, so its pushes are bounded as messages are
// (takeRoomSlot), and a room of another owner that the login has not opened
// gives none.

// pushQuestionEvery is how often the states are read with no event.
const pushQuestionEvery = 30 * time.Second

const (
	pushKindQuestion = "question"
	pushKindRefused  = "refused"
)

// asking is what one read says of an agent, and the room its push opens.
type asking struct {
	name, room string
	kind       string // pushKindQuestion or pushKindRefused
	word       askWord
	rank       int // the best room has the lowest
}

type askWord int

const (
	askOpen    askWord = iota
	askNone            // not so
	askAway            // the manager does not run: a refusal stays as it was
	askUnknown         // not known: nothing is said of it
)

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

// questionPass is one read for each login. seen holds, by login, each agent
// read with each kind, true when it was told of. The first read of a login, and
// the first word of an agent whose state was not known, only teach what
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
		if !p.g.loginCurrent(login) {
			continue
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
		agents := p.askingAgents(login, list, recs)
		now := map[string]bool{}
		for _, k := range slices.Sorted(maps.Keys(agents)) {
			told, known := was[k]
			switch a := agents[k]; a.word {
			case askNone:
				now[k] = false
			case askAway:
				now[k] = told
			case askUnknown:
				now[k] = told || !known
			case askOpen:
				if had && !told {
					if wait, _ := p.takeRoomSlot(login, k); wait > 0 {
						now[k] = false // a later pass tells it
						continue
					}
					p.notifyQuestion(context.WithoutCancel(ctx), login, a)
				}
				now[k] = true
			}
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

// askingAgents is the agents of login's own rooms, by kind, instance and
// name. A
// room of another owner counts once the login opened it, by this list and
// not by p.foreign, which may be of an older one.
func (p *Push) askingAgents(login string, list []ChatRoom, recs map[string]AgentRecord) map[string]asking {
	out := map[string]asking{}
	for _, r := range list {
		if !r.CanPost || !ids.ValidRoom(r.ID) || r.Source == rooms.SourceHub && !p.store.Opened(login, r.ID) {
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
			state := m.State
			if m.Instance == "" {
				rec, ok := recs[m.Name]
				var phase string
				if phase, state = agentState(rec, ok, false); phase != "running" {
					state = phase
				}
			}
			unknown := m.Instance != "" && (state == "" || state == "unreachable")
			for _, kind := range []string{pushKindQuestion, pushKindRefused} {
				a := asking{name: m.Name, room: r.ID, kind: kind, word: askNone, rank: rank}
				switch {
				case state == kind:
					a.word = askOpen
				case unknown, state == pushKindRefused: // which hides a question
					a.word = askUnknown
				case kind == pushKindRefused && !slices.Contains([]string{"running", "working", "waiting", "idle", "question"}, cmp.Or(state, "running")):
					// Its instance says so only while it runs, so a manager
					// that starts again is not refused anew.
					a.word = askAway
				}
				k := kind + "\x00" + m.Instance + "/" + m.Name
				if had, ok := out[k]; !ok || cmp.Or(cmp.Compare(a.word, had.word), cmp.Compare(rank, had.rank), strings.Compare(r.ID, had.room)) < 0 {
					out[k] = a
				}
			}
		}
	}
	return out
}

func (p *Push) notifyQuestion(ctx context.Context, login string, a asking) {
	payload, _ := json.Marshal(struct {
		V     int    `json:"v"`
		Room  string `json:"room"`
		Agent string `json:"agent"`
		Kind  string `json:"kind"`
	}{1, a.room, a.name, a.kind})
	p.sendAll(ctx, login, a.room, payload)
}
