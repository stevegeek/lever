package config

import (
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
