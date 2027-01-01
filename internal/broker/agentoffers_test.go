package broker

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/chatserver"
)

// offered makes b hold an offer of inst with these agents, as if inst had
// made it now.
func offered(b *Broker, inst string, agents ...string) {
	o := chatserver.Offer{Agents: []chatserver.AgentOffer{}}
	for _, a := range agents {
		o.Agents = append(o.Agents, chatserver.AgentOffer{Name: a, State: chatserver.AgentIdle})
	}
	b.offers.mu.Lock()
	defer b.offers.mu.Unlock()
	b.offers.loadLocked(b)
	b.offers.from[inst] = keptOffer{At: b.now().UTC(), Offer: o}
}

// forget drops what b knows, as a restart does; the file stays.
func forget(b *Broker) {
	b.offers.mu.Lock()
	b.offers.from = nil
	b.offers.mu.Unlock()
}

func instanceView(t *testing.T, b *Broker, inst string) RoomInstanceView {
	t.Helper()
	rec := callOperator(t, b, http.MethodGet, PathOperatorRoomsInstances+"?login="+opLogin, "")
	var out RoomInstancesResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("instances: %d %s", rec.Code, rec.Body)
	}
	for _, x := range out.Instances {
		if x.ID == inst {
			return x
		}
	}
	t.Fatalf("%s is not listed: %s", inst, rec.Body)
	return RoomInstanceView{}
}

func offeredNames(v RoomInstanceView) []string {
	var out []string
	for _, a := range v.Offered {
		out = append(out, a.Name)
	}
	slices.Sort(out)
	return out
}

