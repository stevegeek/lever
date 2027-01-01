package brokerctl

import (
	"reflect"
	"slices"
	"testing"

	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/state"
)

// TestRemoteConfigHashTracksRemoteOnly: the hash moves when anything the
// proxy reads changes, and not for config it never reads (every unrelated
// edit would bounce the proxy and drop live sessions).
func TestRemoteConfigHashTracksRemoteOnly(t *testing.T) {
	base := &config.App{Remote: config.Remote{Enabled: true, Port: 8445, BaseURL: "https://h.ts.net"}}
	h := RemoteConfigHash(base, state.State{})

	same := &config.App{Remote: config.Remote{Enabled: true, Port: 8445, BaseURL: "https://h.ts.net"}}
	if RemoteConfigHash(same, state.State{}) != h {
		t.Error("identical remote config must hash identically, or every apply restarts the proxy")
	}

	for name, mutate := range map[string]func(*config.App){
		"allowed_users":        func(a *config.App) { a.Remote.AllowedUsers = []config.RemoteUser{{Login: "me@example.com"}} },
		"base_url":             func(a *config.App) { a.Remote.BaseURL = "https://other.ts.net" },
		"port":                 func(a *config.App) { a.Remote.Port = 9445 },
		"enabled":              func(a *config.App) { a.Remote.Enabled = false },
		"identity_header":      func(a *config.App) { a.Remote.IdentityHeader = "X-ExeDev-Email" },
		"bind":                 func(a *config.App) { a.Remote.Bind = "10.0.0.5" },
		"allow_wildcard_bind":  func(a *config.App) { a.Remote.AllowWildcardBind = true },
		"trust_forwarded_host": func(a *config.App) { a.Remote.TrustForwardedHost = true },
	} {
		changed := &config.App{Remote: base.Remote}
		mutate(changed)
		if RemoteConfigHash(changed, state.State{}) == h {
			t.Errorf("changing %s did not change the hash — the running proxy would keep the old value", name)
		}
	}

	// Writing the default out, or the header in another case, is not a change.
	spelled := &config.App{Remote: base.Remote}
	spelled.Remote.IdentityHeader = "tailscale-user-login"
	spelled.Remote.Bind = "127.0.0.1"
	if RemoteConfigHash(spelled, state.State{}) != h {
		t.Error("spelling out the default identity header or bind must not bounce the proxy")
	}

	// Broker/worker config is not the proxy's to care about.
	unrelated := &config.App{Remote: base.Remote, Rooms: []config.Room{{Name: "r", Members: []string{"a", "b"}}}}
	if RemoteConfigHash(unrelated, state.State{}) != h {
		t.Error("an unrelated config change must NOT bounce the proxy")
	}
}

// TestRemoteConfigHashCoversWhatTheProxyCaptures: app.Name picks the jail the
// proxy dials and app.Backend the transport, so a rename must not leave a
// running proxy fronting the old machine's hub.
func TestRemoteConfigHashCoversWhatTheProxyCaptures(t *testing.T) {
	base := &config.App{Name: "assistant", Backend: "orbstack",
		Remote: config.Remote{Enabled: true, Port: 8445, BaseURL: "https://h.ts.net"}}
	h := RemoteConfigHash(base, state.State{})

	renamed := *base
	renamed.Name = "other"
	if RemoteConfigHash(&renamed, state.State{}) == h {
		t.Error("a renamed instance must not reuse a proxy pointed at the old jail")
	}
	rebacked := *base
	rebacked.Backend = "lima"
	if RemoteConfigHash(&rebacked, state.State{}) == h {
		t.Error("a changed backend must not reuse a proxy built for the other transport")
	}
}

// The proxy reads the pinned instances' addresses and the framing settings
// at its start, so a change of any restarts it.
func TestRemoteConfigHashCoversFraming(t *testing.T) {
	hash := func(origins []string, pins ...config.ChatInstancePin) string {
		return RemoteConfigHash(&config.App{Name: "a", Remote: config.Remote{Enabled: true, BaseURL: "https://h.ts.net", HubOrigins: origins},
			Chat: config.Chat{Instances: pins}}, state.State{})
	}
	pin := config.ChatInstancePin{Instance: "i", Name: "lab"}
	with, framed := pin, pin
	with.URL, framed.URL, framed.Frames = "https://lab.example", "https://lab.example", true
	typing := &config.App{Name: "a", Remote: config.Remote{Enabled: true, BaseURL: "https://h.ts.net", HubOrigins: []string{"https://hub.example"}, HubTyping: true}}
	if RemoteConfigHash(typing, state.State{}) == hash([]string{"https://hub.example"}) {
		t.Error("typing does not change the hash")
	}
	chat := &config.App{Name: "a", Remote: config.Remote{Enabled: true, BaseURL: "https://h.ts.net", ChatOrigins: []string{"https://work.example"}}}
	read := RemoteConfigHash(chat, state.State{})
	chat.Remote.ChatWriting = true
	if read == hash(nil) || read == RemoteConfigHash(chat, state.State{}) {
		t.Error("the chat's frames do not change the hash")
	}
	if hash(nil) != hash(nil, pin) {
		t.Error("a pin with no address changes the hash")
	}
	seen := map[string]string{}
	for name, h := range map[string]string{"none": hash(nil), "origins": hash([]string{"https://hub.example"}), "url": hash(nil, with), "frames": hash(nil, framed)} {
		if other, dup := seen[h]; dup {
			t.Errorf("%s hashes as %s", name, other)
		}
		seen[h] = name
	}
}

