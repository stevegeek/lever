package rooms

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// fakeRegistry is the broker's registry of spawned agents.
type fakeRegistry map[string]Spawned

func (r fakeRegistry) Spawned(name string) (Spawned, bool) { s, ok := r[name]; return s, ok }
func (r fakeRegistry) Names() []string {
	var out []string
	for n := range r {
		out = append(out, n)
	}
	return out
}

// The fixture of the plan's table test: a manager; workers a and b in
// room:pair; worker c in no configured room; s1 spawned by the manager; s2
// spawned by the operator; t1 and t2 from a template that names room:pool;
// z sealed by its record; z2 sealed by its template now; g, whose template
// has left the config; operator op@x; contact con@x listing a; contact
// con2@x listing the manager.
func fixtureConfig() Config {
	return Config{
		Manager:   "mgr",
		Workers:   []string{"a", "b", "c"},
		Operators: []string{"op@x"},
		Contacts:  map[string][]string{"con@x": {"a"}, "con2@x": {"mgr"}},
		Named:     []Named{{Name: "pair", Members: []string{"a", "b"}}, {Name: "pool"}},
	}
}

func fixtureRegistry() fakeRegistry {
	return fakeRegistry{
		"s1": {ManagerMay: true},
		"s2": {},
		"t1": {Rooms: []string{"pool"}},
		"t2": {Rooms: []string{"pool"}},
		// The broker computes Sealed from the record or the template now; a
		// sealed agent's other fields must not matter.
		"z":  {Sealed: true, ManagerMay: true, Rooms: []string{"pool"}},
		"z2": {Sealed: true, ManagerMay: true, Rooms: []string{"pool"}},
		"g":  {},
	}
}

func fixture(t *testing.T) *Table {
	t.Helper()
	tb, err := New(fixtureConfig(), fixtureRegistry())
	if err != nil {
		t.Fatal(err)
	}
	return tb
}

var (
	agentNames = []string{"mgr", "a", "b", "c", "s1", "s2", "t1", "t2", "z", "z2", "g", "unknown"}
	loginNames = []string{"op@x", "con@x", "con2@x", "nobody@x"}
)

func fixtureParties() []Party {
	var ps []Party
	for _, n := range agentNames {
		ps = append(ps, Agent(n))
	}
	for _, l := range loginNames {
		ps = append(ps, User(l))
	}
	return ps
}

// fixtureRooms is every room id the fixture can form, existing or not.
func fixtureRooms() []string {
	var rs []string
	for _, a := range agentNames {
		for _, l := range loginNames {
			rs = append(rs, DM(a, l))
		}
		rs = append(rs, AgentRoom(a))
	}
	return append(rs, NamedRoom("pair"), NamedRoom("pool"), NamedRoom("nope"))
}

func triple(p Party, act Action, room string) string {
	return fmt.Sprintf("%s %d %s", p, act, room)
}

// expectedTrue is the whole list of allowed (party, action, room) triples.
func expectedTrue() map[string]bool {
	want := map[string]bool{}
	both := func(room string, ps ...Party) {
		for _, p := range ps {
			want[triple(p, Post, room)] = true
			want[triple(p, Read, room)] = true
		}
	}
	existing := []string{}
	// Web chat: the operator with every agent that is known and not sealed.
	for _, a := range []string{"mgr", "a", "b", "c", "s1", "s2", "t1", "t2", "g"} {
		both(DM(a, "op@x"), Agent(a), User("op@x"))
		existing = append(existing, DM(a, "op@x"))
	}
	both(DM("a", "con@x"), Agent("a"), User("con@x"))
	both(DM("mgr", "con2@x"), Agent("mgr"), User("con2@x"))
	existing = append(existing, DM("a", "con@x"), DM("mgr", "con2@x"))
	// The manager's rooms: config workers, and s1, which the manager
	// spawned from a template that still lets it.
	for _, a := range []string{"a", "b", "c", "s1"} {
		both(AgentRoom(a), Agent(a), Agent("mgr"))
		existing = append(existing, AgentRoom(a))
	}
	both(NamedRoom("pair"), Agent("a"), Agent("b"))
	both(NamedRoom("pool"), Agent("t1"), Agent("t2"))
	existing = append(existing, NamedRoom("pair"), NamedRoom("pool"))
	// The operator reads every room of its instance.
	for _, r := range existing {
		want[triple(User("op@x"), Read, r)] = true
	}
	return want
}

// 1. Exhaustive: anything not on the list is false.
func TestMayExhaustive(t *testing.T) {
	tb := fixture(t)
	want := expectedTrue()
	seen := 0
	for _, p := range fixtureParties() {
		for _, r := range fixtureRooms() {
			for _, act := range []Action{Post, Read} {
				k := triple(p, act, r)
				if got := tb.May(p, act, r); got != want[k] {
					t.Errorf("May(%s) = %v, want %v", k, got, want[k])
				}
				if want[k] {
					seen++
				}
			}
		}
	}
	if seen != len(want) {
		t.Fatalf("the expected list has %d triples the loop never formed", len(want)-seen)
	}
}

