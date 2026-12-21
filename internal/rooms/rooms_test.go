package rooms

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/mention"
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

// fakeBook is the room book.
type fakeBook []PageRoom

func (b fakeBook) PageRooms() []PageRoom { return b }

// Page room keys of the fixture.
var (
	pk1   = "page:" + strings.Repeat("1", 32)
	pk2   = "page:" + strings.Repeat("2", 32)
	pk3   = "page:" + strings.Repeat("3", 32)
	pk4   = "page:" + strings.Repeat("4", 32)
	pkBad = "page:" + strings.Repeat("A", 32)
)

// The fixture of the plan's table test: a manager; workers a and b in
// room:pair; worker c in no configured room of agents only; s1 spawned by
// the manager; s2 spawned by the operator; t1 and t2 from a template that
// names room:pool; t3 from a template that names room:docs, which holds a
// contact, so t3 is not in it; z sealed by its record; z2 sealed by its
// template now; g, whose template has left the config; operator op@x with
// the handle op; contact con@x listing a; contact con2@x listing the
// manager; contact con3@x (handle carol) listing b, on the room contacts
// list; contact con4@x listing c, not on it.
//
// Configured rooms: pair (a, b), pool (template only), core (mgr, a and the
// operator), docs (b, c and con3@x). Page rooms: p1 (c, s2, the operator;
// con4@x, sealed z and an unknown agent are listed but are not members), a
// page room named core (hidden by the configured room), p3 (s2, t1 and
// con3@x), p4 (s2 and c), and one with a malformed key.
func fixtureConfig() Config {
	return Config{
		Manager:      "mgr",
		Workers:      []string{"a", "b", "c"},
		Operators:    []string{"op@x"},
		Contacts:     map[string][]string{"con@x": {"a"}, "con2@x": {"mgr"}, "con3@x": {"b"}, "con4@x": {"c"}},
		RoomContacts: []string{"con3@x"},
		Handles:      map[string]string{"op@x": "op", "con3@x": "carol"},
		Named: []Named{
			{Name: "pair", Members: []string{"a", "b"}},
			{Name: "pool"},
			{Name: "core", Members: []string{"mgr", "a"}, People: []string{"OP@x"}},
			{Name: "docs", Members: []string{"b", "c"}, People: []string{"con3@x"}},
		},
	}
}

func fixtureRegistry() fakeRegistry {
	return fakeRegistry{
		"s1": {ManagerMay: true},
		"s2": {},
		"t1": {Rooms: []string{"pool"}},
		"t2": {Rooms: []string{"pool"}},
		"t3": {Rooms: []string{"docs"}},
		// The broker computes Sealed from the record or the template now; a
		// sealed agent's other fields must not matter.
		"z":  {Sealed: true, ManagerMay: true, Rooms: []string{"pool"}},
		"z2": {Sealed: true, ManagerMay: true, Rooms: []string{"pool"}},
		"g":  {},
	}
}

func fixtureBook() fakeBook {
	return fakeBook{
		{Key: pk1, Name: "p1", Members: []Party{Agent("c"), Agent("s2"), User("op@x"), User("con4@x"), Agent("z"), Agent("ghost")}},
		{Key: pk2, Name: "core", Members: []Party{Agent("c"), Agent("s1")}},
		{Key: pk3, Name: "p3", Members: []Party{Agent("s2"), Agent("t1"), {Kind: KindUser, Name: "CON3@x"}}},
		{Key: pk4, Name: "p4", Members: []Party{Agent("s2"), Agent("c")}},
		{Key: pkBad, Name: "bad", Members: []Party{Agent("a"), Agent("c")}},
	}
}