// TestRemoteIdentityMirrorsConfigRemote: a field added to config.Remote
// without a counterpart in state.RemoteIdentity would silently escape the
// hash, and a running proxy would keep the old value across apply.
func TestRemoteIdentityMirrorsConfigRemote(t *testing.T) {
	remote := reflect.TypeFor[config.Remote]()
	identity := reflect.TypeFor[state.RemoteIdentity]()
	// room_contacts is the broker's (RoomsConfig, in the broker's config
	// hash); the proxy reads none of it, so it has no counterpart until a
	// proxy reader exists.
	notProxy := map[string]bool{"RoomContacts": true}
	for i := range remote.NumField() {
		f := remote.Field(i)
		if notProxy[f.Name] {
			if _, ok := identity.FieldByName(f.Name); ok {
				t.Errorf("state.RemoteIdentity.%s exists, but the proxy has no reader for it", f.Name)
			}
			continue
		}
		g, ok := identity.FieldByName(f.Name)
		if !ok {
			t.Errorf("config.Remote.%s has no state.RemoteIdentity counterpart — add it to RemoteConfigHash", f.Name)
			continue
		}
		// allowed_users is hashed through remoteUserKeys (one string per
		// user, tier and agents included), not copied as its config type.
		if f.Name == "AllowedUsers" && g.Type == reflect.TypeFor[[]string]() {
			continue
		}
		// agent_messages is hashed as AgentMessagesOn: the proxy reads only
		// whether to filter, never the limits (the broker enforces those).
		if f.Name == "AgentMessages" && g.Type == reflect.TypeFor[bool]() {
			continue
		}
		// files is hashed as its effective limits and switches, and only
		// while on (FilesOn).
		if f.Name == "Files" && g.Type == reflect.TypeFor[*state.FilesIdentity]() {
			continue
		}
		// voice is hashed as its effective settings, and only while on
		// (VoiceOn).
		if f.Name == "Voice" && g.Type == reflect.TypeFor[*state.VoiceIdentity]() {
			continue
		}
		// push is hashed as its subject while on: the proxy captures only
		// whether to push and the VAPID subject.
		if f.Name == "Push" && g.Type == reflect.TypeFor[string]() {
			continue
		}
		if g.Type != f.Type {
			t.Errorf("state.RemoteIdentity.%s is %s, config.Remote.%s is %s", f.Name, g.Type, f.Name, f.Type)
		}
	}
	// Name, Backend, Workers, Tree, Spawned (templates configured), Peers and Hooks (chat.hooks).
	const appExtras = 7
	if got, want := identity.NumField(), remote.NumField()-len(notProxy)+appExtras; got != want {
		t.Errorf("state.RemoteIdentity has %d fields, want %d (config.Remote but the broker's fields + Name + Backend + Workers + Tree + Spawned + Peers + Hooks)", got, want)
	}
}

// Any change of a chat hook restarts the proxy, which read it at its start.
func TestRemoteIdentityCoversChatHooks(t *testing.T) {
	seen := map[string]bool{}
	for _, h := range []config.ChatHook{
		{Name: "a", Socket: "/s", Rooms: []string{"r"}, Links: []string{"https://a/"}},
		{Name: "b", Socket: "/s", Rooms: []string{"r"}, Links: []string{"https://a/"}},
		{Name: "a", Socket: "/t", Rooms: []string{"r"}, Links: []string{"https://a/"}},
		{Name: "a", Socket: "/s", Rooms: []string{"r", "q"}, Links: []string{"https://a/"}},
		{Name: "a", Socket: "/s", Rooms: []string{"r"}, Links: []string{"https://b/"}},
		{Name: "a", Socket: "/s", Rooms: []string{"r"}, Links: []string{"https://a/"}, Contacts: true},
	} {
		app := &config.App{}
		app.Remote.Enabled = true
		app.Chat.Hooks = []config.ChatHook{h}
		seen[RemoteConfigHash(app, state.State{})] = true
	}
	if len(seen) != 6 {
		t.Fatalf("%d stamps of 6 configs", len(seen))
	}
}

