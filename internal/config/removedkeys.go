package config

import (
	"fmt"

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

// LoadLever1x is Load for lever-upgrade-1x: a Lever 1.x install's config
// still holds its scion: block, which is ignored here rather than refused.
// The operator deletes it before the first `lever up`.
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
