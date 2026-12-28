package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/stevegeek/lever/internal/fsutil"
	"gopkg.in/yaml.v3"
)

// templates_dir: templates a deploy writes. The directory sits at the
// instance root and outside the mounted tree, so only the host user writes
// it; each *.yaml file in it holds one template, as an entry of `templates:`
// does. The files join the config at load, so everything that checks
// lever.yaml checks them too, and a bad file fails the load (an apply, a up)
// by name before anything is changed. Template names and prefixes must be
// unique across lever.yaml and the directory (validateTemplates). A file's
// instructions_file is relative to the instance root, as in lever.yaml.

// Bounds on the directory.
const (
	// MaxTemplateFiles bounds how many files one templates_dir holds.
	MaxTemplateFiles = 100
	// MaxTemplateFileBytes bounds one template file.
	MaxTemplateFileBytes = 64 << 10
)

// loadTemplatesDir appends the templates of a.TemplatesDir to a.Templates.
// realTree is the tree, links resolved: the directory must not be in it.
func (a *App) loadTemplatesDir(realTree string) error {
	if a.TemplatesDir == "" {
		return nil
	}
	if !confinedRel(a.TemplatesDir) {
		return fmt.Errorf("config: templates_dir %q must be a relative path inside the instance root (no \"..\", not absolute)", a.TemplatesDir)
	}
	dir := filepath.Join(a.dir, a.TemplatesDir)
	// The directory itself is no link: a link would let the files be read
	// from wherever it points.
	fi, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("config: templates_dir %q: %w", a.TemplatesDir, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("config: templates_dir %q is not a directory (a link to one is refused too)", a.TemplatesDir)
	}
	real, err := resolveExisting(dir)
	if err != nil {
		return fmt.Errorf("config: templates_dir %q: %w", a.TemplatesDir, err)
	}
	inside, err := insideTreeByIdentity(realTree, real)
	if err != nil {
		return errCannotPlace("templates_dir", dir, err)
	}
	if inside {
		return fmt.Errorf("config: templates_dir %q is inside the mounted tree (%s); agents can write there, and these files decide what an agent is — keep it at the instance root", a.TemplatesDir, a.Tree)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("config: templates_dir %q: %w", a.TemplatesDir, err)
	}
	var names []string
	for _, e := range entries {
		n := e.Name()
		// A dotfile (an editor's swap file, a deploy's temporary) is not a
		// template; any other name that is not *.yaml is refused, so a typo
		// cannot leave a template silently out.
		if strings.HasPrefix(n, ".") {
			continue
		}
		if !strings.HasSuffix(n, ".yaml") {
			return fmt.Errorf("config: templates_dir %q: %q is not a *.yaml file; a template file ends in .yaml (a name starting with a dot is skipped)", a.TemplatesDir, n)
		}
		names = append(names, n)
	}
	slices.Sort(names)
	if len(names) > MaxTemplateFiles {
		return fmt.Errorf("config: templates_dir %q holds %d files; at most %d", a.TemplatesDir, len(names), MaxTemplateFiles)
	}
	for _, n := range names {
		path := filepath.Join(dir, n)
		who := fmt.Sprintf("templates_dir %q: %s", a.TemplatesDir, n)
		li, err := os.Lstat(path)
		if err != nil {
			return fmt.Errorf("config: %s: %w", who, err)
		}
		if !li.Mode().IsRegular() {
			return fmt.Errorf("config: %s is not a regular file (a link is refused)", who)
		}
		b, err := fsutil.ReadRegularFile(path, MaxTemplateFileBytes)
		if err != nil {
			return fmt.Errorf("config: %s: %w", who, err)
		}
		var doc yaml.Node
		if yaml.Unmarshal(b, &doc) == nil && len(doc.Content) > 0 {
			if err := refuseLLMAuth(filepath.Join(a.TemplatesDir, n)+": ", doc.Content[0]); err != nil {
				return err
			}
		}
		var t Template
		dec := yaml.NewDecoder(bytes.NewReader(b))
		dec.KnownFields(true)
		if err := dec.Decode(&t); err != nil {
			if errors.Is(err, io.EOF) {
				return fmt.Errorf("config: %s is empty: it holds one template", who)
			}
			return fmt.Errorf("config: %s: %w", who, err)
		}
		// One template a file: a second document is refused, not ignored.
		var extra yaml.Node
		if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
			return fmt.Errorf("config: %s holds more than one YAML document; one template a file", who)
		}
		a.Templates = append(a.Templates, t)
	}
	return nil
}
