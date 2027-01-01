package host

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/stevegeek/lever/v2/internal/apply"
	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/podmanrt"
	"github.com/stevegeek/lever/v2/internal/state"
)

// checkTemplateImages is one row for each template that builds its image
// from a recipe (image_build): built, missing (lever start builds it) or
// failed (the last build's log is kept), and the base it is built on. A
// built image that live agents of the template do not run on yet is a
// warning, with the verb that moves them. held reports whether the jail
// holds an image; nil (a backend that cannot) skips the rows.
func checkTemplateImages(ctx context.Context, app *config.App, st state.State, spawned broker.AgentsState, held func(context.Context, string) bool) []checkResult {
	if held == nil {
		return nil
	}
	var rows []checkResult
	images := recordImages(st)
	for _, t := range app.Templates {
		b := t.ImageBuild
		if b == nil {
			continue
		}
		name := "template image " + t.Name
		logPath := apply.BuildLogPath(st.ImageBuildLogs(), t.Name)
		switch {
		case held(ctx, b.Ref):
			// Agents of the template still on an image built from an older recipe.
			var old []string
			for _, a := range spawned.Agents {
				if a.Template == t.Name && a.State != broker.AgentDestroyed && images[a.Name] != "" && images[a.Name] != b.Ref {
					old = append(old, a.Name)
				}
			}
			slices.Sort(old)
			detail := fmt.Sprintf("built: %s, on %s", b.Ref, b.Base)
			if len(old) == 0 {
				rows = append(rows, checkResult{name, true, detail, ""})
				continue
			}
			rows = append(rows, checkResult{name, true,
				fmt.Sprintf("%s; %d agent(s) still run an older image (%s)", detail, len(old), strings.Join(old, ", ")),
				"suspend each, then `lever agent update NAME` and resume it (see Moving a long-lived agent to a new image)"})
		case buildFailed(logPath, b.Ref):
			rows = append(rows, checkResult{name, false,
				fmt.Sprintf("the last build of %s failed; its output is in %s", b.Ref, logPath),
				"fix the recipe in " + b.Context + " (or the network the build needs), then run `lever start`"})
		default:
			rows = append(rows, checkResult{name, false,
				fmt.Sprintf("%s is not built yet (on %s)", b.Ref, b.Base), "run `lever start`: it builds the image"})
		}
	}
	return rows
}

// buildFailed reads the end of a build's log: a failed build says so there.
func buildFailed(path, ref string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return strings.Contains(string(b[max(0, len(b)-512):]), "== build failed: "+ref+":")
}

// recordImages is the image each agent's runtime record runs, by name.
func recordImages(st state.State) map[string]string {
	out := map[string]string{}
	store, err := podmanrt.OpenStore(st.RuntimeAgents(), st.RuntimeLock())
	if err != nil {
		return out
	}
	f, err := store.Load()
	if err != nil {
		return out
	}
	for _, r := range f.Agents {
		out[r.Name] = r.Image
	}
	return out
}
