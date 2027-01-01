package config

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/identity"
)

// remote.hub_origins: exact https origins, at most four, not this page's.
func TestHubOrigins(t *testing.T) {
	c := serverCard(t, identity.KindServer)
	load := func(list string) (*App, error) {
		return LoadNoHostChecks(hubConfig(t, c, "", "", "remote:\n  enabled: true\n  base_url: \"https://demo.example.com\"\n  allowed_users: [op@example.com]\n  hub_origins: ["+list+"]\n"))
	}
	app, err := load(`"https://hub.example.com:8445"`)
	if err != nil || fmt.Sprint(app.Remote.HubOrigins) != "[https://hub.example.com:8445]" {
		t.Fatalf("%v", err)
	}
	for list, want := range map[string]string{
		`"*"`:                                              "exactly",
		`"https://*.example.com"`:                          "exactly",
		`"http://hub.example.com"`:                         "exactly",
		`"https://hub.example.com/"`:                       "exactly",
		`"https://h.example.com; script-src *"`:            "exactly",
		`"https://DEMO.example.com"`:                       "own remote.base_url",
		`"https://a.example.com", "https://A.example.com"`: "twice",
		`"https://a.b", "https://b.b", "https://c.b", "https://d.b", "https://e.b"`: "at most 4",
	} {
		if _, err := load(list); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v (want %q)", list, err, want)
		}
	}
}

// remote.hub_typing is off unless set, and needs a page to type from.
func TestHubTyping(t *testing.T) {
	c := serverCard(t, identity.KindServer)
	load := func(rest string) (*App, error) {
		return LoadNoHostChecks(hubConfig(t, c, "", "", "remote:\n  enabled: true\n  base_url: \"https://demo.example.com\"\n  allowed_users: [op@example.com]\n"+rest))
	}
	const origins = "  hub_origins: [\"https://hub.example.com\"]\n"
	if app, err := load(origins); err != nil || app.Remote.HubTyping {
		t.Fatalf("off: %v", err)
	}
	if app, err := load(origins + "  hub_typing: true\n"); err != nil || !app.Remote.HubTyping {
		t.Fatalf("on: %v", err)
	}
	if _, err := load("  hub_typing: true\n"); err == nil || !strings.Contains(err.Error(), "needs remote.hub_origins") {
		t.Fatalf("no origins: %v", err)
	}
}

// remote.chat_origins takes what hub_origins takes, on a hub too, and
// chat_writing needs it.
func TestChatOrigins(t *testing.T) {
	c := serverCard(t, identity.KindServer)
	load := func(rest string) (*App, error) {
		return LoadNoHostChecks(hubConfig(t, c, "", "", "remote:\n  enabled: true\n  base_url: \"https://demo.example.com\"\n  allowed_users: [op@example.com]\n"+rest))
	}
	const origins = "  chat_origins: [\"https://work.example.com:8445\"]\n"
	if app, err := load(origins); err != nil || fmt.Sprint(app.Remote.ChatOrigins) != "[https://work.example.com:8445]" || app.Remote.ChatWriting {
		t.Fatalf("%v", err)
	}
	if app, err := load(origins + "  chat_writing: true\n"); err != nil || !app.Remote.ChatWriting {
		t.Fatalf("writing: %v", err)
	}
	for rest, want := range map[string]string{
		"  chat_writing: true\n":                           "needs remote.chat_origins",
		"  chat_origins: [\"https://*.example.com\"]\n":    "remote.chat_origins: ",
		"  chat_origins: [\"https://demo.example.com\"]\n": "own remote.base_url",
	} {
		if _, err := load(rest); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v (want %q)", rest, err, want)
		}
	}
}

// frames on a pin needs its url, and is bounded.
func TestPinFrames(t *testing.T) {
	c := serverCard(t, identity.KindServer)
	const remote = "remote:\n  enabled: true\n  base_url: \"https://demo.example.com\"\n  allowed_users: [op@example.com]\n"
	load := func(rest string) (*App, error) {
		return LoadNoHostChecks(hubConfig(t, c, "", "  instances:\n    - {instance: "+hubID+", fingerprint: \""+hubFP+"\""+rest+"}\n", remote))
	}
	app, err := load(`, url: "https://lab.example.com", frames: true`)
	if err != nil || !app.PinnedInstances()[0].Frames {
		t.Fatalf("%v", err)
	}
	if _, err := load(", frames: true"); err == nil || !strings.Contains(err.Error(), "frames needs url") {
		t.Fatalf("no url: %v", err)
	}
	pins := make([]PinnedInstance, MaxFramedInstances+1)
	for i := range pins {
		pins[i] = PinnedInstance{Instance: fmt.Sprint(i), URL: fmt.Sprintf("https://h%d.example.com", i), Frames: true}
	}
	if err := app.checkPeerURLs("chat.instances", pins); err == nil || !strings.Contains(err.Error(), "more than 16") {
		t.Fatalf("17: %v", err)
	}
	if err := app.checkPeerURLs("chat.instances", pins[1:]); err != nil {
		t.Fatalf("16: %v", err)
	}
}
