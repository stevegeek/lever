package config

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"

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
		return hubFormError(n.Line)
	}
	return nil
}

// hubFormError is the refusal of a hub: key in any form but "hub: {}". It
// is an ErrHubConfig all the same (errors.Is), so the commands that refuse
// a hub's directory refuse it whatever the value's form: the key says what
// the directory is meant to be.
type hubFormError int

func (e hubFormError) Error() string {
	return fmt.Sprintf(`config: line %d: hub: a hub has no settings; write "hub: {}"`, int(e))
}
func (e hubFormError) Is(target error) bool { return target == ErrHubConfig }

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
		return true, hubFormError(probe.Hub.Line)
	}
	return true, nil
}

// IsHubFile reports whether the config at path has a top-level hub: key,
// in any form: the commands that read no config but build a jail
// (provision) refuse such a directory.
func IsHubFile(path string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	hub, _ := detectHub(b)
	return hub
}

// checkHubTopKeys refuses every top-level key a hub does not have, and
// every key under remote: but hubRemoteKeys', merge keys included. A key
// that is not a plain scalar (an alias, whose node carries the anchor's
// name and not the key it stands for, or a complex key) is refused before
// its name is read.
func checkHubTopKeys(b []byte) error {
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return err
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return errors.New("config: a hub config must be a map")
	}
	top := doc.Content[0]
	if err := checkHubKeys(top, "", hubTopKeys); err != nil {
		return err
	}
	for i := 0; i+1 < len(top.Content); i += 2 {
		if top.Content[i].Value != "remote" {
			continue
		}
		v := deref(top.Content[i+1])
		switch {
		case v.Kind == yaml.ScalarNode && v.Tag == "!!null":
		case v.Kind != yaml.MappingNode:
			return fmt.Errorf("config: hub: remote (line %d) must be a map", v.Line)
		default:
			if err := checkHubKeys(v, "remote.", hubRemoteYAMLKeys()); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkHubKeys refuses a key of the mapping m that is not a plain scalar
// in allow; prefix names m in the error.
func checkHubKeys(m *yaml.Node, prefix string, allow []string) error {
	for i := 0; i+1 < len(m.Content); i += 2 {
		k := m.Content[i]
		if k.Kind != yaml.ScalarNode {
			return fmt.Errorf("config: hub: line %d: a key is an alias or not a plain word; a hub writes each key of %s as itself",
				k.Line, cmp.Or(strings.TrimSuffix(prefix, "."), "the top level"))
		}
		if k.Tag == "!!merge" || !slices.Contains(allow, k.Value) {
			return fmt.Errorf("config: hub: %q (line %d) is not allowed on a hub (no jail, manager, agents or credential); "+
				"a hub has only %s%s, written as plain keys", prefix+k.Value, k.Line, prefix, strings.Join(allow, ", "+prefix))
		}
	}
	return nil
}

// hubRemoteYAMLKeys are the yaml keys of hubRemoteKeys, from the Remote
// struct's tags: one list for the document check and the struct check.
func hubRemoteYAMLKeys() []string {
	t := reflect.TypeFor[Remote]()
	out := make([]string, 0, len(hubRemoteKeys))
	for _, name := range hubRemoteKeys {
		f, ok := t.FieldByName(name)
		if !ok {
			panic("config: hubRemoteKeys names no Remote field " + name)
		}
		k, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		out = append(out, k)
	}
	return out
}

// LoadHubAware is Load for the commands that also serve a hub: a hub config
// is loaded (loadHub) and any other is loaded as Load does.
func LoadHubAware(path string) (*App, error) {
	b, fi, err := readConfigOnce(path)
	if err != nil {
		return nil, err
	}
	hub, err := detectHub(b)
	if err != nil {
		return nil, err
	}
	if hub {
		return loadHub(path, b, fi)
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

// readConfigOnce reads the config at path, and the state of the very file it
// read, taken from the open descriptor before the read: a hub's checks are of
// those bytes, whatever path names by then. The file is opened without
// following a link; a config that is one is read through it, which an
// instance's may be, with the link's own state, which a hub's check refuses.
func readConfigOnce(path string) ([]byte, os.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, syscall.ELOOP) {
		fi, err := os.Lstat(path)
		if err != nil {
			return nil, nil, err
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			return nil, nil, fmt.Errorf("config: %s changed while it was read; run again", path)
		}
		b, err := os.ReadFile(path)
		return b, fi, err
	}
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	b, err := io.ReadAll(f)
	return b, fi, err
}

// loadHub reads a hub config, b, from the file whose state is fi. A hub has no tree, so none of the tree, boot
// material, template, image or credential steps of loadInstance apply, nor
// CheckHost.
func loadHub(path string, b []byte, fi os.FileInfo) (*App, error) {
	if err := refuseRemovedKeys(b, false); err != nil {
		return nil, err
	}
	if err := checkHubTopKeys(b); err != nil {
		return nil, err
	}
	if err := checkHubConfigFile(path, fi, os.Geteuid()); err != nil {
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
	var rawServe, rawPins []string
	if s := app.Chat.Serve; s != nil {
		for i := range s.Instances {
			rawServe = append(rawServe, s.Instances[i].Card)
			s.Instances[i].Card = resolvePath(s.Instances[i].Card, app.dir)
		}
	}
	for i := range app.Chat.Instances {
		rawPins = append(rawPins, app.Chat.Instances[i].Card)
		app.Chat.Instances[i].Card = resolvePath(app.Chat.Instances[i].Card, app.dir)
	}
	app.resolveHookSockets()
	if err := app.Validate(); err != nil {
		return nil, err
	}
	if err := app.checkHubHostPaths(rawCard, rawServe, rawPins); err != nil {
		return nil, err
	}
	if err := app.loadChatServerCard(); err != nil {
		return nil, err
	}
	if err := app.loadServeCards(); err != nil {
		return nil, err
	}
	if err := app.loadPinCards(); err != nil {
		return nil, err
	}
	return &app, nil
}

// CheckHubConfigFile refuses a hub's lever.yaml that another user could
// change or replace: it names the logins that act as the hub's operators.
// The file itself is not a symbolic link, belongs to uid (the hub's user)
// or root, and is writable by neither group nor others. Its directory,
// which also holds the hub's state directory, belongs to uid or root and is
// writable by neither group nor others (a sticky bit does not stand in: a
// rename of the directory's own entries is all it takes).
func CheckHubConfigFile(path string, uid int) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	return checkHubConfigFile(path, fi, uid)
}

// checkHubConfigFile is CheckHubConfigFile of the file whose state is fi.
func checkHubConfigFile(path string, fi os.FileInfo, uid int) error {
	switch {
	case fi.Mode()&os.ModeSymlink != 0:
		return fmt.Errorf("config: hub: %s is a symbolic link; name the file itself", path)
	case !fi.Mode().IsRegular():
		return fmt.Errorf("config: hub: %s is not a regular file", path)
	case fi.Mode().Perm()&0o022 != 0:
		return fmt.Errorf("config: hub: %s is writable by group or others (%#o); it lists who may act as the hub's operators: chmod go-w it",
			path, fi.Mode().Perm())
	}
	if owner := statOwner(fi); owner != uid && owner != 0 {
		return fmt.Errorf("config: hub: %s belongs to uid %d, neither the hub's user (uid %d) nor root; it lists who may act as the hub's operators: chown it",
			path, owner, uid)
	}
	dir := filepath.Dir(path)
	di, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if di.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("config: hub: the directory %s of the hub's config is writable by group or others (%v); "+
			"another user could replace the config or the state directory in it: chmod go-w it", dir, di.Mode().Perm())
	}
	if owner := statOwner(di); owner != uid && owner != 0 {
		return fmt.Errorf("config: hub: the directory %s of the hub's config belongs to uid %d, neither the hub's user (uid %d) nor root: chown it",
			dir, owner, uid)
	}
	return nil
}

// statOwner is fi's owner uid, or -1 when the platform does not say (then
// no owner passes).
func statOwner(fi os.FileInfo) int {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return int(st.Uid)
	}
	return -1
}

// checkHubHostPaths stands in for checkHostPathsOutsideTree, which needs a
// tree: the cards are absolute, have no "..", and are
// not symbolic links themselves. rawServe and rawPins are the chat.serve
// and chat.instances cards as written.
func (a *App) checkHubHostPaths(rawCard string, rawServe, rawPins []string) error {
	paths := []struct{ key, raw, path string }{
		{"chat.server.card", rawCard, a.Chat.Server.Card},
	}
	if a.Chat.Serve != nil {
		for i, in := range a.Chat.Serve.Instances {
			paths = append(paths, struct{ key, raw, path string }{"chat.serve.instances[].card", rawServe[i], in.Card})
		}
	}
	for i, p := range a.Chat.Instances {
		paths = append(paths, struct{ key, raw, path string }{"chat.instances[].card", rawPins[i], p.Card})
	}
	for _, p := range paths {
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
var hubRemoteKeys = []string{"Enabled", "Port", "BaseURL", "AllowedUsers", "IdentityHeader", "Bind", "Push", "Files", "ChatOrigins", "ChatWriting"}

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
	for _, p := range a.Chat.Instances {
		if p.Join != nil {
			return errors.New("config: hub: chat.instances[].join is for an agent instance that takes part in another's rooms; a hub has no agents")
		}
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
		if u.EffectiveTier() != TierOperator || len(u.Agents) > 0 || len(u.See) > 0 || u.Voice != nil {
			return fmt.Errorf("config: hub: allowed_users %q is a contact or names agents or voice; "+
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

// validateHubChat is the hub's need for a chat server: it runs one
// (chat.serve) or uses another's (a central chat.server), never both.
func (a *App) validateHubChat() error {
	switch {
	case a.Chat.Serve != nil && a.Chat.Central():
		return errors.New("config: hub: set one of chat.serve (this hub runs the chat server) and chat.server (it uses another's), not both")
	case a.Chat.Serve == nil && !a.Chat.Central():
		return errors.New("config: hub: a hub needs chat.serve (it runs the chat server), or a central chat.server (url, card, fingerprint)")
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
