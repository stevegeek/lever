package chatserver

import (
	"strings"
	"testing"
	"time"
)

func TestOfferBounds(t *testing.T) {
	room := "11111111-2222-4333-8444-555555555555.r" + strings.Repeat("0", 31) + "1"
	ok := AgentOffer{Name: "a", State: AgentIdle}
	for name, c := range map[string]struct {
		o    Offer
		want bool
	}{
		"none":         {Offer{Agents: []AgentOffer{}}, true},
		"one":          {Offer{Agents: []AgentOffer{ok}, Joined: map[string][]string{room: {"a"}}}, true},
		"no list":      {Offer{}, false},
		"twice":        {Offer{Agents: []AgentOffer{ok, ok}}, false},
		"a state":      {Offer{Agents: []AgentOffer{{Name: "a", State: "reading mail"}}}, false},
		"a name":       {Offer{Agents: []AgentOffer{{Name: "../a", State: AgentIdle}}}, false},
		"a long label": {Offer{Agents: []AgentOffer{{Name: "a", Label: strings.Repeat("x", MaxOfferLabel+1), State: AgentIdle}}}, false},
		"joined alone": {Offer{Agents: []AgentOffer{ok}, Joined: map[string][]string{room: {"b"}}}, false},
		"no room":      {Offer{Agents: []AgentOffer{ok}, Joined: map[string][]string{"x": {"a"}}}, false},
		"too many":     {Offer{Agents: make([]AgentOffer, MaxOfferAgents+1)}, false},
	} {
		if got := c.o.Valid(); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// An offer is served to the instance it is made to only, and a later call
// takes it back.
func TestOfferTo(t *testing.T) {
	var p presence
	now := time.Now()
	if _, ok := p.offerTo("hub", false, now); ok {
		t.Fatal("an offer never made")
	}
	p.offer(now, map[string]Offer{"hub": {Agents: []AgentOffer{{Name: "a", State: AgentIdle}}}})
	if o, ok := p.offerTo("hub", false, now.Add(5*time.Second)); !ok || o.Age != 5 || len(o.Offer.Agents) != 1 {
		t.Fatalf("%+v %v", o, ok)
	}
	if _, ok := p.offerTo("other", false, now); ok {
		t.Fatal("served to another")
	}
	p.offer(now, nil)
	if _, ok := p.offerTo("hub", false, now); ok {
		t.Fatal("still served")
	}
	if o, ok := p.offerTo("hub", true, now); !ok || o.Offer.Agents == nil || len(o.Offer.Agents) != 0 {
		t.Fatalf("one that asks is not told that nothing is offered: %+v %v", o, ok)
	}
	if _, ok := new(presence).offerTo("hub", true, now); ok {
		t.Fatal("an answer for an instance that never called")
	}
}