// 2. A sealed agent is in no room, whether by record or by template.
func TestSealedInNoRoom(t *testing.T) {
	tb := fixture(t)
	for _, z := range []Party{Agent("z"), Agent("z2")} {
		for _, r := range fixtureRooms() {
			for _, act := range []Action{Post, Read} {
				if tb.May(z, act, r) {
					t.Errorf("sealed %s may %d %s", z, act, r)
				}
			}
		}
		for _, x := range fixtureParties() {
			if r, ok := tb.Between(z, x); ok {
				t.Errorf("Between(%s, %s) = %s", z, x, r)
			}
			if r, ok := tb.Between(x, z); ok {
				t.Errorf("Between(%s, %s) = %s", x, z, r)
			}
		}
		if p := tb.Peers(z); len(p) != 0 {
			t.Errorf("Peers(%s) = %v", z, p)
		}
	}
}

// 3. The answers come from config and the registry only.
func TestOnlyConfigAndRegistry(t *testing.T) {
	tb1, tb2 := fixture(t), fixture(t)
	for _, p := range fixtureParties() {
		for _, r := range fixtureRooms() {
			for _, act := range []Action{Post, Read} {
				if tb1.May(p, act, r) != tb2.May(p, act, r) {
					t.Errorf("two tables from the same input differ on %s", triple(p, act, r))
				}
			}
		}
	}
	c := fixtureConfig()
	c.Named = c.Named[1:]
	tb, err := New(c, fixtureRegistry())
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := tb.Between(Agent("a"), Agent("b")); ok {
		t.Errorf("without room:pair, Between(a, b) = %s", r)
	}
	c = fixtureConfig()
	c.Contacts["con@x"] = nil
	tb, err = New(c, fixtureRegistry())
	if err != nil {
		t.Fatal(err)
	}
	if tb.May(User("con@x"), Read, DM("a", "con@x")) || tb.May(Agent("a"), Post, DM("a", "con@x")) {
		t.Error("dm:a:con@x still exists after a left con@x's agents")
	}
	// The registry is read at every check: a destroyed agent leaves its
	// rooms at once.
	reg := fixtureRegistry()
	tb, err = New(fixtureConfig(), reg)
	if err != nil {
		t.Fatal(err)
	}
	delete(reg, "t2")
	if r, ok := tb.Between(Agent("t1"), Agent("t2")); ok {
		t.Errorf("Between(t1, t2) = %s after t2 left the registry", r)
	}
}

// 4. Between is symmetric, with the same room.
func TestBetweenSymmetric(t *testing.T) {
	tb := fixture(t)
	for _, x := range fixtureParties() {
		for _, y := range fixtureParties() {
			r1, ok1 := tb.Between(x, y)
			r2, ok2 := tb.Between(y, x)
			if ok1 != ok2 || r1 != r2 {
				t.Errorf("Between(%s, %s) = %q %v but Between(%s, %s) = %q %v", x, y, r1, ok1, y, x, r2, ok2)
			}
			if ok1 && (!tb.May(x, Post, r1) || !tb.May(y, Post, r1)) {
				t.Errorf("Between(%s, %s) = %s, which one of them may not post in", x, y, r1)
			}
		}
	}
}

// 5. The operator reads every existing room and posts only in its own dm:
// rooms; a contact reads and posts only in its own.
func TestOperatorAndContact(t *testing.T) {
	tb := fixture(t)
	op, con := User("op@x"), User("con@x")
	for _, r := range fixtureRooms() {
		_, _, isDM := ParseDM(r)
		ownDM := isDM && strings.HasSuffix(r, ":op@x")
		exists := false
		for _, p := range fixtureParties() {
			if p != op && tb.May(p, Post, r) {
				exists = true
			}
		}
		if exists && !tb.May(op, Read, r) {
			t.Errorf("operator may not read existing room %s", r)
		}
		if tb.May(op, Post, r) && !ownDM {
			t.Errorf("operator may post in %s", r)
		}
		if got := tb.May(con, Post, r) || tb.May(con, Read, r); got != (r == DM("a", "con@x")) {
			t.Errorf("contact on %s: %v", r, got)
		}
	}
	if tb.Tier("OP@X") != TierOperator || tb.Tier("con2@x") != TierContact || tb.Tier("nobody@x") != "" {
		t.Error("Tier")
	}
	var nilTable *Table
	if nilTable.Tier("op@x") != "" {
		t.Error("nil table has a tier")
	}
}

