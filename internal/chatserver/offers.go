package chatserver

import (
	"net/http"
	"slices"
	"time"

	"github.com/stevegeek/lever/v2/internal/ids"
)

// An offer is what one instance tells another of the agents its config lets
// that one's rooms have, and in which of its rooms they take part. It is a
// help for the people who make rooms there: the offering instance decides
// for itself which agents join. An instance is served only the offers made
// to it.

const (
	// MaxOffers is the most instances one instance makes offers to.
	MaxOffers = 64
	// MaxOfferAgents is the most agents of one offer.
	MaxOfferAgents = 128
	// MaxOfferRooms is the most rooms of one offer.
	MaxOfferRooms = 64
	// MaxOfferLabel is the most bytes of an agent's label.
	MaxOfferLabel = 256
	// maxOffersAnswer bounds the offers of one answer, in bytes as counted
	// by Size. What does not fit is left out, by chance: a later answer has
	// it.
	maxOffersAnswer = MaxResponse / 2
)

// AgentOffer is one agent of an offer. Label is a person's words, "" for
// none; State is one of the states of POST /v1/states.
type AgentOffer struct {
	Name  string `json:"name"`
	Label string `json:"label,omitempty"`
	State string `json:"state"`
}

// Offer is the agents one instance offers another, and the rooms the other
// owns that some of them take part in, by id.
type Offer struct {
	Agents []AgentOffer        `json:"agents"`
	Joined map[string][]string `json:"joined,omitempty"`
	// Partial says that the offer may miss agents or rooms: what is not in
	// it says nothing.
	Partial bool `json:"partial,omitempty"`
}

// OffersRequest is the body of POST /v1/offers: the caller's offers, by the
// instance each is made to, which replace what it offered before. Ask names
// instances whose offer the caller wants to know of: one of them that called
// and offers the caller nothing is answered with an empty offer, so that the
// caller forgets what it was offered earlier.
type OffersRequest struct {
	Offers map[string]Offer `json:"offers"`
	Ask    []string         `json:"ask,omitempty"`
}

// MadeOffer is an offer made to the caller, and how many seconds ago.
type MadeOffer struct {
	Age   int64 `json:"age"`
	Offer Offer `json:"offer"`
}

// OffersAnswer is the offers made to the caller, by the instance that made
// each. The server keeps them in memory: after its start an instance is
// missing until it calls again.
type OffersAnswer struct {
	Instances map[string]MadeOffer `json:"instances"`
}

// Valid reports whether o is within the bounds above.
func (o Offer) Valid() bool {
	if o.Agents == nil || len(o.Agents) > MaxOfferAgents || len(o.Joined) > MaxOfferRooms {
		return false
	}
	seen := make(map[string]bool, len(o.Agents))
	for _, a := range o.Agents {
		if !ids.ValidSlug(a.Name) || seen[a.Name] || len(a.Label) > MaxOfferLabel || !ValidAgentState(a.State) {
			return false
		}
		seen[a.Name] = true
	}
	for room, agents := range o.Joined {
		if !ids.ValidRoom(room) || len(agents) > MaxOfferAgents {
			return false
		}
		for _, a := range agents {
			if !seen[a] {
				return false
			}
		}
	}
	return true
}

// Size is at most about how many bytes o takes in a body.
func (o Offer) Size() int {
	n := 128
	for _, a := range o.Agents {
		n += 64 + len(a.Name) + 6*len(a.Label) // a label's worst JSON escape
	}
	for _, agents := range o.Joined {
		n += 80
		for _, a := range agents {
			n += 3 + len(a)
		}
	}
	return n
}

func (p *presence) offer(now time.Time, offers map[string]Offer) {
	p.mu.Lock()
	p.offeredAt, p.offers = now, offers
	p.mu.Unlock()
}

// offerTo is the offer p's instance made to inst; with ask, an empty one
// when it called and made none.
func (p *presence) offerTo(inst string, ask bool, now time.Time) (MadeOffer, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	o, ok := p.offers[inst]
	if !ok && ask && !p.offeredAt.IsZero() {
		o, ok = Offer{Agents: []AgentOffer{}}, true
	}
	return MadeOffer{Age: max(0, int64(now.Sub(p.offeredAt)/time.Second)), Offer: o}, ok
}

// offers answers POST /v1/offers.
func (s *Server) offers(w http.ResponseWriter, r *http.Request) {
	who, ten, ok := s.tenantOf(w, r)
	if !ok {
		return
	}
	var req OffersRequest
	if !decode(w, r, &req) {
		return
	}
	if len(req.Offers) > MaxOffers || len(req.Ask) > MaxOffers || slices.ContainsFunc(req.Ask, func(id string) bool { return !ids.ValidInstance(id) }) {
		refuse(w, http.StatusBadRequest, WordBadRequest, "too many offers")
		return
	}
	for to, o := range req.Offers {
		if !ids.ValidInstance(to) || to == who.Instance || !o.Valid() {
			refuse(w, http.StatusBadRequest, WordBadRequest, "not an offer to another instance")
			return
		}
	}
	now := s.now()
	if !ten.chargeReads(w, now, 1) {
		return
	}
	ten.presence.offer(now, req.Offers)
	out, size := OffersAnswer{Instances: map[string]MadeOffer{}}, 0
	s.tenantsMu.RLock()
	for id, t := range s.tenants {
		if id == who.Instance {
			continue
		}
		if o, ok := t.presence.offerTo(who.Instance, slices.Contains(req.Ask, id), now); ok {
			if size += o.Offer.Size(); size > maxOffersAnswer {
				break
			}
			out.Instances[id] = o
		}
	}
	s.tenantsMu.RUnlock()
	writeJSON(w, out)
}
