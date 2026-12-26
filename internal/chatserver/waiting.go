package chatserver

import (
	"time"

	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
)

// Waiting says that messages to agents of an instance were stored and the
// instance has not called since: how many seconds ago the first and the
// last of them came. An instance that runs calls every few seconds. In
// memory only, as presence is.
type Waiting struct {
	First int64 `json:"first"`
	Last  int64 `json:"last"`
}

// noteWaiting marks each other instance with an agent among m's recipients.
// It is called after the store took m.
func (s *Server) noteWaiting(who Caller, m msgstore.Message) {
	now := s.now()
	done := map[string]bool{who.Instance: true}
	for p := range m.States {
		pp, ok := ids.ParseParty(p)
		if !ok || pp.Kind != ids.KindAgent || done[pp.Instance] {
			continue
		}
		done[pp.Instance] = true
		if t := s.tenant(pp.Instance); t != nil {
			t.presence.sent(now)
		}
	}
}

func (p *presence) sent(now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.first.IsZero() {
		p.first = now
	}
	p.last = now
}

// waiting is every instance with a message it has not called since.
func (s *Server) waiting() map[string]Waiting {
	s.tenantsMu.RLock()
	defer s.tenantsMu.RUnlock()
	now, out := s.now(), map[string]Waiting{}
	for id, t := range s.tenants {
		p := &t.presence
		p.mu.Lock()
		if !p.first.IsZero() {
			out[id] = Waiting{First: max(0, int64(now.Sub(p.first)/time.Second)), Last: max(0, int64(now.Sub(p.last)/time.Second))}
		}
		p.mu.Unlock()
	}
	return out
}
