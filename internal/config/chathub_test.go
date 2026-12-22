package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/identity"
)

const (
	hubID    = "11111111-1111-4111-8111-111111111111"
	otherID  = "22222222-2222-4222-8222-222222222222"
	hubFP    = "0123 4567 89ab cdef 0123 4567 89ab cdef"
	otherFP  = "fedc ba98 7654 3210 fedc ba98 7654 3210"
	hubPinLn = "    - {instance: " + hubID + ", fingerprint: \"" + hubFP + "\"}\n"
)

// hubConfig writes a central config with a pinned server card. server is
// added to chat.server, chat to chat:, and rest after the chat block.
func hubConfig(t *testing.T, c identity.Card, server, chat, rest string) string {
	t.Helper()
	p := writeConfig(t, identityBase+"chat:\n  server:\n    url: https://relay.example.com:7443\n    card: pins/relay.card.json\n"+
		"    fingerprint: \""+c.Fingerprint()+"\"\n"+server+chat+rest)
	root := filepath.Dir(p)
	for _, d := range []string{"ws", "pins"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "pins", "relay.card.json"), c.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestChatHubKeys(t *testing.T) {
	c := serverCard(t, identity.KindServer)
	pins := "  instances:\n" + hubPinLn
	hub := func(body string) string { return pins + "  hub:\n" + body }
	app, err := LoadNoHostChecks(hubConfig(t, c, "", hub("    instance: "+hubID+"\n    agents: [demo]\n    operators: [boss@x]\n"), ""))
	if err != nil {
		t.Fatal(err)
	}
	if h := app.Chat.Hub; h == nil || h.EffectiveMaxRooms() != DefaultHubRooms || h.Operators[0] != "boss@x" {
		t.Fatalf("hub = %+v", app.Chat.Hub)
	}
	app, err = LoadNoHostChecks(hubConfig(t, c, "", hub(fmt.Sprintf("    instance: %s\n    agents: [demo]\n    max_rooms: %d\n", hubID, MaxHubRooms)), ""))
	if err != nil || app.Chat.Hub.EffectiveMaxRooms() != MaxHubRooms {
		t.Fatalf("max_rooms %d: %v", MaxHubRooms, err)
	}
	ops := make([]string, MaxHubOperators+1)
	for i := range ops {
		ops[i] = fmt.Sprintf("p%d@x", i)
	}
	for name, tc := range map[string]struct{ chat, want string }{
		"unknown hub key":    {hub("    instance: " + hubID + "\n    agents: [demo]\n    peers: []\n"), `unknown key "peers"`},
		"not pinned":         {"  hub:\n    instance: " + hubID + "\n    agents: [demo]\n", "not in chat.instances"},
		"not an id":          {hub("    instance: nope\n    agents: [demo]\n"), "not an instance id"},
		"max_rooms too many": {hub("    instance: " + hubID + "\n    agents: [demo]\n    max_rooms: 49\n"), "max_rooms is 49"},
		"max_rooms negative": {hub("    instance: " + hubID + "\n    agents: [demo]\n    max_rooms: -1\n"), "max_rooms is -1"},
		"no agents":          {hub("    instance: " + hubID + "\n"), "lists no agents"},
		"unknown agent":      {hub("    instance: " + hubID + "\n    agents: [ghost]\n"), `"ghost", which is not a declared worker`},
		"agent twice":        {hub("    instance: " + hubID + "\n    agents: [demo, demo]\n"), "twice"},
		"bad login":          {hub("    instance: " + hubID + "\n    agents: [demo]\n    operators: [Boss X]\n"), "not a login"},
		"login twice":        {hub("    instance: " + hubID + "\n    agents: [demo]\n    operators: [a@x, a@x]\n"), "twice"},
		"too many operators": {hub("    instance: " + hubID + "\n    agents: [demo]\n    operators: [" + strings.Join(ops, ", ") + "]\n"), "at most 32"},
		"server's own id":    {"  instances:\n    - {instance: " + c.ID + ", fingerprint: \"" + hubFP + "\"}\n  hub:\n    instance: " + c.ID + "\n    agents: [demo]\n", "the chat server's own id"},
	} {
		_, err := LoadNoHostChecks(hubConfig(t, c, "", tc.chat, ""))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v (want %q)", name, err, tc.want)
		}
	}
	// Local chat has no pins and no hub.
	rejectNoHost(t, identityBase+"chat:\n  server: local\n"+hub("    instance: "+hubID+"\n    agents: [demo]\n"), "need a central chat.server")
}

