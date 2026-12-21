package config

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Hub is the top-level `hub:` block. It marks a hub: an instance with no
// jail, no manager, no agents and no model credential, whose only work is
// the chat page and the rooms of its operators (lever hub serve). It has no
// keys today; `hub: {}` is the only form.
type Hub struct{}

// UnmarshalYAML refuses every key and every form but an empty map. A null
// value never reaches it (yaml does not call it for one): detectHub refuses
// that from the document.
func (h *Hub) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode || len(n.Content) > 0 {
		return fmt.Errorf("config: line %d: %s", n.Line, hubFormMsg)
	}
	return nil
}

const hubFormMsg = `hub: a hub has no settings; write "hub: {}"`

// IsHub reports whether the config is a hub (a top-level hub: block).
func (a *App) IsHub() bool { return a.Hub != nil }

// ErrHubConfig is what every loader but LoadHubAware returns for a hub: the
// commands that use them start, stop or talk to a jail, a manager or agents,
// and a hub has none.
var ErrHubConfig = errors.New(`config: this lever.yaml is a hub (hub:): it has no jail, manager or agents, ` +
	`so this command does not apply; run it with "lever hub serve" (lever doctor and lever identity also work)`)

// hubTopKeys are the only top-level keys of a hub config. The check is on
// the document, so a key added to App later is refused on a hub until it is
// added here.
var hubTopKeys = []string{"name", "description", "hub", "chat", "remote"}

// detectHub reports whether the document has a top-level hub key, from the
// key itself: `hub:` with no value is a hub too, and is refused with the
// form to write. A merge key that brings one in counts as well.
func detectHub(b []byte) (bool, error) {
	var probe struct {
		Hub yaml.Node `yaml:"hub"`
	}
	// A document this cannot read fails the full parse later, with the real
	// error. An absent key leaves the node's Kind zero; a null one does not.
	if yaml.Unmarshal(b, &probe) != nil || probe.Hub.Kind == 0 {
		return false, nil
	}
	n := deref(&probe.Hub)
	if n.Kind != yaml.MappingNode || len(n.Content) > 0 {
		return true, fmt.Errorf("config: line %d: %s", probe.Hub.Line, hubFormMsg)
	}
	return true, nil
}

// checkHubTopKeys refuses every top-level key a hub does not have, merge
// keys included.
func checkHubTopKeys(b []byte) error {
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return err
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return errors.New("config: a hub config must be a map")
	}
	top := doc.Content[0]
	for i := 0; i+1 < len(top.Content); i += 2 {
		k := top.Content[i]
		if !slices.Contains(hubTopKeys, k.Value) || k.Tag == "!!merge" {
			return fmt.Errorf("config: hub: %q (line %d) is not allowed on a hub (no jail, manager, agents or credential); "+
				"a hub has only %s", k.Value, k.Line, strings.Join(hubTopKeys, ", "))
		}
	}
	return nil
}

// LoadHubAware is Load for the commands that also serve a hub: a hub config
// is loaded (loadHub) and any other is loaded as Load does.
func LoadHubAware(path string) (*App, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	hub, err := detectHub(b)
	if err != nil {
		return nil, err
	}
	if hub {
		return loadHub(path, b)
	}
	app, err := loadInstance(path, b, false)
	if err != nil {
		return nil, err
	}
	if err := app.CheckHost(); err != nil {
		return nil, err
	}
	return app, nil
}

// loadHub reads a hub config. A hub has no tree, so none of the tree, boot
// material, template, image or credential steps of loadInstance apply, nor
// CheckHost.
func loadHub(path string, b []byte) (*App, error) {
	if err := checkHubTopKeys(b); err != nil {
		return nil, err
	}
	if err := checkHubConfigFile(path); err != nil {
		return nil, err
	}
	var app App
	if err := yaml.Unmarshal(b, &app); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	app.Hub = &Hub{}
	app.dir = filepath.Dir(path)
	rawCard := app.Chat.Server.Card
	app.Chat.Server.Card = resolvePath(app.Chat.Server.Card, app.dir)
	if err := app.Validate(); err != nil {
		return nil, err
	}
	if err := app.checkHubHostPaths(rawCard); err != nil {
		return nil, err
	}
	if err := app.loadChatServerCard(); err != nil {
		return nil, err
	}
	return &app, nil
}

