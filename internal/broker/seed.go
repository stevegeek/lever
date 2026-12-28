package broker

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// Seeding a restored agent's workspace from an archive. The archive holds
// what a destroyed agent wrote, so it is read as hostile, by these rules:
//
//   - only directories, regular files and, with seedOpts.Links, symbolic
//     links that stay inside (seedLinks) are written; other links, devices,
//     FIFOs and anything else are skipped (and counted);
//   - every link is made after the last file and directory, only where
//     nothing else is, so nothing is ever written through one;
//   - every name must be a clean relative path: absolute names, ".." and
//     "." components, empty components and over-long names refuse the whole
//     archive;
//   - each name appears once, compared without case (two names a
//     case-insensitive host would merge refuse the archive), names are valid
//     UTF-8, and nothing lies beneath a regular file;
//   - the whole is held to seedLimits (bytes, entries, depth), and a passed
//     limit refuses the archive, never cuts it short; the decompressed
//     stream, tar headers included, is bounded too, and stops when ctx
//     ends;
//   - modes keep the owner's execute bit only (0644 or 0755): no setuid,
//     setgid or sticky bit, no owner;
//   - everything is written through an os.Root on the new agent's own
//     directory, the one spawn just created, each file created exclusively
//     with no link followed at its leaf, so nothing outside it is reached;
//   - the archive is checked whole (seedCheck) before any name is drawn, and
//     checked again as it is written.

// seedLimits bound what a restore writes into the tree.
type seedLimits struct {
	MaxBytes   int64
	MaxEntries int
	MaxDepth   int
}

// defaultSeedLimits match what destroy archives (archiveMaxBytes and
// archiveMaxFiles; a file may lie one level below the deepest directory),
// so every archive destroy wrote can be restored.
var defaultSeedLimits = seedLimits{MaxBytes: archiveMaxBytes, MaxEntries: archiveMaxFiles, MaxDepth: archiveMaxDepth + 1}

// seedMaxNameBytes bounds the names a check holds in memory (each is kept
// to refuse duplicates).
const seedMaxNameBytes = 128 << 20

// seedMaxTrailer bounds what may follow a tar's end in the gzip stream.
const seedMaxTrailer = 1 << 20

// errSeedRefused wraps every reason an archive is refused.
var errSeedRefused = errors.New("the archive was refused")

func seedRefused(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errSeedRefused, fmt.Sprintf(format, args...))
}

// seedStats is what a check or a seed found.
type seedStats struct {
	Files   int
	Dirs    int
	Links   int
	Skipped int
	Bytes   int64
	// Newest is the .jsonl file with the latest modification time (a
	// conversation's transcript): agent-written, sanitize before showing.
	Newest     string
	NewestTime time.Time
}

// seedOpts says where and what a seed writes.
type seedOpts struct {
	// Prefix is the workspace-relative directory the entries go under ("":
	// the workspace itself). Lever's own constant, never archive text.
	Prefix string
	// Skip reports names (archive-relative) to pass over: the template's
	// skill, which spawn already wrote, and lever's own transcript folder.
	Skip   func(name string) bool
	Limits seedLimits
	// Links keeps the symbolic links that stay inside (seedLinks); false
	// skips every one.
	Links bool
}

// seedCheck reads the gzip tar src whole and refuses it as seedTar would,
// writing nothing.
func seedCheck(ctx context.Context, src io.Reader, o seedOpts) (seedStats, error) {
	return seedTar(ctx, src, nil, o)
}