func TestChatInstancesPins(t *testing.T) {
	c := serverCard(t, identity.KindServer)
	app, err := LoadNoHostChecks(hubConfig(t, c, "", "  instances:\n"+hubPinLn+"    - {instance: "+otherID+", fingerprint: \""+strings.ToUpper(otherFP)+"\"}\n", ""))
	if err != nil {
		t.Fatal(err)
	}
	if len(app.Chat.Instances) != 2 {
		t.Fatalf("instances = %+v", app.Chat.Instances)
	}
	var many strings.Builder
	many.WriteString("  instances:\n")
	for i := range MaxChatInstances + 1 {
		fmt.Fprintf(&many, "    - {instance: %08x-1111-4111-8111-111111111111, fingerprint: \"%s\"}\n", i, hubFP)
	}
	room := "rooms:\n  - name: ops\n    members: [demo]\n    shared:\n      id: " + roomOf(c.ID) + "\n      operators:\n        - {instance: " + hubID + ", login: boss@x, fingerprint: \"%s\"}\n"
	for name, tc := range map[string]struct{ chat, rest, want string }{
		"not an id":      {"  instances:\n    - {instance: nope, fingerprint: \"" + hubFP + "\"}\n", "", "not an instance id"},
		"no fingerprint": {"  instances:\n    - {instance: " + hubID + "}\n", "", "no fingerprint"},
		"short":          {"  instances:\n    - {instance: " + hubID + ", fingerprint: \"0123 4567\"}\n", "", "no fingerprint"},
		"twice":          {"  instances:\n" + hubPinLn + hubPinLn, "", "twice"},
		"unknown key":    {"  instances:\n    - {instance: " + hubID + ", fingerprint: \"" + hubFP + "\", label: x}\n", "", `unknown key "label"`},
		"too many":       {many.String(), "", "at most 64"},
		"two keys":       {"  instances:\n" + hubPinLn, fmt.Sprintf(room, otherFP), "one instance has one key"},
	} {
		_, err := LoadNoHostChecks(hubConfig(t, c, "", tc.chat, tc.rest))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v (want %q)", name, err, tc.want)
		}
	}
	// The same key, spelt another way, is one key.
	if _, err := LoadNoHostChecks(hubConfig(t, c, "", "  instances:\n"+hubPinLn, fmt.Sprintf(room, strings.ReplaceAll(hubFP, " ", "")))); err != nil {
		t.Fatalf("one key in two spellings: %v", err)
	}
}

func TestAdminSocketRefusesWeakBind(t *testing.T) {
	c := serverCard(t, identity.KindServer)
	sock := filepath.Join(t.TempDir(), "admin.sock")
	server := "    admin_socket: " + sock + "\n"
	app, err := LoadNoHostChecks(hubConfig(t, c, server, "", ""))
	if err != nil {
		t.Fatal(err)
	}
	if app.Chat.Server.AdminSocket != sock {
		t.Fatalf("admin_socket = %q", app.Chat.Server.AdminSocket)
	}
	remote := "remote:\n  enabled: true\n  base_url: \"https://vm.example.com:8445\"\n  allowed_users: [op@example.com]\n"
	if _, err := LoadNoHostChecks(hubConfig(t, c, server, "", remote)); err != nil {
		t.Fatalf("a hub with remote on loopback: %v", err)
	}
	for name, tc := range map[string]struct{ server, rest, want string }{
		"relative":           {"    admin_socket: run/admin.sock\n", "", "absolute, clean path"},
		"not clean":          {"    admin_socket: " + filepath.Dir(sock) + "/../x/admin.sock\n", "", "absolute, clean path"},
		"forwarded host":     {server, remote + "  trust_forwarded_host: true\n", "refuses allow_wildcard_bind and trust_forwarded_host"},
		"wildcard bind":      {server, remote + "  bind: 0.0.0.0\n  allow_wildcard_bind: true\n  identity_header: X-Example-Email\n", "refuses allow_wildcard_bind and trust_forwarded_host"},
		"in the tree":        {"    admin_socket: TREE/admin.sock\n", "", "inside the mounted tree"},
		"unknown server key": {server + "    admin: x\n", "", `unknown key "admin"`},
	} {
		p := hubConfig(t, c, "", "", "")
		body, _ := os.ReadFile(p)
		s := strings.Replace(string(body), "chat:\n  server:\n", "chat:\n  server:\n"+tc.server, 1) + tc.rest
		s = strings.ReplaceAll(s, "TREE", filepath.Join(filepath.Dir(p), "ws"))
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := LoadNoHostChecks(p)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v (want %q)", name, err, tc.want)
		}
	}
	// Without admin_socket the same proxy settings load.
	if _, err := LoadNoHostChecks(hubConfig(t, c, "", "", remote+"  trust_forwarded_host: true\n")); err != nil {
		t.Fatalf("trust_forwarded_host without admin_socket: %v", err)
	}
}

// roomOf is a room id owned by owner.
func roomOf(owner string) string { return owner + ".r0123456789abcdef0123456789abcdef" }
