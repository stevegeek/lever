package config

import (
	"fmt"
	"strings"
	"testing"
)

// roomsBase has the manager (app) and workers scratch and api.
const roomsBase = templateBase + "  - {name: api, dir: workers/api}\n"

// oneInstance is sessionTmpl with max_instances 1, and otherTmpl a second
// template of one instance.
var oneInstance = strings.Replace(strings.Replace(sessionTmpl, "max_instances: 4", "max_instances: 1", 1), "max_running: 2", "max_running: 1", 1)

const otherTmpl = "  - name: other\n    prefix: o\n    dir_root: others\n    resources: {memory: 2GiB}\n    max_instances: 1\n    max_running: 1\n"

func TestRoomsUnsetValidates(t *testing.T) {
	app := loadTemplates(t, roomsBase+sessionTmpl)
	if len(app.Rooms) != 0 {
		t.Fatalf("%+v", app.Rooms)
	}
}

func TestRoomsLoad(t *testing.T) {
	for name, body := range map[string]string{
		"two workers":          "rooms:\n  - {name: builders, members: [scratch, api]}\n",
		"worker and manager":   "rooms:\n  - {name: builders, members: [scratch, app]}\n",
		"member and template":  "rooms:\n  - {name: builders, members: [api]}\n" + sessionTmpl + "    rooms: [builders]\n",
		"template, 2 or more":  "rooms:\n  - {name: pool}\n" + sessionTmpl + "    rooms: [pool]\n",
		"two templates of one": "rooms:\n  - {name: pool}\n" + oneInstance + "    rooms: [pool]\n" + otherTmpl + "    rooms: [pool]\n",
		"64 rooms, 64 members": manyRooms(MaxRooms, MaxRoomMembers),
	} {
		t.Run(name, func(t *testing.T) {
			app := loadTemplates(t, roomsBase+body)
			if len(app.Rooms) == 0 {
				t.Fatal("rooms not read")
			}
		})
	}
	app := loadTemplates(t, roomsBase+"rooms:\n  - {name: builders, members: [api]}\n"+sessionTmpl+"    rooms: [builders]\n")
	if tm, _ := app.TemplateByName("session"); len(tm.Rooms) != 1 || tm.Rooms[0] != "builders" {
		t.Fatalf("template rooms %v", tm.Rooms)
	}
	if r := app.Rooms[0]; r.Name != "builders" || len(r.Members) != 1 || r.Members[0] != "api" {
		t.Fatalf("%+v", r)
	}
}

// manyRooms is rooms rooms whose first has members members and the rest two.
// It starts with the workers it needs, as more items of roomsBase's workers
// list.
func manyRooms(rooms, members int) string {
	var b strings.Builder
	for i := range members {
		fmt.Fprintf(&b, "  - {name: w%d, dir: many/w%d}\n", i, i)
	}
	b.WriteString("rooms:\n")
	for i := range rooms {
		n := 2
		if i == 0 {
			n = members
		}
		fmt.Fprintf(&b, "  - name: r%d\n    members: [", i)
		for j := range n {
			if j > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "w%d", j)
		}
		b.WriteString("]\n")
	}
	return b.String()
}

