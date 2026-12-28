package config

import (
	"fmt"
	"os"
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

// The keys that put the subscription token into a container fail the load,
// for lever-upgrade-1x too, and the answer names the file to move.
func TestTokenInContainerKeysFailTheLoad(t *testing.T) {
	const (
		head   = "name: x\nbackend: orbstack\ntree: ./tree\n" // 3 lines
		moved  = "Write `oauth_token_file: ~/.config/lever/oauth-token` under broker: (the same file; its mode must be exactly 0600), and delete credential_file and every llm_auth"
		sub    = "set broker.oauth_token_file to the token's file"
		apiKey = "delete the line"
	)
	for _, tc := range []struct{ body, key, want string }{
		{"manager:\n  credential_file: ~/.config/lever/oauth-token\nbroker:\n  llm_auth: subscription\n", "manager.credential_file was removed (line 5)", moved},
		{"x: &m {credential_file: ~/.config/lever/oauth-token}\nmanager:\n  <<: *m\nbroker: {}\n", "manager.credential_file was removed (line 4)", moved},
		{"manager:\n  credential_file: /tok\nbroker:\n  api_key_file: key\n", "manager.credential_file was removed (line 5)", "delete the line, and every llm_auth: the broker pays for every agent with broker.api_key_file"},
		{"manager: {}\nbroker:\n  llm_auth: subscription\n", "broker.llm_auth was removed (line 6)", sub},
		{"manager: {}\nbroker:\n  llm_auth: api-key\n  api_key_file: key\n", "broker.llm_auth was removed (line 6)", apiKey},
		{"manager:\n  llm_auth: subscription\n", "manager.llm_auth was removed (line 5)", sub},
		{"manager: {}\nworkers:\n  - {name: a, dir: a}\n  - {name: b, dir: b, llm_auth: subscription}\n", "workers[1].llm_auth was removed (line 7)", sub},
		{"manager: {}\ntemplates:\n  - name: s\n    llm_auth: api-key\n", "templates[0].llm_auth was removed (line 7)", apiKey},
	} {
		for _, lever1x := range []bool{false, true} {
			_, err := loadNoHostChecks(writeConfig(t, head+tc.body), lever1x)
			if err == nil || !strings.Contains(err.Error(), tc.key) || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "\n") {
				t.Errorf("%q (1.x %v): err %v, want %q and %q", tc.body, lever1x, err, tc.key, tc.want)
			}
		}
	}
}

// The shared-room keys of an earlier 2.0 pre-release fail the load of an
// instance and of a hub, each in one line that names the key, its line and
// what replaces it. lever-upgrade-1x refuses them too.
func TestRemovedChatKeysFailTheLoad(t *testing.T) {
	base := "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\n" // 4 lines
	const (
		shared = "rooms[].shared was removed (line 7): make the room on the owner's page, and give this instance chat.instances[].join on the others"
		hub    = "chat.hub was removed (line 6): use chat.instances[].join"
		socket = "chat.server.admin_socket was removed (line 7): use chat.serve on a hub"
	)
	for _, tc := range []struct{ body, want string }{
		{"rooms:\n  - name: ops\n    shared: {id: x}\n", shared},
		{"rooms:\n  - name: ops\n    members: [x]\n  - name: two\n    shared:\n      id: x\n", "rooms[].shared was removed (line 9)"},
		{"chat:\n  hub:\n    instance: x\n", hub},
		{"chat:\n  hub: {}\n", "chat.hub was removed (line 6)"},
		{"chat:\n  <<: {hub: {}}\n", "chat.hub was removed (line 6)"},
		{"chat:\n  server:\n    admin_socket: /run/x.sock\n", socket},
		{"chat:\n  server: {url: \"https://x\", admin_socket: /x}\n", "chat.server.admin_socket was removed (line 6)"},
	} {
		for _, lever1x := range []bool{false, true} {
			_, err := loadNoHostChecks(writeConfig(t, base+tc.body), lever1x)
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "\n") {
				t.Errorf("%q (1.x %v): err %v, want %q", tc.body, lever1x, err, tc.want)
			}
		}
	}
	// chat.server: local has no keys to remove.
	if _, err := LoadNoHostChecks(writeConfig(t, base+"chat:\n  server: local\n")); err != nil {
		t.Fatalf("chat.server: local: %v", err)
	}
	// On a hub (chat: is line 4).
	for name, tc := range map[string]struct{ hub, chat, want string }{
		"chat.hub":     {"hub: {}\n", "", "chat.hub was removed (line 5): use chat.instances[].join"},
		"admin_socket": {"hub: {}\n", "", "chat.server.admin_socket was removed (line 6): use chat.serve on a hub"},
	} {
		p := writeHub(t, tc.hub, tc.chat, hubRemote)
		b, _ := os.ReadFile(p)
		s := string(b)
		if name == "chat.hub" {
			s = strings.Replace(s, "chat:\n", "chat:\n  hub: {instance: x}\n", 1)
		} else {
			s = strings.Replace(s, "  server:\n", "  server:\n    admin_socket: /run/x.sock\n", 1)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadHubAware(p); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("hub %s: %v, want %q", name, err, tc.want)
		}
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

// Forms of the document a scan by key name misses (an alias as
// a key, two merge keys) still fail the load, and the decoders refuse the
// removed blocks on their own, so no form sets a removed field.
func TestRemovedKeysRefusedInEveryForm(t *testing.T) {
	base := "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\n"
	for _, tc := range []struct{ body, want string }{
		{"description: &h hub\nchat:\n  *h : {instance: x}\n", "chat.hub was removed"},
		{"description: &s shared\nrooms:\n  - name: ops\n    members: [x]\n    *s : {id: x}\n", "rooms[].shared was removed"},
		{"description: &a admin_socket\nchat:\n  server: {url: \"https://x\", *a : /x}\n", "chat.server.admin_socket was removed"},
		{"chat:\n  <<: {server: local}\n  <<: {hub: {}}\n", "hub"},
		// A merge of its own mapping: the scan ends; the result does not matter.
		{"x: &m {<<: *m}\nchat:\n  server: local\n", ""},
	} {
		_, err := loadNoHostChecks(writeConfig(t, base+tc.body), false)
		if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%q: err %v, want %q", tc.body, err, tc.want)
		}
	}
	// On a hub, an alias as a key under chat.
	p := writeHub(t, "hub: {}\n", "", hubRemote)
	b, _ := os.ReadFile(p)
	hs := strings.Replace(strings.Replace(string(b), "description: the rooms", "description: &h hub", 1), "chat:\n", "chat:\n  *h : {instance: x}\n", 1)
	if err := os.WriteFile(p, []byte(hs), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadHubAware(p); err == nil || !strings.Contains(err.Error(), "chat.hub was removed") {
		t.Errorf("hub alias: %v\n%s", err, hs)
	}
}
