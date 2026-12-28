package config

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// refuseRemovedKeys fails the load on a key lever 2.0 removed, so a config
// that still sets one never quietly means something else. Each refusal is
// one line: the key, its line and what replaces it.
//   - ssh: `lever ssh` is gone.
//   - scion: Lever 1.x's engine block. Lever 2.0 runs no scion; a config
//     that still names it belongs to a 1.x install, which lever-upgrade-1x
//     carries over.
//   - rooms[].shared, chat.hub and chat.server.admin_socket: an earlier 2.0
//     pre-release's shared rooms. A room with other instances is made on
//     its owner's page and joined through chat.instances[].join; the chat
//     server those instances share runs on a hub (chat.serve).
//
// lever1x lets the scion: block through: lever-upgrade-1x reads a 1.x
// install's config as it is (LoadLever1x).
func refuseRemovedKeys(b []byte, lever1x bool) error {
	var removed struct {
		SSH   yaml.Node `yaml:"ssh"`
		Scion yaml.Node `yaml:"scion"`
	}
	// A document this cannot read fails the full parse right after, with
	// the real error. A key that is absent leaves its node's Kind zero.
	var doc yaml.Node
	if yaml.Unmarshal(b, &removed) != nil || yaml.Unmarshal(b, &doc) != nil || len(doc.Content) == 0 {
		return nil
	}
	if n := removed.SSH; n.Kind != 0 {
		return fmt.Errorf("config: ssh was removed in lever 2.0 (line %d): `lever ssh` is gone; delete the ssh: block", n.Line)
	}
	if n := removed.Scion; n.Kind != 0 && !lever1x {
		return fmt.Errorf("config: the scion: block was removed in lever 2.0 (line %d): Lever 2.0 runs no scion; delete the block (a Lever 1.x install is upgraded with lever-upgrade-1x, see the upgrade guide)", n.Line)
	}
	top := doc.Content[0]
	if _, rooms := keyIn(top, "rooms"); rooms != nil && rooms.Kind == yaml.SequenceNode {
		for _, r := range rooms.Content {
			if k, _ := keyIn(r, "shared"); k != nil {
				return removedKeyErr(keyShared, k.Line)
			}
		}
	}
	_, chat := keyIn(top, "chat")
	if k, _ := keyIn(chat, "hub"); k != nil {
		return removedKeyErr(keyChatHub, k.Line)
	}
	_, server := keyIn(chat, "server")
	if k, _ := keyIn(server, "admin_socket"); k != nil {
		return removedKeyErr(keyAdminSocket, k.Line)
	}
	return refuseTokenInContainer(top)
}

// refuseTokenInContainer refuses the keys that chose who holds the model
// credential. manager.credential_file goes first, so the answer can name the
// file to move.
func refuseTokenInContainer(top *yaml.Node) error {
	_, manager := keyIn(top, "manager")
	_, broker := keyIn(top, "broker")
	if k, v := keyIn(manager, "credential_file"); k != nil {
		help := fmt.Sprintf("the subscription token stays on the host. Write `oauth_token_file: %s` under broker: (the same file; its mode must be exactly 0600), and delete credential_file and every llm_auth", v.Value)
		if have, _ := keyIn(broker, "api_key_file"); have != nil {
			help += ". The two do not go together: to pay with the subscription, also delete broker.api_key_file; to pay with the API key, keep it and write no oauth_token_file"
		}
		if have, _ := keyIn(broker, "oauth_token_file"); have != nil {
			help = "delete the line, and every llm_auth: the broker pays for every agent with broker.oauth_token_file"
		}
		return fmt.Errorf("config: manager.credential_file was removed (line %d): %s", k.Line, help)
	}
	if err := refuseLLMAuth("broker.", broker); err != nil {
		return err
	}
	if err := refuseLLMAuth("manager.", manager); err != nil {
		return err
	}
	for _, key := range []string{"workers", "templates"} {
		_, list := keyIn(top, key)
		if list == nil || list.Kind != yaml.SequenceNode {
			continue
		}
		for i, m := range list.Content {
			if err := refuseLLMAuth(fmt.Sprintf("%s[%d].", key, i), m); err != nil {
				return err
			}
		}
	}
	return nil
}

// refuseLLMAuth refuses llm_auth in the mapping m; who goes before the key.
func refuseLLMAuth(who string, m *yaml.Node) error {
	k, v := keyIn(m, "llm_auth")
	if k == nil {
		return nil
	}
	help := "delete the line: every agent reaches the model through the broker, which pays with broker.api_key_file or broker.oauth_token_file"
	if v.Value == "subscription" {
		help = "no agent holds the subscription token any more: set broker.oauth_token_file to the token's file (from `claude setup-token`, mode 0600; not together with broker.api_key_file, so delete that one, or keep it to pay with the API key), and delete every llm_auth"
	}
	return fmt.Errorf("config: %sllm_auth was removed (line %d): %s", who, k.Line, help)
}