func TestRoomsRefusals(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"bad name":         {"rooms:\n  - {name: Builders, members: [scratch, api]}\n", `rooms: name "Builders"`},
		"name with colon":  {"rooms:\n  - {name: \"a:b\", members: [scratch, api]}\n", "rooms: name"},
		"reserved name":    {"rooms:\n  - {name: candidates, members: [scratch, api]}\n", `rooms: name "candidates" is reserved`},
		"reserved name 2":  {"rooms:\n  - {name: instances, members: [scratch, api]}\n", `rooms: name "instances" is reserved`},
		"declared twice":   {"rooms:\n  - {name: b, members: [scratch, api]}\n  - {name: b, members: [scratch, api]}\n", `rooms: room "b" is declared twice`},
		"too many rooms":   {manyRooms(MaxRooms+1, 2), "at most 64"},
		"too many members": {manyRooms(1, MaxRoomMembers+1), "members and people; at most 64"},
		"unknown member":   {"rooms:\n  - {name: b, members: [scratch, nope]}\n", `member "nope", which is not a declared worker`},
		"instance member":  {"rooms:\n  - {name: b, members: [scratch, s-abc234]}\n" + sessionTmpl, `member "s-abc234"`},
		"member twice":     {"rooms:\n  - {name: b, members: [scratch, scratch]}\n", `member "scratch" twice`},
		"one member":       {"rooms:\n  - {name: b, members: [scratch]}\n", `room "b" has fewer than two parties`},
		"no members":       {"rooms:\n  - {name: b}\n", "fewer than two parties"},
		"template of one":  {"rooms:\n  - {name: b}\n" + oneInstance + "    rooms: [b]\n", "fewer than two parties"},
		"undeclared room":  {"rooms:\n  - {name: b, members: [scratch, api]}\n" + sessionTmpl + "    rooms: [c]\n", `template "session" rooms names "c", which is not declared`},
		"no rooms at all":  {sessionTmpl + "    rooms: [c]\n", "not declared in rooms"},
		"named twice":      {"rooms:\n  - {name: b, members: [scratch, api]}\n" + sessionTmpl + "    rooms: [b, b]\n", `rooms names "b" twice`},
		"sealed names one": {"rooms:\n  - {name: b, members: [scratch, api]}\n" + sessionTmpl + "    messaging: none\n    rooms: [b]\n", "messaging: none and names rooms"},
	} {
		t.Run(name, func(t *testing.T) {
			rejectNoHost(t, roomsBase+tc.body, tc.want)
		})
	}
}

// validateRooms refuses a sealed template's rooms on its own, without
// validateTemplate's check before it.
func TestValidateRoomsRefusesSealedAlone(t *testing.T) {
	a := &App{
		Name:      "app",
		Workers:   []Worker{{Name: "w"}},
		Rooms:     []Room{{Name: "b", Members: []string{"w", "app"}}},
		Templates: []Template{{Name: "s", Messaging: MessagingNone, MaxInstances: 2, Rooms: []string{"b"}}},
	}
	if err := a.validateRooms(); err == nil || !strings.Contains(err.Error(), "messaging: none") {
		t.Fatalf("err = %v", err)
	}
}

// worker_to_worker was replaced by rooms: either value fails the load and
// the error points at rooms:, and any other unknown key fails too. queue
// still loads.
func TestMessagingRemovedKeyFailsTheLoad(t *testing.T) {
	with := func(messaging string) string {
		return strings.Replace(templateBase, "broker:\n", "broker:\n  messaging: "+messaging+"\n", 1)
	}
	for name, tc := range map[string]struct{ messaging, want string }{
		"worker_to_worker true":  {"{worker_to_worker: true}", "worker_to_worker was removed"},
		"worker_to_worker false": {"{worker_to_worker: false}", "worker_to_worker was removed"},
		"beside queue":           {"{queue: {max_messages: 5}, worker_to_worker: false}", "list them in rooms:"},
		"unknown key":            {"{grove_to_grove: true}", `broker.messaging has unknown key "grove_to_grove"`},
		"not a map":              {"[queue]", "broker.messaging must be a map"},
	} {
		t.Run(name, func(t *testing.T) {
			rejectNoHost(t, with(tc.messaging), tc.want)
		})
	}
	app := loadTemplates(t, with("{queue: {max_messages: 5}}"))
	if q := app.Broker.Messaging.Queue; q == nil || q.MaxMessages != 5 {
		t.Fatalf("queue = %+v", q)
	}
}

// peopleApp has the manager boss, workers w1 and w2, operator op@x, and
// contacts alice@x (on room_contacts) and bob@x (not on it).
func peopleApp() *App {
	return &App{
		Name:    "boss",
		Workers: []Worker{{Name: "w1"}, {Name: "w2"}},
		Remote: Remote{
			Enabled: true,
			AllowedUsers: []RemoteUser{
				{Login: "op@x"},
				{Login: "Alice@x", Tier: TierContact, Agents: []string{"w1"}},
				{Login: "bob@x", Tier: TierContact, Agents: []string{"w2"}},
			},
			RoomContacts: []string{"alice@X"},
		},
		Rooms: []Room{
			{Name: "core", Members: []string{"boss", "w1"}, People: []string{"op@x"}},
			{Name: "docs", Members: []string{"w2"}, People: []string{"OP@x", "alice@x"}},
		},
	}
}

