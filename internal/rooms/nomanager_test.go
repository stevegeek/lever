package rooms

import (
	"slices"
	"strings"
	"testing"
)

// hubTable is a hub's table: two operators, no manager, no agents, and a
// page room whose book entry also names agents, including an empty name.
// The registry reports a spawned agent, which a hub must not see.
func noManagerTable(t *testing.T) *Table {
	t.Helper()
	c := Config{NoManager: true, Operators: []string{"op@x", "op2@x"}, Handles: map[string]string{"op@x": "op"}}
	book := fakeBook{{Key: pk1, Name: "p1", Members: []Party{User("op@x"), User("op2@x"), Agent(""), Agent("s1"), Agent("ghost")}}}
	tb, err := New(c, fakeRegistry{"s1": {ManagerMay: true}, "": {}}, book, nil)
	if err != nil {
		t.Fatal(err)
	}
	return tb
}

func TestNoManagerTable(t *testing.T) {
	tb := noManagerTable(t)
	if got := tb.AllRooms(); !slices.Equal(got, []string{pk1}) {
		t.Fatalf("AllRooms = %v, want only the page room", got)
	}
	m, ok := tb.Members(pk1)
	if !ok || !slices.Equal(m, []Party{User("op@x"), User("op2@x")}) {
		t.Fatalf("Members = %v, %v", m, ok)
	}
	if got := tb.Rooms(User("op@x")); !slices.Equal(got, []string{pk1}) {
		t.Fatalf("Rooms(op) = %v", got)
	}
	// Peers are agents, and a hub has none.
	if got := tb.Peers(User("op@x")); len(got) != 0 {
		t.Fatalf("Peers(op) = %v", got)
	}
	for _, p := range []Party{User("op@x"), User("op2@x")} {
		if !tb.May(p, Post, pk1) || !tb.May(p, Read, pk1) {
			t.Errorf("%s may not use the page room", p)
		}
	}
	// No agent, the empty name above all, is known: in no room, no peer, no
	// dm: or agent: room.
	for _, name := range []string{"", "s1", "ghost"} {
		a := Agent(name)
		if tb.agent(name).known {
			t.Errorf("agent(%q) is known", name)
		}
		if r := tb.Rooms(a); len(r) > 0 {
			t.Errorf("Rooms(%q) = %v", name, r)
		}
		for _, room := range []string{pk1, DM(name, "op@x"), AgentRoom(name), "agent:"} {
			if tb.May(a, Post, room) || tb.May(a, Read, room) {
				t.Errorf("agent %q may use %s", name, room)
			}
			if _, ok := tb.Members(room); ok && room != pk1 {
				t.Errorf("room %s exists", room)
			}
		}
		if r, err := tb.Between(a, User("op@x")); err == nil {
			t.Errorf("Between(%q, op) = %s", name, r)
		}
	}
	for _, room := range tb.AllRooms() {
		if strings.HasPrefix(room, dmPrefix) || strings.HasPrefix(room, agentPrefix) {
			t.Errorf("a hub has room %s", room)
		}
	}
	if got := tb.Handle(User("op@x")); got != "op" {
		t.Errorf("Handle(op) = %q", got)
	}
}

func TestNoManagerOnlyForAHub(t *testing.T) {
	// An empty manager is refused unless the table is a hub's.
	if _, err := New(Config{Operators: []string{"op@x"}}, nil, nil, nil); err == nil || !strings.Contains(err.Error(), "manager") {
		t.Fatalf("empty manager, not a hub: %v", err)
	}
	if _, err := New(Config{NoManager: true}, nil, nil, nil); err != nil {
		t.Fatalf("empty hub table: %v", err)
	}
	for name, edit := range map[string]func(*Config){
		"manager":       func(c *Config) { c.Manager = "mgr" },
		"workers":       func(c *Config) { c.Workers = []string{"a"} },
		"contacts":      func(c *Config) { c.Contacts = map[string][]string{"con@x": {"a"}} },
		"room contacts": func(c *Config) { c.RoomContacts = []string{"con@x"} },
		"named":         func(c *Config) { c.Named = []Named{{Name: "pair"}} },
		"chat.hub":      func(c *Config) { c.Hub = &HubPin{Instance: "x"} },
	} {
		c := Config{NoManager: true, Operators: []string{"op@x"}}
		edit(&c)
		if _, err := New(c, nil, nil, nil); err == nil || !strings.Contains(err.Error(), "no manager (a hub)") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
