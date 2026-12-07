package guest

import (
	"context"
	"fmt"
	"strings"

	"github.com/stevegeek/lever/internal/backend/types"
	"github.com/stevegeek/lever/internal/scion/layout"
	"github.com/stevegeek/lever/internal/scion/projectmarker"
)

// projectSettingsGlob matches every project-configs registration's settings
// file; the registration directory is two levels up from the match.
const projectSettingsGlob = `"$HOME"/` + layout.ProjectConfigsRel + `/*/` + layout.SettingsRel

const workspacePathOf = `grep -E '^` + layout.WorkspacePathKey + `:' "$s" 2>/dev/null | head -1 | sed 's/^` + layout.WorkspacePathKey + `:[[:space:]]*//'`

// registrationShell defines registered SETTINGS: whether the project-configs
// settings file SETTINGS belongs to the workspace $target. An entry named for
// the workspace's slug ($slug, empty when lever cannot derive it) is one
// (scion names entries <slug>__<short id>), and so is one an older scion
// recorded with workspace_path $target, whatever its name. Matching by name
// claims any project of that slug, whatever its workspace: lever registers
// only the tree in the jail, and its mount point names it.
const registrationShell = `registered() {
  _rd=${1%/` + layout.SettingsRel + `}
  _rd=${_rd##*/}
  if [ -n "$slug" ]; then
    case $_rd in "$slug"__*) return 0 ;; esac
  fi
  s=$1
  [ "$(` + workspacePathOf + `)" = "$target" ]
}
`

// targetShell sets $target and $slug for registrationShell.
func targetShell(wp string) string {
	return projectmarker.ProjectShell + registrationShell + `target=` + shellSingleQuote(wp) + `
slug=$(lever_project_slug "$target") || slug=
`
}

// ReadScionProjectState reads scion's project-registration state from the
// guest. Read-only, through the machine-only UserPrefix, so it works before
// EnsureUp.
func (g Guest) ReadScionProjectState(ctx context.Context, workspacePath string) (types.ScionProjectState, error) {
	// The space-separated ENTRY format assumes no whitespace in a workspace
	// path; workspace paths are lever constants under /lever.
	script := markerStateScript(workspacePath) + `
for s in ` + projectSettingsGlob + `; do
  [ -e "$s" ] || continue
  d=$(basename "$(dirname "$(dirname "$s")")")
  wp=$(` + workspacePathOf + `)
  echo "ENTRY $d $wp"
done
`
	res, err := g.UserRun(ctx, "bash", "-lc", script)
	if err != nil {
		return types.ScionProjectState{}, fmt.Errorf("guest: read scion project state: %w", err)
	}
	return parseScionState(res.Stdout), nil
}

// markerStateScript prints "MARKER 1 <id>" only for a marker directory holding
// a valid project-id (projectmarker.ProjectShell). A symlink an agent put in the
// tree is no marker: reading it as one would skip the re-init that removes
// it.
func markerStateScript(workspacePath string) string {
	return projectmarker.ProjectShell + `if id=$(lever_project_id ` + shellSingleQuote(workspacePath) + `); then echo "MARKER 1 $id"; else echo "MARKER 0"; fi`
}

// RemoveScionProjectConfigs removes every ~/.scion/project-configs
// registration of the workspace wp (registrationShell), through the
// machine-only UserPrefix. wp is a lever constant, never user input.
func (g Guest) RemoveScionProjectConfigs(ctx context.Context, wp string) error {
	if _, err := g.UserRun(ctx, "bash", "-lc", scionConfigRemoveScript(wp)); err != nil {
		return fmt.Errorf("guest: remove scion project configs for %s: %w", wp, err)
	}
	return nil
}

// scionConfigRemoveScript is shared with the real-bash test so the deletion
// logic is exercised, not just string-matched. rm -rf on an entry that is a
// symlink removes the link, not what it points at.
func scionConfigRemoveScript(wp string) string {
	return targetShell(wp) + `for s in ` + projectSettingsGlob + `; do
  [ -e "$s" ] || continue
  if registered "$s"; then rm -rf -- "$(dirname "$(dirname "$s")")"; fi
done
`
}

