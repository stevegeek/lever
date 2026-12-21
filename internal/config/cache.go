package config

import (
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/stevegeek/lever/internal/chatfiles"
	"github.com/stevegeek/lever/internal/fsutil"
	"github.com/stevegeek/lever/internal/state"
)

// TemplateCache is one templates[].cache entry: a tree directory that every
// instance of the template, agent or command run, mounts read-only at Path.
// Only trusted code on the host fills it; no agent can write it. The manager
// sees it read-only too, like a manager.read_only entry (ManagerTreeMounts),
// and no agent's dir may overlap it, or that agent would write it through
// its own read-write mount.
type TemplateCache struct {
	// Host is the directory, tree-relative (an absolute path inside the
	// tree is made tree-relative at load). It is spelt like a shared_folders
	// path.
	Host string `yaml:"host"`
	// Path is where an instance mounts it: CacheMountRoot/<name>.
	Path string `yaml:"path"`
}

// CacheMountRoot holds every cache mount in an instance's container.
const CacheMountRoot = "/cache"

// CacheMounts is t's cache plan, each mount read-only.
func (t Template) CacheMounts() []SharedMount {
	out := make([]SharedMount, 0, len(t.Cache))
	for _, c := range t.Cache {
		out = append(out, SharedMount{Name: path.Base(c.Path), Rel: cleanRel(c.Host), Target: c.Path, ReadOnly: true})
	}
	return out
}

// AnyTemplateCache reports whether some template has a cache.
func (a *App) AnyTemplateCache() bool {
	return slices.ContainsFunc(a.Templates, func(t Template) bool { return len(t.Cache) > 0 })
}

// templateCacheDirs is every template's cache dir, cleaned, each once.
func (a *App) templateCacheDirs() []string {
	var out []string
	for _, t := range a.Templates {
		for _, c := range t.Cache {
			if rel := cleanRel(c.Host); !slices.Contains(out, rel) {
				out = append(out, rel)
			}
		}
	}
	return out
}

// relCacheHosts makes each absolute cache host tree-relative. tree is the
// tree as configured and realTree with its links resolved; a host under
// either is accepted. Anything else is left for validateTemplateCaches.
func (a *App) relCacheHosts(realTree string) error {
	for i := range a.Templates {
		t := &a.Templates[i]
		for j := range t.Cache {
			h := t.Cache[j].Host
			if !filepath.IsAbs(h) {
				continue
			}
			rel := ""
			for _, root := range []string{a.Tree, realTree} {
				if r, err := filepath.Rel(root, filepath.Clean(h)); err == nil && filepath.IsLocal(r) {
					rel = r
					break
				}
			}
			if rel == "" {
				return fmt.Errorf("config: template %q cache host %q is outside the tree (%s); a cache must be a directory in the tree, which is all the VM sees", t.Name, h, a.Tree)
			}
			t.Cache[j].Host = filepath.ToSlash(rel)
		}
	}
	return nil
}

