package config

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/identity"
	"gopkg.in/yaml.v3"
)

const hubRemote = "remote:\n  enabled: true\n  base_url: https://hub.example.com\n  allowed_users: [boss@example.com, {login: other@example.com, handle: other}]\n"

// writeHub writes a hub config whose chat.server pins a fresh server card,
// with top added after the hub line and remote as the remote block.
func writeHub(t *testing.T, hub, top, remote string) string {
	t.Helper()
	c := serverCard(t, identity.KindServer)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "relay.card.json"), c.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	body := "name: hub\ndescription: the rooms\n" + hub + top +
		"chat:\n  server:\n    url: https://relay.example.com:7443\n    card: relay.card.json\n    fingerprint: \"" + c.Fingerprint() + "\"\n" + remote
	p := filepath.Join(root, "lever.yaml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestHubLoads(t *testing.T) {
	p := writeHub(t, "hub: {}\n", "", hubRemote)
	app, err := LoadHubAware(p)
	if err != nil {
		t.Fatal(err)
	}
	if !app.IsHub() || app.Name != "hub" || app.Tree != "" {
		t.Fatalf("app = %+v", app)
	}
	if _, ok := app.ChatServerCard(); !ok {
		t.Fatal("no server card")
	}
	if !filepath.IsAbs(app.Chat.Server.Card) {
		t.Fatalf("card %q not resolved", app.Chat.Server.Card)
	}
}

// Every loader that is not hub-aware refuses a hub before reading it further.
func TestLoadRefusesHub(t *testing.T) {
	p := writeHub(t, "hub: {}\n", "", hubRemote)
	for name, load := range map[string]func(string) (*App, error){
		"Load": Load, "LoadNoHostChecks": LoadNoHostChecks, "LoadLever1x": LoadLever1x,
	} {
		if _, err := load(p); !errors.Is(err, ErrHubConfig) {
			t.Errorf("%s: %v, want ErrHubConfig", name, err)
		}
	}
	// So does one with a manager in it: refused as a hub, not loaded as an instance.
	p = writeHub(t, "hub: {}\n", "backend: orbstack\ntree: ws\nmanager:\n  image: x\n", hubRemote)
	if _, err := Load(p); !errors.Is(err, ErrHubConfig) {
		t.Errorf("Load of a hub with a manager: %v", err)
	}
	// A hub brought in through a merge key is a hub too.
	merged := writeHub(t, "base: &b {hub: {}}\n<<: *b\n", "", hubRemote)
	if _, err := Load(merged); !errors.Is(err, ErrHubConfig) {
		t.Errorf("merged hub: %v", err)
	}
	if _, err := LoadHubAware(merged); err == nil || !strings.Contains(err.Error(), "not allowed on a hub") {
		t.Errorf("merged hub through LoadHubAware: %v", err)
	}
}

func TestHubDetectionForms(t *testing.T) {
	for name, tc := range map[string]struct{ hub, want string }{
		"no value":   {"hub:\n", `write "hub: {}"`},
		"null":       {"hub: ~\n", `write "hub: {}"`},
		"scalar":     {"hub: true\n", `write "hub: {}"`},
		"list":       {"hub: []\n", `write "hub: {}"`},
		"with a key": {"hub: {x: 1}\n", `write "hub: {}"`},
	} {
		p := writeHub(t, tc.hub, "", hubRemote)
		for lname, load := range map[string]func(string) (*App, error){"Load": Load, "LoadHubAware": LoadHubAware} {
			if _, err := load(p); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s %s: %v (want %q)", name, lname, err, tc.want)
			}
		}
	}
	// No hub key: an ordinary config, not a hub.
	if hub, err := detectHub([]byte("name: x\n")); hub || err != nil {
		t.Fatalf("detectHub = %v, %v", hub, err)
	}
	// The Hub type refuses the same forms when decoded directly.
	for _, doc := range []string{"true", "[]", "{x: 1}"} {
		var n struct {
			Hub *Hub `yaml:"hub"`
		}
		if err := yaml.Unmarshal([]byte("hub: "+doc), &n); err == nil {
			t.Errorf("hub: %s decoded", doc)
		}
	}
}

