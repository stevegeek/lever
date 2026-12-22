package rooms

import (
	"strings"
	"testing"
)

// The policy answers as the table did for the same config, and refuses
// what the table refused of the policy part.
func TestPolicyMatchesTable(t *testing.T) {
	c := fixtureConfig()
	c.Pins = map[string]string{"00000000-0000-4000-8000-000000000001": strings.Repeat("ab", 16)}
	tb, err := New(c, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	p, err := NewPolicy(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{"op@x", "OP@X", "con@x", "con3@x", "nobody@x", ""} {
		if p.Tier(l) != tb.Tier(l) {
			t.Errorf("Tier(%q) = %q, table %q", l, p.Tier(l), tb.Tier(l))
		}
	}
	for _, q := range append(fixtureParties(), User("CON3@x"), Party{Kind: "other", Name: "x"}) {
		if p.Handle(q) != tb.Handle(q) {
			t.Errorf("Handle(%v) = %q, table %q", q, p.Handle(q), tb.Handle(q))
		}
	}
	for inst := range c.Pins {
		fp, ok := p.Pin(inst)
		tfp, tok := tb.Pin(inst)
		if fp != tfp || ok != tok {
			t.Errorf("Pin(%s) = %q %v, table %q %v", inst, fp, ok, tfp, tok)
		}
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