func TestRoomPeopleAndRoomContacts(t *testing.T) {
	for name, tc := range map[string]struct {
		mut  func(a *App)
		want string // "" = valid
	}{
		"valid":                        {func(a *App) {}, ""},
		"one agent and one person":     {func(a *App) { a.Rooms[0].Members = []string{"w1"} }, ""},
		"remote off still checks":      {func(a *App) { a.Remote.Enabled = false; a.Rooms[0].People = []string{"x@x"} }, "not in remote.allowed_users"},
		"person not in allowed_users":  {func(a *App) { a.Rooms[0].People = []string{"nobody@x"} }, `person "nobody@x", which is not in remote.allowed_users`},
		"person twice":                 {func(a *App) { a.Rooms[0].People = []string{"op@x", "OP@X"} }, "twice"},
		"contact not on room_contacts": {func(a *App) { a.Rooms[0].People = []string{"bob@x"} }, `contact "bob@x", which remote.room_contacts does not list`},
		"room_contacts unknown":        {func(a *App) { a.Remote.RoomContacts = []string{"nobody@x"} }, "not in allowed_users"},
		"room_contacts an operator":    {func(a *App) { a.Remote.RoomContacts = []string{"op@x"} }, "not a tier: contact login"},
		"room_contacts twice":          {func(a *App) { a.Remote.RoomContacts = []string{"alice@x", "ALICE@x"} }, "twice"},
		"too many with people": {func(a *App) {
			for i := range MaxRoomMembers {
				a.Rooms[0].People = append(a.Rooms[0].People, fmt.Sprintf("u%d@x", i))
			}
		}, "members and people; at most 64"},
		"only one person": {func(a *App) { a.Rooms[0].Members = nil }, "fewer than two parties"},
		"remote off: people do not count": {func(a *App) {
			a.Remote.Enabled = false
			a.Rooms[0].Members = []string{"w1"}
		}, "fewer than two parties"},
		"template names a contact room": {func(a *App) {
			a.Templates = []Template{{Name: "s", MaxInstances: 2, Rooms: []string{"docs"}}}
		}, `template "s" rooms names "docs", which lists a contact`},
		"template names a room with an operator": {func(a *App) {
			a.Templates = []Template{{Name: "s", MaxInstances: 2, Rooms: []string{"core"}}}
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			a := peopleApp()
			tc.mut(a)
			err := a.validateRooms()
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

// The YAML keys load: people, room_contacts and handle.
func TestRoomPeopleLoad(t *testing.T) {
	app, err := LoadNoHostChecks(writeConfig(t, remoteWithWorkers+
		"  allowed_users:\n    - {login: op@example.com, handle: boss}\n    - {login: alice@example.com, tier: contact, agents: [w1]}\n"+
		"  room_contacts: [alice@example.com]\n"+
		"rooms:\n  - {name: docs, members: [w1, w2], people: [op@example.com, alice@example.com]}\n"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if r := app.Rooms[0]; len(r.People) != 2 || r.People[1] != "alice@example.com" {
		t.Fatalf("people %+v", r)
	}
	if len(app.Remote.RoomContacts) != 1 || app.Remote.AllowedUsers[0].Handle != "boss" {
		t.Fatalf("remote %+v", app.Remote)
	}
	h, warn := app.Handles()
	if h["op@example.com"] != "boss" || h["alice@example.com"] != "alice" || len(warn) != 0 {
		t.Fatalf("handles %v %v", h, warn)
	}
	rejectNoHost(t, remoteWithWorkers+"  allowed_users:\n    - op@example.com\n    - {login: alice@example.com, tier: contact, agents: [w1]}\n"+
		"rooms:\n  - {name: docs, members: [w1], people: [alice@example.com]}\n", "remote.room_contacts does not list")
	rejectNoHost(t, remoteWithWorkers+"  allowed_users:\n    - {login: op@example.com, nick: o}\n", "unknown key")
	// validate checks handles itself, with or without rooms.
	rejectNoHost(t, remoteWithWorkers+"  allowed_users:\n    - {login: op@example.com, handle: alice}\n    - {login: alice@example.com, tier: contact, agents: [w1]}\n",
		`which is the handle derived from "alice@example.com"`)
	rejectNoHost(t, remoteWithWorkers+"  allowed_users:\n    - {login: op@example.com, handle: w1}\n", "agent's name")
}
