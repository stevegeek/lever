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
	for name, tc := range map[string]struct{ chat, rest, want string }{
		"not an id":      {"  instances:\n    - {instance: nope, fingerprint: \"" + hubFP + "\"}\n", "", "not an instance id"},
		"no fingerprint": {"  instances:\n    - {instance: " + hubID + "}\n", "", "no fingerprint"},
		"short":          {"  instances:\n    - {instance: " + hubID + ", fingerprint: \"0123 4567\"}\n", "", "no fingerprint"},
		"twice":          {"  instances:\n" + hubPinLn + hubPinLn, "", "twice"},
		"unknown key":    {"  instances:\n    - {instance: " + hubID + ", fingerprint: \"" + hubFP + "\", label: x}\n", "", `unknown key "label"`},
		"too many":       {many.String(), "", "at most 64"},
	} {
		_, err := LoadNoHostChecks(hubConfig(t, c, "", tc.chat, tc.rest))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v (want %q)", name, err, tc.want)
		}
	}
}