// Structural: any top-level key but name, description, hub, chat and remote
// is refused, a key no version of lever has among them.
func TestHubRefusesTopLevelKeys(t *testing.T) {
	for _, k := range []string{
		"backend: orbstack", "egress: closed", "tree: ws", "manager: {image: x}", "workers: []",
		"templates: []", "templates_dir: t", "rooms: []", "security: {require_image_digest: true}",
		"broker: {api_key_file: k}", "operator: {allowed_signers: s}", "shared_folders: []",
		"disk: 10GiB", "nested_virt: true", "cpus: 2", "memory: 4GiB", "host_swap: true",
		"guest_kernel: hwe", "guest_profile: small", "tree_backup: {enabled: true}",
		"ssh: {}", "a_future_key: 1",
	} {
		p := writeHub(t, "hub: {}\n", k+"\n", hubRemote)
		_, err := LoadHubAware(p)
		key, _, _ := strings.Cut(k, ":")
		if err == nil || !strings.Contains(err.Error(), "not allowed on a hub") && !strings.Contains(err.Error(), "removed") {
			t.Errorf("%s: %v", key, err)
		}
	}
}

// For an App built in code, validateHub refuses every field but the allowed
// ones, by reflection.
func TestValidateHubStructural(t *testing.T) {
	base := func() App {
		return App{Name: "hub", Hub: &Hub{},
			Chat:   Chat{Server: ChatServer{URL: "https://relay.example.com", Card: "/c", Fingerprint: hubFP}},
			Remote: Remote{Enabled: true, BaseURL: "https://hub.example.com", AllowedUsers: []RemoteUser{{Login: "boss@example.com"}}}}
	}
	a := base()
	if err := a.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		set  func(*App)
		want string
	}{
		"backend":        {func(a *App) { a.Backend = "lima" }, "backend is not allowed on a hub"},
		"tree":           {func(a *App) { a.Tree = "ws" }, "tree is not allowed"},
		"manager":        {func(a *App) { a.Manager.Image = "x" }, "manager is not allowed"},
		"workers":        {func(a *App) { a.Workers = []Worker{{Name: "w"}} }, "workers is not allowed"},
		"templates_dir":  {func(a *App) { a.TemplatesDir = "t" }, "templates_dir is not allowed"},
		"broker":         {func(a *App) { a.Broker.APIKeyFile = "/k" }, "broker is not allowed"},
		"operator":       {func(a *App) { a.Operator.SigningKey = "k" }, "operator is not allowed"},
		"tree_backup":    {func(a *App) { a.TreeBackup.Enabled = true }, "tree_backup is not allowed"},
		"cpus":           {func(a *App) { a.CPUs = 2 }, "cpus is not allowed"},
		"local chat":     {func(a *App) { a.Chat.Server = ChatServer{} }, "a hub needs chat.serve"},
		"remote off":     {func(a *App) { a.Remote.Enabled = false }, "needs remote.enabled: true"},
		"room_contacts":  {func(a *App) { a.Remote.RoomContacts = []string{"x"} }, "remote.room_contacts is not available"},
		"labels_file":    {func(a *App) { a.Remote.LabelsFile = "l" }, "remote.labels_file is not available"},
		"agent_messages": {func(a *App) { a.Remote.AgentMessages.Enabled = true }, "remote.agent_messages is not available"},
		"push subject":   {func(a *App) { a.Remote.Push.Enabled = true }, "push.subject"},
		"voice":          {func(a *App) { a.Remote.Voice.Enabled = true }, "remote.voice is not available"},
		"wildcard":       {func(a *App) { a.Remote.AllowWildcardBind = true }, "remote.allow_wildcard_bind is not available"},
		"forwarded host": {func(a *App) { a.Remote.TrustForwardedHost = true }, "remote.trust_forwarded_host is not available"},
		"bind":           {func(a *App) { a.Remote.Bind = "10.0.0.1" }, "must be a loopback address"},
		"bind wildcard":  {func(a *App) { a.Remote.Bind = "0.0.0.0" }, "must be a loopback address"},
		"contact": {func(a *App) {
			a.Remote.AllowedUsers = append(a.Remote.AllowedUsers, RemoteUser{Login: "c@x", Tier: TierContact, Agents: []string{"hub"}})
		}, "is a contact"},
		"user voice": {func(a *App) {
			f := false
			a.Remote.AllowedUsers[0].Voice = &f
		}, "is a contact or names agents or voice"},
		"no name":  {func(a *App) { a.Name = "" }, "name is required"},
		"bad name": {func(a *App) { a.Name = "Hub" }, "must match"},
	} {
		a := base()
		tc.set(&a)
		if err := a.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v (want %q)", name, err, tc.want)
		}
	}
	// A loopback bind other than the default is fine, and so are files, with
	// each login's own switch.
	a = base()
	a.Remote.Bind = "::1"
	no := false
	a.Remote.Files.Enabled, a.Remote.AllowedUsers[0].Files = true, &no
	if err := a.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestHubRemoteRules(t *testing.T) {
	for name, tc := range map[string]struct{ remote, want string }{
		"remote off":  {"remote:\n  enabled: false\n", "needs remote.enabled: true"},
		"no remote":   {"", "needs remote.enabled: true"},
		"no subject":  {hubRemote + "  push: {enabled: true}\n", "push.subject"},
		"bad subject": {hubRemote + "  push: {enabled: true, subject: op@example.com}\n", "push.subject"},
		"test hosts":  {hubRemote + "  push: {test_hosts: [\"127.0.0.1:9447\"]}\n", "push.test_hosts is set but push is off"},
		"hub typing":  {hubRemote + "  hub_typing: true\n", `"remote.hub_typing" (line`},
		"hub origins": {hubRemote + "  hub_origins: [\"https://a.example.com\"]\n", `"remote.hub_origins" (line`},
		"wildcard":    {hubRemote + "  bind: 0.0.0.0\n  allow_wildcard_bind: true\n", `"remote.allow_wildcard_bind" (line`},
		"private ip":  {hubRemote + "  bind: 10.1.2.3\n", "must be a loopback address"},
		"contact":     {"remote:\n  enabled: true\n  base_url: https://hub.example.com\n  allowed_users: [boss@x, {login: c@x, tier: contact, agents: [hub]}]\n", "is a contact"},
		"no operator": {"remote:\n  enabled: true\n  base_url: https://hub.example.com\n", "needs an operator login"},
	} {
		if _, err := LoadHubAware(writeHub(t, "hub: {}\n", "", tc.remote)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v (want %q)", name, err, tc.want)
		}
	}
	files, err := LoadHubAware(writeHub(t, "hub: {}\n", "", hubRemote+"  files: {enabled: true, scripts: false}\n"))
	if err != nil || !files.FilesOn() || files.FilesScriptsOn() {
		t.Fatalf("files: %v", err)
	}
	// Push is an instance's block, off unless enabled.
	app, err := LoadHubAware(writeHub(t, "hub: {}\n", "", hubRemote+"  push: {enabled: true, subject: \"mailto:op@example.com\"}\n"))
	if err != nil || !app.PushOn() {
		t.Fatalf("push: %v", err)
	}
	if app, err = LoadHubAware(writeHub(t, "hub: {}\n", "", hubRemote)); err != nil || app.PushOn() {
		t.Fatalf("push on by default (%v)", err)
	}
	// A pin of a member instance is kept.
	p := writeHub(t, "hub: {}\n", "", hubRemote)
	b, _ := os.ReadFile(p)
	withPin := strings.Replace(string(b), "remote:", "  instances: [{instance: "+hubID+", fingerprint: \""+hubFP+"\"}]\nremote:", 1)
	if err := os.WriteFile(p, []byte(withPin), 0o644); err != nil {
		t.Fatal(err)
	}
	if app, err := LoadHubAware(p); err != nil || len(app.Chat.Instances) != 1 {
		t.Fatalf("pin: %v", err)
	}
}

