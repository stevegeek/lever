package config

import (
	"fmt"
	"strings"
	"testing"
)

// Keys lever 2.0 removed fail the load, naming the release.
func TestRemovedKeysFailTheLoad(t *testing.T) {
	base := "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\n"
	for _, tc := range []struct{ body, want string }{
		{"scion:\n  version: abc123\n", "the scion: block was removed in lever 2.0"},
		{"scion: {}\n", "lever-upgrade-1x"},
		{"ssh:\n  enabled: true\n  deny_ports: [5432]\n", "ssh was removed in lever 2.0"},
		{"ssh: {}\n", "ssh was removed in lever 2.0"},
	} {
		if _, err := LoadNoHostChecks(writeConfig(t, base+tc.body)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: err %v, want %q", tc.body, err, tc.want)
		}
	}
	if _, err := LoadNoHostChecks(writeConfig(t, base)); err != nil {
		t.Fatalf("a config without them: %v", err)
	}
	// lever-upgrade-1x reads a 1.x config with its block.
	if _, err := loadNoHostChecks(writeConfig(t, base+"scion:\n  version: abc123\n"), true); err != nil {
		t.Fatalf("a 1.x config for the upgrade: %v", err)
	}
	if _, err := loadNoHostChecks(writeConfig(t, base+"ssh: {}\n"), true); err == nil {
		t.Fatal("ssh: let through for the upgrade")
	}
}

// 1.x needs `landing: chat` while push is on, so lever-upgrade-1x reads a
// config that has it; lever itself still refuses it.
func TestLever1xLandingLoadsForTheUpgrade(t *testing.T) {
	remote := "  landing: chat # opens on the chat page\n  push: {enabled: true, subject: \"mailto:a@example.com\"}\n"
	body := remoteOn + remote
	if !strings.Contains(body, "remote:") {
		t.Fatal("no remote block in the test config")
	}
	app, err := loadNoHostChecks(writeConfig(t, body), true)
	if err != nil {
		t.Fatalf("for the upgrade: %v", err)
	}
	if !app.Remote.Push.Enabled {
		t.Fatal("the keys after landing were lost")
	}
	rejectNoHost(t, body, "remote.landing was removed")
	// An unknown key is refused for the upgrade too, by its own line.
	bad := writeConfig(t, remoteOn+"  landing: chat\n  nonsense: 1\n")
	want := fmt.Sprintf("line %d", strings.Count(remoteOn, "\n")+2)
	if _, err := loadNoHostChecks(bad, true); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("an unknown key: %v, want %s", err, want)
	}
}
