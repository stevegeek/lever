package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/identity"
)

// chatServerFile writes chat-server.yaml with body, and each card beside it.
func chatServerFile(t *testing.T, body string, cards map[string]identity.Card) string {
	t.Helper()
	dir := t.TempDir()
	for name, c := range cards {
		if err := os.WriteFile(filepath.Join(dir, name), c.Marshal(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p := filepath.Join(dir, "chat-server.yaml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadChatServer(t *testing.T) {
	a, b := serverCard(t, identity.KindInstance), serverCard(t, identity.KindInstance)
	head := "listen: 127.0.0.1:7443\nstate: /var/lib/lever-chat\nname: relay\ninstances:\n"
	inst := func(file string, c identity.Card) string {
		return "  - card: " + file + "\n    fingerprint: \"" + c.Fingerprint() + "\"\n"
	}
	good := head + inst("a.card.json", a) + inst("b.card.json", b) + "    quota: {posts: 10, store_mib: 5}\n"
	f, err := LoadChatServer(chatServerFile(t, good, map[string]identity.Card{"a.card.json": a, "b.card.json": b}))
	if err != nil {
		t.Fatal(err)
	}
	if f.Listen != "127.0.0.1:7443" || f.State != "/var/lib/lever-chat" || f.Name != "relay" || len(f.Instances) != 2 ||
		!f.Instances[0].Card.Pin().Equal(a.Pin()) || f.Instances[1].Quota != (ChatServerQuota{Posts: 10, StoreMiB: 5}) {
		t.Fatalf("loaded %+v", f)
	}

	twin := a
	twin.Name = "twin"
	server := serverCard(t, identity.KindServer)
	for name, tc := range map[string]struct {
		body  string
		cards map[string]identity.Card
	}{
		"unknown key":         {"bogus: 1\n" + head + inst("a", a), map[string]identity.Card{"a": a}},
		"unknown inst key":    {head + inst("a", a) + "    extra: 1\n", map[string]identity.Card{"a": a}},
		"unknown quota key":   {head + inst("a", a) + "    quota: {cpu: 1}\n", map[string]identity.Card{"a": a}},
		"negative quota":      {head + inst("a", a) + "    quota: {rooms: -1}\n", map[string]identity.Card{"a": a}},
		"repeated key":        {"listen: :1\n" + head + inst("a", a), map[string]identity.Card{"a": a}},
		"no instances":        {head, nil},
		"relative state":      {strings.Replace(head, "/var/lib/lever-chat", "chat", 1) + inst("a", a), map[string]identity.Card{"a": a}},
		"host name listen":    {strings.Replace(head, "127.0.0.1", "relay.example.com", 1) + inst("a", a), map[string]identity.Card{"a": a}},
		"no port":             {strings.Replace(head, ":7443", "", 1) + inst("a", a), map[string]identity.Card{"a": a}},
		"missing card":        {head + inst("a", a), nil},
		"wrong fingerprint":   {head + "  - card: a\n    fingerprint: \"" + b.Fingerprint() + "\"\n", map[string]identity.Card{"a": a}},
		"bad fingerprint":     {head + "  - card: a\n    fingerprint: \"abc\"\n", map[string]identity.Card{"a": a}},
		"a server's card":     {head + inst("s", server), map[string]identity.Card{"s": server}},
		"two cards, one id":   {head + inst("a", a) + inst("t", twin), map[string]identity.Card{"a": a, "t": twin}},
		"the same card twice": {head + inst("a", a) + inst("a", a), map[string]identity.Card{"a": a}},
		"a control in name":   {strings.Replace(head, "relay", "\"re\\u001blay\"", 1) + inst("a", a), map[string]identity.Card{"a": a}},
		"two documents":       {head + inst("a", a) + "---\nlisten: :2\n", map[string]identity.Card{"a": a}},
	} {
		if _, err := LoadChatServer(chatServerFile(t, tc.body, tc.cards)); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}

	// A card behind a symbolic link is refused.
	dir := filepath.Dir(chatServerFile(t, "", map[string]identity.Card{"a": a}))
	if err := os.Symlink(filepath.Join(dir, "a"), filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "chat-server.yaml")
	if err := os.WriteFile(p, []byte(head+inst("link", a)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadChatServer(p); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("a linked card: %v", err)
	}
}

// chat-server.yaml itself is refused behind a symbolic link, or when its
// group or others may write it.
func TestLoadChatServerFileItself(t *testing.T) {
	a := serverCard(t, identity.KindInstance)
	body := "listen: 127.0.0.1:7443\nstate: /var/lib/lever-chat\nname: relay\ninstances:\n  - card: a\n    fingerprint: \"" + a.Fingerprint() + "\"\n"
	p := chatServerFile(t, body, map[string]identity.Card{"a": a})
	if _, err := LoadChatServer(p); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []os.FileMode{0o664, 0o646} {
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadChatServer(p); err == nil || !strings.Contains(err.Error(), "writable") {
			t.Errorf("mode %04o: %v", mode, err)
		}
	}
	if err := os.Chmod(p, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(filepath.Dir(p), "link.yaml")
	if err := os.Symlink(p, link); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadChatServer(link); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Errorf("a symbolic link: %v", err)
	}
}

func TestChatServerAdminListen(t *testing.T) {
	base := "listen: 127.0.0.1:7443\nstate: /var/lib/relay\nrequests: true\n"
	f, err := LoadChatServer(chatServerFile(t, base+"admin_listen: 127.0.0.1:7444\n", nil))
	if err != nil || f.AdminListen != "127.0.0.1:7444" {
		t.Fatalf("a loopback admin_listen: %+v %v", f, err)
	}
	if f, err := LoadChatServer(chatServerFile(t, base, nil)); err != nil || f.AdminListen != "" {
		t.Fatalf("off by default: %+v %v", f, err)
	}
	for _, bad := range []string{"0.0.0.0:7444", "192.0.2.1:7444", "localhost:7444", "127.0.0.1", "127.0.0.1:0", "127.0.0.1:7443"} {
		if _, err := LoadChatServer(chatServerFile(t, base+"admin_listen: "+bad+"\n", nil)); err == nil {
			t.Errorf("admin_listen %s was accepted", bad)
		}
	}
}

func TestChatServerSharedStore(t *testing.T) {
	base := "listen: 127.0.0.1:7443\nstate: /var/lib/relay\nrequests: true\n"
	f, err := LoadChatServer(chatServerFile(t, base+"shared: {store_mib: 2048}\n", nil))
	if err != nil || f.SharedStoreMiB != 2048 {
		t.Fatalf("shared.store_mib: %+v %v", f, err)
	}
	if f, err := LoadChatServer(chatServerFile(t, base, nil)); err != nil || f.SharedStoreMiB != 0 {
		t.Fatalf("the default: %+v %v", f, err)
	}
	for _, bad := range []string{"shared: {store_mib: 0}", "shared: {store_mib: -1}", "shared: {store_mib: 2000000}", "shared: {}", "shared: {size: 1}"} {
		if _, err := LoadChatServer(chatServerFile(t, base+bad+"\n", nil)); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
}
