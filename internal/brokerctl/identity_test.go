package brokerctl

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/rooms"
	"github.com/stevegeek/lever/v2/internal/state"
)

// ConfigHash is deterministic, sensitive to broker-relevant config, and
// insensitive to config the broker does not bake in at start.
func TestConfigHash(t *testing.T) {
	mk := func() *config.App {
		return &config.App{
			Name: "hello", Backend: "orbstack", Tree: "/tmp/tree",
			Manager: config.Manager{Image: "img"},
			Broker: config.Broker{
				JailPort: 8443, AdminPort: 8444,
				Tools: []config.Tool{{Name: "db", Command: []string{"db-server"}}},
			},
			Workers: []config.Worker{{Name: "scratch", Dir: "workers/scratch"}},
		}
	}

	base := mk()
	if got, again := ConfigHash(base), ConfigHash(mk()); got == "" || got != again {
		t.Fatalf("hash not deterministic: %q vs %q", got, again)
	}

	tool := mk()
	tool.Broker.Tools = append(tool.Broker.Tools, config.Tool{Name: "qmd", Command: []string{"qmd-server"}})
	if ConfigHash(tool) == ConfigHash(base) {
		t.Fatal("adding a tool must change the hash")
	}

	worker := mk()
	worker.Workers[0].Dir = "workers/elsewhere"
	if ConfigHash(worker) == ConfigHash(base) {
		t.Fatal("changing a worker spec must change the hash")
	}

	egress := mk()
	egress.Workers[0].Egress = config.EgressClosed
	if ConfigHash(egress) == ConfigHash(base) {
		t.Fatal("closing a worker must change the hash")
	}
	if b, err := json.Marshal(base.Workers[0]); err != nil || strings.Contains(string(b), "Egress") {
		t.Fatalf("an unset egress is in the hash: %s, %v", b, err)
	}

	image := mk()
	image.Manager.Image = "img:v2"
	if ConfigHash(image) != ConfigHash(base) {
		t.Fatal("a manager-image change must NOT change the hash (no broker restart)")
	}

	// The manager's claude block rides its envelope: a change must restart
	// the broker so the next apply re-mints and re-stages it.
	claude := mk()
	claude.Manager.ClaudeSettings.AutoCompactWindow = 400000
	if ConfigHash(claude) == ConfigHash(base) {
		t.Fatal("changing manager.claude_settings must change the hash")
	}
	note := mk()
	note.Manager.AfterCompactNote = "Re-read NOTES.md"
	if ConfigHash(note) == ConfigHash(base) || ConfigHash(note) == ConfigHash(claude) {
		t.Fatal("changing manager.after_compact_note must change the hash")
	}
	workerNote := mk()
	workerNote.Workers[0].AfterCompactNote = "Re-read TASK.md"
	if ConfigHash(workerNote) == ConfigHash(base) {
		t.Fatal("changing a worker's after_compact_note must change the hash")
	}
	// status_line reaches every envelope the broker stages: turning it off
	// must restart the broker. Setting it to its default must not.
	off, on := mk(), mk()
	no, yes := false, true
	off.StatusLine, on.StatusLine = &no, &yes
	if ConfigHash(off) == ConfigHash(base) {
		t.Fatal("status_line: false must change the hash")
	}
	if ConfigHash(on) != ConfigHash(base) {
		t.Fatal("status_line: true is the default and must not change the hash")
	}

	// A template's caches are baked into its instances' specs at start.
	withTmpl := func(cache ...config.TemplateCache) *config.App {
		a := mk()
		a.Templates = []config.Template{{Name: "ci", DirRoot: "runs", Cache: cache}}
		return a
	}
	none, goMod := withTmpl(), withTmpl(config.TemplateCache{Host: "caches/go-mod", Path: "/cache/go-mod"})
	if ConfigHash(goMod) == ConfigHash(none) {
		t.Fatal("adding a template cache must change the hash")
	}
	if ConfigHash(withTmpl(config.TemplateCache{Host: "caches/other", Path: "/cache/go-mod"})) == ConfigHash(goMod) {
		t.Fatal("changing a cache's host must change the hash")
	}
	if ConfigHash(withTmpl(config.TemplateCache{Host: "caches/go-mod", Path: "/cache/go"})) == ConfigHash(goMod) {
		t.Fatal("changing a cache's path must change the hash")
	}
}