// The keys of an earlier 2.0 pre-release. App has no field for any of
// them, so a form of the document the scan above misses (an alias as a
// key, a merge) sets nothing; the scan is there for the one-line refusal.
const (
	keyShared      = "rooms[].shared"
	keyChatHub     = "chat.hub"
	keyAdminSocket = "chat.server.admin_socket"
)

var removedKeyHelp = map[string]string{
	keyShared:      "make the room on the owner's page, and give this instance chat.instances[].join on the others",
	keyChatHub:     "use chat.instances[].join",
	keyAdminSocket: "use chat.serve on a hub",
}

// removedKeyErr is the one-line refusal of a removed key; line 0 when it is
// not known.
func removedKeyErr(key string, line int) error {
	at := ""
	if line > 0 {
		at = fmt.Sprintf(" (line %d)", line)
	}
	return fmt.Errorf("config: %s was removed%s: %s", key, at, removedKeyHelp[key])
}

// keyIn finds key in the mapping m, through aliases and merge keys, and
// returns its key node and its value (dereferenced); nil when m is not a
// mapping or has no such key.
func keyIn(m *yaml.Node, key string) (k, v *yaml.Node) {
	return keyInDepth(m, key, 0)
}

// maxMergeDepth bounds the merge keys keyIn follows, so a merge that names
// its own mapping cannot recurse without end.
const maxMergeDepth = 16

func keyInDepth(m *yaml.Node, key string, depth int) (k, v *yaml.Node) {
	m = deref(m)
	if depth > maxMergeDepth {
		return nil, nil
	}
	if m == nil || m.Kind != yaml.MappingNode {
		return nil, nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if kn := deref(m.Content[i]); kn != nil && kn.Value == key && kn.Tag != "!!merge" {
			return m.Content[i], deref(m.Content[i+1])
		}
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Tag != "!!merge" {
			continue
		}
		src := []*yaml.Node{m.Content[i+1]}
		if d := deref(m.Content[i+1]); d != nil && d.Kind == yaml.SequenceNode {
			src = d.Content
		}
		for _, s := range src {
			if k, v := keyInDepth(s, key, depth+1); k != nil {
				return k, v
			}
		}
	}
	return nil, nil
}

// dropLever1xKeys blanks a running 1.x install's remote.landing. 1.x refuses
// remote.push without `landing: chat` and 2.0 refuses the key, so with push
// on no one lever.yaml would serve both 1.x and the export. The line is
// blanked, not removed, so an error still names the file's own line.
func dropLever1xKeys(b []byte) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return b, nil
	}
	remote := mapValue(doc.Content[0], "remote")
	if remote == nil || remote.Kind != yaml.MappingNode {
		return b, nil
	}
	for i := 0; i+1 < len(remote.Content); i += 2 {
		k, v := remote.Content[i], remote.Content[i+1]
		if k.Value != "landing" {
			continue
		}
		// Only the plain form, alone on its line: anything else (a flow map,
		// a value on another line) is left for the full parse to refuse.
		lines := strings.SplitAfter(string(b), "\n")
		if v.Kind != yaml.ScalarNode || v.Line != k.Line || remote.Style&yaml.FlowStyle != 0 || k.Line > len(lines) {
			return b, nil
		}
		blank := ""
		if strings.HasSuffix(lines[k.Line-1], "\n") {
			blank = "\n"
		}
		lines[k.Line-1] = blank
		return []byte(strings.Join(lines, "")), nil
	}
	return b, nil
}

func mapValue(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// LoadLever1x is Load for lever-upgrade-1x: a Lever 1.x install's config
// still holds its scion: block and can hold remote.landing, which are
// ignored here rather than refused. The operator deletes them before the
// first `lever up`.
func LoadLever1x(path string) (*App, error) {
	app, err := loadNoHostChecks(path, true)
	if err != nil {
		return nil, err
	}
	if err := app.CheckHost(); err != nil {
		return nil, err
	}
	return app, nil
}

// Lever1xGuestScript exits Lever1xGuestFound when the VM still holds a
// Lever 1.x install: scion's hub database in the run user's home, its
// binary, or a container it labelled. lever up and lever apply run it once
// the VM answers and refuse such a VM; lever-upgrade-1x import removes all
// three.
const Lever1xGuestScript = `[ -e "$HOME/.scion/hub.db" ] || [ -L "$HOME/.scion/hub.db" ] && exit 3
[ -e /usr/local/bin/scion ] || [ -L /usr/local/bin/scion ] && exit 3
if command -v podman >/dev/null 2>&1; then
  [ -z "$(podman ps --all --quiet --filter label=scion.name 2>/dev/null | head -c 1)" ] || exit 3
fi
exit 0
`

// Lever1xGuestFound is Lever1xGuestScript's exit code for a 1.x VM.
const Lever1xGuestFound = 3
