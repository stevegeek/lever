// Package chatfiles is the host side of the files of chat messages: which
// names and types are allowed, where the files an agent receives lie in its
// workspace, and storing them there.
//
// Everything here runs as the operator on the host, in a directory the
// agent can write. So every path goes through fsutil's no-link walk and a
// new file is created O_EXCL. What lever sends or serves is always a
// private copy (Stage), never the tree file itself.
package chatfiles

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/stevegeek/lever/v2/internal/fsutil"
)

const (
	// Dir is lever's directory in every agent's workspace.
	Dir = ".lever-files"
	// Keep is how long a received file stays in the workspace.
	Keep = 30 * 24 * time.Hour
	// MaxNameLen bounds a file name, in bytes (names are ASCII).
	MaxNameLen = 120
	// ContainerWorkspace is where an agent's workspace is mounted in its
	// container (agentrt.ContainerWorkspace; a test pins the two together).
	ContainerWorkspace = "/workspace"
	maxTries           = 10
)

// DefaultExtensions are the file types remote.files accepts when the
// config names none.
var DefaultExtensions = []string{"pdf", "xlsx", "xlsm", "xls", "csv", "docx", "doc", "png", "jpg", "jpeg", "gif", "webp",
	"txt", "md", "json", "html", "zip"}

// MacroExtensions are Office types that can carry macros (VBA): the legacy
// binary formats and the macro-enabled ones. Some are in DefaultExtensions
// on purpose (a workbook with macros is the work); doctor names them.
var MacroExtensions = []string{"doc", "dot", "docm", "dotm", "xls", "xlt", "xla", "xlsm", "xltm", "xlam", "xlsb",
	"ppt", "pot", "pps", "pptm", "potm", "ppsm", "ppam"}

var (
	ErrTooLarge = errors.New("too-large")
	ErrEmpty    = errors.New("empty")
	ErrBadPath  = errors.New("bad-path")
	ErrBusy     = errors.New("busy")
)

// InDir is where the files of message msgID lie in the workspace ws,
// tree-relative ("." is the manager's workspace, the tree). The message is
// named by a hash: its id holds an instance id and is long.
func InDir(ws, msgID string) string {
	h := sha256.Sum256([]byte("lever-files\x00" + msgID))
	return path.Join(ws, Dir, "in", hex.EncodeToString(h[:12]))
}

