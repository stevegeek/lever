package rooms

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/ids"
)

const (
	selfUUID = "0a1b2c3d-4e5f-4607-8819-2a3b4c5d6e7f"
	hubUUID  = "1b2c3d4e-5f60-4718-8293-a4b5c6d7e8f9"
)

// standingFixture is fixtureConfig (fixture_test.go) as a StandingConfig.
func standingFixture() StandingConfig {
	c := fixtureConfig()
	sc := StandingConfig{
		Self: selfUUID, Manager: c.Manager, Workers: c.Workers, Operators: c.Operators,
		Contacts: c.Contacts, RoomContacts: c.RoomContacts,
	}
	for _, n := range c.Named {
		sc.Named = append(sc.Named, StandingNamed{Name: n.Name, Members: n.Members, People: n.People})
	}
	return sc
}

func mustStanding(t *testing.T, c StandingConfig, r Registry) *StandingSet {
	t.Helper()
	s, err := Standing(c, r)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestStandingCases names each kind of room the room table made, on a small
// config, with its slot and members.
func TestStandingCases(t *testing.T) {
	ag := func(n string) ids.Party { return ids.Party{Kind: ids.KindAgent, Instance: selfUUID, Name: n} }
	us := func(l string) ids.Party { return ids.Party{Kind: ids.KindUser, Instance: selfUUID, Name: l} }
	hubOp := ids.Party{Kind: ids.KindUser, Instance: hubUUID, Name: "boss@hub"}
	c := StandingConfig{
		Self: selfUUID, Manager: "mgr", Workers: []string{"w"},
		Operators: []string{"Op@x"}, Contacts: map[string][]string{"con@x": {"w"}},
		RoomContacts: []string{"con@x"},
		Named: []StandingNamed{
			{Name: "team", Members: []string{"mgr", "w"}, People: []string{"op@x"}},
			{Name: "help", Members: []string{"w"}, People: []string{"con@x"}},
			{Name: "pool"},
		},
		Remote: []RemoteJoin{{Instance: hubUUID, Agents: []string{"mgr"}, Operators: []string{"Boss@hub"}}},
	}
	reg := fakeRegistry{
		"s": {ManagerMay: true, Rooms: []string{"pool", "help"}},
		"o": {Rooms: []string{"pool"}},
		"x": {Sealed: true, ManagerMay: true, Rooms: []string{"pool"}},
	}
	s := mustStanding(t, c, reg)
	cases := []struct {
		name, slot string
		members    []ids.Party
		contact    bool
	}{
		{"operator and manager", "direct/mgr/op@x", []ids.Party{ag("mgr"), us("op@x")}, false},
		{"operator and worker", "direct/w/op@x", []ids.Party{ag("w"), us("op@x")}, false},
		{"operator and spawned", "direct/s/op@x", []ids.Party{ag("s"), us("op@x")}, false},
		{"operator and spawned by the operator", "direct/o/op@x", []ids.Party{ag("o"), us("op@x")}, false},
		{"contact and its agent", "direct/w/con@x", []ids.Party{ag("w"), us("con@x")}, true},
		{"manager and worker", "agents/w", []ids.Party{ag("w"), ag("mgr")}, false},
		{"manager and spawned it may reach", "agents/s", []ids.Party{ag("s"), ag("mgr")}, false},
		{"named with an operator", "named/team", []ids.Party{ag("mgr"), ag("w"), us("op@x")}, false},
		{"named with a contact: no spawned agent", "named/help", []ids.Party{ag("w"), us("con@x")}, true},
		{"named by templates only", "named/pool", []ids.Party{ag("o"), ag("s")}, false},
		{"remote", "remote/mgr/" + hubUUID, []ids.Party{ag("mgr"), hubOp}, false},
	}
	if len(s.Rooms()) != len(cases) {
		var got []string
		for _, r := range s.Rooms() {
			got = append(got, r.Slot)
		}
		t.Errorf("rooms %v, want %d", got, len(cases))
	}
	for _, tc := range cases {
		id := ids.Room(selfUUID, tc.slot)
		r, ok := s.Room(id)
		if !ok {
			t.Errorf("%s: no room %s", tc.name, tc.slot)
			continue
		}
		if r.Slot != tc.slot || !slices.Equal(r.Members, tc.members) || r.Contact != tc.contact || s.HoldsContact(id) != tc.contact {
			t.Errorf("%s: %+v, want %v contact %v", tc.name, r, tc.members, tc.contact)
		}
	}
	// Absent: the manager has no agents room, a contact no room with an
	// agent it does not list, a spawned agent the manager may not reach no
	// agents room, a sealed agent no room at all.
	for _, slot := range []string{"agents/mgr", "direct/mgr/con@x", "agents/o", "direct/x/op@x", "agents/x"} {
		if _, ok := s.Room(ids.Room(selfUUID, slot)); ok {
			t.Errorf("room %s exists", slot)
		}
	}
	// The operator reads every room, posts only in its own; the hub's
	// operator only in its remote room; a system party in none.
	remote := ids.Room(selfUUID, "remote/mgr/"+hubUUID)
	help := ids.Room(selfUUID, "named/help")
	switch {
	case !s.May(us("OP@x"), Read, help), s.May(us("op@x"), Post, help):
		t.Error("operator in a room it is not a member of")
	case !s.May(hubOp, Post, remote), s.May(hubOp, Read, help):
		t.Error("the hub's operator")
	case s.May(ids.Party{Kind: ids.KindSystem, Instance: selfUUID}, Read, help):
		t.Error("a system party")
	case s.May(ag("w"), Action(9), help):
		t.Error("an unknown action")
	}
	if got := s.RoomsOf(us("con@x")); !slices.Equal(got, []string{ids.Room(selfUUID, "direct/w/con@x"), help}) {
		t.Errorf("RoomsOf(contact) = %v", got)
	}
	// A remote room carries no message between this instance's parties.
	if got, err := s.Between(ag("mgr"), hubOp); got != "" || !errors.Is(err, ErrNoRoom) {
		t.Errorf("Between with the hub's operator = %q, %v", got, err)
	}
	// Two agents whose only common room holds a contact.
	c2 := c
	c2.Workers, c2.Remote = nil, nil
	c2.Contacts = map[string][]string{"con@x": {"mgr"}}
	c2.Named = []StandingNamed{{Name: "help", Members: []string{"mgr"}, People: []string{"con@x"}}}
	if _, err := mustStanding(t, c2, fakeRegistry{"o": {Rooms: []string{"help"}}}).Between(ag("mgr"), ag("o")); !errors.Is(err, ErrNoRoom) {
		t.Errorf("a spawned agent was let into a contact's room: %v", err)
	}
	// A join with no operator makes no room.
	c3 := c
	c3.Remote = []RemoteJoin{{Instance: hubUUID, Agents: []string{"mgr"}}}
	if _, ok := mustStanding(t, c3, nil).Room(remote); ok {
		t.Error("a remote room with no operator")
	}
}

// A join's patterns match the registry's agents by their template, never
// by their name; a sealed agent and one with no template now match none.
func TestStandingJoinPatterns(t *testing.T) {
	reg := fakeRegistry{
		"rev-1": {Template: "rev"}, "rev-2": {Template: "rev"}, "rev-3": {Template: "job"},
		"rev-4": {Template: "rev", Sealed: true}, "rev-5": {},
	}
	for _, tc := range []struct{ agents, want []string }{
		{[]string{"mgr"}, []string{"mgr"}},
		{[]string{"template:rev"}, []string{"rev-1", "rev-2"}},
		{[]string{"template:rev", "w", "template:none"}, []string{"rev-1", "rev-2", "w"}},
		{[]string{"*"}, []string{"mgr", "w", "rev-1", "rev-2", "rev-3"}},
		{[]string{"rev-3x", "*"}, nil},
		{[]string{"rev-1"}, nil}, // a spawned agent by name
		{[]string{"template:"}, nil},
		{[]string{"template:Rev"}, nil},
		{[]string{"template:rev", "template:rev"}, nil},
		{[]string{"*", "*"}, nil},
		{[]string{"rev-*"}, nil},
		{[]string{"w", "*", "template:job"}, []string{"w", "mgr", "rev-1", "rev-2", "rev-3"}},
	} {
		c := StandingConfig{Self: selfUUID, Manager: "mgr", Workers: []string{"w"},
			Contacts: map[string][]string{"con@x": {"w"}},
			Remote:   []RemoteJoin{{Instance: hubUUID, Agents: tc.agents, Operators: []string{"boss@hub"}}}}
		s, err := Standing(c, reg)
		if tc.want == nil {
			if err == nil {
				t.Errorf("%v accepted", tc.agents)
			}
			continue
		}
		if err != nil {
			t.Errorf("%v: %v", tc.agents, err)
			continue
		}
		var got []string
		for _, r := range s.Rooms() {
			rest, ok := strings.CutPrefix(r.Slot, ids.SlotRemote)
			if !ok {
				continue
			}
			a, _, _ := strings.Cut(rest, "/")
			got = append(got, a)
			if r.Spawned != strings.HasPrefix(a, "rev-") || r.Contact || len(r.Members) != 2 || !s.Joins(hubUUID, a) {
				t.Errorf("%v: room %+v", tc.agents, r)
			}
		}
		if !slices.Equal(got, tc.want) || s.Joins(hubUUID, "rev-4") || s.Joins(hubUUID, "rev-5") || s.Joins(selfUUID, "w") {
			t.Errorf("%v matches %v, want %v", tc.agents, got, tc.want)
		}
	}
}

func TestStandingIDsAreNew(t *testing.T) {
	s := mustStanding(t, standingFixture(), fixtureRegistry())
	for _, r := range s.Rooms() {
		for _, key := range []string{"dm:", "agent:", "room:", "page:"} {
			if strings.HasPrefix(r.Slot, key) {
				t.Errorf("slot %s has an alpha.6 form", r.Slot)
			}
		}
		if owner, _ := ids.RoomOwner(r.ID); r.ID != ids.Room(selfUUID, r.Slot) || owner != selfUUID {
			t.Errorf("%s: id %s", r.Slot, r.ID)
		}
	}
}

func TestStandingRefuses(t *testing.T) {
	bad := []func(c *StandingConfig){
		func(c *StandingConfig) { c.Self = "nope" },
		func(c *StandingConfig) { c.Manager = "Bad" },
		func(c *StandingConfig) { c.Workers = []string{"a", "a"} },
		func(c *StandingConfig) { c.Workers = []string{"mgr"} },
		func(c *StandingConfig) { c.Operators = []string{"op@x", "OP@x"} },
		func(c *StandingConfig) { c.Operators = append(c.Operators, "con@x") },
		func(c *StandingConfig) { c.Contacts = map[string][]string{"con@x": {"ghost"}} },
		func(c *StandingConfig) { c.RoomContacts = []string{"op@x"} },
		func(c *StandingConfig) { c.Named = append(c.Named, StandingNamed{Name: "pair"}) },
		func(c *StandingConfig) { c.Named = append(c.Named, StandingNamed{Name: "x", Members: []string{"s1"}}) },
		func(c *StandingConfig) {
			c.Named = append(c.Named, StandingNamed{Name: "x", People: []string{"nobody@x"}})
		},
		func(c *StandingConfig) {
			c.Named = append(c.Named, StandingNamed{Name: "x", People: []string{"con@x"}})
		},
		func(c *StandingConfig) { c.Remote = []RemoteJoin{{Instance: selfUUID, Agents: []string{"a"}}} },
		func(c *StandingConfig) {
			c.Remote = []RemoteJoin{{Instance: hubUUID, Agents: []string{"a"}}, {Instance: hubUUID, Agents: []string{"b"}}}
		},
		func(c *StandingConfig) { c.Remote = []RemoteJoin{{Instance: hubUUID, Agents: []string{"s1"}}} },
		func(c *StandingConfig) { c.Remote = []RemoteJoin{{Instance: hubUUID, Operators: []string{"a/b"}}} },
	}
	for i, f := range bad {
		c := standingFixture()
		f(&c)
		if _, err := Standing(c, fixtureRegistry()); err == nil {
			t.Errorf("case %d: accepted", i)
		}
	}
}

// A standing room has at most MaxRoomParties members: config past it is
// refused, and spawned agents past it are not members (in name order).
func TestStandingPartiesBound(t *testing.T) {
	c := StandingConfig{Self: selfUUID, Manager: "mgr"}
	var ops []string
	for i := 0; i < MaxRoomParties; i++ {
		ops = append(ops, fmt.Sprintf("op%02d@x", i))
	}
	c.Operators = ops
	c.Named = []StandingNamed{{Name: "big", Members: []string{"mgr"}, People: ops}}
	if _, err := Standing(c, nil); err == nil {
		t.Error("a named room of 65 members was accepted")
	}
	c.Named = nil
	c.Remote = []RemoteJoin{{Instance: hubUUID, Agents: []string{"mgr"}, Operators: ops}}
	if _, err := Standing(c, nil); err == nil {
		t.Error("a join of 64 operators was accepted")
	}

	c.Remote = nil
	c.Named = []StandingNamed{{Name: "big", Members: []string{"mgr"}, People: ops[:MaxRoomParties-3]}}
	reg := fakeRegistry{}
	for i := 0; i < 4; i++ {
		reg[fmt.Sprintf("s%d", i)] = Spawned{Rooms: []string{"big"}}
	}
	s := mustStanding(t, c, reg)
	ag := func(n string) ids.Party { return ids.Party{Kind: ids.KindAgent, Instance: selfUUID, Name: n} }
	m, _ := s.Members(ids.Room(selfUUID, ids.NamedSlot("big")))
	if len(m) != MaxRoomParties {
		t.Fatalf("%d members", len(m))
	}
	if !slices.Contains(m, ag("s1")) || slices.Contains(m, ag("s2")) || slices.Contains(m, ag("s3")) {
		t.Errorf("spawned members past the bound: %v", m)
	}
}