// A config that sets none of the claude keys keeps a golden hash, so
// upgrading lever does not restart the broker for them. The rooms release
// changed it on purpose: the rooms table's config is always hashed, and
// broker.messaging lost its removed key. Stage 3 and 2.0 changed it again
// (a removed key, then the engine block), and so did the end of llm_auth.
func TestConfigHashUnchangedWithoutClaudeKeys(t *testing.T) {
	app := &config.App{
		Name: "hello", Backend: "orbstack", Tree: "/tmp/tree",
		Manager: config.Manager{Image: "img"},
		Broker: config.Broker{
			JailPort: 8443, AdminPort: 8444,
			Tools: []config.Tool{{Name: "db", Command: []string{"db-server"}}},
		},
		Workers: []config.Worker{{Name: "scratch", Dir: "workers/scratch", Model: "m", InstructionsFile: "w.md"}},
	}
	const golden = "b90fe1d57c20327fdef353d1866e623f73443dedefc7371b7a6321b461fc03ce"
	if got := ConfigHash(app); got != golden {
		t.Fatalf("ConfigHash = %s, want %s (an unset new field must not change it)", got, golden)
	}
}

// What the broker reads once at its start changes the hash, so apply restarts it.
func TestConfigHashCoversWhatTheBrokerReadsAtStart(t *testing.T) {
	seen := map[string]string{ConfigHash(&config.App{Name: "hello"}): "nothing set"}
	for _, c := range []struct {
		name string
		set  func(*config.App)
	}{
		{"manager.obtain", func(a *config.App) { a.Manager.Obtain = []config.Grant{{Tool: "db", Op: "read"}} }},
		{"manager.obtain values", func(a *config.App) {
			a.Manager.Obtain = []config.Grant{{Tool: "db", Op: "read", Values: map[string][]string{"table": {"a"}}}}
		}},
		{"manager.delegate", func(a *config.App) {
			a.Manager.Delegate = []config.DelegateGrant{{Tool: "db", Op: "read", To: []string{"scratch"}}}
		}},
		{"manager.model", func(a *config.App) { a.Manager.Model = "m" }},
		{"egress", func(a *config.App) { a.Egress = config.EgressClosed }},
		{"operator.allowed_signers", func(a *config.App) { a.Operator.AllowedSigners = "signers" }},
		{"operator.directive_expiry_max", func(a *config.App) {
			a.Operator.AllowedSigners, a.Operator.DirectiveExpiryMax = "signers", time.Minute
		}},
	} {
		app := &config.App{Name: "hello"}
		c.set(app)
		h := ConfigHash(app)
		if other, dup := seen[h]; dup {
			t.Errorf("%s hashes as %s", c.name, other)
		}
		seen[h] = c.name
	}
}

// Each field of chat.server changes the hash, so `lever apply` restarts a
// broker that would keep the old URL or pinned key.
func TestConfigHashFollowsTheChatServer(t *testing.T) {
	mk := func(edit func(*config.ChatServer)) string {
		app := &config.App{Name: "hello", Backend: "orbstack", Tree: "/tmp/tree", Chat: config.Chat{Server: config.ChatServer{
			URL: "https://relay.example.com:7443", Card: "/etc/lever/server.card",
			Fingerprint: "3f2a 91c0 77de 0b14 5a6e c2d1 08f3 e4b9"}}}
		if edit != nil {
			edit(&app.Chat.Server)
		}
		return ConfigHash(app)
	}
	base := mk(nil)
	if base == "" || base != mk(nil) {
		t.Fatal("hash not deterministic")
	}
	for name, edit := range map[string]func(*config.ChatServer){
		"url":         func(s *config.ChatServer) { s.URL = "https://other.example.com:7443" },
		"fingerprint": func(s *config.ChatServer) { s.Fingerprint = "0000 91c0 77de 0b14 5a6e c2d1 08f3 e4b9" },
	} {
		if mk(edit) == base {
			t.Errorf("changing chat.server %s must change the hash", name)
		}
	}
}

// TestConfigHashFollowsTheRemoteLogins: the broker routes a message by its
// sender label, so replacing one allowed login with another (same count, same
// on/off) must restart it.
func TestConfigHashFollowsTheRemoteLogins(t *testing.T) {
	mk := func(logins ...string) *config.App {
		app := &config.App{Name: "hello", Backend: "orbstack", Tree: "/tmp/tree", Remote: config.Remote{Enabled: true}}
		for _, l := range logins {
			app.Remote.AllowedUsers = append(app.Remote.AllowedUsers, config.RemoteUser{Login: l})
		}
		return app
	}
	if ConfigHash(mk("a@example.com")) == ConfigHash(mk("b@example.com")) {
		t.Fatal("changing an allowed login must change the hash")
	}
	if ConfigHash(mk("a@example.com")) != ConfigHash(mk("a@example.com")) {
		t.Fatal("hash not deterministic")
	}
	// A contact's agents are part of its rooms.
	contact := func(agents ...string) *config.App {
		app := mk("a@example.com")
		app.Workers = []config.Worker{{Name: "w1"}, {Name: "w2"}}
		app.Remote.AllowedUsers = append(app.Remote.AllowedUsers, config.RemoteUser{Login: "c@x", Tier: config.TierContact, Agents: agents})
		return app
	}
	if ConfigHash(contact("w1")) == ConfigHash(contact("w2")) {
		t.Fatal("changing a contact's agents must change the hash")
	}
}

