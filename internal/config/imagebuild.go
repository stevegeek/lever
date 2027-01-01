package config

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/stevegeek/lever/v2/internal/imagebuild"
	"github.com/stevegeek/lever/v2/internal/imageref"
	"github.com/stevegeek/lever/v2/internal/jailabi"
)

// BuildVersion is Lever's version, part of a built image's tag: a release
// builds its recipes again. The host binary sets it.
var BuildVersion = "dev"

// ImageBuild is a template's build recipe: a directory on the host holding a
// Containerfile and the files it COPYs. Lever builds it in its own VM on top
// of the manager's image, which the recipe names as `FROM ${BASE}`, and runs
// the template's agents on the result. Only lever.yaml names a recipe.
type ImageBuild struct {
	// Context is the directory, relative to the instance root and outside
	// the tree (agents can write the tree).
	Context string `yaml:"context"`
	// Containerfile is a file of the context; "Containerfile" when unset.
	Containerfile string `yaml:"containerfile" json:",omitempty"`
	// Args are build arguments, passed with --build-arg. BASE is fixed.
	Args map[string]string `yaml:"args" json:",omitempty"`

	// Dir, Ref and Base are resolved at load, not read from the file: the
	// context's absolute path, the image's name and the base image's.
	Dir  string `yaml:"-" json:"-"`
	Ref  string `yaml:"-" json:"-"`
	Base string `yaml:"-" json:"-"`
	// Digest is the context's digest at load: a build sends only the same bytes.
	Digest string `yaml:"-" json:"-"`
}

// EffectiveContainerfile is the file the build reads.
func (b ImageBuild) EffectiveContainerfile() string {
	if b.Containerfile != "" {
		return b.Containerfile
	}
	return imagebuild.DefaultContainerfile
}

// validateImageBuild checks the recipe's own fields (its files are read at
// resolveImageBuilds).
func (a *App) validateImageBuild(who string, t Template) error {
	b := t.ImageBuild
	if b == nil {
		return nil
	}
	// (Once resolved, Image is the built name: a second Validate is not a clash.)
	if (t.Image != "" && t.Image != b.Ref) || t.ImageTar != "" {
		return fmt.Errorf("config: %s names image_build and image or image_tar: a template's image comes from one of them", who)
	}
	if !confinedRel(b.Context) {
		return fmt.Errorf("config: %s image_build.context %q must be a relative path inside the instance root (no \"..\", not absolute)", who, b.Context)
	}
	if !confinedRel(b.EffectiveContainerfile()) || !imagebuild.PlainName(b.EffectiveContainerfile()) {
		return fmt.Errorf("config: %s image_build.containerfile %q must be a relative path inside the context (no \"..\", not absolute) of letters, digits, dots, dashes, underscores and slashes", who, b.Containerfile)
	}
	if err := imagebuild.CheckArgs(b.Args); err != nil {
		return fmt.Errorf("config: %s image_build.args: %w", who, err)
	}
	return nil
}

// resolveImageBuilds reads each recipe's context and sets the template's
// Image to the name the image is built under. The name is a hash of the
// recipe and everything it is built on (imagebuild.Ref), so it changes when
// and only when one of them does.
func (a *App) resolveImageBuilds(realTree string) error {
	for i := range a.Templates {
		b := a.Templates[i].ImageBuild
		if b == nil {
			continue
		}
		who := fmt.Sprintf("templates[%s].image_build", a.Templates[i].Name)
		dir := filepath.Join(a.dir, b.Context)
		fi, err := os.Lstat(dir)
		if err != nil {
			return fmt.Errorf("config: %s.context %q: %w", who, b.Context, err)
		}
		if !fi.IsDir() {
			return fmt.Errorf("config: %s.context %q is not a directory (a link to one is refused too)", who, b.Context)
		}
		real, err := resolveExisting(dir)
		if err != nil {
			return fmt.Errorf("config: %s.context %q: %w", who, b.Context, err)
		}
		inside, err := insideTreeByIdentity(realTree, real)
		if err != nil {
			return errCannotPlace(who+".context", dir, err)
		}
		if inside {
			return fmt.Errorf("config: %s.context %q is inside the mounted tree (%s); agents can write there, and this is what the agents' image is built from — keep it at the instance root", who, b.Context, a.Tree)
		}
		// A context that holds the tree would pack what the agents wrote.
		holds, err := insideTreeByIdentity(real, realTree)
		if err != nil {
			return errCannotPlace(who+".context", dir, err)
		}
		if holds {
			return fmt.Errorf("config: %s.context %q holds the mounted tree (%s); agents can write there, and this is what the agents' image is built from — use a directory beside the tree, not above it", who, b.Context, a.Tree)
		}
		if err := imagebuild.CheckContainerfile(dir, b.EffectiveContainerfile()); err != nil {
			return fmt.Errorf("config: %s: %w", who, err)
		}
		digest, err := imagebuild.Digest(dir)
		if err != nil {
			return fmt.Errorf("config: %s.context %q: %w", who, b.Context, err)
		}
		base := a.ManagerImage()
		identity := ""
		if tp := a.ManagerImageTarPath(); tp != "" {
			// A rebuilt archive under the same name is another base.
			if st, err := os.Stat(tp); err == nil {
				identity = fmt.Sprintf("%d:%d", st.Size(), st.ModTime().UnixNano())
			}
		}
		b.Dir, b.Base, b.Digest = dir, imageref.Agent(base), digest
		b.Ref = imagebuild.Ref(imagebuild.Inputs{
			Template: a.Templates[i].Name, ContextDigest: digest, Containerfile: b.EffectiveContainerfile(), Args: b.Args,
			Base: base, BaseIdentity: identity, Version: BuildVersion, JailABI: jailabi.JailABI,
		})
		a.Templates[i].Image = b.Ref
	}
	return nil
}
