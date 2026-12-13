package config

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/stevegeek/lever/internal/scion/layout"
)

// scionConfigDir is scion's in-tree project configuration directory. scion
// reads templates, harness-configs and settings from it ahead of the global
// tier (layout.ProjectTierEntries), in the commands lever runs on the tree
// (scion init, hub link, config get) and at any agent start of its broker,
// so whoever writes it steers scion. lever's runtime always mounts it
// read-only over the manager's /workspace (podmanrt) and no other agent
// mounts the tree root, so no lever-declared mount may name it.
const scionConfigDir = layout.ProjectMarker

// inScionConfig reports whether any component of the tree-relative path rel
// is scion's configuration directory. Case-folded, for case-insensitive
// hosts; strings.EqualFold also folds the Unicode letters that fold onto
// ASCII ones (U+017F onto s).
func inScionConfig(rel string) bool {
	return slices.ContainsFunc(strings.Split(filepath.ToSlash(rel), "/"), func(part string) bool {
		return strings.EqualFold(part, scionConfigDir)
	})
}

// validateScionConfigFence refuses every tree path lever mounts into an agent
// (or pins in the manager) that is, or lies inside, scion's configuration
// directory: a read-write mount of it anywhere but under the manager's
// built-in read-only one would let that agent rewrite the project tier.
func (a *App) validateScionConfigFence() error {
	const why = "scion's project configuration directory, which scion reads templates and settings from; no agent may mount it"
	for _, d := range a.AgentDirs() {
		if inScionConfig(d.Dir) {
			return fmt.Errorf("config: %s is or lies inside %s, %s; move it", d, scionConfigDir, why)
		}
	}
	for _, e := range a.Manager.ReadOnly {
		if inScionConfig(e) {
			// A read_only entry is also pinned read-write at each ancestor.
			return fmt.Errorf("config: manager.read_only entry %q is or lies inside %s, %s (lever already mounts it read-only in the manager); remove the entry", e, scionConfigDir, why)
		}
	}
	for _, s := range a.SharedFolders {
		if inScionConfig(s.Path) {
			return fmt.Errorf("config: shared_folders %q is or lies inside %s, %s; keep shared folders out of it", s.Path, scionConfigDir, why)
		}
	}
	return nil
}

// maxTierNames bounds the names a refusal lists from a tier directory.
const maxTierNames = 3

// CheckScionProjectTier refuses an in-tree scion project tier that holds
// anything: lever writes nothing there and the manager always has it
// read-only, so content there came from the host or a restored backup, and
// scion would prefer it to lever's own templates and settings in the next
// command lever runs on the tree. apply checks it before every step that
// runs scion and before every manager start, and the broker before each
// scion suspend or delete (the move off scion, an orphan purge). lever
// refuses rather than deletes: it cannot tell an operator's file from a
// planted one, and the delete would not be undoable.
//
// present reports whether the tree has a .scion entry at all. A regular file
// there is the retired one-file marker, which holds no tier. Nothing is
// followed: a symbolic link at .scion or at a tier entry is refused (scion
// refuses a linked .scion too).
func (a *App) CheckScionProjectTier() (present bool, err error) {
	dir := filepath.Join(a.Tree, scionConfigDir)
	fi, err := os.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("config: scion project configuration: %w", err)
	case fi.Mode()&os.ModeSymlink != 0:
		return true, fmt.Errorf("config: %s is a symbolic link; scion refuses one there and lever does not follow it. Replace it with the real directory", dir)
	case fi.Mode().IsRegular():
		return true, nil
	case !fi.IsDir():
		return true, fmt.Errorf("config: %s is neither a directory nor a file; remove it", dir)
	}
	for _, name := range layout.ProjectTierEntries {
		p := filepath.Join(dir, name)
		fi, err := os.Lstat(p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err != nil:
			return true, fmt.Errorf("config: scion project configuration: %w", err)
		case fi.IsDir() && slices.Contains(layout.ProjectTierEmptyDirs, name):
			names, err := dirNamesNoFollow(p, fi, maxTierNames+1)
			if err != nil {
				return true, fmt.Errorf("config: scion project configuration: %w", err)
			}
			if len(names) == 0 {
				continue
			}
			list := make([]string, 0, maxTierNames+1)
			for i, n := range names {
				if i == maxTierNames {
					list = append(list, "and more")
					break
				}
				list = append(list, fmt.Sprintf("%q", n))
			}
			return true, tierRefusal(p, "holds "+strings.Join(list, ", "))
		default:
			return true, tierRefusal(p, "exists")
		}
	}
	return true, nil
}

func tierRefusal(p, what string) error {
	return fmt.Errorf("config: %s %s: scion reads it as the project's configuration, ahead of lever's own templates and settings. lever puts nothing there and the manager has it read-only, so it came from the host, a restored backup or a manager started by an older lever without that mount; lever does not delete it for you. Move it out of the tree, then run the command again", p, what)
}

// dirNamesNoFollow lists up to n names of the directory p, which Lstat gave
// as fi, refusing a directory swapped for something else after the Lstat.
func dirNamesNoFollow(p string, fi fs.FileInfo, n int) ([]string, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	got, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(fi, got) {
		return nil, fmt.Errorf("%s changed while lever read it", p)
	}
	names, err := f.Readdirnames(n)
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return names, err
}
