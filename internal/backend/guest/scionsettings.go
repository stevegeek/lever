package guest

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/stevegeek/lever/internal/scion/layout"
	"gopkg.in/yaml.v3"
)

// EnsureScionSettings converges the jail's ~/.scion/settings.yaml for the
// hub: it removes auto_inject_gcloud_adc (see withoutGcloudADC) and turns the
// hub's self-update off (see withUpdatesDisabled). No agent starts through
// scion, so the file's telemetry block is no longer lever's: it is left as it
// is.
func (g Guest) EnsureScionSettings(ctx context.Context) error {
	res, err := g.UserRun(ctx, "/bin/bash", "-c", readScionSettingsScript)
	if err != nil {
		// Fatal, like ensureHubLoginSettings: treating an unreadable file as
		// absent would rewrite scion's machine configuration from nothing.
		return fmt.Errorf("guest: read %s: %w", layout.SettingsRel, err)
	}
	existing, hasServerYAML, err := parseScionSettingsRead(res.Stdout)
	if err != nil {
		return err
	}
	updated, removed, err := withoutGcloudADC(existing)
	if err != nil {
		return err
	}
	updated, pinned, err := withUpdatesDisabled(updated, hasServerYAML)
	if err != nil || !removed && !pinned {
		return err
	}
	return g.writeScionSettings(ctx, existing, updated)
}

// updatePolicyDisabled is scion's server.maintenance.update_policy that turns
// off the hub's scheduled release check and its automatic update. From scion
// e8160a10 on, a version-stamped hub checks GitHub for releases (notify by
// default). It does not stop a hub admin starting update-binary by hand: the
// remote proxy refuses maintenance writes for that. The hub reads it at start.
const updatePolicyDisabled = "disabled"

// withUpdatesDisabled sets server.maintenance.update_policy to disabled,
// keeping every other key. It reports whether it changed anything. An older
// scion ignores the key. With a legacy server.yaml and no `server:` key it
// changes nothing: scion reads server settings from settings.yaml once it
// has that key, so adding one would silently drop server.yaml (the hub-auth
// step refuses that case and names the fix).
func withUpdatesDisabled(existing []byte, hasServerYAML bool) ([]byte, bool, error) {
	if len(bytes.TrimSpace(existing)) == 0 {
		if hasServerYAML {
			return existing, false, nil
		}
		return []byte("server:\n  maintenance:\n    update_policy: " + updatePolicyDisabled + "\n"), true, nil
	}
	doc, err := parseJailSettings(existing)
	if err != nil {
		return nil, false, fmt.Errorf("guest: parse the jail's %s: %w", layout.SettingsRel, err)
	}
	root := layout.DocumentRoot(doc)
	if root == nil {
		return nil, false, fmt.Errorf("guest: the jail's %s is not a YAML mapping", layout.SettingsRel)
	}
	if hasServerYAML && layout.MapGet(root, "server") == nil {
		return existing, false, nil
	}
	server, err := childMapping(root, "server")
	if err != nil {
		return nil, false, err
	}
	maint, err := childMapping(server, "maintenance")
	if err != nil {
		return nil, false, err
	}
	if cur := layout.MapGet(maint, "update_policy"); cur != nil && cur.Kind == yaml.ScalarNode && cur.Value == updatePolicyDisabled {
		return existing, false, nil
	}
	layout.MapSet(maint, "update_policy", layout.StringNode(updatePolicyDisabled))
	out, err := encodeSettings(doc)
	if err != nil {
		return nil, false, err
	}
	return out, true, nil
}

// childMapping returns m's mapping under key, adding an empty one when the
// key is absent. A key that holds something else is an error to fix by hand.
func childMapping(m *yaml.Node, key string) (*yaml.Node, error) {
	n := layout.MapGet(m, key)
	if n == nil {
		n = layout.NewMapping()
		layout.MapSet(m, key, n)
		return n, nil
	}
	if n.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("guest: `%s:` in the jail's %s is not a mapping — fix it by hand", key, layout.SettingsRel)
	}
	return n, nil
}

// keyGcloudADC is the settings key that makes scion's broker copy the jail
// user's gcloud application-default credentials into every agent it starts.
// Any loopback caller, an agent included, can set it through the workstation
// settings route, and the broker reads it at each start. lever never sets it,
// so every apply removes it.
const keyGcloudADC = "auto_inject_gcloud_adc"

func withoutGcloudADC(existing []byte) ([]byte, bool, error) {
	if !bytes.Contains(existing, []byte(keyGcloudADC)) {
		return existing, false, nil
	}
	doc, err := parseJailSettings(existing)
	if err != nil {
		return nil, false, fmt.Errorf("guest: parse the jail's %s: %w", layout.SettingsRel, err)
	}
	root := layout.DocumentRoot(doc)
	if root == nil || layout.MapGet(root, keyGcloudADC) == nil {
		return existing, false, nil
	}
	layout.MapDelete(root, keyGcloudADC)
	out, err := encodeSettings(doc)
	if err != nil {
		return nil, false, err
	}
	return out, true, nil
}

const settingsErrMax = 200

// parseJailSettings is for a settings file the guest wrote: a YAML error can
// quote the text it failed on (an alias quotes its whole anchor name).
func parseJailSettings(content []byte) (*yaml.Node, error) {
	doc, err := layout.ParseSettings(content)
	if err != nil {
		return nil, errors.New(SafeLine(err.Error(), settingsErrMax))
	}
	return doc, nil
}