// ScionProjectRegistered reports whether workspacePath already has EXACTLY ONE
// valid scion registration: one project-configs entry for it, and the in-tree
// marker naming that entry. A query error is returned so the caller can fail
// OPEN to the destructive clean+init path rather than treat it as "safe to
// skip".
func (g Guest) ScionProjectRegistered(ctx context.Context, workspacePath string) (bool, error) {
	st, err := g.ReadScionProjectState(ctx, workspacePath)
	if err != nil {
		return false, fmt.Errorf("guest: check scion project registration for %s: %w", workspacePath, err)
	}
	return scionProjectRegistered(st, workspacePath), nil
}

func scionProjectRegistered(st types.ScionProjectState, workspacePath string) bool {
	reg := ScionRegistrations(st, workspacePath)
	if len(reg) != 1 || !st.MarkerPresent {
		return false
	}
	want, err := projectmarker.ProjectConfigsEntry(workspacePath, st.ProjectID)
	return err == nil && reg[0].Name == want
}

// ScionRegistrations returns the entries of st that belong to workspacePath,
// as registrationShell selects them.
func ScionRegistrations(st types.ScionProjectState, workspacePath string) []types.ScionProjectEntry {
	prefix, err := projectmarker.ProjectEntryPrefix(workspacePath)
	var reg []types.ScionProjectEntry
	for _, e := range st.Entries {
		if e.WorkspacePath == workspacePath || err == nil && strings.HasPrefix(e.Name, prefix) {
			reg = append(reg, e)
		}
	}
	return reg
}

// parseScionState ignores unknown or malformed lines.
func parseScionState(out string) types.ScionProjectState {
	var st types.ScionProjectState
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		switch f[0] {
		case "MARKER":
			st.MarkerPresent = len(f) == 3 && f[1] == "1" && projectmarker.ValidProjectID(f[2])
			st.ProjectID = ""
			if st.MarkerPresent {
				st.ProjectID = f[2]
			}
		case "ENTRY":
			switch len(f) {
			case 2:
				st.Entries = append(st.Entries, types.ScionProjectEntry{Name: f[1]})
			case 3:
				st.Entries = append(st.Entries, types.ScionProjectEntry{Name: f[1], WorkspacePath: f[2]})
			}
		}
	}
	return st
}

// RepairScionHubEndpoint rewrites the hub endpoint in every project-configs
// registration of the workspace wp, when it differs from endpoint.
// Idempotent. See backend.Backend for why it can be stale. wp and endpoint
// are lever constants, never user input. From scion e8160a10 the CLI reads
// hubs from ~/.scion/context.yaml instead and this key is only imported
// once, so the rewrite matters on older pins (apply.Deps.RepairScionHubEndpoint).
func (g Guest) RepairScionHubEndpoint(ctx context.Context, wp, endpoint string) error {
	if endpoint == "" {
		return nil
	}
	if _, err := g.UserRun(ctx, "bash", "-lc", scionHubEndpointRepairScript(wp, endpoint)); err != nil {
		return fmt.Errorf("guest: repair scion hub endpoint for %s: %w", wp, err)
	}
	return nil
}

// scionHubEndpointRepairScript relies on the `hub:` block's endpoint being
// the only `endpoint:` key scion writes into a project settings.yaml.
func scionHubEndpointRepairScript(wp, endpoint string) string {
	return targetShell(wp) + `want=` + shellSingleQuote(endpoint) + `
for s in ` + projectSettingsGlob + `; do
  [ -e "$s" ] || continue
  registered "$s" || continue
  have=$(grep -E '^[[:space:]]*endpoint:[[:space:]]*' "$s" 2>/dev/null | head -1 | sed 's/^[[:space:]]*endpoint:[[:space:]]*//')
  [ -n "$have" ] || continue
  [ "$have" = "$want" ] && continue
  tmp="$s.lever-repair"
  sed "s|^\([[:space:]]*\)endpoint:[[:space:]]*.*$|\1endpoint: $want|" "$s" > "$tmp" && mv "$tmp" "$s"
  echo "REPAIRED $s $have -> $want"
done
`
}
