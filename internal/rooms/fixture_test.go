package rooms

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

// The fixture: a manager; workers a and b in room:pair; worker c in no
// configured room of agents only; operator op@x with the handle op;
// contact con@x listing a; contact con2@x listing the manager; contact
// con3@x (handle carol) listing b, on the room contacts list; contact
// con4@x listing c, not on it. Configured rooms: pair (a, b), pool
// (template only), core (mgr, a and the operator), docs (b, c and con3@x).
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

// fixtureRegistry is the spawned agents: s1 spawned by the manager; s2 by
// the operator; t1 and t2 from a template that names room:pool; t3 from a
// template that names room:docs, which holds a contact, so t3 is not in
// it; z sealed by its record; z2 sealed by its template now; g, whose
// template has left the config.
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