// Every input of the rooms table is in the hash, so a broker never decides
// a message on rooms the config no longer has.
func TestConfigHashFollowsRooms(t *testing.T) {
	mk := func(rs ...config.Room) *config.App {
		return &config.App{Name: "hello", Backend: "orbstack", Tree: "/tmp/tree",
			Workers: []config.Worker{{Name: "a"}, {Name: "b"}, {Name: "c"}}, Rooms: rs}
	}
	base := ConfigHash(mk())
	if ConfigHash(mk(config.Room{Name: "pair", Members: []string{"a", "b"}})) == base {
		t.Fatal("adding a room must change the hash")
	}
	if ConfigHash(mk(config.Room{Name: "pair", Members: []string{"a", "b"}})) == ConfigHash(mk(config.Room{Name: "pair", Members: []string{"a", "c"}})) {
		t.Fatal("changing a room's members must change the hash")
	}
	tmpl := mk()
	tmpl.Templates = []config.Template{{Name: "s", Rooms: []string{"pair"}}}
	if ConfigHash(tmpl) == base {
		t.Fatal("a template's rooms must change the hash")
	}
}

// Off, agent_messages leaves the broker's stamp unchanged: an upgrade alone
// never bounces the broker.
func TestConfigHashUnchangedWhileAgentMessagesOff(t *testing.T) {
	app := &config.App{Name: "hello", Backend: "orbstack", Tree: "/tmp/tree", Remote: config.Remote{Enabled: true,
		AllowedUsers: []config.RemoteUser{{Login: "op@x"}, {Login: "c@x", Tier: config.TierContact, Agents: []string{"w1"}}}}}
	old := state.HashJSON(struct {
		Broker       config.Broker
		Workers      []config.Worker
		VerifiedChat bool
		Rooms        rooms.Config
	}{app.Broker, app.Workers, ChatConfigured(app), RoomsConfig(app)})
	if ConfigHash(app) != old {
		t.Fatal("off must keep the pre-change hash")
	}
	app.Remote.AgentMessages = config.AgentMessages{FollowUpAfter: 48 * time.Hour} // set but off
	if ConfigHash(app) != old {
		t.Fatal("limits without enabled must not change the hash")
	}
	app.Remote.AgentMessages.Enabled = true
	on := ConfigHash(app)
	if on == old {
		t.Fatal("turning agent messages on must bounce the broker")
	}
	app.Remote.AllowedUsers[1].Agents = []string{"w1", "w2"}
	if ConfigHash(app) == on {
		t.Fatal("a contact's agents must be in the stamp while on")
	}
	app.Remote.AllowedUsers[1].Agents = []string{"w1"}
	app.Remote.AgentMessages.MaxOpen = 3
	if ConfigHash(app) == on {
		t.Fatal("max_open must be in the stamp while on")
	}
	app.Remote.AgentMessages.MaxOpen = 0
	app.Manager.AgentMessages.MaxOpen = 3
	if ConfigHash(app) == on {
		t.Fatal("the manager's max_open must be in the stamp while on")
	}
	app.Manager.AgentMessages.MaxOpen = 0
	if ConfigHash(app) != on {
		t.Fatal("unset max_open must keep the stamp")
	}
	app.Workers = []config.Worker{{Name: "w1", Dir: "w/w1"}}
	withWorker := ConfigHash(app)
	app.Workers[0].AgentMessages = config.AgentMessageLimits{}
	if ConfigHash(app) != withWorker {
		t.Fatal("an unset worker agent_messages must keep the stamp")
	}
	app.Workers[0].AgentMessages.MaxOpen = 3
	if ConfigHash(app) == withWorker {
		t.Fatal("a worker's max_open must be in the stamp")
	}
}

