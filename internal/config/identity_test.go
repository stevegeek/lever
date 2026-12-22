package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/testutil"
)

const identityBase = "name: demo\nbackend: orbstack\ntree: ws\n"

// serverCard makes a fresh chat server identity and returns its card.
func serverCard(t *testing.T, kind string) identity.Card {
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
	return id.Card(kind, "relay", "a chat server")
}

// centralConfig writes a config whose chat.server pins card at cardRel
// (relative to the instance root) with fingerprint fp, and writes the card
// there unless cardRel is "".
func centralConfig(t *testing.T, cardRel string, card []byte, fp string) string {
	t.Helper()
	p := writeConfig(t, identityBase+"chat:\n  server:\n    url: https://relay.example.com:7443\n    card: "+cardRel+
		"\n    fingerprint: \""+fp+"\"\n")
	root := filepath.Dir(p)
	if err := os.MkdirAll(filepath.Join(root, "ws"), 0o755); err != nil {
		t.Fatal(err)
	}
	if card != nil {
		cp := filepath.Join(root, cardRel)
		if err := os.MkdirAll(filepath.Dir(cp), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cp, card, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

func TestChatDefaultIsLocal(t *testing.T) {
	for _, body := range []string{
		identityBase,
		identityBase + "chat:\n  server: local\n",
		identityBase + "chat: {}\n",
	} {
		app, err := LoadNoHostChecks(writeConfig(t, body))
		if err != nil {
			t.Fatalf("%q: %v", body, err)
		}
		if app.Chat.Central() {
			t.Fatalf("%q: central", body)
		}
		if _, ok := app.ChatServerCard(); ok {
			t.Fatalf("%q: a server card in local mode", body)
		}
	}
}

func TestChatBlockStrict(t *testing.T) {
	cases := map[string]struct{ body, want string }{
		"unknown chat key":     {"chat:\n  server: local\n  peers: []\n", `unknown key "peers"`},
		"server word":          {"chat:\n  server: central\n", `chat.server must be "local"`},
		"server LOCAL":         {"chat:\n  server: LOCAL\n", `chat.server must be "local"`},
		"server list":          {"chat:\n  server: [a]\n", "chat.server"},
		"unknown server key":   {"chat:\n  server:\n    url: https://r.example.com\n    card: c.json\n    fingerprint: x\n    ca: y\n", `unknown key "ca"`},
		"no fingerprint":       {"chat:\n  server:\n    url: https://r.example.com\n    card: c.json\n", "needs url, card and fingerprint"},
		"no card":              {"chat:\n  server:\n    url: https://r.example.com\n    fingerprint: x\n", "needs url, card and fingerprint"},
		"no url":               {"chat:\n  server:\n    card: c.json\n    fingerprint: x\n", "needs url, card and fingerprint"},
		"chat not a map":       {"chat: local\n", "chat must be a mapping"},
		"http url":             {centralBody("http://r.example.com:7443", goodFP), "must be https://"},
		"url with path":        {centralBody("https://r.example.com/chat", goodFP), "must be https://"},
		"url with user":        {centralBody("https://u@r.example.com", goodFP), "must be https://"},
		"url with query":       {centralBody("https://r.example.com?x=1", goodFP), "must be https://"},
		"url no host":          {centralBody("https://:7443", goodFP), "must be https://"},
		"fingerprint upper":    {centralBody("https://r.example.com", strings.ToUpper(goodFP)), "eight groups"},
		"fingerprint no space": {centralBody("https://r.example.com", strings.ReplaceAll(goodFP, " ", "")), "eight groups"},
		"fingerprint short":    {centralBody("https://r.example.com", goodFP[:34]), "eight groups"},
	}
	for what, c := range cases {
		t.Run(what, func(t *testing.T) {
			rejectNoHost(t, identityBase+c.body, c.want)
		})
	}
}

const goodFP = "3f2a 91c0 77de 0b14 5a6e c2d1 08f3 e4b9"

func centralBody(url, fp string) string {
	return "chat:\n  server:\n    url: " + url + "\n    card: pins/relay.card.json\n    fingerprint: \"" + fp + "\"\n"
}

func TestDescription(t *testing.T) {
	ok := []string{"", "Build and review agents", strings.Repeat("\u00e9", identity.MaxDescription)}
	for _, d := range ok {
		if _, err := LoadNoHostChecks(writeConfig(t, identityBase+"description: \""+d+"\"\n")); err != nil {
			t.Errorf("description %q: %v", d, err)
		}
	}
	bad := map[string]string{
		`"a\nb"`:      "control, hidden",
		`"a\tb"`:      "control, hidden",
		`"a\u202eb"`:  "control, hidden",
		`"a\u200bb"`:  "control, hidden",
		`"a\u2028b"`:  "control, hidden",
		"|\n  a\n  b": "control, hidden",
		`"` + strings.Repeat("d", identity.MaxDescription+1) + `"`: "over 500",
	}
	for d, want := range bad {
		rejectNoHost(t, identityBase+"description: "+d+"\n", "description", want)
	}
	// One text rule with the card: U+FFFD is refused here as ParseCard
	// refuses it, so a description that loads always makes a card that
	// parses.
	rejectNoHost(t, identityBase+"description: \"a\ufffdb\"\n", "description", "replacement")
	if err := identity.CheckText("description", "a\ufffdb", identity.MaxDescription); err == nil {
		t.Fatal("identity.CheckText accepted U+FFFD")
	}
}

func TestChatServerCardPinned(t *testing.T) {
	c := serverCard(t, identity.KindServer)
	p := centralConfig(t, "pins/relay.card.json", c.Marshal(), c.Fingerprint())
	app, err := LoadNoHostChecks(p)
	if err != nil {
		t.Fatal(err)
	}
	if !app.Chat.Central() {
		t.Fatal("not central")
	}
	got, ok := app.ChatServerCard()
	if !ok || got != c {
		t.Fatalf("ChatServerCard = %+v, %v", got, ok)
	}
	// An absolute path outside the instance works too.
	abs := filepath.Join(t.TempDir(), "relay.card.json")
	if err := os.WriteFile(abs, c.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadNoHostChecks(centralConfig(t, abs, nil, c.Fingerprint())); err != nil {
		t.Fatalf("an absolute card path: %v", err)
	}
	// A ~/ path is resolved once, so the tree check sees the file the load reads.
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.WriteFile(filepath.Join(home, "relay.card.json"), c.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadNoHostChecks(centralConfig(t, "~/relay.card.json", nil, c.Fingerprint())); err != nil {
		t.Fatalf("a ~/ card path: %v", err)
	}
}

func TestChatServerCardRefused(t *testing.T) {
	c := serverCard(t, identity.KindServer)
	t.Run("fingerprint mismatch", func(t *testing.T) {
		other := serverCard(t, identity.KindServer)
		_, err := LoadNoHostChecks(centralConfig(t, "pins/relay.card.json", c.Marshal(), other.Fingerprint()))
		testutil.WantErrContaining(t, err, "does not match chat.server.fingerprint")
		if strings.Contains(err.Error(), c.Fingerprint()) {
			t.Fatal("the error prints the card's own fingerprint")
		}
	})
	t.Run("swapped card file", func(t *testing.T) {
		// The fingerprint is the pin: another valid server card in its place fails.
		swapped := serverCard(t, identity.KindServer)
		_, err := LoadNoHostChecks(centralConfig(t, "pins/relay.card.json", swapped.Marshal(), c.Fingerprint()))
		testutil.WantErrContaining(t, err, "does not match")
	})
	t.Run("card in the tree", func(t *testing.T) {
		_, err := LoadNoHostChecks(centralConfig(t, "ws/relay.card.json", c.Marshal(), c.Fingerprint()))
		testutil.WantErrContaining(t, err, "chat.server.card", "inside the mounted tree")
	})
	t.Run("card reached through a link into the tree", func(t *testing.T) {
		p := centralConfig(t, "ws/relay.card.json", c.Marshal(), c.Fingerprint())
		root := filepath.Dir(p)
		if err := os.Symlink(filepath.Join(root, "ws"), filepath.Join(root, "pins")); err != nil {
			t.Fatal(err)
		}
		body, _ := os.ReadFile(p)
		if err := os.WriteFile(p, []byte(strings.Replace(string(body), "card: ws/", "card: pins/", 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := LoadNoHostChecks(p)
		testutil.WantErrContaining(t, err, "chat.server.card", "inside the mounted tree")
	})
	t.Run("~/ card in the tree", func(t *testing.T) {
		p := writeConfig(t, identityBase+"chat:\n  server:\n    url: https://relay.example.com\n    card: ~/ws/relay.card.json\n    fingerprint: \""+c.Fingerprint()+"\"\n")
		root := filepath.Dir(p)
		t.Setenv("HOME", root)
		if err := os.MkdirAll(filepath.Join(root, "ws"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "ws", "relay.card.json"), c.Marshal(), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := LoadNoHostChecks(p)
		testutil.WantErrContaining(t, err, "chat.server.card", "inside the mounted tree")
	})
	t.Run("card is a symlink", func(t *testing.T) {
		p := centralConfig(t, "relay.card.json", nil, c.Fingerprint())
		real := filepath.Join(t.TempDir(), "real.card.json")
		if err := os.WriteFile(real, c.Marshal(), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(real, filepath.Join(filepath.Dir(p), "relay.card.json")); err != nil {
			t.Fatal(err)
		}
		_, err := LoadNoHostChecks(p)
		testutil.WantErrContaining(t, err, "symbolic link")
	})
	t.Run("missing card", func(t *testing.T) {
		_, err := LoadNoHostChecks(centralConfig(t, "pins/relay.card.json", nil, c.Fingerprint()))
		testutil.WantErrContaining(t, err, "chat.server.card")
	})
	t.Run("card is a directory", func(t *testing.T) {
		p := centralConfig(t, "pins/relay.card.json", nil, c.Fingerprint())
		if err := os.MkdirAll(filepath.Join(filepath.Dir(p), "pins", "relay.card.json"), 0o755); err != nil {
			t.Fatal(err)
		}
		_, err := LoadNoHostChecks(p)
		testutil.WantErrContaining(t, err, "not a regular file")
	})
	t.Run("an instance card", func(t *testing.T) {
		ic := serverCard(t, identity.KindInstance)
		_, err := LoadNoHostChecks(centralConfig(t, "pins/relay.card.json", ic.Marshal(), ic.Fingerprint()))
		testutil.WantErrContaining(t, err, `kind "instance"`)
	})
	t.Run("a tampered card", func(t *testing.T) {
		bad := c
		bad.Name = "trusted"
		_, err := LoadNoHostChecks(centralConfig(t, "pins/relay.card.json", bad.Marshal(), c.Fingerprint()))
		testutil.WantErrContaining(t, err, "signature does not verify")
	})
	t.Run("a card with an unknown field", func(t *testing.T) {
		b := strings.Replace(string(c.Marshal()), `"v": 1,`, `"v": 1, "extra": 1,`, 1)
		_, err := LoadNoHostChecks(centralConfig(t, "pins/relay.card.json", []byte(b), c.Fingerprint()))
		testutil.WantErrContaining(t, err, "unknown field")
	})
}

// ids keeps its own copy of the agent name rule; it must be nameRE.
func TestSlugRuleMatchesNameRE(t *testing.T) {
	if nameRE.String() != ids.SlugPattern {
		t.Fatalf("nameRE %q and ids.SlugPattern %q differ", nameRE.String(), ids.SlugPattern)
	}
}

// A remote login becomes part of a person id, so config applies
// ids.ValidLogin (after lower-casing, as ids.Person does).
func TestRemoteLoginUsesIDsRule(t *testing.T) {
	for _, bad := range []string{"a/b@x.com", "a:b@x.com", "a​b@x.com", "a b@x.com", strings.Repeat("a", ids.MaxLogin) + "@x.com"} {
		t.Run(bad, func(t *testing.T) {
			rejectNoHost(t, remoteOnBare+fmt.Sprintf("  allowed_users: [%q]\n", bad), "allowed_users", "login")
		})
	}
	// Upper case is fine: ids.Person lower-cases it.
	if _, err := LoadNoHostChecks(writeConfig(t, remoteOnBare+"  allowed_users: [\"Me@Example.com\"]\n")); err != nil {
		t.Fatalf("an upper-case login: %v", err)
	}
}

// A shared room names a room of the pinned server, has agents only, and
// needs a central chat.server.
func TestSharedRoomConfig(t *testing.T) {
	c := serverCard(t, identity.KindServer)
	room := ids.Room(c.ID, "shared:0123456789abcdef0123456789abcdef")
	load := func(rooms string) error {
		p := centralConfig(t, "pins/relay.card.json", c.Marshal(), c.Fingerprint())
		b, _ := os.ReadFile(p)
		if err := os.WriteFile(p, append(b, []byte(rooms)...), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := LoadNoHostChecks(p)
		return err
	}
	ok := "rooms:\n  - name: ops\n    members: [demo]\n    shared: {id: " + room + "}\n"
	if err := load(ok); err != nil {
		t.Fatalf("a shared room: %v", err)
	}
	withOps := "rooms:\n  - name: ops\n    members: [demo]\n    shared:\n      id: " + room + "\n      operators:\n        - {instance: 11111111-1111-4111-8111-111111111111, login: boss@x, fingerprint: \"0123 4567 89ab cdef 0123 4567 89ab cdef\"}\n"
	if err := load(withOps); err != nil {
		t.Fatalf("a shared room with an operator of another instance: %v", err)
	}
	for name, tc := range map[string]struct{ body, want string }{
		"another owner":               {"rooms:\n  - name: ops\n    members: [demo]\n    shared: {id: " + ids.Room("11111111-1111-4111-8111-111111111111", "x") + "}\n", "not a room of the pinned chat server"},
		"not an id":                   {"rooms:\n  - name: ops\n    members: [demo]\n    shared: {id: nope}\n", "not a room id"},
		"no members":                  {"rooms:\n  - name: ops\n    shared: {id: " + room + "}\n", "lists no member agent"},
		"unknown key":                 {"rooms:\n  - name: ops\n    members: [demo]\n    shared: {id: " + room + ", other: 1}\n", "other"},
		"operator, bad instance":      {"rooms:\n  - name: ops\n    members: [demo]\n    shared: {id: " + room + ", operators: [{instance: nope, login: boss@x, fingerprint: 0123456789abcdef0123456789abcdef}]}\n", "not an instance id"},
		"operator, bad login":         {"rooms:\n  - name: ops\n    members: [demo]\n    shared: {id: " + room + ", operators: [{instance: 11111111-1111-4111-8111-111111111111, login: Boss X, fingerprint: 0123456789abcdef0123456789abcdef}]}\n", "not a login"},
		"operator, twice":             {"rooms:\n  - name: ops\n    members: [demo]\n    shared: {id: " + room + ", operators: [{instance: 11111111-1111-4111-8111-111111111111, login: boss@x, fingerprint: 0123456789abcdef0123456789abcdef}, {instance: 11111111-1111-4111-8111-111111111111, login: boss@x, fingerprint: 0123456789abcdef0123456789abcdef}]}\n", "twice"},
		"operator, no fingerprint":    {"rooms:\n  - name: ops\n    members: [demo]\n    shared: {id: " + room + ", operators: [{instance: 11111111-1111-4111-8111-111111111111, login: boss@x}]}\n", "no fingerprint"},
		"operator, short fingerprint": {"rooms:\n  - name: ops\n    members: [demo]\n    shared: {id: " + room + ", operators: [{instance: 11111111-1111-4111-8111-111111111111, login: boss@x, fingerprint: \"0123 4567\"}]}\n", "no fingerprint"},
		"operator, unknown key":       {"rooms:\n  - name: ops\n    members: [demo]\n    shared: {id: " + room + ", operators: [{instance: 11111111-1111-4111-8111-111111111111, login: boss@x, tier: operator, fingerprint: 0123456789abcdef0123456789abcdef}]}\n", "tier"},
		"twice":                       {"rooms:\n  - name: ops\n    members: [demo]\n    shared: {id: " + room + "}\n  - name: ops2\n    members: [demo]\n    shared: {id: " + room + "}\n", "used by another room"},
	} {
		if err := load(tc.body); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v (want %q)", name, err, tc.want)
		}
	}
	// A local chat server cannot share.
	p := writeConfig(t, identityBase+ok)
	_ = os.MkdirAll(filepath.Join(filepath.Dir(p), "ws"), 0o755)
	if _, err := LoadNoHostChecks(p); err == nil || !strings.Contains(err.Error(), "needs a central chat.server") {
		t.Errorf("a local server: %v", err)
	}
}

// serveHub writes a hub whose chat.serve block is serve (indented under
// chat:), with a fresh instance card at lab.card.json, and returns the path
// and that card.
func serveHub(t *testing.T, serve func(c identity.Card) string, remote string) (string, identity.Card) {
	t.Helper()
	c := serverCard(t, identity.KindInstance)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "lab.card.json"), c.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	body := "name: relay\nhub: {}\nchat:\n" + serve(c) + remote
	p := filepath.Join(root, "lever.yaml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p, c
}

func serveBlock(listen string) func(identity.Card) string {
	return func(c identity.Card) string {
		return "  serve:\n    listen: \"" + listen + "\"\n    instances:\n      - {instance: " + c.ID + ", fingerprint: \"" + c.Fingerprint() +
			"\", card: lab.card.json, name: lab, quota: {posts: 100}}\n"
	}
}

// A hub runs the central chat server with chat.serve: one literal address,
// its served instances pinned by card and fingerprint.
func TestChatServeLoads(t *testing.T) {
	p, c := serveHub(t, serveBlock("100.64.0.5:7443"), hubRemote)
	app, err := LoadHubAware(p)
	if err != nil {
		t.Fatal(err)
	}
	if !app.ServesChat() || app.Chat.Central() {
		t.Fatalf("serves %v, central %v", app.ServesChat(), app.Chat.Central())
	}
	in := app.Chat.Serve.Instances
	if len(in) != 1 || in[0].Name != "lab" || in[0].Quota == nil || in[0].Quota.Posts != 100 {
		t.Fatalf("instances %+v", in)
	}
	pin, ok := in[0].Pin()
	if !ok || !pin.Equal(c.Pin()) {
		t.Fatalf("pin %v %v", pin, ok)
	}
	for _, listen := range []string{"[fd7a:115c:a1e0::1]:7443", "127.0.0.1:7443"} {
		p, _ := serveHub(t, serveBlock(listen), hubRemote)
		if _, err := LoadHubAware(p); err != nil {
			t.Errorf("%s: %v", listen, err)
		}
	}
}

// chat.serve.listen is one literal address of this host: every unspecified
// form, a host name and a bad port are refused.
func TestChatServeListenRefused(t *testing.T) {
	for _, listen := range []string{
		"0.0.0.0:7443", "[::]:7443", ":7443", "[::ffff:0.0.0.0]:7443", "relay.example.com:7443", "localhost:7443",
		"100.64.0.5", "100.64.0.5:0", "100.64.0.5:70000", "100.64.0.5:07443", "[fe80::1%eth0]:7443", "224.0.0.1:7443", "",
	} {
		p, _ := serveHub(t, serveBlock(listen), hubRemote)
		_, err := LoadHubAware(p)
		if err == nil || !strings.Contains(err.Error(), "name one address of this host") {
			t.Errorf("%q: %v", listen, err)
		}
	}
}

// chat.serve is a hub's alone, with nothing of the other models beside it.
func TestChatServeRules(t *testing.T) {
	// An instance with agents never listens for chat.
	c := serverCard(t, identity.KindInstance)
	p := writeConfig(t, identityBase+"chat:\n"+serveBlock("100.64.0.5:7443")(c))
	_ = os.MkdirAll(filepath.Join(filepath.Dir(p), "ws"), 0o755)
	if _, err := LoadNoHostChecks(p); err == nil || !strings.Contains(err.Error(), "chat.serve needs hub: (an instance with agents never listens for chat)") {
		t.Errorf("chat.serve on an instance: %v", err)
	}
	server := "  server:\n    url: https://relay.example.com:7443\n    card: lab.card.json\n    fingerprint: \"0123 4567 89ab cdef 0123 4567 89ab cdef\"\n"
	pin := func(c identity.Card) string {
		return "  instances:\n    - {instance: " + c.ID + ", fingerprint: \"" + c.Fingerprint() + "\"}\n"
	}
	for name, tc := range map[string]struct {
		serve func(identity.Card) string
		want  string
	}{
		"both":    {func(c identity.Card) string { return serveBlock("100.64.0.5:7443")(c) + server }, "set one of chat.serve"},
		"neither": {func(identity.Card) string { return "  instances: []\n" }, "a hub needs chat.serve"},
		"pins":    {func(c identity.Card) string { return serveBlock("100.64.0.5:7443")(c) + pin(c) }, "chat.instances is refused with chat.serve"},
		"chat.hub": {func(c identity.Card) string {
			return serveBlock("100.64.0.5:7443")(c) + "  hub: {instance: " + c.ID + "}\n"
		}, "chat.hub is for an agent instance"},
		"join on a hub": {func(c identity.Card) string {
			return server + "  instances:\n    - {instance: " + c.ID + ", fingerprint: \"" + c.Fingerprint() + "\", join: {agents: [x]}}\n"
		}, "join is for an agent instance"},
		"no card": {func(c identity.Card) string {
			return "  serve:\n    listen: 100.64.0.5:7443\n    instances:\n      - {instance: " + c.ID + ", fingerprint: \"" + c.Fingerprint() + "\"}\n"
		}, "needs card"},
		"wrong fingerprint": {func(c identity.Card) string {
			return "  serve:\n    listen: 100.64.0.5:7443\n    instances:\n      - {instance: " + c.ID + ", fingerprint: \"0123 4567 89ab cdef 0123 4567 89ab cdef\", card: lab.card.json}\n"
		}, "does not match its fingerprint"},
		"another instance's card": {func(c identity.Card) string {
			return "  serve:\n    listen: 100.64.0.5:7443\n    instances:\n      - {instance: 11111111-1111-4111-8111-111111111111, fingerprint: \"" + c.Fingerprint() + "\", card: lab.card.json}\n"
		}, "the card of another instance"},
		"twice": {func(c identity.Card) string {
			e := "      - {instance: " + c.ID + ", fingerprint: \"" + c.Fingerprint() + "\", card: lab.card.json}\n"
			return "  serve:\n    listen: 100.64.0.5:7443\n    instances:\n" + e + e
		}, "twice"},
		"bad name": {func(c identity.Card) string {
			return "  serve:\n    listen: 100.64.0.5:7443\n    instances:\n      - {instance: " + c.ID + ", fingerprint: \"" + c.Fingerprint() + "\", card: lab.card.json, name: Lab X}\n"
		}, "must match"},
		"quota key": {func(c identity.Card) string {
			return "  serve:\n    listen: 100.64.0.5:7443\n    instances:\n      - {instance: " + c.ID + ", fingerprint: \"" + c.Fingerprint() + "\", card: lab.card.json, quota: {conns: 9}}\n"
		}, `unknown key "conns"`},
		"quota bound": {func(c identity.Card) string {
			return "  serve:\n    listen: 100.64.0.5:7443\n    instances:\n      - {instance: " + c.ID + ", fingerprint: \"" + c.Fingerprint() + "\", card: lab.card.json, quota: {posts: -1}}\n"
		}, "a quota is at most"},
		"serve key": {func(c identity.Card) string { return "  serve:\n    listen: 100.64.0.5:7443\n    admin: x\n" }, `unknown key "admin"`},
	} {
		p, _ := serveHub(t, tc.serve, hubRemote)
		if _, err := LoadHubAware(p); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v (want %q)", name, err, tc.want)
		}
	}
}

// The header-trust keys are refused on every hub (P0's validateHub), and so
// on one that serves chat: whoever can forge the login header there speaks
// as operator to every agent that joins its rooms. This fails if that rule
// is taken out of validateHub, from the document and from an App built in
// code.
func TestChatServeRefusesHeaderTrust(t *testing.T) {
	for name, extra := range map[string]string{
		"wildcard bind":  "  bind: 0.0.0.0\n  allow_wildcard_bind: true\n",
		"forwarded host": "  trust_forwarded_host: true\n",
	} {
		p, _ := serveHub(t, serveBlock("100.64.0.5:7443"), hubRemote+extra)
		if _, err := LoadHubAware(p); err == nil || !strings.Contains(err.Error(), "not allowed on a hub") {
			t.Errorf("%s: %v", name, err)
		}
	}
	p, _ := serveHub(t, serveBlock("100.64.0.5:7443"), hubRemote)
	app, err := LoadHubAware(p)
	if err != nil {
		t.Fatal(err)
	}
	for name, set := range map[string]func(*App){
		"wildcard bind":  func(a *App) { a.Remote.AllowWildcardBind = true },
		"forwarded host": func(a *App) { a.Remote.TrustForwardedHost = true },
	} {
		a := *app
		set(&a)
		if err := a.Validate(); err == nil || !strings.Contains(err.Error(), "is not available on a hub") {
			t.Errorf("%s in code: %v", name, err)
		}
	}
}

// chat.instances[].join and name, on an agent instance.
func TestChatInstancesJoin(t *testing.T) {
	c := serverCard(t, identity.KindServer)
	load := func(instances string) error {
		_, err := LoadNoHostChecks(hubConfig(t, c, "", "  instances:\n"+instances, ""))
		return err
	}
	const peer = "11111111-1111-4111-8111-111111111111"
	entry := func(rest string) string {
		return "    - {instance: " + peer + ", fingerprint: \"" + hubFP + "\"" + rest + "}\n"
	}
	if err := load(entry(", name: relay, join: {agents: [demo], operators: [you@example.com], max_rooms: 64, wake: true}") +
		"    - {instance: 22222222-2222-4222-8222-222222222222, fingerprint: \"" + hubFP + "\"}\n"); err != nil {
		t.Fatalf("a join: %v", err)
	}
	for name, tc := range map[string]struct{ body, want string }{
		"unknown agent":  {entry(", join: {agents: [ghost]}"), "not a declared worker"},
		"no agents":      {entry(", join: {operators: [you@example.com]}"), "lists no agents"},
		"agent twice":    {entry(", join: {agents: [demo, demo]}"), "twice"},
		"bad login":      {entry(", join: {agents: [demo], operators: [You X]}"), "not a login"},
		"login twice":    {entry(", join: {agents: [demo], operators: [a@x, a@x]}"), "twice"},
		"max_rooms":      {entry(", join: {agents: [demo], max_rooms: 65}"), "max_rooms is 65"},
		"negative rooms": {entry(", join: {agents: [demo], max_rooms: -1}"), "max_rooms is -1"},
		"join key":       {entry(", join: {agents: [demo], admins: [a@x]}"), `unknown key "admins"`},
		"bad name":       {entry(", name: Relay X"), "must match"},
		"name twice": {entry(", name: relay") + "    - {instance: 22222222-2222-4222-8222-222222222222, fingerprint: \"" + hubFP + "\", name: relay}\n",
			"two instances are named"},
	} {
		if err := load(tc.body); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v (want %q)", name, err, tc.want)
		}
	}
	if (ChatJoin{}).EffectiveMaxRooms() != DefaultJoinRooms || (ChatJoin{MaxRooms: 3}).EffectiveMaxRooms() != 3 {
		t.Fatal("EffectiveMaxRooms")
	}
}