// TestRemoteConfigHashCoversTiers: an operator entry hashes as its bare login
// and a contact's tier or agents change the hash.
func TestRemoteConfigHashCoversTiers(t *testing.T) {
	if got := remoteUserKeys([]config.RemoteUser{{Login: "op@x"}}); got[0] != "op@x" {
		t.Fatalf("operator key %q, want the bare login", got[0])
	}
	a := remoteUserKeys([]config.RemoteUser{{Login: "c@x", Tier: config.TierContact, Agents: []string{"w1"}}})
	b := remoteUserKeys([]config.RemoteUser{{Login: "c@x", Tier: config.TierContact, Agents: []string{"w1", "w2"}}})
	if a[0] == b[0] || a[0] == "c@x" {
		t.Fatalf("contact keys %q / %q do not carry tier and agents", a[0], b[0])
	}
}

func remoteTestApp(t *testing.T) *config.App {
	t.Helper()
	return &config.App{Name: "boss", Tree: "/t", Workers: []config.Worker{{Name: "w1", Dir: "workers/w1"}, {Name: "w2", Dir: "workers/w2"}},
		Remote: config.Remote{Enabled: true, Port: 8445, BaseURL: "https://h.ts.net",
			AllowedUsers: []config.RemoteUser{{Login: "op@x"}, {Login: "c@x", Tier: config.TierContact, Agents: []string{"w1"}}}}}
}

func TestRemoteHashCoversChatListInputs(t *testing.T) {
	app := remoteTestApp(t)
	h0 := RemoteConfigHash(app, state.State{})
	for name, mut := range map[string]func(*config.App){
		"see":         func(a *config.App) { a.Remote.AllowedUsers[1].See = []string{"w2"} },
		"labels_file": func(a *config.App) { a.Remote.LabelsFile = "workers/labels.json" },
		"workers":     func(a *config.App) { a.Workers = append(a.Workers, config.Worker{Name: "w9", Dir: "workers/w9"}) },
		"tree":        func(a *config.App) { a.Tree = "/other" },
		"templates":   func(a *config.App) { a.Templates = []config.Template{{Name: "session"}} },
	} {
		a := *app
		a.Workers = slices.Clone(app.Workers)
		a.Remote.AllowedUsers = slices.Clone(app.Remote.AllowedUsers)
		mut(&a)
		if RemoteConfigHash(&a, state.State{}) == h0 {
			t.Errorf("%s: hash unchanged; a running proxy would keep the old list", name)
		}
	}
}

func TestRemoteConfigHashCoversAgentMessages(t *testing.T) {
	app := &config.App{Name: "hello", Backend: "orbstack", Remote: config.Remote{Enabled: true, BaseURL: "https://x.ts.net",
		AllowedUsers: []config.RemoteUser{{Login: "op@x"}, {Login: "c@x", Tier: config.TierContact, Agents: []string{"w1"}}}}}
	off := RemoteConfigHash(app, state.State{})
	app.Remote.AgentMessages.Enabled = true
	if RemoteConfigHash(app, state.State{}) == off {
		t.Fatal("the proxy filters only while on: turning it on must restart the proxy")
	}
	app.Remote.AgentMessages.Enabled = false
	app.Remote.AgentMessages.MaxChars = 100
	if RemoteConfigHash(app, state.State{}) != off {
		t.Fatal("off must keep the proxy's hash")
	}
}
func TestRemoteConfigHashPush(t *testing.T) {
	app := &config.App{Name: "hello", Backend: "orbstack", Tree: "/tmp/tree", Remote: config.Remote{Enabled: true,
		BaseURL: "https://mac.ts.net", AllowedUsers: []config.RemoteUser{{Login: "op@x"}}}}
	off := RemoteConfigHash(app, state.State{})
	app.Remote.Push.Subject = "mailto:a@b" // set but off
	if RemoteConfigHash(app, state.State{}) != off {
		t.Fatal("a subject without enabled must not restart the proxy")
	}
	app.Remote.Push.Enabled = true
	on := RemoteConfigHash(app, state.State{})
	if on == off {
		t.Fatal("turning push on must restart the proxy")
	}
	app.Remote.Push.Subject = "mailto:c@d"
	if RemoteConfigHash(app, state.State{}) == on {
		t.Fatal("the VAPID subject is captured at start: a change must restart the proxy")
	}
	subj := RemoteConfigHash(app, state.State{})
	app.Remote.Push.TestHosts = []string{"127.0.0.1:9447"}
	if RemoteConfigHash(app, state.State{}) == subj {
		t.Fatal("the test hosts are captured at start: a change must restart the proxy")
	}
}
