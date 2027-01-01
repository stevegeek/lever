package apply

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/imagebuild"
	"github.com/stevegeek/lever/v2/internal/progress"
)

// BuildRequest is one image build: the recipe resolved at config load.
type BuildRequest struct {
	Ref           string            // the name the image is built under
	Base          string            // the base image, passed as the BASE build argument
	Dir           string            // the context, a host directory
	Containerfile string            // a file of the context
	Args          map[string]string // the recipe's build arguments
	Digest        string            // the context's digest the name was made from
}

// buildImageTimeout bounds one build: a recipe downloads packages.
const buildImageTimeout = 45 * time.Minute

// buildLogKeep bounds the log kept of a build: its end, where a failure is.
const buildLogKeep = 256 << 10

// BuildLogPath is where the output of template's last build is kept.
func BuildLogPath(dir, template string) string {
	return filepath.Join(dir, template+".log")
}

// runBuildImage builds a template's image unless the jail holds it already:
// the name is a hash of the recipe, the base and this Lever, so an image
// under it is the image these inputs make. A failed build fails the step, and
// its output is kept. After a build, the older built images of the template
// that no agent record names are removed.
func runBuildImage(ctx context.Context, s Step, d Deps, app *config.App) error {
	if d.BuildImage == nil || d.ImageHeld == nil {
		return fmt.Errorf("build-image: this run cannot build images in the jail")
	}
	t, ok := app.TemplateByName(s.Template)
	if !ok || t.ImageBuild == nil || t.ImageBuild.Ref != s.Target {
		return fmt.Errorf("build-image: template %q no longer names this recipe", s.Template)
	}
	rep := progress.From(ctx)
	if d.ImageHeld(ctx, s.Target) {
		rep.Note("already built")
		return nil
	}
	b := t.ImageBuild
	rep.Detail("building " + s.Template + "'s image from " + b.Context + " (packages download: this can take minutes)")
	bctx, cancel := context.WithTimeout(ctx, buildImageTimeout)
	defer cancel()
	out, err := d.BuildImage(bctx, BuildRequest{Ref: s.Target, Base: b.Base, Dir: b.Dir, Containerfile: b.EffectiveContainerfile(), Args: b.Args, Digest: b.Digest})
	logPath := keepBuildLog(d, s.Template, s.Target, out, err)
	if d.PruneImages != nil && ctx.Err() == nil {
		// Layers a failed build leaves, and the untagged copy of a rebuilt one.
		_ = d.PruneImages(ctx)
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		hint := ""
		if logPath != "" {
			hint = " (the build's output is in " + logPath + ")"
		}
		return fmt.Errorf("build-image: template %s: the image build failed%s: %s", s.Template, hint, firstLine(err.Error()))
	}
	rep.Note("built")
	collectBuiltImages(ctx, d, s.Template, s.Target)
	if d.WarmImage != nil {
		warmImage(ctx, s.Target, d)
	}
	return ctx.Err()
}

// keepBuildLog writes the output of a build to <BuildLogDir>/<template>.log
// (0600, its last buildLogKeep bytes), with the error at the end; a build that
// worked leaves a log that says so. A failure to write it is not the build's.
func keepBuildLog(d Deps, template, ref, out string, buildErr error) string {
	if d.BuildLogDir == "" {
		return ""
	}
	if len(out) > buildLogKeep {
		out = "[earlier output dropped]\n" + out[len(out)-buildLogKeep:]
	}
	tail := "\n== build ok: " + ref + " ==\n"
	if buildErr != nil {
		tail = "\n== build failed: " + ref + ": " + firstLine(buildErr.Error()) + " ==\n"
	}
	if err := os.MkdirAll(d.BuildLogDir, 0o700); err != nil {
		return ""
	}
	p := BuildLogPath(d.BuildLogDir, template)
	if err := os.WriteFile(p, []byte(out+tail), 0o600); err != nil {
		return ""
	}
	return p
}

// collectBuiltImages removes the template's built images other than keep that
// no agent record names. A removal that fails (an image a container still
// holds) is left for the next build; it never fails the step.
func collectBuiltImages(ctx context.Context, d Deps, template, keep string) {
	if d.ListBuiltImages == nil || d.RemoveImage == nil || d.UsedImages == nil {
		return
	}
	used, err := d.UsedImages()
	if err != nil {
		// Without the records nothing is known to be unused.
		d.Log("build-image: not removing older images of %s: the agent records could not be read: %v", template, err)
		return
	}
	held, err := d.ListBuiltImages(ctx, imagebuild.Repo(template))
	if err != nil {
		d.Log("build-image: could not list the older images of %s: %v", template, err)
		return
	}
	inUse := map[string]bool{keep: true}
	for _, u := range used {
		inUse[u] = true
	}
	for _, ref := range held {
		if inUse[ref] || !strings.HasPrefix(ref, imagebuild.Repo(template)+":") {
			continue
		}
		if err := d.RemoveImage(ctx, ref); err != nil && !errors.Is(err, context.Canceled) {
			d.Log("build-image: could not remove %s: %v", ref, err)
		}
	}
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
