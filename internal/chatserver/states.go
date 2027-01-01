package chatserver

import (
	"net/http"
	"sync"
	"time"

	"github.com/stevegeek/lever/v2/internal/ids"
)

// The words an instance may say of one of its agents. There is no other:
// what an agent does, and any text of its own, never leaves its instance.
const (
	AgentWorking  = "working"  // a turn runs
	AgentIdle     = "idle"     // running, at its prompt
	AgentQuestion = "question" // running, a question waits in its terminal
	AgentRefused  = "refused"  // running, the model API refuses its credential
	AgentAsleep   = "asleep"   // suspended
	AgentStopped  = "stopped"  // not running, for any other reason
)

// ValidAgentState reports whether s is one of the words above.
func ValidAgentState(s string) bool {
	switch s {
	case AgentWorking, AgentIdle, AgentQuestion, AgentRefused, AgentAsleep, AgentStopped:
		return true
	}
	return false
}

const (
	// MaxStateAgents is the most agents one instance reports.
	MaxStateAgents = 256
	// StateKeep is how long a reported word is served: an instance reports
	// every few seconds.
	StateKeep = time.Minute
)

// StatesRequest is the body of POST /v1/states: the states of the caller's
// own agents, by name, which replace what it reported before; and the rooms
// whose other members it asks about.
type StatesRequest struct {
	Agents map[string]string `json:"agents,omitempty"`
	Rooms  []string          `json:"rooms,omitempty"`
}

// InstanceState is what the server knows of another instance: how many
// seconds ago it last called (-1: not since the server started), and the
// states it reported of its agents in the rooms asked about.
type InstanceState struct {
	Age    int64             `json:"age"`
	Agents map[string]string `json:"agents,omitempty"`
}

// StatesAnswer is the answer to POST /v1/states: the other open member
// instances of the rooms asked about, by id. Up is how many seconds the
// server has run: an instance it never heard from is away only once the
// server has been up for a while.
type StatesAnswer struct {
	Up        int64                    `json:"up"`
	Instances map[string]InstanceState `json:"instances"`
}

// presence is when an instance last called, and what it reported last. In
// memory only: one entry of at most MaxStateAgents words for each instance
// served.
type presence struct {
	mu     sync.Mutex
	seen   time.Time
	at     time.Time
	agents map[string]string
	// unread is the messages that wait, by room (waiting.go).
	unread map[string]waitSpan
	// offers is the offers it made last, by instance (offers.go).
	offeredAt time.Time
	offers    map[string]Offer
}

func (p *presence) heard(now time.Time) {
	p.mu.Lock()
	p.seen = now
	p.mu.Unlock()
}

func (p *presence) report(now time.Time, agents map[string]string) {
	p.mu.Lock()
	p.at, p.agents = now, agents
	p.mu.Unlock()
}

// read is p as another member sees it: only the agents in keep.
func (p *presence) read(now time.Time, keep map[string]bool) InstanceState {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := InstanceState{Age: -1}
	if !p.seen.IsZero() {
		out.Age = max(0, int64(now.Sub(p.seen)/time.Second))
	}
	if now.Sub(p.at) > StateKeep {
		return out
	}
	for a := range keep {
		if s := p.agents[a]; s != "" {
			if out.Agents == nil {
				out.Agents = map[string]string{}
			}
			out.Agents[a] = s
		}
	}
	return out
}

// states answers POST /v1/states. The caller learns only of agents with an
// open span in a room it is an open member of, by that room's record.
func (s *Server) states(w http.ResponseWriter, r *http.Request) {
	who, ten, ok := s.tenantOf(w, r)
	if !ok {
		return
	}
	var req StatesRequest
	if !decode(w, r, &req) {
		return
	}
	if len(req.Agents) > MaxStateAgents || len(req.Rooms) > MaxSummaryRooms {
		refuse(w, http.StatusBadRequest, WordBadRequest, "too many agents or rooms")
		return
	}
	for a, st := range req.Agents {
		if !ids.ValidSlug(a) || !ValidAgentState(st) {
			refuse(w, http.StatusBadRequest, WordBadRequest, "not an agent's name with one of its states")
			return
		}
	}
	asked, foreign := make(map[string]bool, len(req.Rooms)), 0
	for _, rm := range req.Rooms {
		if !ids.ValidRoom(rm) || asked[rm] {
			refuse(w, http.StatusBadRequest, WordBadRequest, "not a room id, or a room named twice")
			return
		}
		asked[rm] = true
		if owner, _ := ids.RoomOwner(rm); owner != who.Instance {
			foreign++
		}
	}
	now := s.now()
	// Each room's record is read from its file.
	if !ten.chargeReads(w, now, max(1, foreign)) {
		return
	}
	ten.presence.report(now, req.Agents)
	keep := map[string]map[string]bool{}
	key := s.pinKey(who.Instance)
	for _, rm := range req.Rooms {
		owner, _ := ids.RoomOwner(rm)
		t := s.tenant(owner)
		if t == nil || t.recs == nil {
			continue
		}
		v, rec, _, _, err := t.recs.served(rm, who.Instance, key, now)
		if err != nil || v != viewOwner && v != viewMember || rec.Deleted {
			continue
		}
		for _, m := range rec.Members {
			if m.Instance == who.Instance || !m.Open() {
				continue
			}
			if keep[m.Instance] == nil {
				keep[m.Instance] = map[string]bool{}
			}
			for _, a := range m.Agents {
				if a.Open() {
					keep[m.Instance][a.Name] = true
				}
			}
		}
	}
	out := StatesAnswer{Up: max(0, int64(now.Sub(s.started)/time.Second)), Instances: map[string]InstanceState{}}
	for inst, agents := range keep {
		if t := s.tenant(inst); t != nil {
			out.Instances[inst] = t.presence.read(now, agents)
		} else {
			out.Instances[inst] = InstanceState{Age: -1}
		}
	}
	writeJSON(w, out)
}