// seedTar reads the gzip tar src and, with dir set, writes its directories
// and regular files, then its links, under dir/o.Prefix. With dir nil it
// only checks.
func seedTar(ctx context.Context, src io.Reader, dir *os.Root, o seedOpts) (seedStats, error) {
	var st seedStats
	if o.Limits.MaxBytes <= 0 {
		o.Limits = defaultSeedLimits
	}
	lim := o.Limits
	zr, err := gzip.NewReader(src)
	if err != nil {
		return st, seedRefused("not a gzip stream: %v", err)
	}
	zr.Multistream(false)
	// Tar headers (PAX and long names, up to 1 MiB each) and the data of
	// skipped entries all come out of the decompressor: bound it whole.
	budget := lim.MaxBytes + int64(lim.MaxEntries)*(64<<10) + seedMaxTrailer
	tr := tar.NewReader(&seedReader{ctx: ctx, r: zr, left: budget})
	seen := map[string]bool{}
	files := map[string]bool{}
	parents := map[string]bool{}
	var links []seedLink
	var skippedBytes, nameBytes, linkBytes int64
	entries := 0
	if dir != nil && o.Prefix != "" {
		if err := dir.MkdirAll(o.Prefix, 0o755); err != nil {
			return st, err
		}
	}
	for {
		if err := ctx.Err(); err != nil {
			return st, err
		}
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return st, seedRefused("reading the archive: %v", err)
		}
		if entries++; entries > lim.MaxEntries {
			return st, seedRefused("more than %d entries", lim.MaxEntries)
		}
		name, keep, err := seedName(h.Name, lim.MaxDepth)
		if err != nil {
			return st, err
		}
		if !keep {
			continue
		}
		switch h.Typeflag {
		case tar.TypeDir, tar.TypeReg, tar.TypeRegA: //nolint:staticcheck // TypeRegA is what old tars write
		default:
			// Links (but for those kept for the end), devices, FIFOs: never
			// written. Their data, if any, still passes through the
			// decompressor, so it counts.
			if h.Size < 0 || h.Size > lim.MaxBytes || skippedBytes+h.Size > lim.MaxBytes {
				return st, seedRefused("more than %d bytes in all", lim.MaxBytes)
			}
			skippedBytes += h.Size
			if h.Typeflag == tar.TypeSymlink && o.Links && o.keepsLink(name, h.Linkname) {
				// Past the cap links are skipped, not refused: an archive whose
				// files fit can always be restored.
				if n := int64(len(name) + len(h.Linkname)); linkBytes+n <= seedMaxNameBytes {
					linkBytes += n
					links = append(links, seedLink{name, h.Linkname})
					continue
				}
			}
			st.Skipped++
			continue
		}
		if !utf8.ValidString(name) {
			return st, seedRefused("an entry name is not valid UTF-8")
		}
		// Keyed without case: on a case-insensitive host (macOS) "a" and
		// "A" are one file, and the second would fail mid-seed.
		key := foldName(name)
		if seen[key] {
			return st, seedRefused("%q appears twice (names are compared without case)", name)
		}
		if nameBytes += int64(len(name)); nameBytes > seedMaxNameBytes {
			return st, seedRefused("more than %d MiB of names", seedMaxNameBytes>>20)
		}
		seen[key] = true
		if h.Typeflag != tar.TypeDir && parents[key] {
			return st, seedRefused("%q is a file, and an earlier entry lies beneath it", name)
		}
		for p := path.Dir(key); p != "."; p = path.Dir(p) {
			if files[p] {
				return st, seedRefused("%q lies beneath the file %q", name, p)
			}
			if !parents[p] {
				if len(parents) >= lim.MaxEntries {
					return st, seedRefused("more than %d folders", lim.MaxEntries)
				}
				parents[p] = true
			}
		}
		skip := o.Skip != nil && o.Skip(name)
		if h.Typeflag == tar.TypeDir {
			st.Dirs++
			if dir != nil && !skip {
				if err := dir.MkdirAll(path.Join(o.Prefix, name), 0o755); err != nil {
					return st, fmt.Errorf("%s: %w", name, err)
				}
			}
			continue
		}
		if h.Size < 0 || st.Bytes+h.Size > lim.MaxBytes || st.Bytes+h.Size+skippedBytes > lim.MaxBytes {
			return st, seedRefused("more than %d bytes in all", lim.MaxBytes)
		}
		files[key] = true
		st.Bytes += h.Size
		if skip {
			st.Skipped++
			continue
		}
		st.Files++
		mtime := h.ModTime
		if strings.HasSuffix(name, ".jsonl") && (st.Newest == "" || mtime.After(st.NewestTime)) {
			st.Newest, st.NewestTime = name, mtime
		}
		if dir == nil {
			if _, err := io.CopyN(io.Discard, tr, h.Size); err != nil {
				return st, seedRefused("%q: %v", name, err)
			}
			continue
		}
		if err := seedFile(dir, path.Join(o.Prefix, name), h, tr); err != nil {
			return st, fmt.Errorf("%s: %w", name, err)
		}
	}
	// gzip checks its CRC and length only at the stream's end: read on, so a
	// damaged archive is refused rather than half seeded.
	if n, err := io.Copy(io.Discard, io.LimitReader(zr, seedMaxTrailer+1)); err != nil {
		return st, seedRefused("reading the archive: %v", err)
	} else if n > seedMaxTrailer {
		return st, seedRefused("more than %d bytes after the end of the archive", seedMaxTrailer)
	}
	err = seedLinks(ctx, dir, o, links, seen, files, parents, &st)
	return st, err
}

// seedLink is a symbolic link kept until every file is written.
type seedLink struct{ name, target string }

// seedMaxTarget bounds a link's target: macOS takes no longer one.
const seedMaxTarget = 1023

// foldName is name for a comparison without case: through upper case, as a
// case-insensitive host also reads "\u017f" as "s".
func foldName(name string) string { return strings.ToLower(strings.ToUpper(name)) }

// keepsLink reports whether the link name -> target may be written. The
// target is relative and climbs only at its front (linkStaysInside), and
// where it leads, read from the link's own directory, is inside the
// workspace, not its top, and not a path Skip leaves out.
//
// This holds for the resolved target too, through any chain of links. A
// link's own directory is a real one (seedLinks), so the climb is over real
// directories; the rest only descends, and a link met on the way leads
// again to a place this check passed. No chain reaches lever's own paths:
// only the folders above them hold them, and a link to one of those, or to
// the top, is not kept.
func (o seedOpts) keepsLink(name, target string) bool {
	if len(target) > seedMaxTarget || strings.ContainsRune(target, 0) || !utf8.ValidString(target) || !utf8.ValidString(name) {
		return false
	}
	// "./x" is "x", as ln -s often writes it.
	if !linkStaysInside(name, strings.TrimPrefix(target, "./")) {
		return false
	}
	to := path.Join(path.Dir(name), target)
	return to != "." && (o.Skip == nil || !o.Skip(name) && !o.Skip(to))
}

