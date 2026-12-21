package rooms

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// The hub fixture: the pinned server srv, the hub instance hubInst with
// key hubFP, and this instance self.
const (
	srv      = "11111111-2222-4333-8444-555555555555"
	hubInst  = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	self     = "99999999-8888-4777-8666-555555555555"
	stranger = "12345678-1234-4234-8234-123456789abc"
	hubFP    = "0123456789abcdef0123456789abcdef"
	otherFP  = "fedcba9876543210fedcba9876543210"
)

// rid is a room id of owner whose hex is 32 copies of c.
func rid(owner string, c string) string { return owner + ".r" + strings.Repeat(c, 32) }

type fakeHub []HubRoom

func (h fakeHub) HubRooms() []HubRoom { return h }

// hubConfig: manager lead, workers w and v, operator op@x, room contact
// c@x; configured shared room dev (w) with an operator of hubInst; a hub
// whose rooms w, v and lead may join, at most 2.
func hubConfig() Config {
	return Config{
		Manager:      "lead",
		Workers:      []string{"w", "v", "u"},
		Operators:    []string{"op@x"},
		Contacts:     map[string][]string{"c@x": {"w"}},
		RoomContacts: []string{"c@x"},
		Named: []Named{{Name: "dev", Members: []string{"w"},
			Shared: &Shared{ID: rid(srv, "0"), Operators: []SharedOperator{{Instance: hubInst, Login: "cfg@x", Fingerprint: hubFP}}}}},
		SharedServer: srv,
		Pins:         map[string]string{hubInst: hubFP},
		Hub:          &HubPin{Instance: hubInst, Operators: []string{"boss@x"}, Agents: []string{"lead", "w", "v"}, MaxRooms: 2},
	}
}

var (
	ps1 = "page:" + strings.Repeat("a", 32)
	ps2 = "page:" + strings.Repeat("b", 32)
	ps3 = "page:" + strings.Repeat("c", 32)
	ps4 = "page:" + strings.Repeat("d", 32)
	ps5 = "page:" + strings.Repeat("e", 32)
	ps6 = "page:" + strings.Repeat("f", 32)
)

func hubBook() fakeBook {
	return fakeBook{
		// People only: the agent the book lists is left out.
		{Key: ps1, Name: "talk", Members: []Party{User("op@x"), User("c@x"), Agent("w")}, Shared: &Shared{ID: rid(srv, "1")}},
		// Another owner's id: not a room.
		{Key: ps2, Name: "foreign", Members: []Party{User("op@x")}, Shared: &Shared{ID: rid(stranger, "2")}},
		// One id, two rooms: neither.
		{Key: ps3, Name: "twin-a", Members: []Party{User("op@x")}, Shared: &Shared{ID: rid(srv, "3")}},
		{Key: ps4, Name: "twin-b", Members: []Party{User("op@x")}, Shared: &Shared{ID: rid(srv, "3")}},
		// The configured room's id: not a room.
		{Key: ps5, Name: "copy", Members: []Party{User("op@x")}, Shared: &Shared{ID: rid(srv, "0")}},
		// A local page room whose name is a hub room's derived name.
		{Key: ps6, Name: "hub-" + strings.Repeat("9", 32), Members: []Party{Agent("w"), Agent("lead")}},
	}
}

func hubFeed() fakeHub {
	return fakeHub{
		{ID: rid(srv, "8"), Agents: []string{"w", "v"}},
		{ID: rid(srv, "5"), Agents: []string{"v", "lead", "u", "s1", "v"}}, // u and s1 are not chat.hub agents
		{ID: rid(srv, "9"), Agents: []string{"w"}},                         // name taken by page room ps6
		{ID: rid(stranger, "4"), Agents: []string{"w"}},                    // another owner
		{ID: rid(srv, "1"), Agents: []string{"w"}},                         // a shared page room's id
		{ID: rid(srv, "0"), Agents: []string{"w"}},                         // the configured room's id
		{ID: rid(srv, "6"), Agents: []string{"u"}},                         // no agent chat.hub lists
		{ID: rid(srv, "7"), Agents: []string{"w"}},
		{ID: rid(srv, "7"), Agents: []string{"v"}}, // twice: neither
		{ID: rid(srv, "a"), Agents: []string{"w"}}, // over the bound of 2
	}
}