// The hub lists the agents an instance's join admits, and no other, and
// takes no name the instance does not offer; what it learned outlives a
// restart, with its time.
func TestHubListsOfferedAgents(t *testing.T) {
	x := newMentionFx(t)
	ctx := context.Background()
	x.hb.offers.mu.Lock()
	x.hb.offers.from = map[string]keptOffer{}
	x.hb.offers.mu.Unlock()
	create := func(agent string) (int, string) {
		t.Helper()
		raw, _ := json.Marshal(RoomCreateRequest{Login: opLogin, Name: "with-" + agent, Shared: []RoomInstance{{Instance: x.a.ID(), Agents: []string{agent}}}})
		rec := callOperator(t, x.hb, http.MethodPost, PathOperatorRoomsCreate, string(raw))
		return rec.Code, rec.Header().Get(ReasonHeader)
	}

	// Never heard from: no name can be checked, and none is taken.
	if v := instanceView(t, x.hb, x.a.ID()); v.OfferedAt != nil || v.Fresh || v.Offered != nil {
		t.Fatalf("before an offer: %+v", v)
	}
	if code, why := create("worker"); code != http.StatusConflict || why != ReasonRoomUnchecked {
		t.Fatalf("an unchecked name: %d %s", code, why)
	}

	x.af.b.offersPass(ctx)
	x.hb.offersPass(ctx)
	v := instanceView(t, x.hb, x.a.ID())
	if got := offeredNames(v); !slices.Equal(got, []string{"scratch", "worker"}) || !v.Fresh || v.OfferedAt == nil {
		t.Fatalf("offered %v, %+v", got, v)
	}
	for _, a := range v.Offered {
		if !chatserver.ValidAgentState(a.State) {
			t.Errorf("%s reads %q", a.Name, a.State)
		}
	}
	if code, why := create("wroker"); code != http.StatusConflict || why != ReasonRoomNotOffered {
		t.Fatalf("a mistyped name: %d %s", code, why)
	}
	if code, why := create("worker"); code != http.StatusCreated {
		t.Fatalf("an offered name: %d %s", code, why)
	}

	// A restart of the other instance: until its first join pass its offer
	// says it is partial, and nobody reads as not joined by it.
	foreign := x.af.b.recRooms.foreign.Load()
	x.af.b.recRooms.foreign.Store(nil)
	x.af.b.offersPass(ctx)
	x.hb.offersPass(ctx)
	if k, _ := x.hb.offerOf(x.a.ID()); !k.Offer.Partial || len(k.Offer.Agents) != 2 {
		t.Fatalf("before a join pass: %+v", k)
	}
	x.af.b.recRooms.foreign.Store(foreign)

	// Z is offered nothing by A: its join names only the hub.
	ans, err := x.zc.Offers(ctx, chatserver.OffersRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if o, ok := ans.Instances[x.a.ID()]; ok && len(o.Offer.Agents) > 0 {
		t.Fatalf("Z learned of %+v", o)
	}

	// After a restart with the instance away: the last list, and its age.
	forget(x.hb)
	at := *v.OfferedAt
	k, _ := x.hb.offerOf(x.a.ID())
	k.At = k.At.Add(-3 * time.Hour)
	x.hb.offers.mu.Lock()
	x.hb.offers.from[x.a.ID()] = k
	x.hb.offers.mu.Unlock()
	v = instanceView(t, x.hb, x.a.ID())
	if len(v.Offered) != 2 || v.Fresh || v.OfferedAt == nil || at.Sub(*v.OfferedAt).Round(time.Hour) != 3*time.Hour {
		t.Fatalf("after a restart: %+v", v)
	}
	if code, why := create("scratch"); code != http.StatusCreated {
		t.Fatalf("a name of the last list: %d %s", code, why)
	}
}

// A member whose instance offers no such agent any more reads as not
// joined, and so does an offered one that takes no part, after a while.
func TestNotJoinedMembers(t *testing.T) {
	x := newMentionFx(t)
	ctx := context.Background()
	room := x.room(t, "joint", []string{"worker"}, []string{"bot"})
	see := func(inst, agent string) string {
		t.Helper()
		key, _ := x.hb.pageRoomKey(room)
		for _, m := range x.hb.recRooms.otherMembers(key) {
			if m.Instance == inst && m.Name == agent {
				return m.NotJoined
			}
		}
		t.Fatalf("%s is no member", agent)
		return ""
	}
	x.af.b.offersPass(ctx)
	x.hb.offersPass(ctx)
	if k, _ := x.hb.offerOf(x.a.ID()); !slices.Contains(k.Offer.Joined[room], "worker") {
		t.Fatalf("A does not say that worker is in the room: %+v", k)
	}
	if got := see(x.a.ID(), "worker"); got != "" {
		t.Fatalf("a joined agent reads %q", got)
	}
	if got := see(x.z.ID(), "bot"); got != "" {
		t.Fatalf("one put in the room just now reads %q", got)
	}
	x.hb.offers.mu.Lock()
	k := x.hb.offers.from[x.z.ID()]
	k.At = k.At.Add(offersJoinGrace + time.Minute)
	x.hb.offers.from[x.z.ID()] = k
	x.hb.offers.mu.Unlock()
	if got := see(x.z.ID(), "bot"); got != NotJoinedYet {
		t.Fatalf("one that never joined reads %q", got)
	}
	offered(x.hb, x.z.ID(), "another")
	if got := see(x.z.ID(), "bot"); got != NotJoinedNoAgent {
		t.Fatalf("one that is gone reads %q", got)
	}
}

func TestOfferLabel(t *testing.T) {
	for in, want := range map[string]string{" Site editor ": "Site editor", "": "", strings.Repeat("x", 300): ""} {
		if got := offerLabel(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
	if got := offerLabel("a\u202eb\x1b[31m"); strings.ContainsAny(got, "\u202e\x1b") {
		t.Errorf("a label with hidden characters: %q", got)
	}
}

// An instance that offers this one nothing any more takes back what it
// offered, and a list of agents may still lose one that is gone.
func TestWithdrawnOffer(t *testing.T) {
	x := newMentionFx(t)
	ctx := context.Background()
	room := x.room(t, "joint", []string{"worker", "scratch"}, nil)
	add := func(agents ...string) (int, string) {
		t.Helper()
		raw, _ := json.Marshal(RoomMemberRequest{Login: opLogin, Room: room, Instance: x.z.ID(), Agents: agents})
		rec := callOperator(t, x.hb, http.MethodPost, PathOperatorRoomsAdd, string(raw))
		return rec.Code, rec.Header().Get(ReasonHeader)
	}
	offered(x.hb, x.z.ID(), "bot", "gone", "other")
	if code, why := add("bot", "gone", "other"); code != http.StatusOK {
		t.Fatalf("add: %d %s", code, why)
	}
	if _, err := x.zc.Offers(ctx, chatserver.OffersRequest{}); err != nil {
		t.Fatal(err)
	}
	// Any time after the offer the test put there.
	x.hb.offers.mu.Lock()
	k := x.hb.offers.from[x.z.ID()]
	k.At = k.At.Add(-time.Minute)
	x.hb.offers.from[x.z.ID()] = k
	x.hb.offers.mu.Unlock()
	x.hb.offersPass(ctx)
	if k, ok := x.hb.offerOf(x.z.ID()); !ok || len(k.Offer.Agents) != 0 {
		t.Fatalf("a withdrawn offer stays: %+v", k)
	}
	if code, why := add("bot", "gone"); code != http.StatusOK {
		t.Fatalf("taking one out: %d %s", code, why)
	}
	if code, why := add("bot", "new"); code != http.StatusConflict || why != ReasonRoomNotOffered {
		t.Fatalf("a new one: %d %s", code, why)
	}
}