// 6 and 7. The manager's rooms and the workers' rooms.
func TestBetweenCases(t *testing.T) {
	tb := fixture(t)
	for _, tc := range []struct {
		a, b Party
		room string // "" means refused
	}{
		{Agent("mgr"), Agent("s1"), AgentRoom("s1")},
		{Agent("mgr"), Agent("s2"), ""},
		{Agent("mgr"), Agent("g"), ""},
		{Agent("mgr"), Agent("a"), AgentRoom("a")},
		{Agent("a"), Agent("b"), NamedRoom("pair")},
		{Agent("a"), Agent("c"), ""},
		{Agent("t1"), Agent("t2"), NamedRoom("pool")},
		{Agent("t1"), Agent("a"), ""},
		{Agent("g"), Agent("t1"), ""},
		{Agent("a"), User("con@x"), DM("a", "con@x")},
		{Agent("b"), User("con@x"), ""},
		{Agent("mgr"), User("CON2@x"), DM("mgr", "con2@x")},
		{Agent("s2"), User("op@x"), DM("s2", "op@x")},
		{User("op@x"), User("con@x"), ""},
		{Agent("unknown"), User("op@x"), ""},
		{Agent("a"), User("nobody@x"), ""},
		// A party writing to itself uses a room it is in.
		{Agent("c"), Agent("c"), DM("c", "op@x")},
		{User("op@x"), User("op@x"), ""},
	} {
		r, ok := tb.Between(tc.a, tc.b)
		if ok != (tc.room != "") || r != tc.room {
			t.Errorf("Between(%s, %s) = %q %v, want %q", tc.a, tc.b, r, ok, tc.room)
		}
	}
	// With no logins, a worker's own room with the manager permits writing
	// to itself.
	c := fixtureConfig()
	c.Operators, c.Contacts = nil, nil
	tb, err := New(c, fixtureRegistry())
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := tb.Between(Agent("c"), Agent("c")); !ok || r != AgentRoom("c") {
		t.Errorf("Between(c, c) = %q %v", r, ok)
	}
	if r, ok := tb.Between(Agent("mgr"), Agent("mgr")); !ok || r != AgentRoom("a") {
		t.Errorf("Between(mgr, mgr) = %q %v", r, ok)
	}
	if r, ok := tb.Between(Agent("g"), Agent("g")); ok {
		t.Errorf("g is in no room, but Between(g, g) = %q", r)
	}
}

// 8. Closed on bad input.
func TestClosedOnBadInput(t *testing.T) {
	var nilTable *Table
	if nilTable.May(Agent("a"), Post, AgentRoom("a")) {
		t.Error("nil table allows")
	}
	if _, ok := nilTable.Between(Agent("a"), Agent("mgr")); ok || nilTable.Peers(Agent("a")) != nil {
		t.Error("nil table Between or Peers")
	}
	tb := fixture(t)
	if tb.May(Party{}, Read, AgentRoom("a")) || tb.May(Party{Kind: "robot", Name: "a"}, Read, AgentRoom("a")) ||
		tb.May(Party{Kind: KindAgent}, Read, AgentRoom("a")) {
		t.Error("a zero or unknown-kind party is allowed")
	}
	if tb.May(Agent("a"), 0, AgentRoom("a")) || tb.May(Agent("a"), Read+1, AgentRoom("a")) {
		t.Error("an unknown action is allowed")
	}
	bad := []string{"", "dm:", "dm:a", "dm::x", "dm:a:", "room:", "agent:", "agent:mgr", "dm:A:op@x",
		"dm:a:OP@x", "dm:a:op x", "x:a", "Agent:a", "room:pair ", " agent:a", "dm:a:op@x\n"}
	for _, r := range bad {
		for _, p := range fixtureParties() {
			for _, act := range []Action{Post, Read} {
				if tb.May(p, act, r) {
					t.Errorf("May(%s, %d, %q)", p, act, r)
				}
			}
		}
	}
	// A login that differs only in case is the same party.
	if !tb.May(User("Op@X"), Post, DM("a", "op@x")) || !tb.May(Party{Kind: KindUser, Name: "CON@x"}, Post, DM("a", "CON@X")) {
		t.Error("login case changes the party")
	}
	if User("Op@X") != User("op@x") {
		t.Error("User does not lowercase")
	}
	// Agent names are exact: a registry cannot answer for a malformed name.
	reg := fixtureRegistry()
	reg["Bad"] = Spawned{ManagerMay: true}
	reg["mgr"] = Spawned{Sealed: true} // config names are never looked up
	tb, err := New(fixtureConfig(), reg)
	if err != nil {
		t.Fatal(err)
	}
	if tb.May(Agent("Bad"), Post, DM("Bad", "op@x")) || slices.Contains(tb.Peers(User("op@x")), Agent("Bad")) {
		t.Error("malformed spawned name allowed")
	}
	if !tb.May(Agent("mgr"), Post, AgentRoom("a")) {
		t.Error("the registry overrode config for the manager")
	}
}