// validateTemplateCaches checks every templates[].cache entry's shape; the
// host reads are checkTemplateCacheHosts' and PrepareManagerReadOnlyHost's.
// A cache dir must be disjoint from every agent's dir (a workspace mounts
// read-write), from every shared folder and manager.read_only entry, and
// from every other template's cache dir unless it is the same one. Every
// comparison folds case for case-insensitive hosts.
func (a *App) validateTemplateCaches() error {
	type entry struct{ who, host string }
	var seen []entry
	for _, t := range a.Templates {
		who := fmt.Sprintf("template %q", t.Name)
		paths := map[string]string{}
		for i, c := range t.Cache {
			h := c.Host
			if h == "" {
				return fmt.Errorf("config: %s cache entry %d has no host", who, i)
			}
			if filepath.IsAbs(h) || filepath.Clean(h) != h || h == "." || slices.Contains(strings.Split(filepath.ToSlash(h), "/"), "..") {
				return fmt.Errorf("config: %s cache host %q must be a clean path inside the tree, relative to it or absolute below it (no \"./\" or trailing slash, no \"..\", not the tree itself)", who, h)
			}
			if strings.ContainsAny(h, readOnlyForbiddenChars) {
				return fmt.Errorf("config: %s cache host %q must not contain any of %q (the runtime splits mount options on : and , and a shell would expand $VAR and ~)", who, h, readOnlyForbiddenChars)
			}
			if !isASCII(h) {
				return fmt.Errorf("config: %s cache host %q must be ASCII — APFS treats the composed and decomposed spellings of an accented name as one directory, so a non-ASCII path can have a second spelling that every comparison here misses", who, h)
			}
			name, ok := strings.CutPrefix(c.Path, CacheMountRoot+"/")
			if !ok || !sharedNameRE.MatchString(name) {
				return fmt.Errorf("config: %s cache %q: path %q must be %s/<name>, the name matching %s", who, h, c.Path, CacheMountRoot, sharedNameRE)
			}
			if prev, ok := paths[c.Path]; ok {
				return fmt.Errorf("config: %s cache %q and %q both mount at %s; give each its own path", who, prev, h, c.Path)
			}
			paths[c.Path] = h
			for _, part := range strings.Split(filepath.ToSlash(h), "/") {
				for _, host := range []string{".lever", state.DirName, chatfiles.Dir} {
					if strings.EqualFold(part, host) {
						return fmt.Errorf("config: %s cache %q is or lies inside %s, a directory lever writes for the host; keep caches out of it", who, h, part)
					}
				}
			}
			for _, d := range a.AgentDirs() {
				if fsutil.RelOverlapFold(d.Dir, h) {
					return fmt.Errorf("config: %s cache %q overlaps %s — the agent mounts its dir read-write, so it could write the cache, or read another agent's workspace through it; move the cache out of every agent's dir", who, h, d)
				}
			}
			for _, s := range a.SharedFolders {
				if fsutil.RelOverlapFold(s.Path, h) {
					return fmt.Errorf("config: %s cache %q overlaps shared_folders %q, which its writers mount read-write; keep the cache apart from every shared folder", who, h, s.Path)
				}
			}
			for _, e := range a.Manager.ReadOnly {
				if fsutil.RelOverlapFold(e, h) {
					return fmt.Errorf("config: %s cache %q overlaps manager.read_only %q; list the directory in one of them only", who, h, e)
				}
			}
			for _, o := range seen {
				same := strings.EqualFold(o.host, h)
				switch {
				case same && o.who == who:
					return fmt.Errorf("config: %s lists cache %q twice", who, h)
				case same && o.host != h:
					return fmt.Errorf("config: %s cache %q and %s cache %q differ only in case; spell the directory the same way", who, h, o.who, o.host)
				case !same && fsutil.RelOverlapFold(o.host, h):
					return fmt.Errorf("config: %s cache %q and %s cache %q overlap — one contains the other; use the same directory or separate ones", who, h, o.who, o.host)
				}
			}
			seen = append(seen, entry{who, h})
		}
	}
	return nil
}

// checkTemplateCacheHosts refuses, at load, a cache dir reached through a
// symbolic link or that is not a directory, and one that is, holds or lies
// in the state directory, compared by identity. A missing one is allowed
// here: the manager's create and every instance's start refuse it, with the
// fix (PrepareManagerReadOnlyHost, the broker's mount-time check).
func (a *App) checkTemplateCacheHosts() error {
	st := state.ForConfig(a.InstanceDir()).Dir
	for _, t := range a.Templates {
		for _, c := range t.Cache {
			bad := func(format string, args ...any) error {
				return fmt.Errorf("config: template %q cache %q %s", t.Name, c.Host, fmt.Sprintf(format, args...))
			}
			if err := walkNoSymlink(a.Tree, c.Host, true); err != nil {
				return bad("%v", err)
			}
			dir := filepath.Join(a.Tree, filepath.FromSlash(c.Host))
			for _, p := range [][2]string{{dir, st}, {st, dir}} {
				in, err := fsutil.InsideByIdentity(p[0], p[1])
				if err != nil {
					return bad("cannot be placed against the state directory (%v), and lever refuses what it cannot check", err)
				}
				if in {
					return bad("overlaps the state directory %s; keep caches apart from it", st)
				}
			}
		}
	}
	return nil
}

// PrepareTemplateCachesHost requires each cache dir to be a real directory
// reached through no symbolic link: the guest resolves a mount source
// through links, and the tree is agent-writable. As for a shared folder the
// contents are not walked for links: one resolves in the reading container,
// where it reaches only what that container already sees.
func (a *App) PrepareTemplateCachesHost() error {
	for _, t := range a.Templates {
		for _, c := range t.Cache {
			if err := walkNoSymlink(a.Tree, c.Host, false); err != nil {
				return fmt.Errorf("config: template %q cache %q: %w (create it as a real directory in the tree, and fill it from the host, before starting lever)", t.Name, c.Host, err)
			}
		}
	}
	return nil
}

// CheckTemplateCacheLinks is CheckSharedFolderLinks for the cache dirs: a
// file with a hard link outside its cache could be edited through that name
// by an agent that can write it.
func (a *App) CheckTemplateCacheLinks() error {
	for _, rel := range a.templateCacheDirs() {
		if err := refuseOutsideHardLinks(filepath.Join(a.Tree, filepath.FromSlash(rel))); err != nil {
			return fmt.Errorf("config: template cache %q: %w", rel, err)
		}
	}
	return nil
}
