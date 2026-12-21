package broker

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/stevegeek/lever/internal/fsutil"
)

// cacheMountRoot mirrors config.CacheMountRoot (no config import).
const cacheMountRoot = "/cache"

// ErrCacheDir refuses a start or resume of a template's agent or run whose
// cache dir is missing on the host, reached through a symbolic link, or
// overlaps a directory an agent mounts read-write.
var ErrCacheDir = errors.New("template cache is missing, reached through a symbolic link, or overlaps an agent's dir")

// verifyCacheSources is the mount-time check of spec's cache dirs, on top of
// config validation: each must be a real directory under the tree, reached
// through no symlink (the tree is agent-writable and the guest resolves a
// bind source through links), mounted read-only, and clear of every
// workspace and template dir_root the broker knows, which agents mount
// read-write.
func (b *Broker) verifyCacheSources(spec WorkerSpec) error {
	if len(spec.Cache) == 0 {
		return nil
	}
	if b.tree == "" {
		return fmt.Errorf("no tree is wired to check the cache dirs of %s: %w", spec.Name, ErrCacheDir)
	}
	var writable []string
	for _, n := range b.workers.names() {
		if s, ok := b.workers.get(n); ok {
			writable = append(writable, s.WorkspaceSubdir)
		}
	}
	for _, t := range b.workers.templateList() {
		writable = append(writable, t.DirRoot)
	}
	writable = append(writable, spec.WorkspaceSubdir)
	for _, m := range spec.Cache {
		if !m.Volume.ReadOnly {
			return fmt.Errorf("cache %q would be mounted read-write: %w", m.Rel, ErrCacheDir)
		}
		for _, w := range writable {
			if w != "" && fsutil.RelOverlapFold(w, m.Rel) {
				return fmt.Errorf("cache %q overlaps %q, which an agent mounts read-write: %w", m.Rel, w, ErrCacheDir)
			}
		}
		if err := refuseEscapingDir(b.tree, filepath.FromSlash(m.Rel), true); err != nil {
			return fmt.Errorf("cache %q: %v: %w", m.Rel, err, ErrCacheDir)
		}
		fi, err := os.Lstat(filepath.Join(b.tree, filepath.FromSlash(m.Rel)))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("cache %q does not exist on the host: %w", m.Rel, ErrCacheDir)
			}
			return fmt.Errorf("cache %q: %v: %w", m.Rel, err, ErrCacheDir)
		}
		if !fi.IsDir() {
			return fmt.Errorf("cache %q is not a directory: %w", m.Rel, ErrCacheDir)
		}
	}
	return nil
}

// cacheDirText is the refusal for ErrCacheDir.
func cacheDirText(name string) string {
	return "forbidden: a template cache of " + name + " is missing on the host, reached through a symbolic link, or overlaps an agent's dir; the operator creates it as a real directory in the tree, outside every agent's dir, and fills it from the host"
}
