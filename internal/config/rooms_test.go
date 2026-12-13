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
		"declared twice":   {"rooms:\n  - {name: b, members: [scratch, api]}\n  - {name: b, members: [scratch, api]}\n", `rooms: room "b" is declared twice`},
		"too many rooms":   {manyRooms(MaxRooms+1, 2), "at most 64"},
		"too many members": {manyRooms(1, MaxRoomMembers+1), "members; at most 64"},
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
