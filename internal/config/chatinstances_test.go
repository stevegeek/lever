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

// An optional card on a chat.instances entry is read at load like a
// chat.serve.instances card: an instance's card, of the entry's id, with
// the entry's fingerprint. Pin gives its key; an entry without a card is
// still a pin by fingerprint alone.
func TestChatInstancesCard(t *testing.T) {
	server := serverCard(t, identity.KindServer)
	peer := serverCard(t, identity.KindInstance)
	other := serverCard(t, identity.KindInstance)
	load := func(card string, file []byte, entry string) (*App, error) {
		t.Helper()
		p := hubConfig(t, server, "", "  instances:\n"+entry+hubPinLn, "")
		if file != nil {
			if err := os.WriteFile(filepath.Join(filepath.Dir(p), card), file, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return LoadNoHostChecks(p)
	}
	entry := func(id, fp, card string) string {
		return "    - {instance: " + id + ", fingerprint: \"" + fp + "\", card: " + card + "}\n"
	}
	app, err := load("pins/peer.card.json", peer.Marshal(), entry(peer.ID, strings.ToUpper(peer.Fingerprint()), "pins/peer.card.json"))
	if err != nil {
		t.Fatal(err)
	}
	if pin, ok := app.Chat.Instances[0].Pin(); !ok || !pin.Equal(peer.Pin()) {
		t.Fatalf("pin %v %v", pin, ok)
	}
	if _, ok := app.Chat.Instances[1].Pin(); ok {
		t.Fatal("an entry with no card has a pin")
	}
	for name, tc := range map[string]struct {
		file  []byte
		entry string
		want  string
	}{
		"server card":       {server.Marshal(), entry(server.ID, server.Fingerprint(), "pins/x.card.json"), "not of an instance"},
		"another instance":  {other.Marshal(), entry(peer.ID, other.Fingerprint(), "pins/x.card.json"), "the card of another instance"},
		"wrong fingerprint": {peer.Marshal(), entry(peer.ID, otherFP, "pins/x.card.json"), "does not match its fingerprint"},
		"no file":           {nil, entry(peer.ID, peer.Fingerprint(), "pins/x.card.json"), "no such file"},
		"not a card":        {[]byte("{}"), entry(peer.ID, peer.Fingerprint(), "pins/x.card.json"), "identity card refused"},
		"in the tree":       {peer.Marshal(), entry(peer.ID, peer.Fingerprint(), "ws/x.card.json"), "inside the mounted tree"},
	} {
		_, err := load(strings.TrimSuffix(strings.SplitN(tc.entry, "card: ", 2)[1], "}\n"), tc.file, tc.entry)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v (want %q)", name, err, tc.want)
		}
	}
	// A card that is a symbolic link is refused, as chat.server.card's is.
	p := hubConfig(t, server, "", "  instances:\n"+entry(peer.ID, peer.Fingerprint(), "pins/link.card.json"), "")
	real := filepath.Join(t.TempDir(), "peer.card.json")
	if err := os.WriteFile(real, peer.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(filepath.Dir(p), "pins", "link.card.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadNoHostChecks(p); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("a linked card: %v", err)
	}
}

// A pinned instance's url (W14a): an https origin written exactly, on a
// pin of chat.instances or chat.serve.instances, with remote on, not this
// instance's own base_url and not another pin's.
func TestChatInstancesURL(t *testing.T) {
	c := serverCard(t, identity.KindServer)
	const remote = "remote:\n  enabled: true\n  base_url: \"https://demo.example.com\"\n  allowed_users: [op@example.com]\n"
	pin := func(id, fp, url string) string {
		return "    - {instance: " + id + ", fingerprint: \"" + fp + "\", url: \"" + url + "\"}\n"
	}
	app, err := LoadNoHostChecks(hubConfig(t, c, "", "  instances:\n"+pin(hubID, hubFP, "https://lab.example.com:8445")+
		"    - {instance: "+otherID+", fingerprint: \""+otherFP+"\", name: other}\n", remote))
	if err != nil {
		t.Fatal(err)
	}
	got := app.PinnedInstances()
	want := []PinnedInstance{{Instance: hubID, URL: "https://lab.example.com:8445"}, {Instance: otherID, Name: "other"}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("pinned = %+v, want %+v", got, want)
	}
	for name, tc := range map[string]struct{ url, rest, want string }{
		"http":           {"http://lab.example.com", remote, "must be https://<host>"},
		"path":           {"https://lab.example.com/lever", remote, "must be https://<host>"},
		"final slash":    {"https://lab.example.com/", remote, "must be https://<host>"},
		"query":          {"https://lab.example.com?a=1", remote, "must be https://<host>"},
		"fragment":       {"https://lab.example.com#x", remote, "must be https://<host>"},
		"user":           {"https://me@lab.example.com", remote, "must be https://<host>"},
		"user and pass":  {"https://me:pw@lab.example.com", remote, "must be https://<host>"},
		"ipv6":           {"https://[fd7a::1]:8445", remote, "must be https://<host>"},
		"escaped":        {"https://lab%2eexample.com", remote, "must be https://<host>"},
		"port zero":      {"https://lab.example.com:0", remote, "must be https://<host>"},
		"port too big":   {"https://lab.example.com:65536", remote, "must be https://<host>"},
		"port leading 0": {"https://lab.example.com:08445", remote, "must be https://<host>"},
		"empty port":     {"https://lab.example.com:", remote, "must be https://<host>"},
		"no host":        {"https://", remote, "must be https://<host>"},
		"javascript":     {"javascript:alert(1)", remote, "must be https://<host>"},
		"own base_url":   {"https://DEMO.example.com", remote, "own remote.base_url"},
		"remote off":     {"https://lab.example.com", "", "needs remote.enabled"},
	} {
		_, err := LoadNoHostChecks(hubConfig(t, c, "", "  instances:\n"+pin(hubID, hubFP, tc.url), tc.rest))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v (want %q)", name, err, tc.want)
		}
	}
	_, err = LoadNoHostChecks(hubConfig(t, c, "", "  instances:\n"+pin(hubID, hubFP, "https://lab.example.com")+
		pin(otherID, otherFP, "https://LAB.example.com"), remote))
	if err == nil || !strings.Contains(err.Error(), "also the url of instance "+hubID) {
		t.Errorf("twice: %v", err)
	}
}

// The same key on a hub's chat.serve.instances.
func TestChatServeInstancesURL(t *testing.T) {
	base := func(url string) App {
		return App{Name: "hub", Hub: &Hub{},
			Chat: Chat{Serve: &ChatServe{Listen: "100.64.0.1:7443", Instances: []ChatServeInstance{
				{Instance: hubID, Fingerprint: hubFP, Card: "/c", URL: url}}}},
			Remote: Remote{Enabled: true, BaseURL: "https://hub.example.com", AllowedUsers: []RemoteUser{{Login: "boss@example.com"}}}}
	}
	a := base("https://lab.example.com")
	if err := a.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := a.PinnedInstances(); len(got) != 1 || got[0].URL != "https://lab.example.com" {
		t.Fatalf("pinned = %+v", got)
	}
	for url, want := range map[string]string{
		"https://lab.example.com/x": "must be https://<host>",
		"https://hub.example.com":   "own remote.base_url",
	} {
		a := base(url)
		if err := a.Validate(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v (want %q)", url, err, want)
		}
	}
}

func TestPeerOrigin(t *testing.T) {
	for s, want := range map[string]bool{
		"https://lab.example.com":       true,
		"https://lab-1.example.ts.net":  true,
		"https://lab.example.com:443":   true,
		"https://10.0.0.1:8445":         true,
		"https://lab..example.com":      false,
		"https://.example.com":          false,
		"https://lab.example.com.":      false,
		"https://lab.example.com:1:2":   false,
		"https://lab.example.com:+1":    false,
		"https://lab_x.example.com":     false,
		"HTTPS://lab.example.com":       false,
		"https://lab.example.com\n":     false,
		"https://lab.example.com\\@x.y": false,
	} {
		if got := PeerOrigin(s); got != want {
			t.Errorf("PeerOrigin(%q) = %v, want %v", s, got, want)
		}
	}
}
