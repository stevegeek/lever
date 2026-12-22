package brokerctl

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/rooms"
)

const (
	hubTestID = "11111111-1111-4111-8111-111111111111"
	hubTestFP = "0123 4567 89ab cdef 0123 4567 89ab cdef"
)

// centralApp loads a central config with a pinned server card and the chat
// block's extra lines.
func centralApp(t *testing.T, card identity.Card, chat string) *config.App {
	t.Helper()
	root := t.TempDir()
	for _, d := range []string{"ws", "pins"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "pins", "relay.card.json"), card.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	body := "name: demo\nbackend: orbstack\ntree: ws\nbroker:\n  llm_auth: subscription\nchat:\n  server:\n" +
		"    url: https://relay.example.com:7443\n    card: pins/relay.card.json\n    fingerprint: \"" + card.Fingerprint() + "\"\n" + chat
	p := filepath.Join(root, "lever.yaml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	app, err := config.LoadNoHostChecks(p)
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func testServerCard(t *testing.T) identity.Card {
	t.Helper()
	held, err := identity.Lock(filepath.Join(t.TempDir(), "identity"))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Unlock()
	id, err := identity.Create(held, strings.Repeat("ab", 16))
	if err != nil {
		t.Fatal(err)
	}
	return id.Card(identity.KindServer, "relay", "a chat server")
}

// The server's id, the pins and chat.hub reach the rooms table, and its
// config hash: a pin that changes restarts the broker, one never set does
// not move the hash.
func TestRoomsConfigHubAndPins(t *testing.T) {
	card := testServerCard(t)
	pins := "  instances:\n    - {instance: " + hubTestID + ", fingerprint: \"" + hubTestFP + "\"}\n"
	// chat.hub is refused in a file, so it is set on the loaded App.
	withHub := func() *config.App {
		a := centralApp(t, card, pins)
		a.Chat.Hub = &config.ChatHub{Instance: hubTestID, Agents: []string{"demo"}, Operators: []string{"boss@x"}}
		return a
	}
	app := withHub()
	c := RoomsConfig(app)
	if c.SharedServer != card.ID || c.Pins[hubTestID] != config.SharedOperatorFingerprint(hubTestFP) || len(c.Pins) != 1 {
		t.Fatalf("server %q pins %v", c.SharedServer, c.Pins)
	}
	if c.Hub == nil || c.Hub.Instance != hubTestID || c.Hub.MaxRooms != config.DefaultHubRooms || c.Hub.Agents[0] != "demo" || c.Hub.Operators[0] != "boss@x" {
		t.Fatalf("hub %+v", c.Hub)
	}
	if err := checkRooms(c); err != nil {
		t.Fatal(err)
	}
	if config.MaxHubRooms != rooms.MaxHubRooms {
		t.Fatalf("config.MaxHubRooms %d, rooms.MaxHubRooms %d", config.MaxHubRooms, rooms.MaxHubRooms)
	}

	base := ConfigHash(centralApp(t, card, ""))
	if ConfigHash(centralApp(t, card, "")) != base {
		t.Fatal("the hash moves with nothing changed")
	}
	withPins := ConfigHash(centralApp(t, card, pins))
	if withPins == base {
		t.Fatal("a pin does not change the hash")
	}
	other := "  instances:\n    - {instance: " + hubTestID + ", fingerprint: \"fedc ba98 7654 3210 fedc ba98 7654 3210\"}\n"
	if ConfigHash(centralApp(t, card, other)) == withPins {
		t.Fatal("a changed pin does not change the hash")
	}
	if ConfigHash(withHub()) == withPins {
		t.Fatal("chat.hub does not change the hash")
	}
	// Unset fields add nothing to the table's config.
	if c := RoomsConfig(centralApp(t, card, "")); c.Pins != nil || c.Hub != nil {
		t.Fatalf("unset pins or hub: %+v", c)
	}
	// Local chat: no server, no pins.
	if c := RoomsConfig(roomsApp(true)); c.SharedServer != "" || c.Pins != nil || c.Hub != nil {
		t.Fatalf("local chat: %+v", c)
	}
}