func hubTable(t *testing.T) *Table {
	t.Helper()
	tb, err := New(hubConfig(), fixtureRegistry(), hubBook(), hubFeed())
	if err != nil {
		t.Fatal(err)
	}
	return tb
}

func TestSharedPageRoom(t *testing.T) {
	tb := hubTable(t)
	if id, ok := tb.SharedID(ps1); !ok || id != rid(srv, "1") {
		t.Fatalf("SharedID(ps1) = %q %v", id, ok)
	}
	if k := tb.SharedKey(rid(srv, "1")); k != ps1 {
		t.Fatalf("SharedKey = %q", k)
	}
	if s := tb.SharedSource(ps1); s != SourcePage {
		t.Fatalf("SharedSource(ps1) = %q", s)
	}
	m, ok := tb.Members(ps1)
	if !ok || !slices.Equal(m, []Party{User("op@x"), User("c@x")}) {
		t.Fatalf("Members(ps1) = %v %v (people only)", m, ok)
	}
	for _, k := range []string{ps2, ps3, ps4, ps5} {
		if _, ok := tb.Members(k); ok {
			t.Errorf("%s is a room", k)
		}
		if _, ok := tb.SharedID(k); ok {
			t.Errorf("%s has a shared id", k)
		}
	}
	if k := tb.SharedKey(rid(srv, "3")); k != "" {
		t.Errorf("a duplicated id has the key %q", k)
	}
	if k := tb.SharedKey(rid(srv, "0")); k != NamedRoom("dev") {
		t.Errorf("the configured id is %q", k)
	}
	// Without a pinned server no shared page room is a room.
	c := hubConfig()
	c.SharedServer, c.Hub = "", nil
	tb2, err := New(c, fixtureRegistry(), hubBook(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := tb2.Members(ps1); ok {
		t.Fatal("a shared page room with no pinned server")
	}
	if got := tb2.SharedRooms(); !slices.Equal(got, []string{NamedRoom("dev")}) {
		t.Fatalf("SharedRooms = %v", got)
	}
	// A local page room stays as it was.
	if m, ok := tb.Members(ps6); !ok || len(m) != 2 {
		t.Fatalf("Members(ps6) = %v %v", m, ok)
	}
	if _, ok := tb.SharedID(DM("w", "op@x")); ok {
		t.Fatal("a dm room is shared")
	}
}

func TestHubRoomsInTable(t *testing.T) {
	tb := hubTable(t)
	k5, k8 := HubKey(rid(srv, "5")), HubKey(rid(srv, "8"))
	if k5 != "hub:"+strings.Repeat("5", 32) || HubName(k5) != "hub-"+strings.Repeat("5", 32) {
		t.Fatalf("key %q name %q", k5, HubName(k5))
	}
	if HubKey("nope") != "" || HubName("hub:short") != "" || HubName(ps1) != "" {
		t.Fatal("a malformed id or key derived a hub key or name")
	}
	// In id order, capped at 2 after the rooms that are not rooms are out.
	want := []string{NamedRoom("dev"), ps1, k5, k8}
	if got := tb.SharedRooms(); !slices.Equal(got, want) {
		t.Fatalf("SharedRooms = %v, want %v", got, want)
	}
	if s := tb.SharedSource(k5); s != SourceHub {
		t.Fatalf("SharedSource = %q", s)
	}
	if id, ok := tb.SharedID(k8); !ok || id != rid(srv, "8") || tb.SharedKey(id) != k8 {
		t.Fatalf("SharedID(k8) = %q %v", id, ok)
	}
	for _, c := range []string{"9", "4", "1", "0", "6", "7", "a"} {
		if k := HubKey(rid(srv, c)); slices.Contains(tb.AllRooms(), k) {
			t.Errorf("hub room %s is a room", c)
		}
	}
	m, ok := tb.Members(k5)
	if !ok || !slices.Equal(m, []Party{Agent("lead"), Agent("v")}) {
		t.Fatalf("Members(k5) = %v %v (chat.hub agents only, sorted)", m, ok)
	}
	if !tb.May(Agent("v"), Post, k8) || !tb.May(User("op@x"), Read, k8) || tb.May(User("op@x"), Post, k8) || tb.May(Agent("u"), Post, k5) {
		t.Fatal("May in a hub room")
	}
	all := tb.AllRooms()
	if !slices.Equal(all[len(all)-2:], []string{k5, k8}) {
		t.Fatalf("AllRooms ends %v", all[len(all)-2:])
	}
	// A hub room is never the room between two agents: w and v share only
	// k8, so they are no peers and msg send has no room.
	if r, err := tb.Between(Agent("w"), Agent("v")); !errors.Is(err, ErrNoRoom) {
		t.Fatalf("Between(w, v) = %q %v, want ErrNoRoom", r, err)
	}
	if slices.Contains(tb.Peers(Agent("v")), Agent("w")) {
		t.Fatalf("Peers(v) = %v", tb.Peers(Agent("v")))
	}
	a, ok := tb.Address(Agent("w"), k8, nil, "")
	if !ok || !slices.Equal(a.Deliver, []Party{Agent("v")}) {
		t.Fatalf("Address = %+v %v", a, ok)
	}
	if !slices.Contains(tb.Rooms(Agent("lead")), k5) {
		t.Fatal("Rooms(lead) misses its hub room")
	}
	// The hub is read at every look: a room it drops is gone at once.
	feed := &mutableHub{rooms: hubFeed()}
	tb2, err := New(hubConfig(), fixtureRegistry(), hubBook(), feed)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := tb2.Members(k5); !ok {
		t.Fatal("no hub room")
	}
	feed.rooms = nil
	if _, ok := tb2.Members(k5); ok || len(tb2.SharedRooms()) != 2 {
		t.Fatal("a hub room the hub dropped is still a room")
	}
	// With no chat.hub the hub's rooms are not read.
	c := hubConfig()
	c.Hub = nil
	tb3, err := New(c, fixtureRegistry(), hubBook(), hubFeed())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := tb3.Members(k5); ok {
		t.Fatal("a hub room with no chat.hub")
	}
}

type mutableHub struct{ rooms []HubRoom }

func (h *mutableHub) HubRooms() []HubRoom { return h.rooms }

func TestSharedOperatorPinBySource(t *testing.T) {
	tb := hubTable(t)
	for _, tc := range []struct {
		name, id, inst, login, fp string
	}{
		{"configured, listed", rid(srv, "0"), hubInst, "cfg@x", hubFP},
		{"configured, the hub's login", rid(srv, "0"), hubInst, "boss@x", ""},
		{"page room, none listed", rid(srv, "1"), hubInst, "boss@x", ""},
		{"hub room, a hub operator", rid(srv, "5"), hubInst, "boss@x", hubFP},
		{"hub room, another login", rid(srv, "5"), hubInst, "cfg@x", ""},
		{"hub room, another instance", rid(srv, "5"), stranger, "boss@x", ""},
		{"no room", rid(srv, "7"), hubInst, "boss@x", ""},
	} {
		fp, ok := tb.SharedOperatorPin(tc.id, tc.inst, tc.login)
		if ok != (tc.fp != "") || fp != tc.fp {
			t.Errorf("%s: %q %v", tc.name, fp, ok)
		}
	}
	// A page room's operators come from the book.
	book := hubBook()
	book[0].Shared.Operators = []SharedOperator{{Instance: stranger, Login: "pal@x", Fingerprint: otherFP}}
	tb2, err := New(hubConfig(), fixtureRegistry(), book, nil)
	if err != nil {
		t.Fatal(err)
	}
	if fp, ok := tb2.SharedOperatorPin(rid(srv, "1"), stranger, "pal@x"); !ok || fp != otherFP {
		t.Fatalf("page room operator: %q %v", fp, ok)
	}
}

func TestHubJoin(t *testing.T) {
	pin := HubPin{Instance: hubInst, Agents: []string{"w", "v"}, MaxRooms: 4}
	pins := map[string]string{hubInst: hubFP}
	hub := DirMember{Instance: hubInst, Fingerprint: hubFP}
	me := DirMember{Instance: self, Fingerprint: otherFP, Agents: []string{"x", "w", "v", "w"}}
	room := func(id string, ms ...DirMember) DirRoom { return DirRoom{ID: id, Members: ms} }
	id := rid(srv, "5")
	for _, tc := range []struct {
		name   string
		pin    HubPin
		pins   map[string]string
		server string
		room   DirRoom
		why    string
		agents []string
	}{
		{"joined", pin, pins, srv, room(id, hub, me), "", []string{"v", "w"}},
		{"joined, members in another order", pin, pins, srv, room(id, me, hub), "", []string{"v", "w"}},
		{"another owner", pin, pins, srv, room(rid(stranger, "5"), hub, me), HubWhyOwner, nil},
		{"not a room id", pin, pins, srv, room("nope", hub, me), HubWhyOwner, nil},
		{"no server", pin, pins, "", room(id, hub, me), HubWhyOwner, nil},
		{"no hub", pin, pins, srv, room(id, me), HubWhyKey, nil},
		{"hub with another key", pin, pins, srv, room(id, DirMember{Instance: hubInst, Fingerprint: otherFP}, me), HubWhyKey, nil},
		{"hub not pinned", pin, map[string]string{}, srv, room(id, hub, me), HubWhyKey, nil},
		{"a third member", pin, pins, srv, room(id, hub, me, DirMember{Instance: stranger, Fingerprint: otherFP}), HubWhyThirdMember, nil},
		{"the hub twice", pin, pins, srv, room(id, hub, me, hub), HubWhyThirdMember, nil},
		{"this instance twice", pin, pins, srv, room(id, hub, me, me), HubWhyThirdMember, nil},
		{"hub alone", pin, pins, srv, room(id, hub), HubWhyNoAgent, nil},
		{"no listed agent", pin, pins, srv, room(id, hub, DirMember{Instance: self, Agents: []string{"x"}}), HubWhyNoAgent, nil},
		{"pin lists no agent", HubPin{Instance: hubInst, MaxRooms: 4}, pins, srv, room(id, hub, me), HubWhyNoAgent, nil},
	} {
		agents, why := HubJoin(tc.pin, tc.pins, tc.server, self, tc.room)
		if why != tc.why || !slices.Equal(agents, tc.agents) {
			t.Errorf("%s: %v %q, want %v %q", tc.name, agents, why, tc.agents, tc.why)
		}
	}
	// The hub as this instance is never a room of two.
	if _, why := HubJoin(pin, pins, srv, hubInst, room(id, hub, DirMember{Instance: hubInst, Fingerprint: hubFP, Agents: []string{"w"}})); why != HubWhyThirdMember {
		t.Errorf("hub is self: %q", why)
	}
}

func TestPinLookup(t *testing.T) {
	tb := hubTable(t)
	if fp, ok := tb.Pin(hubInst); !ok || fp != hubFP {
		t.Fatalf("Pin(hub) = %q %v", fp, ok)
	}
	if _, ok := tb.Pin(stranger); ok {
		t.Fatal("a pin for an instance config does not list")
	}
	var nilTable *Table
	if _, ok := nilTable.Pin(hubInst); ok || nilTable.SharedRooms() != nil || nilTable.SharedKey(rid(srv, "0")) != "" || nilTable.SharedSource(ps1) != "" {
		t.Fatal("a nil table answers")
	}
	for name, tc := range map[string]struct {
		edit func(*Config)
		want string
	}{
		"bad server":       {func(c *Config) { c.SharedServer = "nope" }, "shared server"},
		"bad pin id":       {func(c *Config) { c.Pins["nope"] = hubFP }, "pin of"},
		"upper-case pin":   {func(c *Config) { c.Pins[stranger] = strings.ToUpper(otherFP) }, "pin of"},
		"hub not pinned":   {func(c *Config) { c.Hub.Instance = stranger }, "not pinned"},
		"hub, no server":   {func(c *Config) { c.SharedServer = "" }, "needs the shared server"},
		"no rooms":         {func(c *Config) { c.Hub.MaxRooms = 0 }, "must be 1 to 48"},
		"too many rooms":   {func(c *Config) { c.Hub.MaxRooms = MaxHubRooms + 1 }, "must be 1 to 48"},
		"a spawned agent":  {func(c *Config) { c.Hub.Agents = []string{"s1"} }, "not the manager or a config worker"},
		"a malformed user": {func(c *Config) { c.Hub.Operators = []string{"Boss X"} }, "not a login"},
	} {
		c := hubConfig()
		tc.edit(&c)
		if _, err := New(c, fixtureRegistry(), nil, nil); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v (want %q)", name, err, tc.want)
		}
	}
}