func TestConfigHashFilesOnlyWhileOn(t *testing.T) {
	app := remoteTestApp(t)
	off := ConfigHash(app)
	app.Remote.Files.MaxBytes = 5 << 20 // set but off
	if ConfigHash(app) != off {
		t.Fatal("files settings while off changed the broker hash")
	}
	app.Remote.Files.Enabled = true
	on := ConfigHash(app)
	if on == off {
		t.Fatal("turning files on must bounce the broker")
	}
	app.Remote.Files.Extensions = []string{"pdf"}
	if ConfigHash(app) == on {
		t.Fatal("extensions must be in the broker hash")
	}
}

func TestRemoteConfigHashFilesOnlyWhileOn(t *testing.T) {
	app := remoteTestApp(t)
	off := RemoteConfigHash(app, state.State{})
	app.Remote.Files.MaxBytes = 5 << 20
	if RemoteConfigHash(app, state.State{}) != off {
		t.Fatal("files settings while off changed the proxy hash")
	}
	app.Remote.Files.Enabled = true
	if RemoteConfigHash(app, state.State{}) == off {
		t.Fatal("turning files on must restart the proxy")
	}
}

// Off, remote.files leaves the proxy's stamp unchanged.
func TestRemoteConfigHashUnchangedWhileFilesOff(t *testing.T) {
	app := remoteTestApp(t)
	id := state.RemoteIdentity{Enabled: true, Port: 8445, BaseURL: "https://h.ts.net", AllowedUsers: remoteUserKeys(app.Remote.AllowedUsers),
		IdentityHeader: app.EffectiveRemoteIdentityHeader(), Bind: app.EffectiveRemoteBind(),
		Name: "boss", Workers: []string{"w1", "w2"}, Tree: "/t"}
	if RemoteConfigHash(app, state.State{}) != state.RemoteConfigHash(id) {
		t.Fatal("off must keep the pre-change proxy hash")
	}
}

// Each switch restarts the process that acts on it, and only when it is not
// the default.
func TestFilesSwitchesInTheStamps(t *testing.T) {
	yes, no := true, false
	app := remoteTestApp(t)
	app.Remote.Files.Enabled = true
	stamps := func() [2]string { return [2]string{ConfigHash(app), RemoteConfigHash(app, state.State{})} }
	was := stamps()
	app.Remote.Files.Uploads, app.Remote.Files.Shares, app.Remote.Files.Scripts, app.Remote.AllowedUsers[1].Files = &yes, &yes, &yes, &yes
	if stamps() != was {
		t.Fatal("explicit defaults changed a stamp")
	}
	for name, tc := range map[string]struct {
		at            **bool
		broker, proxy bool
	}{
		"uploads":      {&app.Remote.Files.Uploads, false, true},
		"shares":       {&app.Remote.Files.Shares, true, false},
		"scripts":      {&app.Remote.Files.Scripts, false, true},
		"files: false": {&app.Remote.AllowedUsers[1].Files, false, true},
	} {
		*tc.at = &no
		if now := stamps(); now[0] != was[0] != tc.broker || now[1] != was[1] != tc.proxy {
			t.Errorf("%s: broker restarts %v, proxy restarts %v", name, now[0] != was[0], now[1] != was[1])
		}
		*tc.at = &yes
	}
	app.Remote.Files.Enabled = false
	off := RemoteConfigHash(app, state.State{})
	app.Remote.AllowedUsers[1].Files = nil
	if RemoteConfigHash(app, state.State{}) != off {
		t.Fatal("files off: the login switch is ignored")
	}
}

// remote.voice is the proxy's alone: on, every setting and the per-login
// switch restart the proxy; the broker never acts on it; off, nothing of it
// is in either stamp.
func TestRemoteConfigHashVoiceOnlyWhileOn(t *testing.T) {
	app := remoteTestApp(t)
	b0, off := ConfigHash(app), RemoteConfigHash(app, state.State{})
	app.Remote.Voice = config.Voice{Socket: "/run/lever/whisper.sock", MaxSeconds: 60}
	no := false
	app.Remote.AllowedUsers[1].Voice = &no
	if RemoteConfigHash(app, state.State{}) != off || ConfigHash(app) != b0 {
		t.Fatal("voice settings while off changed a stamp")
	}
	app.Remote.AllowedUsers[1].Voice = nil
	app.Remote.Voice.Enabled = true
	on := RemoteConfigHash(app, state.State{})
	if on == off {
		t.Fatal("turning voice on must restart the proxy")
	}
	if ConfigHash(app) != b0 {
		t.Fatal("voice must not bounce the broker")
	}
	for name, mut := range map[string]func(a *config.App){
		"socket":     func(a *config.App) { a.Remote.Voice.Socket = "/run/lever/other.sock" },
		"max":        func(a *config.App) { a.Remote.Voice.MaxSeconds = 120 },
		"read aloud": func(a *config.App) { a.Remote.Voice.ReadAloud = config.ReadAloudOff },
		"server": func(a *config.App) {
			a.Remote.Voice.ReadAloud, a.Remote.Voice.SpeakSocket = config.ReadAloudServer, "/run/lever/tts.sock"
		},
		"login": func(a *config.App) { a.Remote.AllowedUsers[1].Voice = &no },
	} {
		c := *app
		c.Remote.AllowedUsers = slices.Clone(app.Remote.AllowedUsers)
		mut(&c)
		if RemoteConfigHash(&c, state.State{}) == on {
			t.Errorf("%s: no proxy restart", name)
		}
	}
	// read_aloud device, written or not, and a speak_socket it does not
	// use, keep the stamp.
	for name, mut := range map[string]func(a *config.App){
		"device":       func(a *config.App) { a.Remote.Voice.ReadAloud = config.ReadAloudDevice },
		"speak socket": func(a *config.App) { a.Remote.Voice.SpeakSocket = "/run/lever/tts.sock" },
	} {
		c := *app
		mut(&c)
		if RemoteConfigHash(&c, state.State{}) != on {
			t.Errorf("%s: the stamp changed", name)
		}
	}
}

