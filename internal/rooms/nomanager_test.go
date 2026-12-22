package rooms

import (
	"strings"
	"testing"
)

// Only a hub's config may leave the manager empty, and it names no agent,
// contact or configured room.
func TestNoManagerOnlyForAHub(t *testing.T) {
	if _, err := NewPolicy(Config{Operators: []string{"op@x"}}); err == nil || !strings.Contains(err.Error(), "manager") {
		t.Fatalf("empty manager, not a hub: %v", err)
	}
	p, err := NewPolicy(Config{NoManager: true, Operators: []string{"op@x"}, Handles: map[string]string{"op@x": "op"}})
	if err != nil {
		t.Fatalf("a hub's config: %v", err)
	}
	if p.Tier("op@x") != TierOperator || p.Handle(User("op@x")) != "op" {
		t.Fatal("a hub's operator")
	}
	for name, edit := range map[string]func(*Config){
		"manager":       func(c *Config) { c.Manager = "mgr" },
		"workers":       func(c *Config) { c.Workers = []string{"a"} },
		"contacts":      func(c *Config) { c.Contacts = map[string][]string{"con@x": {"a"}} },
		"room contacts": func(c *Config) { c.RoomContacts = []string{"con@x"} },
		"named":         func(c *Config) { c.Named = []Named{{Name: "pair"}} },
	} {
		c := Config{NoManager: true, Operators: []string{"op@x"}}
		edit(&c)
		if _, err := NewPolicy(c); err == nil || !strings.Contains(err.Error(), "no manager (a hub)") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