// SanitizeName reduces a client- or agent-given name to a plain file name of
// at most MaxNameLen bytes from [A-Za-z0-9._ -]: no directory, no hidden
// file, no "." or "..", no leading "-" a shell reads as an option, and no
// Windows device name (the operator may save the file on Windows).
func SanitizeName(raw string) string {
	if i := strings.LastIndexAny(raw, `/\`); i >= 0 {
		raw = raw[i+1:]
	}
	b := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '.', c == '_', c == ' ', c == '-':
			b = append(b, c)
		default:
			b = append(b, '_')
		}
	}
	s := strings.TrimRight(strings.TrimLeft(string(b), " "), ". ")
	if s == "" {
		return "file"
	}
	if s[0] == '.' || s[0] == '-' {
		s = "_" + s[1:]
	}
	s = notDevice(s)
	if len(s) > MaxNameLen {
		ext := path.Ext(s)
		if len(ext) > 16 {
			ext = ""
		}
		// The cut can leave a device name ("con", many spaces, more text).
		// It then dropped a space at least, so there is room for the "_".
		s = notDevice(strings.TrimRight(s[:MaxNameLen-len(ext)], ". ") + ext)
	}
	return s
}

// notDevice is s, after a "_" when Windows would open it as a device.
func notDevice(s string) string {
	if base, _, _ := strings.Cut(s, "."); windowsDevice.MatchString(strings.TrimRight(base, " ")) {
		return "_" + s
	}
	return s
}

// windowsDevice is a base name Windows opens as a device, whatever the
// extension.
var windowsDevice = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[1-9]|lpt[1-9])$`)

// ExtAllowed reports whether name's extension (case-folded) is one of exts.
func ExtAllowed(name string, exts []string) bool {
	ext := Ext(name)
	return ext != "" && path.Ext(name) != name && slices.Contains(exts, ext)
}

// Unique returns names with each one that equals an earlier one, compared
// without case, given a number: two files of one message must not take each
// other's place, also not on a filesystem that folds case.
func Unique(names []string) []string {
	taken := map[string]bool{}
	out := make([]string, len(names))
	for i, n := range names {
		u := n
		for k := 2; taken[strings.ToLower(u)]; k++ {
			u = numbered(n, k)
		}
		taken[strings.ToLower(u)] = true
		out[i] = u
	}
	return out
}

// numbered is name with "-k" before its extension, within MaxNameLen.
func numbered(name string, k int) string {
	ext, tail := path.Ext(name), "-"+strconv.Itoa(k)
	base := strings.TrimSuffix(name, ext)
	if n := MaxNameLen - len(ext) - len(tail); len(base) > n {
		base = base[:max(n, 0)]
	}
	return base + tail + ext
}

// Store writes src, a private copy of size bytes with the SHA-256 sha, as a
// new file in dirRel (0600; missing directories 0700) and returns its
// tree-relative path. Rootless podman keep-id makes the agent's container
// user the host owner, so the agent reads it and no other user does. A
// taken name, a link the agent planted included, is never opened for
// writing: the file is there already when it holds the same bytes (a
// delivery tried again), else the next free name is used.
func Store(tree, dirRel, name string, src io.ReadSeeker, sha string, size int64) (string, error) {
	for k := 1; k <= maxTries; k++ {
		n := name
		if k > 1 {
			n = numbered(name, k)
		}
		rel := path.Join(dirRel, n)
		f, err := fsutil.CreateInTreeNoLinks(tree, rel, 0o700, 0o600)
		if errors.Is(err, fs.ErrExist) {
			if holds(tree, rel, sha, size) {
				return rel, nil
			}
			continue
		}
		if err != nil {
			return "", err
		}
		if _, err = src.Seek(0, io.SeekStart); err == nil {
			_, err = io.Copy(f, src)
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = fsutil.RemoveInTreeNoLinks(tree, rel)
			return "", err
		}
		return rel, nil
	}
	return "", ErrBusy
}

// holds reports whether rel is a regular file, reached with no link, of
// these bytes.
func holds(tree, rel, sha string, size int64) bool {
	f, _, err := fsutil.OpenInTreeNoLinks(tree, rel, size)
	if err != nil {
		return false
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, size+1))
	return err == nil && n == size && hex.EncodeToString(h.Sum(nil)) == sha
}

// inNameRE is a directory InDir names.
var inNameRE = regexp.MustCompile(`^[0-9a-f]{24}$`)

