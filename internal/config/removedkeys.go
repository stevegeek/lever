package config

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// refuseRemovedKeys fails the load on a key lever 2.0 removed, so a config
// that still sets one never quietly means something else.
//   - ssh: `lever ssh` is gone.
//   - scion: Lever 1.x's engine block. Lever 2.0 runs no scion; a config
//     that still names it belongs to a 1.x install, which lever-upgrade-1x
//     carries over.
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
	if yaml.Unmarshal(b, &removed) != nil {
		return nil
	}
	if n := removed.SSH; n.Kind != 0 {
		return fmt.Errorf("config: ssh was removed in lever 2.0 (line %d): `lever ssh` is gone; delete the ssh: block", n.Line)
	}
	if n := removed.Scion; n.Kind != 0 && !lever1x {
		return fmt.Errorf("config: the scion: block was removed in lever 2.0 (line %d): Lever 2.0 runs no scion; delete the block (a Lever 1.x install is upgraded with lever-upgrade-1x, see the upgrade guide)", n.Line)
	}
	return nil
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
