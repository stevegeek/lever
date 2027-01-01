package broker

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/stevegeek/lever/v2/internal/fsutil"
)

// cacheMountRoot mirrors config.CacheMountRoot (no config import).
const cacheMountRoot = "/cache"

// ErrCacheDir refuses a start or resume of a template's agent or run whose
// cache dir is missing on the host, reached through a symbolic link, or
// overlaps a directory an agent mounts read-write.
var ErrCacheDir = errors.New("template cache is missing, reached through a symbolic link, or overlaps an agent's dir")

// cacheDirError is an ErrCacheDir naming the cache and the cause, which the
// refusal gives the caller (cacheDirText); the detail is the audit's.
type cacheDirError struct {
	rel, cause string
	detail     error
}

func (e *cacheDirError) Error() string {
	s := fmt.Sprintf("cache %q %s", e.rel, e.cause)
	if e.detail != nil {
		s += ": " + e.detail.Error()
	}
	return s + ": " + ErrCacheDir.Error()
}

func (e *cacheDirError) Unwrap() error { return ErrCacheDir }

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
		return &cacheDirError{spec.Cache[0].Rel, "cannot be checked: lever has no tree wired", nil}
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
			return &cacheDirError{m.Rel, "would be mounted read-write", nil}
		}
		for _, w := range writable {
			if w != "" && fsutil.RelOverlapFold(w, m.Rel) {
				return &cacheDirError{m.Rel, fmt.Sprintf("overlaps %q, which an agent mounts read-write", w), nil}
			}
		}
		if err := refuseEscapingDir(b.tree, filepath.FromSlash(m.Rel), true); err != nil {
			if errors.Is(err, fsutil.ErrEscapesTree) {
				return &cacheDirError{m.Rel, "is reached through a symbolic link or lies outside the tree", err}
			}
			return &cacheDirError{m.Rel, "cannot be checked on the host", err}
		}
		fi, err := os.Lstat(filepath.Join(b.tree, filepath.FromSlash(m.Rel)))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return &cacheDirError{m.Rel, "does not exist on the host", nil}
		case err != nil:
			return &cacheDirError{m.Rel, "cannot be checked on the host", err}
		case !fi.IsDir():
			return &cacheDirError{m.Rel, "is not a directory", nil}
		}
	}
	return nil
}

// cacheDirText is the refusal for ErrCacheDir: which cache, and why.
func cacheDirText(name string, err error) string {
	what := "a template cache of " + name + " is missing on the host, reached through a symbolic link, or overlaps an agent's dir"
	var ce *cacheDirError
	if errors.As(err, &ce) {
		what = fmt.Sprintf("template cache %q of %s %s", ce.rel, name, ce.cause)
	}
	return "forbidden: " + what + "; the operator creates it as a real directory in the tree, outside every agent's dir, and fills it from the host once the manager holds it read-only"
}
