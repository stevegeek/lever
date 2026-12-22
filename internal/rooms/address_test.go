package rooms

import (
	"slices"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/mention"
)

// The rooms of the address tests, as their members are now: core (mgr, a
// and the operator op@x, handle op), docs (b, c and the contact con3@x,
// handle carol), p1 (c, s2 and op@x), p3 (s2, t1 and con3@x) and a room of
// two (a and the contact con@x, no handle).
var (
	addrCore = []Party{Agent("mgr"), Agent("a"), User("op@x")}
	addrDocs = []Party{Agent("b"), Agent("c"), User("con3@x")}
	addrP1   = []Party{Agent("c"), Agent("s2"), User("op@x")}
	addrP3   = []Party{Agent("s2"), Agent("t1"), User("con3@x")}
	addrDM   = []Party{Agent("a"), User("con@x")}
)

// addrHandle is Policy.Handle over a config whose only handles are op@x's
// and con3@x's.
func addrHandle(t *testing.T) func(Party) string {
	t.Helper()
	p, err := NewPolicy(Config{
		Manager: "mgr", Workers: []string{"a", "b", "c"}, Operators: []string{"op@x"},
		Contacts:     map[string][]string{"con@x": {"a"}, "con3@x": {"b"}},
		RoomContacts: []string{"con3@x"},
		Handles:      map[string]string{"op@x": "op", "con3@x": "carol"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return p.Handle
}

func partyStrings(ps []Party) string {
	var out []string
	for _, p := range ps {
		out = append(out, p.String())
	}
	return strings.Join(out, " ")
}

func TestAddress(t *testing.T) {
	handle := addrHandle(t)
	for _, tc := range []struct {
		name         string
		sender       Party
		members      []Party
		names        []string
		first        string
		to, deliver  string
		unresolved   []string
		unknownFirst string
	}{
		{name: "no mention: every agent but the sender", sender: User("op@x"), members: addrCore,
			deliver: "agent:mgr agent:a"},
		{name: "an agent's whole-room post skips itself", sender: Agent("a"), members: addrCore,
			deliver: "agent:mgr"},
		{name: "one agent", sender: User("op@x"), members: addrCore, names: []string{"a"}, first: "a",
			to: "agent:a", deliver: "agent:a"},
		{name: "two agents, case and repeats", sender: User("op@x"), members: addrCore, names: []string{"A", "mgr", "a"},
			to: "agent:a agent:mgr", deliver: "agent:a agent:mgr"},
		{name: "only people: no agent", sender: Agent("mgr"), members: addrCore, names: []string{"op"},
			to: "user:op@x"},
		{name: "a person and an agent", sender: Agent("b"), members: addrDocs, names: []string{"carol", "c"},
			to: "user:con3@x agent:c", deliver: "agent:c"},
		{name: "a non-member is text", sender: User("op@x"), members: addrCore, names: []string{"b", "property"},
			deliver: "agent:mgr agent:a", unresolved: []string{"b", "property"}},
		{name: "the sender's own handle is text", sender: User("op@x"), members: addrCore, names: []string{"OP", "a"},
			to: "agent:a", deliver: "agent:a", unresolved: []string{"OP"}},
		{name: "unresolved repeats once", sender: User("op@x"), members: addrCore, names: []string{"zz", "ZZ"},
			deliver: "agent:mgr agent:a", unresolved: []string{"zz"}},
		// R1: an unknown first name delivers to the whole room (the
		// whole_room resend), whatever To holds.
		{name: "an unknown first name", sender: User("op@x"), members: addrCore, names: []string{"ci-fixr", "a"}, first: "ci-fixr",
			to: "agent:a", deliver: "agent:mgr agent:a", unresolved: []string{"ci-fixr"}, unknownFirst: "ci-fixr"},
		{name: "an agent's unknown first name skips itself", sender: Agent("a"), members: addrCore, names: []string{"zz", "mgr"}, first: "zz",
			to: "agent:mgr", deliver: "agent:mgr", unresolved: []string{"zz"}, unknownFirst: "zz"},
		// S2: a raw first token (not among names) is unknown even when it
		// spells a member's handle.
		{name: "a raw first token", sender: User("op@x"), members: addrCore, first: "ci_fixer",
			deliver: "agent:mgr agent:a", unknownFirst: "ci_fixer"},
		{name: "a raw first token spelling a handle", sender: User("op@x"), members: addrCore, first: "a",
			deliver: "agent:mgr agent:a", unknownFirst: "a"},
		// The same raw token resolves when it is also a valid mention later
		// in the text (mention.Names then lists it in names).
		{name: "a raw first token that is also a later mention", sender: User("op@x"), members: addrCore, names: []string{"a"}, first: "a",
			to: "agent:a", deliver: "agent:a"},
		// The sender's own handle first is plain text, not unknown.
		{name: "the sender first is text", sender: Agent("a"), members: addrCore, names: []string{"a"}, first: "a",
			deliver: "agent:mgr", unresolved: []string{"a"}},
		{name: "a person's own handle first is text", sender: User("op@x"), members: addrCore, names: []string{"Op"}, first: "Op",
			deliver: "agent:mgr agent:a", unresolved: []string{"Op"}},
		{name: "a person with no handle is not mentioned", sender: User("op@x"), members: addrP1, names: []string{"op", "con4"},
			deliver: "agent:c agent:s2", unresolved: []string{"op", "con4"}},
		{name: "a non-member agent is not mentioned", sender: User("op@x"), members: addrP1, names: []string{"z", "ghost"},
			deliver: "agent:c agent:s2", unresolved: []string{"z", "ghost"}},
		{name: "a contact's whole-room post", sender: User("con3@x"), members: addrP3,
			deliver: "agent:s2 agent:t1"},
		{name: "a contact mentions an agent outside its agents list", sender: User("con3@x"), members: addrDocs, names: []string{"c"},
			to: "agent:c", deliver: "agent:c"},
		{name: "room of two", sender: User("con@x"), members: addrDM, deliver: "agent:a"},
	} {
		a := AddressIn(tc.sender, tc.members, handle, tc.names, tc.first)
		if partyStrings(a.To) != tc.to || partyStrings(a.Deliver) != tc.deliver || !slices.Equal(a.Unresolved, tc.unresolved) || a.UnknownFirst != tc.unknownFirst {
			t.Errorf("%s: got to %q deliver %q unresolved %q first %q; want %q %q %q %q", tc.name,
				partyStrings(a.To), partyStrings(a.Deliver), a.Unresolved, a.UnknownFirst, tc.to, tc.deliver, tc.unresolved, tc.unknownFirst)
		}
	}
	// Whatever names are given, every recipient is a member of the room,
	// never the sender, and Deliver holds agents only.
	all := []string{"mgr", "a", "b", "c", "s1", "s2", "t1", "t2", "t3", "z", "g", "op", "carol", "con4", "ghost"}
	for _, ms := range [][]Party{addrCore, addrDocs, addrP1, addrP3, addrDM} {
		for _, p := range ms {
			a := AddressIn(p, ms, handle, all, "")
			for _, q := range append(slices.Clone(a.To), a.Deliver...) {
				if q == p || !slices.Contains(ms, q) {
					t.Errorf("AddressIn(%s, %v) chose %s", p, ms, q)
				}
			}
			for _, q := range a.Deliver {
				if q.Kind != KindAgent {
					t.Errorf("AddressIn(%s, %v) delivers to %s", p, ms, q)
				}
			}
		}
	}
}

// A handle two members share resolves to neither: a spawned agent named as
// a person's handle (the broker refuses that spawn) cannot take her
// mentions, nor she its.
func TestAddressAmbiguousHandle(t *testing.T) {
	members := append(slices.Clone(addrP3), Agent("carol"))
	a := AddressIn(Agent("s2"), members, addrHandle(t), []string{"carol"}, "carol")
	if len(a.To) != 0 || a.UnknownFirst != "carol" || !slices.Equal(a.Unresolved, []string{"carol"}) {
		t.Fatalf("ambiguous handle: %+v", a)
	}
}

// AddressIn over mention.Names: the exact rules end to end.
func TestAddressWithMentions(t *testing.T) {
	handle := addrHandle(t)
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
		a := AddressIn(User("op@x"), addrCore, handle, names, first)
		if got := partyStrings(a.Deliver); got != tc.deliver || a.UnknownFirst != tc.unknownFirst {
			t.Errorf("%q: deliver %q first %q; want %q %q", tc.text, got, a.UnknownFirst, tc.deliver, tc.unknownFirst)
		}
	}
}

func TestKeys(t *testing.T) {
	for _, l := range []string{"op@x", "Op.Er+1@x.y", "x"} {
		agent, login, ok := ParseDirectKey(DirectKey("worker-1", l))
		if !ok || agent != "worker-1" || login != strings.ToLower(l) {
			t.Errorf("ParseDirectKey(DirectKey(worker-1, %q)) = %q %q %v", l, agent, login, ok)
		}
	}
	// A login holds no separator, control character or hidden line break.
	for _, l := range []string{"", "a:b@x", "a/b@x", "a,b@x", "a b@x", "a\tb", "a\u2028b", "a\u2029b", "a\u0085b", "a\u00a0b", "a\x7fb", "a\u200db", "a\ufeffb"} {
		if _, _, ok := ParseDirectKey("dm:a:" + l); ok {
			t.Errorf("ParseDirectKey accepts login %q", l)
		}
	}
	if _, _, ok := ParseDirectKey("dm:a:alice@example.com"); !ok {
		t.Error("ParseDirectKey refuses a plain login")
	}
	if _, _, ok := ParseDirectKey("dm:a:é@x"); !ok {
		t.Error("ParseDirectKey refuses a non-ASCII login")
	}
	if AgentsKey("a") != "agent:a" || NamedKey("pair") != "room:pair" || DirectKey("a", "B@x") != "dm:a:b@x" {
		t.Error("keys")
	}
	if Agent("a").String() != "agent:a" || User("B@x").String() != "user:b@x" {
		t.Error("party strings")
	}
}