// 9. Ids round-trip.
func TestIDs(t *testing.T) {
	for _, l := range []string{"op@x", "Op:Er@x:y", "a:b:c", "x"} {
		agent, login, ok := ParseDM(DM("worker-1", l))
		if !ok || agent != "worker-1" || login != strings.ToLower(l) {
			t.Errorf("ParseDM(DM(worker-1, %q)) = %q %q %v", l, agent, login, ok)
		}
	}
	if AgentRoom("a") != "agent:a" || NamedRoom("pair") != "room:pair" || DM("a", "B@x") != "dm:a:b@x" {
		t.Error("ids")
	}
	if Agent("a").String() != "agent:a" || User("B@x").String() != "user:b@x" {
		t.Error("party strings")
	}
}

func TestPeers(t *testing.T) {
	tb := fixture(t)
	for _, p := range fixtureParties() {
		peers := tb.Peers(p)
		if !slices.IsSortedFunc(peers, func(x, y Party) int { return strings.Compare(x.String(), y.String()) }) {
			t.Errorf("Peers(%s) not sorted: %v", p, peers)
		}
		if len(slices.Compact(slices.Clone(peers))) != len(peers) {
			t.Errorf("Peers(%s) has duplicates: %v", p, peers)
		}
		for _, q := range peers {
			if q == p || q == Agent("z") || q == Agent("z2") {
				t.Errorf("Peers(%s) holds %s", p, q)
			}
			if _, ok := tb.Between(p, q); !ok {
				t.Errorf("Peers(%s) holds %s, which it shares no room with", p, q)
			}
		}
	}
	for _, tc := range []struct {
		p    Party
		want string
	}{
		{Agent("a"), "agent:b agent:mgr user:con@x user:op@x"},
		{Agent("mgr"), "agent:a agent:b agent:c agent:s1 user:con2@x user:op@x"},
		{Agent("t1"), "agent:t2 user:op@x"},
		{User("con@x"), "agent:a"},
		{User("op@x"), "agent:a agent:b agent:c agent:g agent:mgr agent:s1 agent:s2 agent:t1 agent:t2"},
		{User("nobody@x"), ""},
	} {
		var got []string
		for _, q := range tb.Peers(tc.p) {
			got = append(got, q.String())
		}
		if strings.Join(got, " ") != tc.want {
			t.Errorf("Peers(%s) = %v, want %s", tc.p, got, tc.want)
		}
	}
}

func TestNewRefuses(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(*Config)
		want string
	}{
		"duplicate worker":       {func(c *Config) { c.Workers = append(c.Workers, "a") }, `"a" is listed twice`},
		"worker is the manager":  {func(c *Config) { c.Workers = append(c.Workers, "mgr") }, `"mgr" is listed twice`},
		"malformed worker":       {func(c *Config) { c.Workers = append(c.Workers, "a:b") }, "worker"},
		"no manager":             {func(c *Config) { c.Manager = "" }, "manager"},
		"operator and contact":   {func(c *Config) { c.Operators = append(c.Operators, "CON@x") }, "listed twice"},
		"duplicate operator":     {func(c *Config) { c.Operators = append(c.Operators, "OP@x") }, "listed twice"},
		"empty login":            {func(c *Config) { c.Operators = append(c.Operators, "") }, "login"},
		"login with space":       {func(c *Config) { c.Operators = append(c.Operators, "a b") }, "login"},
		"contact lists unknown":  {func(c *Config) { c.Contacts["con@x"] = []string{"s1"} }, "not the manager or a config worker"},
		"contact lists twice":    {func(c *Config) { c.Contacts["con@x"] = []string{"a", "a"} }, "twice"},
		"member not an agent":    {func(c *Config) { c.Named[0].Members = []string{"a", "s1"} }, "not the manager or a config worker"},
		"member twice":           {func(c *Config) { c.Named[0].Members = []string{"a", "a"} }, "twice"},
		"room declared twice":    {func(c *Config) { c.Named = append(c.Named, Named{Name: "pair"}) }, "declared twice"},
		"malformed room name":    {func(c *Config) { c.Named[0].Name = "Pair" }, "room name"},
		"room name with a colon": {func(c *Config) { c.Named[0].Name = "a:b" }, "room name"},
	} {
		c := fixtureConfig()
		tc.edit(&c)
		if _, err := New(c, nil); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
	// New copies its input: a later change to the caller's slices does not
	// change the table.
	c := fixtureConfig()
	tb, err := New(c, nil)
	if err != nil {
		t.Fatal(err)
	}
	c.Named[0].Members[1] = "c"
	if _, ok := tb.Between(Agent("a"), Agent("b")); !ok {
		t.Error("the table aliases the caller's config")
	}
}