// shared_folders and manager.read_only must restart the broker when
// changed; an instance that sets neither keeps the golden hash.
func TestConfigHashCoversSharedFoldersAndReadOnly(t *testing.T) {
	mk := func() *config.App {
		return &config.App{
			Name: "hello", Backend: "orbstack", Tree: "/tmp/tree",
			Workers:       []config.Worker{{Name: "w1", Dir: "workers/w1"}, {Name: "w2", Dir: "workers/w2"}},
			SharedFolders: []config.SharedFolder{{Path: "shared/x", Writers: []string{"w1"}, Readers: []string{"w2"}}},
		}
	}
	base := ConfigHash(mk())
	if base != ConfigHash(mk()) {
		t.Fatal("hash not deterministic")
	}
	for name, change := range map[string]func(*config.App){
		"writers":   func(a *config.App) { a.SharedFolders[0].Writers = nil },
		"readers":   func(a *config.App) { a.SharedFolders[0].Readers = []string{config.SharedAllWorkers} },
		"path":      func(a *config.App) { a.SharedFolders[0].Path = "shared/y" },
		"name":      func(a *config.App) { a.SharedFolders[0].Name = "z" },
		"removed":   func(a *config.App) { a.SharedFolders = nil },
		"read_only": func(a *config.App) { a.Manager.ReadOnly = []string{"bin"} },
	} {
		a := mk()
		change(a)
		if ConfigHash(a) == base {
			t.Errorf("changing %s must change the hash", name)
		}
	}
	ro := mk()
	ro.Manager.ReadOnly = []string{"bin"}
	ro2 := mk()
	ro2.Manager.ReadOnly = []string{"tools"}
	if ConfigHash(ro) == ConfigHash(ro2) {
		t.Fatal("changing a read_only entry must change the hash")
	}

	// Neither set: the golden hash.
	plain := mk()
	plain.SharedFolders = nil
	plain.Manager.ReadOnly = []string{} // empty, not nil: still omitted
	old := state.HashJSON(struct {
		Broker       config.Broker
		Workers      []config.Worker
		VerifiedChat bool
		Rooms        rooms.Config
	}{plain.Broker, plain.Workers, ChatConfigured(plain), RoomsConfig(plain)})
	if ConfigHash(plain) != old {
		t.Fatal("an instance without shared_folders or read_only must keep its hash")
	}
}

// broker.messaging.queue is in the hash only once set, so an instance that
// never sets it keeps its hash across the upgrade that added it.
func TestConfigHashMessageQueueOnlyWhileSet(t *testing.T) {
	mk := func() *config.App {
		return &config.App{Name: "hello", Backend: "orbstack", Tree: "/tmp/tree", Manager: config.Manager{Image: "img"},
			Broker: config.Broker{JailPort: 8443, AdminPort: 8444}}
	}
	base := ConfigHash(mk())
	old := state.HashJSON(struct {
		Broker       config.Broker
		Workers      []config.Worker
		VerifiedChat bool
		Rooms        rooms.Config
	}{mk().Broker, nil, false, RoomsConfig(mk())})
	if base != old {
		t.Fatal("an unset queue must keep the hash")
	}
	set := mk()
	set.Broker.Messaging.Queue = &config.MessageQueue{MaxMessages: 5}
	if ConfigHash(set) == base {
		t.Fatal("setting the queue's limits must change the hash")
	}
}
