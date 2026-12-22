package rooms

import (
	"strings"
	"testing"
)

// The policy's answers on the fixture.
func TestPolicy(t *testing.T) {
	c := fixtureConfig()
	pinned := "00000000-0000-4000-8000-000000000001"
	c.Pins = map[string]string{pinned: strings.Repeat("ab", 16)}
	p, err := NewPolicy(c)
	if err != nil {
		t.Fatal(err)
	}
	for l, want := range map[string]string{"op@x": TierOperator, "OP@X": TierOperator, "con@x": TierContact,
		"con3@x": TierContact, "nobody@x": "", "": ""} {
		if got := p.Tier(l); got != want {
			t.Errorf("Tier(%q) = %q, want %q", l, got, want)
		}
	}
	for q, want := range map[Party]string{Agent("a"): "a", Agent("s1"): "s1", User("op@x"): "op", User("CON3@x"): "carol",
		User("con@x"): "", User("nobody@x"): "", {Kind: "other", Name: "x"}: ""} {
		if got := p.Handle(q); got != want {
			t.Errorf("Handle(%v) = %q, want %q", q, got, want)
		}
	}
	if fp, ok := p.Pin(pinned); !ok || fp != c.Pins[pinned] {
		t.Errorf("Pin(%s) = %q %v", pinned, fp, ok)
	}
	if _, ok := p.Pin("00000000-0000-4000-8000-000000000002"); ok {
		t.Error("an instance config does not pin is pinned")
	}
	var none *Policy
	if none.Tier("op@x") != "" || none.Handle(User("op@x")) != "" {
		t.Error("a nil policy answers")
	}
}

func TestPolicyRefuses(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(*Config)
		want string
	}{
		"duplicate worker":      {func(c *Config) { c.Workers = append(c.Workers, "a") }, `"a" is listed twice`},
		"no manager":            {func(c *Config) { c.Manager = "" }, "manager"},
		"operator and contact":  {func(c *Config) { c.Operators = append(c.Operators, "CON@x") }, "listed twice"},
		"login with space":      {func(c *Config) { c.Operators = append(c.Operators, "a b") }, "login"},
		"contact lists unknown": {func(c *Config) { c.Contacts["con@x"] = []string{"s1"} }, "not the manager or a config worker"},
		"contact lists twice":   {func(c *Config) { c.Contacts["con@x"] = []string{"a", "a"} }, "twice"},
		"room contact unknown":  {func(c *Config) { c.RoomContacts = append(c.RoomContacts, "nobody@x") }, "not a contact"},
		"room contact twice":    {func(c *Config) { c.RoomContacts = append(c.RoomContacts, "CON3@x") }, "twice"},
		"handle unknown login":  {func(c *Config) { c.Handles["nobody@x"] = "nob" }, "not a login"},
		"handle malformed":      {func(c *Config) { c.Handles["con@x"] = "Bad" }, "must match"},
		"handle is an agent":    {func(c *Config) { c.Handles["con@x"] = "b" }, "agent's name"},
		"handle twice":          {func(c *Config) { c.Handles["con@x"] = "carol" }, "is given to"},
		"two handles by case":   {func(c *Config) { c.Handles["OP@x"] = "op2" }, "two handles"},
		"bad pin":               {func(c *Config) { c.Pins = map[string]string{"x": "y"} }, "pin"},
		"hub with workers":      {func(c *Config) { c.NoManager, c.Manager = true, "" }, "no manager"},
	} {
		c := fixtureConfig()
		tc.edit(&c)
		if _, err := NewPolicy(c); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}