func fixture(t *testing.T) *Table {
	t.Helper()
	tb, err := New(fixtureConfig(), fixtureRegistry(), fixtureBook(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return tb
}

var (
	agentNames = []string{"mgr", "a", "b", "c", "s1", "s2", "t1", "t2", "t3", "z", "z2", "g", "ghost", "unknown"}
	loginNames = []string{"op@x", "con@x", "con2@x", "con3@x", "con4@x", "nobody@x"}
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

// fixtureRooms is every room key the fixture can form, existing or not.
func fixtureRooms() []string {
	var rs []string
	for _, a := range agentNames {
		for _, l := range loginNames {
			rs = append(rs, DM(a, l))
		}
		rs = append(rs, AgentRoom(a))
	}
	return append(rs, NamedRoom("pair"), NamedRoom("pool"), NamedRoom("core"), NamedRoom("docs"), NamedRoom("nope"),
		NamedRoom("p1"), pk1, pk2, pk3, pk4, pkBad, "page:"+strings.Repeat("5", 32))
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
	for _, a := range []string{"mgr", "a", "b", "c", "s1", "s2", "t1", "t2", "t3", "g"} {
		both(DM(a, "op@x"), Agent(a), User("op@x"))
		existing = append(existing, DM(a, "op@x"))
	}
	both(DM("a", "con@x"), Agent("a"), User("con@x"))
	both(DM("mgr", "con2@x"), Agent("mgr"), User("con2@x"))
	both(DM("b", "con3@x"), Agent("b"), User("con3@x"))
	both(DM("c", "con4@x"), Agent("c"), User("con4@x"))
	existing = append(existing, DM("a", "con@x"), DM("mgr", "con2@x"), DM("b", "con3@x"), DM("c", "con4@x"))
	// The manager's rooms: config workers, and s1, which the manager
	// spawned from a template that still lets it.
	for _, a := range []string{"a", "b", "c", "s1"} {
		both(AgentRoom(a), Agent(a), Agent("mgr"))
		existing = append(existing, AgentRoom(a))
	}
	both(NamedRoom("pair"), Agent("a"), Agent("b"))
	both(NamedRoom("pool"), Agent("t1"), Agent("t2"))
	// People are members of configured rooms only where people: lists
	// them; a template cannot add an agent to a room with a contact.
	both(NamedRoom("core"), Agent("mgr"), Agent("a"), User("op@x"))
	both(NamedRoom("docs"), Agent("b"), Agent("c"), User("con3@x"))
	// Page rooms: only members that exist, and a contact only on the room
	// contacts list. The page room named core is not a room, nor is the one
	// with a malformed key.
	both(pk1, Agent("c"), Agent("s2"), User("op@x"))
	both(pk3, Agent("s2"), Agent("t1"), User("con3@x"))
	both(pk4, Agent("s2"), Agent("c"))
	existing = append(existing, NamedRoom("pair"), NamedRoom("pool"), NamedRoom("core"), NamedRoom("docs"), pk1, pk3, pk4)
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
			if r, ok := between(tb, z, x); ok {
				t.Errorf("Between(%s, %s) = %s", z, x, r)
			}
			if r, ok := between(tb, x, z); ok {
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
	tb, err := New(c, fixtureRegistry(), fixtureBook(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := between(tb, Agent("a"), Agent("b")); ok {
		t.Errorf("without room:pair, Between(a, b) = %s", r)
	}
	c = fixtureConfig()
	c.Contacts["con@x"] = nil
	tb, err = New(c, fixtureRegistry(), fixtureBook(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if tb.May(User("con@x"), Read, DM("a", "con@x")) || tb.May(Agent("a"), Post, DM("a", "con@x")) {
		t.Error("dm:a:con@x still exists after a left con@x's agents")
	}
	// The registry is read at every check: a destroyed agent leaves its
	// rooms at once.
	reg := fixtureRegistry()
	tb, err = New(fixtureConfig(), reg, fixtureBook(), nil)
	if err != nil {
		t.Fatal(err)
	}
	delete(reg, "t2")
	if r, ok := between(tb, Agent("t1"), Agent("t2")); ok {
		t.Errorf("Between(t1, t2) = %s after t2 left the registry", r)
	}
}

// 4. Between is symmetric, with the same room.
func TestBetweenSymmetric(t *testing.T) {
	tb := fixture(t)
	for _, x := range fixtureParties() {
		for _, y := range fixtureParties() {
			r1, ok1 := between(tb, x, y)
			r2, ok2 := between(tb, y, x)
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
// rooms and the rooms that list it; a contact reads and posts only in its
// own, and in configured or page rooms only while room contacts lists it.
func TestOperatorAndContact(t *testing.T) {
	tb := fixture(t)
	op, con := User("op@x"), User("con@x")
	for _, r := range fixtureRooms() {
		_, _, isDM := ParseDM(r)
		ownDM := isDM && strings.HasSuffix(r, ":op@x") || r == NamedRoom("core") || r == pk1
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
		con3 := r == DM("b", "con3@x") || r == NamedRoom("docs") || r == pk3
		if got := tb.May(User("con3@x"), Post, r) || tb.May(User("con3@x"), Read, r); got != con3 {
			t.Errorf("room contact on %s: %v", r, got)
		}
		if got := tb.May(User("con4@x"), Post, r) || tb.May(User("con4@x"), Read, r); got != (r == DM("c", "con4@x")) {
			t.Errorf("contact not on the list, on %s: %v", r, got)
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
		// A party and itself have no room between them.
		{Agent("c"), Agent("c"), ""},
		{Agent("mgr"), Agent("mgr"), ""},
		{User("op@x"), User("OP@x"), ""},
		// Two agents: a room with no person first, then one with people,
		// never one with a contact.
		{Agent("mgr"), Agent("a"), AgentRoom("a")}, // core holds the operator too
		{Agent("c"), Agent("s2"), pk4},             // p1 comes first but holds a person
		{Agent("b"), Agent("c"), ""},               // docs holds a contact
		{Agent("s2"), Agent("t1"), ""},             // p3 holds a contact
		{Agent("c"), Agent("s1"), ""},              // the page room named core is hidden
		{Agent("a"), Agent("c"), ""},               // the page room with a bad key is no room
		{Agent("t3"), Agent("b"), ""},              // a template cannot join a contact room
		// An agent and a person: their room of two only, never a shared room.
		{Agent("c"), User("con3@x"), ""},
		{Agent("b"), User("con3@x"), DM("b", "con3@x")},
	} {
		r, ok := between(tb, tc.a, tc.b)
		if ok != (tc.room != "") || r != tc.room {
			t.Errorf("Between(%s, %s) = %q %v, want %q", tc.a, tc.b, r, ok, tc.room)
		}
	}
}

// Between(a, a) is no room, and Between says why there is none.
func TestBetweenReasons(t *testing.T) {
	tb := fixture(t)
	for _, p := range fixtureParties() {
		if r, err := tb.Between(p, p); r != "" || err != ErrNoRoom {
			t.Errorf("Between(%s, %s) = %q %v", p, p, r, err)
		}
	}
	for _, tc := range []struct {
		a, b Party
		want error
	}{
		{Agent("a"), Agent("b"), nil},
		{Agent("b"), Agent("c"), ErrContactOnly},   // only docs, which holds a contact
		{Agent("s2"), Agent("t1"), ErrContactOnly}, // only p3, which holds a contact
		{Agent("a"), Agent("c"), ErrNoRoom},
		{Agent("t3"), Agent("b"), ErrNoRoom}, // a template cannot join a contact room
		{Agent("b"), User("con@x"), ErrNoRoom},
		{User("op@x"), User("con@x"), ErrNoRoom},
		{Agent("z"), Agent("a"), ErrNoRoom},
	} {
		for _, pair := range [][2]Party{{tc.a, tc.b}, {tc.b, tc.a}} {
			if _, err := tb.Between(pair[0], pair[1]); err != tc.want {
				t.Errorf("Between(%s, %s) err = %v, want %v", pair[0], pair[1], err, tc.want)
			}
		}
	}
	var nilTable *Table
	if _, err := nilTable.Between(Agent("a"), Agent("b")); err != ErrNoRoom {
		t.Errorf("nil table: %v", err)
	}
}

// between is Between as a found flag, for the tests that need no reason.
func between(tb *Table, a, b Party) (string, bool) {
	r, err := tb.Between(a, b)
	return r, err == nil
}

// 8. Closed on bad input.
func TestClosedOnBadInput(t *testing.T) {
	var nilTable *Table
	if nilTable.May(Agent("a"), Post, AgentRoom("a")) {
		t.Error("nil table allows")
	}
	if _, ok := between(nilTable, Agent("a"), Agent("mgr")); ok || nilTable.Peers(Agent("a")) != nil {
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
	tb, err := New(fixtureConfig(), reg, fixtureBook(), nil)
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
	for _, l := range []string{"op@x", "Op.Er+1@x.y", "x"} {
		agent, login, ok := ParseDM(DM("worker-1", l))
		if !ok || agent != "worker-1" || login != strings.ToLower(l) {
			t.Errorf("ParseDM(DM(worker-1, %q)) = %q %q %v", l, agent, login, ok)
		}
	}
	// A login holds no separator, control character or hidden line break.
	for _, l := range []string{"", "a:b@x", "a/b@x", "a,b@x", "a b@x", "a\tb", "a\u2028b", "a\u2029b", "a\u0085b", "a\u00a0b", "a\x7fb", "a\u200db", "a\ufeffb"} {
		if _, _, ok := ParseDM("dm:a:" + l); ok {
			t.Errorf("ParseDM accepts login %q", l)
		}
	}
	if _, _, ok := ParseDM("dm:a:alice@example.com"); !ok {
		t.Error("ParseDM refuses a plain login")
	}
	if _, _, ok := ParseDM("dm:a:é@x"); !ok {
		t.Error("ParseDM refuses a non-ASCII login")
	}
	if !ValidPageKey(pk1) || ValidPageKey(pkBad) || ValidPageKey("page:"+strings.Repeat("1", 31)) ||
		ValidPageKey("page:"+strings.Repeat("1", 33)) || ValidPageKey("room:"+strings.Repeat("1", 32)) {
		t.Error("ValidPageKey")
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
			if _, ok := between(tb, p, q); !ok {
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
		{User("op@x"), "agent:a agent:b agent:c agent:g agent:mgr agent:s1 agent:s2 agent:t1 agent:t2 agent:t3"},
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
		"login with a slash":     {func(c *Config) { c.Operators = append(c.Operators, "a/b@x") }, "login"},
		"login with a colon":     {func(c *Config) { c.Operators = append(c.Operators, "a:b@x") }, "login"},
		"person unknown":         {func(c *Config) { c.Named[2].People = []string{"nobody@x"} }, "not a login"},
		"person twice":           {func(c *Config) { c.Named[2].People = []string{"op@x", "OP@X"} }, "twice"},
		"contact not listed":     {func(c *Config) { c.Named[3].People = []string{"con@x"} }, "room contacts does not list"},
		"room contact unknown":   {func(c *Config) { c.RoomContacts = append(c.RoomContacts, "nobody@x") }, "not a contact"},
		"room contact operator":  {func(c *Config) { c.RoomContacts = append(c.RoomContacts, "op@x") }, "not a contact"},
		"room contact twice":     {func(c *Config) { c.RoomContacts = append(c.RoomContacts, "CON3@x") }, "twice"},
		"handle unknown login":   {func(c *Config) { c.Handles["nobody@x"] = "nob" }, "not a login"},
		"handle malformed":       {func(c *Config) { c.Handles["con@x"] = "Bad" }, "must match"},
		"handle is an agent":     {func(c *Config) { c.Handles["con@x"] = "b" }, "agent's name"},
		"handle is the manager":  {func(c *Config) { c.Handles["con@x"] = "mgr" }, "agent's name"},
		"handle twice":           {func(c *Config) { c.Handles["con@x"] = "carol" }, "is given to"},
		"two handles by case":    {func(c *Config) { c.Handles["OP@x"] = "op2" }, "two handles"},
	} {
		c := fixtureConfig()
		tc.edit(&c)
		if _, err := New(c, nil, nil, nil); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
	// New copies its input: a later change to the caller's slices does not
	// change the table.
	c := fixtureConfig()
	tb, err := New(c, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	c.Named[0].Members[1] = "c"
	if _, ok := between(tb, Agent("a"), Agent("b")); !ok {
		t.Error("the table aliases the caller's config")
	}
}

// Members, Rooms and HoldsContact read the same lists May does.
func TestMembersRoomsHoldsContact(t *testing.T) {
	tb := fixture(t)
	str := func(ps []Party) string {
		var out []string
		for _, p := range ps {
			out = append(out, p.String())
		}
		return strings.Join(out, " ")
	}
	for _, tc := range []struct {
		room, want string
		ok         bool
	}{
		{NamedRoom("core"), "agent:mgr agent:a user:op@x", true},
		{NamedRoom("docs"), "agent:b agent:c user:con3@x", true},
		{NamedRoom("pool"), "agent:t1 agent:t2", true},
		{pk1, "agent:c agent:s2 user:op@x", true},
		{pk3, "agent:s2 agent:t1 user:con3@x", true},
		{pk2, "", false},
		{pkBad, "", false},
		{DM("a", "con@x"), "agent:a user:con@x", true},
		{AgentRoom("t3"), "", false},
	} {
		m, ok := tb.Members(tc.room)
		if ok != tc.ok || str(m) != tc.want {
			t.Errorf("Members(%s) = %q %v, want %q %v", tc.room, str(m), ok, tc.want, tc.ok)
		}
	}
	// Every member, and nobody else, may post: Members agrees with May.
	for _, r := range fixtureRooms() {
		m, _ := tb.Members(r)
		for _, p := range fixtureParties() {
			if tb.May(p, Post, r) != slices.Contains(m, p) {
				t.Errorf("Members(%s) and May(%s, Post) disagree", r, p)
			}
		}
	}
	for _, tc := range []struct {
		p    Party
		want []string
	}{
		{User("OP@x"), []string{DM("mgr", "op@x"), DM("a", "op@x"), DM("b", "op@x"), DM("c", "op@x"), DM("g", "op@x"),
			DM("s1", "op@x"), DM("s2", "op@x"), DM("t1", "op@x"), DM("t2", "op@x"), DM("t3", "op@x"), NamedRoom("core"), pk1}},
		{User("con3@x"), []string{DM("b", "con3@x"), NamedRoom("docs"), pk3}},
		{User("con4@x"), []string{DM("c", "con4@x")}},
		{Agent("c"), []string{DM("c", "con4@x"), DM("c", "op@x"), AgentRoom("c"), NamedRoom("docs"), pk1, pk4}},
		{Agent("t3"), []string{DM("t3", "op@x")}},
		{Agent("z"), nil},
		{Agent("ghost"), nil},
		{User("nobody@x"), nil},
	} {
		if got := tb.Rooms(tc.p); !slices.Equal(got, tc.want) {
			t.Errorf("Rooms(%s) = %q, want %q", tc.p, got, tc.want)
		}
	}
	// Rooms agrees with May for every party.
	for _, p := range fixtureParties() {
		got := tb.Rooms(p)
		for _, r := range fixtureRooms() {
			m, _ := tb.Members(r)
			if slices.Contains(got, r) != (tb.May(p, Post, r) && slices.Contains(m, norm(p))) {
				t.Errorf("Rooms(%s) and May disagree on %s", p, r)
			}
		}
	}
	for r, want := range map[string]bool{
		NamedRoom("docs"): true, pk3: true, DM("a", "con@x"): true,
		NamedRoom("core"): false, pk1: false, pk4: false, AgentRoom("a"): false,
		NamedRoom("nope"): false, pk2: false, DM("a", "op@x"): false,
	} {
		if got := tb.HoldsContact(r); got != want {
			t.Errorf("HoldsContact(%s) = %v", r, got)
		}
	}
	var nilTable *Table
	if _, ok := nilTable.Members(pk1); ok || nilTable.Rooms(Agent("a")) != nil || nilTable.HoldsContact(pk3) || nilTable.Handle(Agent("a")) != "" {
		t.Error("nil table answers")
	}
}

// The book is read at every check: a page room made, changed or deleted
// takes effect at once, and a contact or agent the table does not accept
// is never a member whatever the book says.
func TestBookReadAtEveryCheck(t *testing.T) {
	book := &mutableBook{}
	tb, err := New(fixtureConfig(), fixtureRegistry(), book, nil)
	if err != nil {
		t.Fatal(err)
	}
	if tb.May(Agent("a"), Post, pk1) {
		t.Fatal("a member of a room that is not in the book")
	}
	book.rooms = []PageRoom{{Key: pk1, Name: "new", Members: []Party{Agent("a"), Agent("b"), User("con@x"), User("con3@x")}}}
	if !tb.May(Agent("a"), Post, pk1) || !tb.May(User("con3@x"), Read, pk1) {
		t.Fatal("a room added to the book is not a room")
	}
	if tb.May(User("con@x"), Read, pk1) {
		t.Fatal("a contact off the room contacts list is a member of a page room")
	}
	if !tb.May(User("op@x"), Read, pk1) || tb.May(User("op@x"), Post, pk1) {
		t.Fatal("the operator reads a page room it is not in, and only reads")
	}
	// Two page rooms with one name: neither is trusted. The same for keys.
	book.rooms = append(book.rooms, PageRoom{Key: pk2, Name: "new", Members: []Party{Agent("a"), Agent("b")}})
	if tb.May(Agent("a"), Post, pk1) || tb.May(Agent("a"), Post, pk2) {
		t.Fatal("a page room with a duplicate name is a room")
	}
	book.rooms = []PageRoom{{Key: pk1, Name: "x1", Members: []Party{Agent("a"), Agent("b")}}, {Key: pk1, Name: "x2", Members: []Party{Agent("a")}}}
	if tb.May(Agent("a"), Post, pk1) {
		t.Fatal("a page room with a duplicate key is a room")
	}
	// A malformed name is no room.
	book.rooms = []PageRoom{{Key: pk1, Name: "Bad Name", Members: []Party{Agent("a"), Agent("b")}}}
	if tb.May(Agent("a"), Post, pk1) {
		t.Fatal("a page room with a malformed name is a room")
	}
	book.rooms = nil
	if tb.May(Agent("a"), Post, pk1) {
		t.Fatal("a deleted page room is still a room")
	}
	// The table copies nothing of a member list: a duplicate member counts once.
	book.rooms = []PageRoom{{Key: pk1, Name: "dup", Members: []Party{Agent("a"), Agent("a"), User("OP@x"), User("op@x")}}}
	if m, _ := tb.Members(pk1); len(m) != 2 {
		t.Fatalf("Members with duplicates = %v", m)
	}
}

type mutableBook struct{ rooms []PageRoom }

func (b *mutableBook) PageRooms() []PageRoom { return b.rooms }

// countingBook counts its reads, and hands out a different book on every
// read after the first: a public method that read it twice would see two.
type countingBook struct {
	reads int
	rooms []PageRoom
}

func (b *countingBook) PageRooms() []PageRoom {
	b.reads++
	if b.reads > 1 {
		return nil
	}
	return b.rooms
}

// R3: every public method reads the book once, and decides on that read.
func TestBookReadOncePerCall(t *testing.T) {
	for name, call := range map[string]func(*Table) bool{
		"May":          func(tb *Table) bool { return tb.May(Agent("c"), Post, pk4) },
		"Members":      func(tb *Table) bool { m, ok := tb.Members(pk4); return ok && len(m) == 2 },
		"Rooms":        func(tb *Table) bool { return slices.Contains(tb.Rooms(Agent("c")), pk4) },
		"HoldsContact": func(tb *Table) bool { return tb.HoldsContact(pk3) },
		"Between":      func(tb *Table) bool { r, err := tb.Between(Agent("c"), Agent("s2")); return err == nil && r == pk4 },
		"Peers":        func(tb *Table) bool { return slices.Contains(tb.Peers(Agent("c")), Agent("s2")) },
		"Address": func(tb *Table) bool {
			a, ok := tb.Address(Agent("c"), pk4, []string{"s2"}, "s2")
			return ok && len(a.To) == 1 && a.UnknownFirst == ""
		},
	} {
		book := &countingBook{rooms: fixtureBook()}
		tb, err := New(fixtureConfig(), fixtureRegistry(), book, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !call(tb) {
			t.Errorf("%s: wrong answer on one read of the book", name)
		}
		if book.reads != 1 {
			t.Errorf("%s read the book %d times", name, book.reads)
		}
	}
}

// Address chooses recipients only among the room's members, never the
// sender, and delivers only to agents: the three rows of plan 3.4.
func TestAddress(t *testing.T) {
	tb := fixture(t)
	str := func(ps []Party) string {
		var out []string
		for _, p := range ps {
			out = append(out, p.String())
		}
		return strings.Join(out, " ")
	}
	for _, tc := range []struct {
		name         string
		sender       Party
		room         string
		names        []string
		first        string
		to, deliver  string
		unresolved   []string
		unknownFirst string
	}{
		{name: "no mention: every agent but the sender", sender: User("op@x"), room: NamedRoom("core"),
			deliver: "agent:mgr agent:a"},
		{name: "an agent's whole-room post skips itself", sender: Agent("a"), room: NamedRoom("core"),
			deliver: "agent:mgr"},
		{name: "one agent", sender: User("op@x"), room: NamedRoom("core"), names: []string{"a"}, first: "a",
			to: "agent:a", deliver: "agent:a"},
		{name: "two agents, case and repeats", sender: User("op@x"), room: NamedRoom("core"), names: []string{"A", "mgr", "a"},
			to: "agent:a agent:mgr", deliver: "agent:a agent:mgr"},
		{name: "only people: no agent", sender: Agent("mgr"), room: NamedRoom("core"), names: []string{"op"},
			to: "user:op@x"},
		{name: "a person and an agent", sender: Agent("b"), room: NamedRoom("docs"), names: []string{"carol", "c"},
			to: "user:con3@x agent:c", deliver: "agent:c"},
		{name: "a non-member is text", sender: User("op@x"), room: NamedRoom("core"), names: []string{"b", "property"},
			deliver: "agent:mgr agent:a", unresolved: []string{"b", "property"}},
		{name: "the sender's own handle is text", sender: User("op@x"), room: NamedRoom("core"), names: []string{"OP", "a"},
			to: "agent:a", deliver: "agent:a", unresolved: []string{"OP"}},
		{name: "unresolved repeats once", sender: User("op@x"), room: NamedRoom("core"), names: []string{"zz", "ZZ"},
			deliver: "agent:mgr agent:a", unresolved: []string{"zz"}},
		// R1: an unknown first name delivers to the whole room (the
		// whole_room resend), whatever To holds.
		{name: "an unknown first name", sender: User("op@x"), room: NamedRoom("core"), names: []string{"ci-fixr", "a"}, first: "ci-fixr",
			to: "agent:a", deliver: "agent:mgr agent:a", unresolved: []string{"ci-fixr"}, unknownFirst: "ci-fixr"},
		{name: "an agent's unknown first name skips itself", sender: Agent("a"), room: NamedRoom("core"), names: []string{"zz", "mgr"}, first: "zz",
			to: "agent:mgr", deliver: "agent:mgr", unresolved: []string{"zz"}, unknownFirst: "zz"},
		// S2: a raw first token (not among names) is unknown even when it
		// spells a member's handle.
		{name: "a raw first token", sender: User("op@x"), room: NamedRoom("core"), first: "ci_fixer",
			deliver: "agent:mgr agent:a", unknownFirst: "ci_fixer"},
		{name: "a raw first token spelling a handle", sender: User("op@x"), room: NamedRoom("core"), first: "a",
			deliver: "agent:mgr agent:a", unknownFirst: "a"},
		// Nit: the same raw token resolves when it is also a valid mention
		// later in the text (mention.Names then lists it in names).
		{name: "a raw first token that is also a later mention", sender: User("op@x"), room: NamedRoom("core"), names: []string{"a"}, first: "a",
			to: "agent:a", deliver: "agent:a"},
		// The sender's own handle first is plain text, not unknown.
		{name: "the sender first is text", sender: Agent("a"), room: NamedRoom("core"), names: []string{"a"}, first: "a",
			deliver: "agent:mgr", unresolved: []string{"a"}},
		{name: "a person's own handle first is text", sender: User("op@x"), room: NamedRoom("core"), names: []string{"Op"}, first: "Op",
			deliver: "agent:mgr agent:a", unresolved: []string{"Op"}},
		{name: "a person with no handle is not mentioned", sender: User("op@x"), room: pk1, names: []string{"op", "con4"},
			deliver: "agent:c agent:s2", unresolved: []string{"op", "con4"}},
		{name: "a hidden member is not mentioned", sender: User("op@x"), room: pk1, names: []string{"z", "ghost"},
			deliver: "agent:c agent:s2", unresolved: []string{"z", "ghost"}},
		{name: "a contact's whole-room post", sender: User("con3@x"), room: pk3,
			deliver: "agent:s2 agent:t1"},
		{name: "a contact mentions an agent outside its agents list", sender: User("con3@x"), room: NamedRoom("docs"), names: []string{"c"},
			to: "agent:c", deliver: "agent:c"},
		{name: "room of two", sender: User("con@x"), room: DM("a", "con@x"), deliver: "agent:a"},
	} {
		a, ok := tb.Address(tc.sender, tc.room, tc.names, tc.first)
		if !ok {
			t.Errorf("%s: refused", tc.name)
			continue
		}
		if str(a.To) != tc.to || str(a.Deliver) != tc.deliver || !slices.Equal(a.Unresolved, tc.unresolved) || a.UnknownFirst != tc.unknownFirst {
			t.Errorf("%s: got to %q deliver %q unresolved %q first %q; want %q %q %q %q", tc.name,
				str(a.To), str(a.Deliver), a.Unresolved, a.UnknownFirst, tc.to, tc.deliver, tc.unresolved, tc.unknownFirst)
		}
	}
	// Refused: the sender may not post in the room.
	for _, tc := range []struct {
		sender Party
		room   string
	}{
		{User("op@x"), NamedRoom("docs")}, // the operator reads, never posts
		{User("con@x"), NamedRoom("core")},
		{User("con4@x"), pk1}, // listed in the book, not on the room contacts list
		{Agent("z"), pk1},     // sealed
		{Agent("b"), NamedRoom("core")},
		{Agent("a"), pk2},
		{Agent("a"), "room:nope"},
	} {
		if _, ok := tb.Address(tc.sender, tc.room, []string{"a"}, ""); ok {
			t.Errorf("Address(%s, %s) allowed", tc.sender, tc.room)
		}
	}
	// Exhaustive: whatever names are given, every recipient is a member of
	// the room, never the sender, and Deliver holds agents only.
	all := []string{"mgr", "a", "b", "c", "s1", "s2", "t1", "t2", "t3", "z", "g", "op", "carol", "con4", "ghost"}
	for _, p := range fixtureParties() {
		for _, r := range fixtureRooms() {
			a, ok := tb.Address(p, r, all, "")
			if ok != tb.May(p, Post, r) {
				t.Errorf("Address(%s, %s) ok %v", p, r, ok)
			}
			m, _ := tb.Members(r)
			for _, q := range append(slices.Clone(a.To), a.Deliver...) {
				if q == norm(p) || !slices.Contains(m, q) {
					t.Errorf("Address(%s, %s) chose %s", p, r, q)
				}
			}
			for _, q := range a.Deliver {
				if q.Kind != KindAgent {
					t.Errorf("Address(%s, %s) delivers to %s", p, r, q)
				}
			}
		}
	}
}

// A handle two members share resolves to neither: a spawned agent named as
// a person's handle (the broker refuses that spawn) cannot take her
// mentions, nor she its.
func TestAddressAmbiguousHandle(t *testing.T) {
	reg := fixtureRegistry()
	reg["carol"] = Spawned{}
	book := fixtureBook()
	book[2].Members = append(book[2].Members, Agent("carol"))
	tb, err := New(fixtureConfig(), reg, book, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, ok := tb.Address(Agent("s2"), pk3, []string{"carol"}, "carol")
	if !ok || len(a.To) != 0 || a.UnknownFirst != "carol" || !slices.Equal(a.Unresolved, []string{"carol"}) {
		t.Fatalf("ambiguous handle: %+v %v", a, ok)
	}
}

// Address over mention.Names: the exact rules end to end.
func TestAddressWithMentions(t *testing.T) {
	tb := fixture(t)
	for _, tc := range []struct {
		text, deliver, unknownFirst string
	}{
		{"@a please look", "agent:a", ""},
		{"@ci/cd is red", "agent:mgr agent:a", "ci/cd"}, // S2: a refused first token
		{"see a@example.com", "agent:mgr agent:a", ""},
		{"`@a` is the name", "agent:mgr agent:a", ""},
		{"```\n@a\n```\nall", "agent:mgr agent:a", ""},
		{"\\@a hello", "agent:mgr agent:a", ""},
		{"@a@b hi", "agent:mgr agent:a", "a@b"},
		{"so @ci/cd is red", "agent:mgr agent:a", ""},
		{"@ci-fixr restart the deploy", "agent:mgr agent:a", "ci-fixr"},
		{"thanks @ci-fixr", "agent:mgr agent:a", ""},
		{"@MGR and @a", "agent:mgr agent:a", ""},
		{"@op fyi", "agent:mgr agent:a", ""}, // the sender's own handle is plain text
		// S2: a refused first token still refuses the post.
		{"@a_ restart", "agent:mgr agent:a", "a_"},
		{"@ci_fixer restart", "agent:mgr agent:a", "ci_fixer"},
		{"@ci-fixer/ restart", "agent:mgr agent:a", "ci-fixer/"},
		{"\u200d@ci-fixr restart", "agent:mgr agent:a", "ci-fixr"},
		{"\u200d@a restart", "agent:mgr agent:a", "a"},
		{"\ufeff@a restart", "agent:mgr agent:a", "a"},
		{"\u200d@a restart, @a", "agent:a", ""}, // resolves only through the later valid @a
		{"\u3164@a restart, @a", "agent:a", ""},
		{"@\u200da restart, @a", "agent:mgr agent:a", "\u200da"}, // spelled differently: unknown
		// Invisible characters before or after the "@" (mention.Invisible).
		{"\ufe0f@ci-fixr go", "agent:mgr agent:a", "ci-fixr"},
		{"\u034f@ci-fixr go", "agent:mgr agent:a", "ci-fixr"},
		{"\u3164@ci-fixr go", "agent:mgr agent:a", "ci-fixr"},
		{"\u200b@ci-fixr go", "agent:mgr agent:a", "ci-fixr"},
		{"@\u200dci-fixr go", "agent:mgr agent:a", "\u200dci-fixr"},
		{"\u3164@a go", "agent:mgr agent:a", "a"},
		{"```x``` @a", "agent:a", ""}, // a span, not a fence
		// S1: a lookalike or a hidden joiner is no mention of a.
		{"hi @a\u200dx", "agent:mgr agent:a", ""},
		{"hi @a\u2011x", "agent:mgr agent:a", ""},
		{"hi @\u0430", "agent:mgr agent:a", ""}, // Cyrillic a
		// S3 and R1: an unknown first mention goes to the whole room.
		{"@a-/cd and @a", "agent:mgr agent:a", "a-/cd"},
		{"~~~\n@a\n~~~\nall", "agent:mgr agent:a", ""},
		{"`@a and @mgr", "agent:a agent:mgr", ""}, // an unpaired backtick is text
	} {
		names, first := mention.Names(tc.text)
		a, ok := tb.Address(User("op@x"), NamedRoom("core"), names, first)
		var got []string
		for _, p := range a.Deliver {
			got = append(got, p.String())
		}
		want := tc.deliver
		if !ok || strings.Join(got, " ") != want || a.UnknownFirst != tc.unknownFirst {
			t.Errorf("%q: deliver %v first %q ok %v; want %q %q", tc.text, got, a.UnknownFirst, ok, want, tc.unknownFirst)
		}
	}
}

// Between falls back to a room that holds a person but no contact when two
// agents share no room without a person.
func TestBetweenFallsBackToARoomWithPeople(t *testing.T) {
	book := fixtureBook()[:3] // p1 and p3, no p4
	tb, err := New(fixtureConfig(), fixtureRegistry(), book, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := between(tb, Agent("c"), Agent("s2")); !ok || r != pk1 {
		t.Fatalf("Between(c, s2) = %q %v, want %s", r, ok, pk1)
	}
	if r, ok := between(tb, Agent("s2"), Agent("c")); !ok || r != pk1 {
		t.Fatalf("Between(s2, c) = %q %v, want %s", r, ok, pk1)
	}
}

// A shared room may hold this instance's people (never a contact), and
// counts another instance's person as its operator only when its config lists
// that instance and login for that room.
func TestSharedRoomPeopleAndOperators(t *testing.T) {
	const sid = "11111111-2222-4333-8444-555555555555.r0123456789abcdef0123456789abcdef"
	const other = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	base := Config{Manager: "lead", Workers: []string{"w"}, Operators: []string{"op@x"}, Contacts: map[string][]string{"c@x": {"w"}}, RoomContacts: []string{"c@x"},
		Named: []Named{{Name: "dev", Members: []string{"w"}, People: []string{"op@x"},
			Shared: &Shared{ID: sid, Operators: []SharedOperator{{Instance: other, Login: "boss@x", Fingerprint: "0123456789abcdef0123456789abcdef"}}}}}}
	tb, err := New(base, fixtureRegistry(), fixtureBook(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !tb.May(User("op@x"), Post, NamedRoom("dev")) {
		t.Fatal("this instance's person is not in its shared room")
	}
	for _, tc := range []struct {
		inst, login string
		want        bool
	}{
		{other, "boss@x", true},
		{other, "someone@x", false},
		{"11111111-2222-4333-8444-555555555555", "boss@x", false},
	} {
		fp, got := tb.SharedOperatorPin(sid, tc.inst, tc.login)
		if got != tc.want || got && fp != "0123456789abcdef0123456789abcdef" {
			t.Errorf("SharedOperatorPin(%s, %s) = %q %v", tc.inst, tc.login, fp, got)
		}
	}
	if _, ok := tb.SharedOperatorPin("22222222-2222-4333-8444-555555555555.r0123456789abcdef0123456789abcdef", other, "boss@x"); ok {
		t.Error("another room's id counted")
	}
	// A contact is refused in a shared room.
	bad := base
	bad.Named = []Named{{Name: "dev", Members: []string{"w"}, People: []string{"c@x"}, Shared: &Shared{ID: sid}}}
	if _, err := New(bad, fixtureRegistry(), fixtureBook(), nil); err == nil || !strings.Contains(err.Error(), "holds no contact") {
		t.Fatalf("a contact in a shared room: %v", err)
	}
}
