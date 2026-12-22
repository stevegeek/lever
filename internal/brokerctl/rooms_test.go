package brokerctl

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/rooms"
)

func roomsApp(remote bool) *config.App {
	return &config.App{
		Name:    "app",
		Workers: []config.Worker{{Name: "api"}, {Name: "web"}},
		Rooms: []config.Room{
			{Name: "builders", Members: []string{"api", "web"}},
			{Name: "docs", Members: []string{"web"}, People: []string{"Op@X", "c@x"}},
		},
		Remote: config.Remote{Enabled: remote, RoomContacts: []string{"c@x"}, AllowedUsers: []config.RemoteUser{
			{Login: "Op@X"},
			{Login: "c@x", Tier: config.TierContact, Agents: []string{"api"}, See: []string{"web"}, Handle: "carol"},
		}},
	}
}

// RoomsConfig maps the config one to one: the manager by its slug, the
// workers, the rooms with their people, the logins by tier, the room
// contacts and the handles. A contact's see: list gives no room.
func TestRoomsConfig(t *testing.T) {
	want := rooms.Config{
		Manager:      "app",
		Workers:      []string{"api", "web"},
		Operators:    []string{"Op@X"},
		Contacts:     map[string][]string{"c@x": {"api"}},
		RoomContacts: []string{"c@x"},
		Handles:      map[string]string{"Op@X": "op", "c@x": "carol"},
		Named: []rooms.Named{
			{Name: "builders", Members: []string{"api", "web"}},
			{Name: "docs", Members: []string{"web"}, People: []string{"Op@X", "c@x"}},
		},
	}
	if got := RoomsConfig(roomsApp(true)); !reflect.DeepEqual(got, want) {
		t.Fatalf("RoomsConfig = %+v, want %+v", got, want)
	}
	if err := checkRooms(RoomsConfig(roomsApp(true))); err != nil {
		t.Fatal(err)
	}
}

// With remote access off no person signs in, so no login is in a room.
func TestRoomsConfigRemoteOff(t *testing.T) {
	got := RoomsConfig(roomsApp(false))
	if got.Operators != nil || got.Contacts != nil || got.RoomContacts != nil || got.Handles != nil {
		t.Fatalf("logins with remote off: %+v", got)
	}
	if len(got.Named) != 2 || len(got.Workers) != 2 || got.Named[1].People != nil {
		t.Fatalf("%+v", got)
	}
	if err := checkRooms(got); err != nil {
		t.Fatal(err)
	}
}

// A config the table refuses stops the broker at start.
func TestCheckRoomsRefuses(t *testing.T) {
	app := roomsApp(true)
	app.Remote.AllowedUsers = append(app.Remote.AllowedUsers, config.RemoteUser{Login: "op@x"})
	if err := checkRooms(RoomsConfig(app)); err == nil {
		t.Fatal("a login listed twice (by case) was accepted")
	}
	app = roomsApp(true)
	app.Remote.RoomContacts = nil
	if err := checkRooms(RoomsConfig(app)); err == nil {
		t.Fatal("a contact in a room without room_contacts was accepted")
	}
}

// room_contacts, a room's people and a handle are part of the broker's
// config hash: a change restarts the broker on the next apply.
func TestConfigHashFollowsRoomPeople(t *testing.T) {
	base := ConfigHash(roomsApp(true))
	for name, mut := range map[string]func(*config.App){
		"room_contacts": func(a *config.App) { a.Remote.RoomContacts = nil },
		"people":        func(a *config.App) { a.Rooms[1].People = []string{"Op@X"} },
		"handle":        func(a *config.App) { a.Remote.AllowedUsers[1].Handle = "caro" },
	} {
		app := roomsApp(true)
		mut(app)
		if ConfigHash(app) == base {
			t.Errorf("changing %s keeps the config hash", name)
		}
	}
}

// A configured room the table takes and the standing set refuses (past
// rooms.MaxRoomParties members) stops the start, rather than leaving the
// broker with no rooms (t2098-w7a-review.md, S4).
func TestCheckRoomsStandingBounds(t *testing.T) {
	c := rooms.Config{Manager: "manager"}
	var members []string
	for i := range rooms.MaxRoomParties + 1 {
		w := fmt.Sprintf("w%d", i)
		c.Workers = append(c.Workers, w)
		members = append(members, w)
	}
	c.Named = []rooms.Named{{Name: "big", Members: members}}
	if _, err := rooms.New(c, nil, nil, nil); err != nil {
		t.Skipf("the table refuses it too: %v", err)
	}
	if err := checkRooms(c); err == nil || !strings.Contains(err.Error(), "at most") {
		t.Fatalf("checkRooms: %v", err)
	}
	c.Named[0].Members = members[:3]
	if err := checkRooms(c); err != nil {
		t.Fatal(err)
	}
}