// Sweep removes from the workspace ws the received files of messages whose
// directory did not change since before, and returns how many messages'.
// It enters no link, and removes only what InDir names.
func Sweep(tree, ws string, before time.Time) (int, error) {
	in, err := fsutil.OpenDirInTreeNoLinks(tree, path.Join(ws, Dir, "in"))
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer in.Close()
	d, err := in.Open(".")
	if err != nil {
		return 0, err
	}
	defer d.Close()
	n := 0
	// Bounded: an agent may add entries as fast as they are read.
	for range 4096 {
		ents, err := d.ReadDir(256)
		for _, e := range ents {
			fi, serr := in.Lstat(e.Name())
			if serr != nil || !inNameRE.MatchString(e.Name()) || !fi.IsDir() || !fi.ModTime().Before(before) {
				continue
			}
			if in.RemoveAll(e.Name()) == nil {
				n++
			}
		}
		if errors.Is(err, io.EOF) {
			return n, nil
		}
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

// Stage copies src, at most max bytes, into an unlinked 0600 temp file
// in dir (the system's own when "") and returns it at offset 0 with its sha256 and size.
// Nothing is sent, served or put in an agent's tree before the whole of it
// was read and every limit checked.
func Stage(dir string, src io.Reader, max int64) (*os.File, string, int64, error) {
	tmp, err := os.CreateTemp(dir, "lever-file-*")
	if err != nil {
		return nil, "", 0, fmt.Errorf("%w: %w", ErrStage, err)
	}
	_ = os.Remove(tmp.Name())
	h := sha256.New()
	dst := &hostWriter{w: tmp}
	n, err := io.Copy(io.MultiWriter(dst, h), io.LimitReader(src, max+1))
	switch {
	case dst.err != nil:
		err = fmt.Errorf("%w: %w", ErrStage, dst.err)
	case err == nil && n > max:
		err = ErrTooLarge
	case err == nil:
		if _, serr := tmp.Seek(0, io.SeekStart); serr != nil {
			err = fmt.Errorf("%w: %w", ErrStage, serr)
		}
	}
	if err != nil {
		tmp.Close()
		return nil, "", 0, err
	}
	return tmp, hex.EncodeToString(h.Sum(nil)), n, nil
}

// ErrStage is a host fault while staging (the temp file), as opposed to
// an error reading the body.
var ErrStage = errors.New("staging the file failed")

// hostWriter keeps the first write error, so Stage can tell a host fault
// from a body that could not be read.
type hostWriter struct {
	w   io.Writer
	err error
}

func (h *hostWriter) Write(p []byte) (int, error) {
	n, err := h.w.Write(p)
	if err != nil && h.err == nil {
		h.err = err
	}
	return n, err
}

// OpenOut copies the file an agent of workspace ws names as p into a private
// file in the directory stage (see Stage) and returns it with its name, SHA-256 and size: what is hashed, sent
// and signed is the copy, which the agent cannot change. p is a path in the
// container or relative to the workspace. No link is followed, and the two
// directories lever itself keeps in a tree are refused.
func OpenOut(stage, tree, ws, p string, max int64) (f *os.File, name, sha string, size int64, err error) {
	p = path.Clean(strings.TrimPrefix(p, ContainerWorkspace+"/"))
	if p == "." || strings.ContainsAny(p, "\\\x00") || !filepath.IsLocal(filepath.FromSlash(p)) {
		return nil, "", "", 0, ErrBadPath
	}
	for _, part := range strings.Split(p, "/") {
		if strings.EqualFold(part, ".lever") || strings.EqualFold(part, ".lever-state") {
			return nil, "", "", 0, ErrBadPath
		}
	}
	src, _, err := fsutil.OpenInTreeNoLinks(tree, path.Join(ws, p), max)
	if err != nil {
		return nil, "", "", 0, err
	}
	defer src.Close()
	f, sha, size, err = Stage(stage, src, max)
	if err == nil && size == 0 {
		f.Close()
		f, err = nil, ErrEmpty
	}
	return f, SanitizeName(path.Base(p)), sha, size, err
}

// ContainerPath is where the agent of workspace ws sees the tree-relative
// rel: under /workspace, with ws itself removed.
func ContainerPath(ws, rel string) string {
	if ws != "." {
		rel = strings.TrimPrefix(rel, ws+"/")
	}
	return path.Join(ContainerWorkspace, rel)
}

// The kinds of file the chat page knows, by extension.
const (
	KindImage    = "image"
	KindText     = "text"
	KindMarkdown = "markdown"
	KindCSV      = "csv"
	KindPDF      = "pdf"
	KindPage     = "page"
	KindOther    = "other"
)

// ImageTypes are the image types the page shows, by extension.
var ImageTypes = map[string]string{"png": "image/png", "jpg": "image/jpeg", "jpeg": "image/jpeg", "gif": "image/gif", "webp": "image/webp"}

// Ext is name's extension, lower-case and without the dot.
func Ext(name string) string { return strings.ToLower(strings.TrimPrefix(path.Ext(name), ".")) }

// Kind is the kind of a file, by its name only.
func Kind(name string) string {
	switch ext := Ext(name); ext {
	case "txt", "log", "json", "yaml", "yml", "toml":
		return KindText
	case "md":
		return KindMarkdown
	case "csv":
		return KindCSV
	case "pdf":
		return KindPDF
	case "html", "htm":
		return KindPage
	default:
		if ImageTypes[ext] != "" {
			return KindImage
		}
	}
	return KindOther
}

// outsideRE finds what a page would load from outside itself: a source, a
// stylesheet link, a CSS url() or @import that is no data: address and no
// place in the page.
var outsideRE = regexp.MustCompile(`(?i)(?:\bsrc\s*=\s*["']|<link\b[^>]*\bhref\s*=\s*["']?|\burl\(\s*["']?|@import\s+(?:url\(\s*)?["']?)\s*([^\s"'>);]+)`)

// NeedsOutside reports whether the text of a page seems to load something
// outside the page itself. A plain scan for the sender's help, not a check.
func NeedsOutside(html []byte) bool {
	for _, m := range outsideRE.FindAllSubmatch(html, -1) {
		if v := strings.ToLower(string(m[1])); !strings.HasPrefix(v, "data:") && !strings.HasPrefix(v, "#") && !strings.HasPrefix(v, "blob:") {
			return true
		}
	}
	return false
}