func TestHubHostPaths(t *testing.T) {
	p := writeHub(t, "hub: {}\n", "", hubRemote)
	if err := os.Chmod(p, 0o664); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadHubAware(p); err == nil || !strings.Contains(err.Error(), "writable by group or others") {
		t.Fatalf("group-writable: %v", err)
	}
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	root := filepath.Dir(p)
	write := func(s string) {
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// A card behind a "..".
	if err := os.MkdirAll(filepath.Join(root, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(strings.Replace(string(b), "card: relay.card.json", "card: d/../relay.card.json", 1))
	if _, err := LoadHubAware(p); err == nil || !strings.Contains(err.Error(), `no ".."`) {
		t.Fatalf("dotdot card: %v", err)
	}
	// A pin's card on a hub: read and checked, and never a symbolic link.
	peer := serverCard(t, identity.KindInstance)
	if err := os.WriteFile(filepath.Join(root, "peer.card.json"), peer.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	pin := func(card string) string {
		return strings.Replace(string(b), "remote:", "  instances: [{instance: "+peer.ID+", fingerprint: \""+peer.Fingerprint()+"\", card: "+card+"}]\nremote:", 1)
	}
	write(pin("peer.card.json"))
	if app, err := LoadHubAware(p); err != nil {
		t.Fatalf("a pin's card: %v", err)
	} else if got, ok := app.Chat.Instances[0].Pin(); !ok || !got.Equal(peer.Pin()) {
		t.Fatalf("a pin's card: pin %v %v", got, ok)
	}
	if err := os.Symlink(filepath.Join(root, "peer.card.json"), filepath.Join(root, "link.card.json")); err != nil {
		t.Fatal(err)
	}
	write(pin("link.card.json"))
	if _, err := LoadHubAware(p); err == nil || !strings.Contains(err.Error(), "chat.instances[].card") || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("linked pin card: %v", err)
	}
	write(pin("d/../peer.card.json"))
	if _, err := LoadHubAware(p); err == nil || !strings.Contains(err.Error(), `no ".."`) {
		t.Fatalf("dotdot pin card: %v", err)
	}
	// An ordinary config still loads through LoadHubAware, with its host checks.
	c := serverCard(t, identity.KindServer)
	inst := centralConfig(t, "pins/relay.card.json", c.Marshal(), c.Fingerprint())
	if app, err := LoadHubAware(inst); err != nil || app.IsHub() {
		t.Fatalf("ordinary config: %v", err)
	}
}

// Under remote: only the keys a hub has, as plain keys: a mistyped
// identity_header would otherwise leave the default header trusted.
func TestHubRemoteKeysAreStrict(t *testing.T) {
	for name, remote := range map[string]string{
		"typo":          hubRemote + "  identity_headr: X-Auth-Request-Email\n",
		"unknown":       hubRemote + "  a_future_key: 1\n",
		"merge":         hubRemote + "  <<: {identity_header: X-Auth-Request-Email}\n",
		"complex key":   hubRemote + "  ? [identity_header]\n  : X-Auth-Request-Email\n",
		"remote a list": "remote: [enabled]\n",
	} {
		_, err := LoadHubAware(writeHub(t, "hub: {}\n", "", remote))
		if err == nil || !strings.Contains(err.Error(), "not allowed on a hub") && !strings.Contains(err.Error(), "must be a map") &&
			!strings.Contains(err.Error(), "is an alias") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// An alias key whose anchor names an allowed key.
	p := writeHub(t, "hub: {}\n", "", hubRemote+"  *k : X-Auth-Request-Email\n")
	b, _ := os.ReadFile(p)
	if err := os.WriteFile(p, []byte(strings.Replace(string(b), "description: the rooms", "description: &k identity_header", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadHubAware(p); err == nil || !strings.Contains(err.Error(), "is an alias") {
		t.Errorf("alias key under remote: %v", err)
	}
	// Every key the struct check allows passes the document check.
	remote := hubRemote + "  port: 7444\n  identity_header: X-Auth-Request-Email\n  bind: 127.0.0.1\n"
	if _, err := LoadHubAware(writeHub(t, "hub: {}\n", "", remote)); err != nil {
		t.Fatal(err)
	}
	if got := hubRemoteYAMLKeys(); len(got) != len(hubRemoteKeys) || slices.Contains(got, "") {
		t.Fatalf("hubRemoteYAMLKeys = %v", got)
	}
}

// A top-level key that is an alias is refused for being one, not read by
// its anchor's name.
func TestHubRefusesAliasKeys(t *testing.T) {
	p := writeHub(t, "hub: {}\n", "", hubRemote)
	b, _ := os.ReadFile(p)
	doc := strings.Replace(string(b), "description: the rooms\n", "description: &description manager\n", 1) + "*description : {model: x}\n"
	if err := os.WriteFile(p, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadHubAware(p); err == nil || !strings.Contains(err.Error(), "is an alias") {
		t.Fatalf("alias key: %v", err)
	}
}

// A hub: key in a malformed form is still a hub to every loader that
// refuses one.
func TestMalformedHubIsAHub(t *testing.T) {
	for _, hub := range []string{"hub:\n", "hub: true\n", "hub: {x: 1}\n"} {
		p := writeHub(t, hub, "", hubRemote)
		for name, load := range map[string]func(string) (*App, error){
			"Load": Load, "LoadNoHostChecks": LoadNoHostChecks, "LoadLever1x": LoadLever1x, "LoadHubAware": LoadHubAware,
		} {
			if _, err := load(p); !errors.Is(err, ErrHubConfig) || !strings.Contains(err.Error(), `write "hub: {}"`) {
				t.Errorf("%q %s: %v", hub, name, err)
			}
		}
	}
}

// The config and its directory belong to the hub's user or root and no
// other user may write either.
func TestCheckHubConfigFile(t *testing.T) {
	p := writeHub(t, "hub: {}\n", "", hubRemote)
	dir := filepath.Dir(p)
	uid := os.Geteuid()
	if err := CheckHubConfigFile(p, uid); err != nil {
		t.Fatal(err)
	}
	if uid != 0 {
		if err := CheckHubConfigFile(p, uid+1); err == nil || !strings.Contains(err.Error(), "neither the hub's user") {
			t.Fatalf("another owner: %v", err)
		}
	}
	for _, mode := range []os.FileMode{0o777, 0o775, 0o777 | os.ModeSticky} {
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
		if err := CheckHubConfigFile(p, uid); err == nil || !strings.Contains(err.Error(), "writable by group or others") {
			t.Errorf("parent %v: %v", mode, err)
		}
		if _, err := LoadHubAware(p); err == nil {
			t.Errorf("LoadHubAware, parent %v: loaded", mode)
		}
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.yaml")
	if err := os.Symlink(p, link); err != nil {
		t.Fatal(err)
	}
	if err := CheckHubConfigFile(link, uid); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("link: %v", err)
	}
}

// The hub's checks are of the file that was read: LoadHubAware takes the
// state from the open file, and a link is never followed to a hub.
func TestHubConfigCheckedAsRead(t *testing.T) {
	p := writeHub(t, "hub: {}\n", "", hubRemote)
	link := filepath.Join(filepath.Dir(p), "link.yaml")
	if err := os.Symlink(p, link); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadHubAware(link); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("a link to a hub's config: %v", err)
	}
	if err := os.Chmod(p, 0o666); err != nil {
		t.Fatal(err)
	}
	b, fi, err := readConfigOnce(p)
	if err != nil {
		t.Fatal(err)
	}
	// Another file takes the name after the read: the state stays the read
	// file's.
	other := p + ".new"
	if err := os.WriteFile(other, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(other, p); err != nil {
		t.Fatal(err)
	}
	if _, err := loadHub(p, b, fi); err == nil || !strings.Contains(err.Error(), "writable by group or others") {
		t.Fatalf("the bytes of a file others may write: %v", err)
	}
}

// An instance's lever.yaml may be a link, as before.
func TestInstanceConfigMayBeALink(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "real.yaml")
	if err := os.WriteFile(p, []byte("name: demo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "lever.yaml")
	if err := os.Symlink(p, link); err != nil {
		t.Fatal(err)
	}
	b, _, err := readConfigOnce(link)
	if err != nil || string(b) != "name: demo\n" {
		t.Fatalf("%q %v", b, err)
	}
}
