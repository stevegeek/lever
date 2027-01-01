package chatserver

import (
	"time"

	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/msgstore"
)

// Waiting says that messages to agents of an instance were stored in rooms
// the instance has not read since: how many seconds ago the first and the
// last of them came, and how many seconds ago the instance last called (at
// most the time the server has run). In memory only, as presence is: a
// server that starts knows of none.
type Waiting struct {
	First int64 `json:"first"`
	Last  int64 `json:"last"`
	Seen  int64 `json:"seen"`
}

// WaitKeep is how long a message counts as waiting: a broker does not
// deliver one it first sees later than this.
const WaitKeep = 10 * time.Minute

// waitSpan is the messages of one room an instance has not read.
type waitSpan struct{ first, last time.Time }

// noteWaiting marks each other instance with an agent to which m, as the
// store has it, is still to be delivered. A post sent again finds its old
// row, and an old row wakes nobody.
func (s *Server) noteWaiting(who Caller, m msgstore.Message) {
	now := s.now()
	if now.Sub(m.Time) > WaitKeep {
		return
	}
	done := map[string]bool{who.Instance: true}
	for p, st := range m.States {
		pp, ok := ids.ParseParty(p)
		if !ok || pp.Kind != ids.KindAgent || st != msgstore.StatePending || done[pp.Instance] {
			continue
		}
		done[pp.Instance] = true
		if t := s.tenant(pp.Instance); t != nil {
			t.presence.sent(m.Room, now)
		}
	}
}

func (p *presence) sent(room string, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dropOldLocked(now)
	if p.unread == nil {
		p.unread = map[string]waitSpan{}
	}
	w, ok := p.unread[room]
	if !ok {
		w.first = now
	}
	w.last = now
	p.unread[room] = w
}

// readRoom ends the wait of the messages that were there when a read of
// room began.
func (p *presence) readRoom(room string, began time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if w, ok := p.unread[room]; ok && !w.last.After(began) {
		delete(p.unread, room)
	}
}

func (p *presence) dropOldLocked(now time.Time) {
	for room, w := range p.unread {
		if now.Sub(w.last) > WaitKeep {
			delete(p.unread, room)
		}
	}
}

// waiting is every instance with messages that wait.
func (s *Server) waiting() map[string]Waiting {
	s.tenantsMu.RLock()
	defer s.tenantsMu.RUnlock()
	now, out := s.now(), map[string]Waiting{}
	ago := func(t time.Time) int64 { return max(0, int64(now.Sub(t)/time.Second)) }
	for id, t := range s.tenants {
		p := &t.presence
		p.mu.Lock()
		p.dropOldLocked(now)
		var all waitSpan
		for _, w := range p.unread {
			if all.first.IsZero() || w.first.Before(all.first) {
				all.first = w.first
			}
			if w.last.After(all.last) {
				all.last = w.last
			}
		}
		seen := p.seen
		p.mu.Unlock()
		if all.last.IsZero() {
			continue
		}
		if seen.Before(s.started) {
			seen = s.started
		}
		out[id] = Waiting{First: ago(all.first), Last: ago(all.last), Seen: ago(seen)}
	}
	return out
}
