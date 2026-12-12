package brokerctl

import (
	"reflect"
	"testing"

	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/rooms"
)

func roomsApp(remote bool) *config.App {
	return &config.App{
		Name:    "app",
		Workers: []config.Worker{{Name: "api"}, {Name: "web"}},
		Rooms:   []config.Room{{Name: "builders", Members: []string{"api", "web"}}},
		Remote: config.Remote{Enabled: remote, AllowedUsers: []config.RemoteUser{
			{Login: "Op@X"},
			{Login: "c@x", Tier: config.TierContact, Agents: []string{"api"}, See: []string{"web"}},
		}},
	}
}

// RoomsConfig maps the config one to one: the manager by its slug, the
// workers, the rooms, and the logins by tier. A contact's see: list gives
// no room.
func TestRoomsConfig(t *testing.T) {
	want := rooms.Config{
		Manager:   "app",
		Workers:   []string{"api", "web"},
		Operators: []string{"Op@X"},
		Contacts:  map[string][]string{"c@x": {"api"}},
		Named:     []rooms.Named{{Name: "builders", Members: []string{"api", "web"}}},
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
	if got.Operators != nil || got.Contacts != nil {
		t.Fatalf("logins with remote off: %+v", got)
	}
	if len(got.Named) != 1 || len(got.Workers) != 2 {
		t.Fatalf("%+v", got)
	}
}

// A config the table refuses stops the broker at start.
func TestCheckRoomsRefuses(t *testing.T) {
	app := roomsApp(true)
	app.Remote.AllowedUsers = append(app.Remote.AllowedUsers, config.RemoteUser{Login: "op@x"})
	if err := checkRooms(RoomsConfig(app)); err == nil {
		t.Fatal("a login listed twice (by case) was accepted")
	}
}