// seedLinks makes the links, once all else is written. One whose name is
// taken, has an entry beneath it, or lies beneath a file is skipped. With
// dir set, every link's folder is made before the first link, and Symlink
// replaces nothing, so no link's folder is ever another link.
func seedLinks(ctx context.Context, dir *os.Root, o seedOpts, links []seedLink, seen, files, parents map[string]bool, st *seedStats) error {
	for _, l := range links {
		for p := path.Dir(foldName(l.name)); p != "." && !parents[p]; p = path.Dir(p) {
			if len(parents) >= o.Limits.MaxEntries {
				return seedRefused("more than %d folders", o.Limits.MaxEntries)
			}
			parents[p] = true
		}
	}
	taken := func(key string) bool {
		if seen[key] || parents[key] {
			return true
		}
		for p := path.Dir(key); p != "."; p = path.Dir(p) {
			if files[p] {
				return true
			}
		}
		return false
	}
	kept := links[:0]
	for _, l := range links {
		key := foldName(l.name)
		if taken(key) {
			st.Skipped++
			continue
		}
		seen[key] = true
		kept = append(kept, l)
	}
	if dir == nil {
		st.Links = len(kept)
		return nil
	}
	for _, l := range kept {
		if d := path.Dir(l.name); d != "." {
			if err := dir.MkdirAll(path.Join(o.Prefix, d), 0o755); err != nil {
				return fmt.Errorf("%s: %w", l.name, err)
			}
		}
	}
	for _, l := range kept {
		if err := ctx.Err(); err != nil {
			return err
		}
		switch err := dir.Symlink(l.target, path.Join(o.Prefix, l.name)); {
		case errors.Is(err, fs.ErrExist):
			st.Skipped++ // the host merged two names foldName keeps apart
		case err != nil:
			return fmt.Errorf("%s: %w", l.name, err)
		default:
			st.Links++
		}
	}
	return nil
}

// seedReader bounds and cancels the decompressed stream.
type seedReader struct {
	ctx  context.Context
	r    io.Reader
	left int64
}

func (s *seedReader) Read(p []byte) (int, error) {
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	if s.left <= 0 {
		return 0, seedRefused("the archive decompresses to more than its limits allow")
	}
	if int64(len(p)) > s.left {
		p = p[:s.left]
	}
	n, err := s.r.Read(p)
	s.left -= int64(n)
	return n, err
}

// seedFile writes one regular file, exclusively, with no link at its leaf.
func seedFile(dir *os.Root, p string, h *tar.Header, r io.Reader) error {
	if d := path.Dir(p); d != "." {
		if err := dir.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	mode := fs.FileMode(0o644)
	if h.Mode&0o100 != 0 {
		mode = 0o755
	}
	f, err := dir.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, mode)
	if err != nil {
		return err
	}
	n, err := io.CopyN(f, r, h.Size)
	if err != nil {
		f.Close()
		return seedRefused("read %d of %d bytes: %v", n, h.Size, err)
	}
	if err := f.Close(); err != nil {
		return err
	}
	// The modification time decides which transcript is newest; a failure
	// to keep it changes nothing else.
	if !h.ModTime.IsZero() {
		_ = dir.Chtimes(p, h.ModTime, h.ModTime)
	}
	return nil
}

// seedName checks an entry's name. keep is false for the top directory
// itself.
func seedName(raw string, maxDepth int) (string, bool, error) {
	name := strings.TrimSuffix(raw, "/")
	name = strings.TrimPrefix(name, "./")
	if raw == "./" || raw == "." {
		return "", false, nil // the top directory itself, as tar -C dir . writes it
	}
	switch {
	case name == "" || name == "." || len(name) > 4096:
		return "", false, seedRefused("an entry name is empty, \".\" or longer than 4096 bytes")
	case strings.HasPrefix(name, "/"):
		return "", false, seedRefused("%q is absolute", raw)
	case strings.ContainsRune(name, 0):
		return "", false, seedRefused("an entry name holds a NUL")
	case path.Clean(name) != name:
		return "", false, seedRefused("%q is not a clean path", raw)
	}
	parts := strings.Split(name, "/")
	if len(parts) > maxDepth {
		return "", false, seedRefused("%q is nested deeper than %d", raw, maxDepth)
	}
	for _, p := range parts {
		if p == "" || p == "." || p == ".." || len(p) > 255 {
			return "", false, seedRefused("%q has an empty, dot, dot-dot or over-long component", raw)
		}
	}
	return name, true, nil
}
