package host

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/stevegeek/lever/v2/internal/chatfiles"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/fsutil"
	"github.com/stevegeek/lever/v2/internal/state"
)

// checkFiles reports remote.files: off; on with no chat to carry them (state
// inside the tree); on with an agent whose directory for received files is
// behind a symbolic link; or on, with the limits and the switches.
func checkFiles(app *config.App, st state.State) checkResult {
	const name = "files"
	if !app.FilesOn() {
		return checkResult{name, true, "off (no message carries files here: one that arrives with files is delivered without them)", ""}
	}
	if !app.IsHub() {
		if inside, what, fix := stateInTree(app, st); inside {
			return checkResult{name, false, "on, but " + what + ": there is no chat to carry files", fix}
		}
	}
	onOff := func(on bool) string {
		if on {
			return "on"
		}
		return "off"
	}
	detail := fmt.Sprintf("on: uploads %s, shares %s, scripts in previews %s, max %d MiB, types %s", onOff(app.FilesUploadsOn()), onOff(app.FilesSharesOn()),
		onOff(app.FilesScriptsOn()), app.EffectiveFilesMaxBytes()>>20, strings.Join(app.EffectiveFilesExtensions(), ","))
	var macro []string
	for _, e := range app.EffectiveFilesExtensions() {
		if slices.Contains(chatfiles.MacroExtensions, e) {
			macro = append(macro, e)
		}
	}
	if len(macro) > 0 {
		detail += " (" + strings.Join(macro, ",") + " can carry macros: open them with macros off)"
	}
	if x := app.FilesExcludedLogins(); len(x) > 0 {
		detail += "; no files for " + strings.Join(x, ", ")
	}
	if app.IsHub() {
		return checkResult{name, true, detail, ""}
	}
	ws := app.AgentWorkspaces()
	for _, agent := range slices.Sorted(maps.Keys(ws)) {
		if link := linkedFilesDir(app.Tree, ws[agent]); link != "" {
			return checkResult{name, false, fmt.Sprintf("%s has a symbolic link at %s: no file sent to %s reaches it", agent, link, agent),
				"remove the link at " + filepath.Join(app.Tree, link) + " (the agent made it; lever makes the directory again)"}
		}
	}
	return checkResult{name, true, detail + "; received files are in each agent's " + chatfiles.Dir + "/in/ for 30 days; agents need an image with this release's lever-agent", ""}
}

// linkedFilesDir is the first symbolic link on the way to the received files
// of the workspace ws, tree-relative, or "".
func linkedFilesDir(tree, ws string) string {
	dir := path.Join(ws, chatfiles.Dir)
	for _, rel := range []string{dir, path.Join(dir, "in")} {
		if r, err := fsutil.OpenDirInTreeNoLinks(tree, rel); errors.Is(err, fsutil.ErrSymlink) {
			return rel
		} else if err == nil {
			r.Close()
		}
	}
	return ""
}
