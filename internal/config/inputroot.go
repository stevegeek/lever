package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/stevegeek/lever/v2/internal/fsutil"
	"github.com/stevegeek/lever/v2/internal/state"
)

// checkInputRoots refuses a templates[].input_root that holds, or lies in,
// something no agent may read (the instance's config and state, a secret
// the config names, the operator's home) or that an agent can write (the
// tree: it could then offer itself any input). The broker copies a named
// directory below it into a new agent's workspace. raw is each template's
// value as written. Everything is compared by identity, through links.
func (a *App) checkInputRoots(raw []string) error {
	type root struct{ who, path string }
	var roots []root
	for i, t := range a.Templates {
		if t.InputRoot == "" {
			continue
		}
		who := fmt.Sprintf("templates[%s].input_root", t.Name)
		bad := func(format string, args ...any) error {
			return fmt.Errorf("config: %s %q %s", who, t.InputRoot, fmt.Sprintf(format, args...))
		}
		if slices.Contains(strings.Split(filepath.ToSlash(raw[i]), "/"), "..") {
			return bad("has a \"..\" component: write it without one")
		}
		if fi, err := os.Stat(t.InputRoot); err == nil && !fi.IsDir() {
			return bad("is not a directory")
		}
		inside := func(inner, outer string) (bool, error) {
			in, err := fsutil.InsideByIdentity(inner, outer)
			if err != nil {
				return true, bad("cannot be placed (%v), and lever refuses what it cannot check", err)
			}
			return in, nil
		}
		// The paths it may not lie in.
		for _, p := range []struct{ path, what string }{
			{a.Tree, "lies in the mounted tree: an agent could write its own input"},
			{state.ForConfig(a.InstanceDir()).Dir, "lies in the state directory"},
		} {
			if in, err := inside(t.InputRoot, p.path); err != nil {
				return err
			} else if in {
				return bad("%s; use a directory of its own", p.what)
			}
		}
		// The paths it may not hold.
		holds := []struct{ path, what string }{
			{a.InstanceDir(), "the instance directory, with lever.yaml and the state directory"},
			{a.Tree, "the mounted tree"},
		}
		if home, err := os.UserHomeDir(); err == nil {
			holds = append(holds, struct{ path, what string }{home, "your home directory"})
		}
		for _, p := range a.hostPaths() {
			if p.kind != hostProgram && p.kind != hostProgramOutside {
				holds = append(holds, struct{ path, what string }{p.path, p.key})
			}
		}
		for _, p := range holds {
			if in, err := inside(p.path, t.InputRoot); err != nil {
				return err
			} else if in {
				return bad("holds %s (%s), which an agent's input must never reach; use a directory of its own", p.what, p.path)
			}
		}
		for _, o := range roots {
			ab, err := inside(t.InputRoot, o.path)
			if err != nil {
				return err
			}
			ba, err := inside(o.path, t.InputRoot)
			if err != nil {
				return err
			}
			if ab != ba {
				return bad("and %s %q overlap: one holds the other, so one template could name the other's inputs; use the same directory or separate ones", o.who, o.path)
			}
		}
		roots = append(roots, root{who, t.InputRoot})
	}
	return nil
}