// checkHubConfigFile refuses a hub's lever.yaml that a group or other users
// may write: it names the logins that act as the hub's operators.
func checkHubConfigFile(path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("config: hub: %s is writable by group or others (%#o); it lists who may act as the hub's operators: chmod go-w it",
			path, fi.Mode().Perm())
	}
	return nil
}

// checkHubHostPaths stands in for checkHostPathsOutsideTree, which needs a
// tree: the card and the admin socket are absolute, have no "..", and are
// not symbolic links themselves.
func (a *App) checkHubHostPaths(rawCard string) error {
	for _, p := range []struct{ key, raw, path string }{
		{"chat.server.card", rawCard, a.Chat.Server.Card},
		{"chat.server.admin_socket", a.Chat.Server.AdminSocket, a.Chat.Server.AdminSocket},
	} {
		if p.path == "" {
			continue
		}
		if !filepath.IsAbs(p.path) || slices.Contains(strings.Split(filepath.ToSlash(p.raw), "/"), "..") {
			return fmt.Errorf("config: hub: %s %q must be a path with no \"..\"", p.key, p.raw)
		}
		if fi, err := os.Lstat(p.path); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("config: hub: %s %q is a symbolic link; name the file itself", p.key, p.raw)
		}
	}
	return nil
}

// hubAppKeys are the App fields a hub may set; every other field must be
// zero (validateHub). The unexported fields are the loader's.
var hubAppKeys = []string{"Name", "Description", "Hub", "Chat", "Remote"}

// hubRemoteKeys are the remote fields a hub may set.
var hubRemoteKeys = []string{"Enabled", "Port", "BaseURL", "AllowedUsers", "IdentityHeader", "Bind"}

// validateHub is Validate for a hub, an allowlist: name, description, a
// central chat server and remote access to the chat page. Any other field,
// including one added to App or Remote later, is refused.
func (a *App) validateHub() error {
	if a.Name == "" {
		return errors.New("config: name is required")
	}
	if !nameRE.MatchString(a.Name) {
		return fmt.Errorf("config: name %q must match %s", a.Name, nameRE)
	}
	if k := firstSetField(*a, hubAppKeys); k != "" {
		return fmt.Errorf("config: hub: %s is not allowed on a hub (no jail, manager, agents or credential)", k)
	}
	if err := a.validateHubChat(); err != nil {
		return err
	}
	if a.Chat.Hub != nil {
		return errors.New("config: hub: chat.hub is for an agent instance that joins a hub's rooms; a hub does not set it")
	}
	if err := a.validateIdentity(); err != nil {
		return err
	}
	r := a.Remote
	if !r.Enabled {
		return errors.New("config: hub: a hub needs remote.enabled: true (its chat page is all it serves)")
	}
	if k := firstSetField(r, hubRemoteKeys); k != "" {
		return fmt.Errorf("config: hub: remote.%s is not available on a hub", k)
	}
	for _, u := range r.AllowedUsers {
		if u.EffectiveTier() != TierOperator || len(u.Agents) > 0 || len(u.See) > 0 || u.Files != nil || u.Voice != nil {
			return fmt.Errorf("config: hub: allowed_users %q is a contact or names agents, files or voice; "+
				"a hub has no agents, so every entry is a login (with an optional handle)", u.Login)
		}
	}
	if ip := net.ParseIP(a.EffectiveRemoteBind()); ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("config: hub: remote.bind %q must be a loopback address: whoever reaches the hub's listener "+
			"is every login, on every instance that pins this hub", a.EffectiveRemoteBind())
	}
	if err := a.validateRemote(); err != nil {
		return err
	}
	return a.validateHandles()
}

// validateHubChat is the hub's need for a chat server.
func (a *App) validateHubChat() error {
	if !a.Chat.Central() {
		return errors.New("config: hub: a hub needs a central chat.server (url, card, fingerprint)")
	}
	return nil
}

// firstSetField is the yaml key of the first non-zero exported field of the
// struct v that allow does not name, or "".
func firstSetField(v any, allow []string) string {
	rv := reflect.ValueOf(v)
	t := rv.Type()
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() || slices.Contains(allow, f.Name) || rv.Field(i).IsZero() {
			continue
		}
		if k, _, _ := strings.Cut(f.Tag.Get("yaml"), ","); k != "" && k != "-" {
			return k
		}
		return f.Name
	}
	return ""
}
