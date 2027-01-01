// Package imagebuild packs a template's build context and names the image
// built from it. A template may name a recipe (image_build: a directory on
// the host and a Containerfile in it) instead of a prebuilt image: Lever
// builds it in its own VM, on top of the image it ships. The image's tag is
// a hash of everything that goes into it, so the same inputs are the same
// tag, a change is a new one, and an image already in the VM under its tag is
// never built again.
//
// The context is host files the operator wrote, outside the tree where no
// agent can write; it is sent to the VM as a tar this package makes, never
// as a path. The tar is the same bytes every time for the same files, which
// is what the hash is taken over.
package imagebuild

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/stevegeek/lever/v2/internal/fsutil"
)

// Limits of one context. A recipe is a Containerfile and the few files it
// COPYs; anything large belongs in the image's own downloads.
const (
	MaxContextBytes = 64 << 20
	MaxContextFiles = 5000
	MaxContextDepth = 16
	maxNameBytes    = 240
)

// DefaultContainerfile is the file the build reads when the recipe names none.
const DefaultContainerfile = "Containerfile"

// BaseArg is the build argument that carries the base image: the recipe's
// `FROM ${BASE}`. It is fixed; a recipe cannot set it.
const BaseArg = "BASE"

// Registry is the name every built image carries, the one Lever's own images
// run under, so the jail's podman never looks for it on a registry.
const Registry = "lever.local"

var (
	argNameRE = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	// argValueRE and nameRE are the characters a value or a file name may
	// have: the argument reaches the VM as one word of a command line the
	// transport may hand to a shell, so nothing a shell reads is allowed.
	argValueRE = regexp.MustCompile(`^[A-Za-z0-9._:/@=+,-]*$`)
	nameRE     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)
	// MaxArgValueBytes bounds one build argument's value.
	MaxArgValueBytes = 1024
)

// CheckArgs refuses a build argument the config may not carry: a name that is
// not an upper-case identifier, the reserved BASE, or a value that is not
// printable single-line text.
func CheckArgs(args map[string]string) error {
	for k, v := range args {
		if !argNameRE.MatchString(k) {
			return fmt.Errorf("build argument %q is not a name of upper-case letters, digits and underscores", k)
		}
		if k == BaseArg {
			return fmt.Errorf("build argument %s is fixed: it is the base image", BaseArg)
		}
		if len(v) > MaxArgValueBytes || !argValueRE.MatchString(v) {
			return fmt.Errorf("build argument %s: the value is at most %d bytes of letters, digits and . _ : / @ = + , - (it reaches a command line, so nothing else)", k, MaxArgValueBytes)
		}
	}
	return nil
}

// PlainName reports whether s is a file name safe on a command line: letters,
// digits, dots, dashes, underscores and slashes, not starting with a dash.
func PlainName(s string) bool { return len(s) <= 200 && nameRE.MatchString(s) }

// Pack writes the tar of dir to w and returns its size. The tar holds the
// directory's regular files and directories only, in name order, with the
// owner, times and mode normalised (0755 for a directory and an executable
// file, 0644 for the rest), so the same files are the same bytes. A link, a
// device, a socket or a pipe refuses the whole context, as does a name that
// is not plain, or any limit passed.
func Pack(dir string, w io.Writer) (int64, error) {
	fi, err := os.Lstat(dir)
	if err != nil {
		return 0, err
	}
	if !fi.IsDir() {
		return 0, fmt.Errorf("%s is not a directory (a link to one is refused too)", dir)
	}
	type entry struct {
		rel  string
		dir  bool
		exec bool
		size int64
	}
	var entries []entry
	var total int64
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == dir {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if len(rel) > maxNameBytes || !utf8.ValidString(rel) || strings.ContainsFunc(rel, func(r rune) bool { return !unicode.IsPrint(r) }) {
			return fmt.Errorf("the name %q is not plain printable text of at most %d bytes", rel, maxNameBytes)
		}
		if strings.Count(rel, "/") >= MaxContextDepth {
			return fmt.Errorf("%s is more than %d levels deep", rel, MaxContextDepth)
		}
		if len(entries) >= MaxContextFiles {
			return fmt.Errorf("the context holds more than %d files and directories", MaxContextFiles)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case info.IsDir():
			entries = append(entries, entry{rel: rel, dir: true})
		case info.Mode().IsRegular():
			total += info.Size()
			if total > MaxContextBytes {
				return fmt.Errorf("the context is over %d MiB", MaxContextBytes>>20)
			}
			entries = append(entries, entry{rel: rel, exec: info.Mode()&0o111 != 0, size: info.Size()})
		default:
			return fmt.Errorf("%s is a %s: a context holds regular files and directories only", rel, info.Mode().Type())
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].rel < entries[j].rel })
	cw := &countWriter{w: w}
	tw := tar.NewWriter(cw)
	for _, e := range entries {
		h := &tar.Header{Name: e.rel, Format: tar.FormatPAX}
		switch {
		case e.dir:
			h.Typeflag, h.Name, h.Mode = tar.TypeDir, e.rel+"/", 0o755
		default:
			h.Typeflag, h.Size, h.Mode = tar.TypeReg, e.size, 0o644
			if e.exec {
				h.Mode = 0o755
			}
		}
		if err := tw.WriteHeader(h); err != nil {
			return cw.n, err
		}
		if e.dir {
			continue
		}
		// The size the walk saw is the size sent: a file that grew meanwhile
		// is cut at it, one that shrank fails the pack.
		b, err := fsutil.ReadRegularFile(filepath.Join(dir, filepath.FromSlash(e.rel)), e.size)
		if err != nil {
			return cw.n, fmt.Errorf("%s: %w", e.rel, err)
		}
		if int64(len(b)) != e.size {
			return cw.n, fmt.Errorf("%s changed while it was read", e.rel)
		}
		if _, err := tw.Write(b); err != nil {
			return cw.n, err
		}
	}
	if err := tw.Close(); err != nil {
		return cw.n, err
	}
	return cw.n, nil
}

type countWriter struct {
	w io.Writer
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// Digest is the sha256 of Pack(dir): the context's identity.
func Digest(dir string) (string, error) {
	h := sha256.New()
	if _, err := Pack(dir, h); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ErrNoContainerfile: the context has no file of the name the recipe gives.
var ErrNoContainerfile = errors.New("the context has no such Containerfile")

// CheckContainerfile refuses a Containerfile that is not a regular file of
// the context.
func CheckContainerfile(dir, name string) error {
	fi, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(name)))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w: %s", ErrNoContainerfile, name)
		}
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", name)
	}
	return nil
}

// Inputs is everything that makes an image what it is.
type Inputs struct {
	Template      string
	ContextDigest string            // Digest of the context
	Containerfile string            // the file the build reads
	Args          map[string]string // the recipe's arguments
	Base          string            // the base image's name
	BaseIdentity  string            // what tells one build of the base from another (an archive's size and time)
	Version       string            // Lever's version
	JailABI       int
}

// Ref names the image built from in: lever.local/build-<template>:<16 hex>.
// Two inputs that differ in any field have different tags.
func Ref(in Inputs) string {
	h := sha256.New()
	put := func(k, v string) { fmt.Fprintf(h, "%s=%d:%s\n", k, len(v), v) }
	put("template", in.Template)
	put("context", in.ContextDigest)
	put("containerfile", in.Containerfile)
	keys := make([]string, 0, len(in.Args))
	for k := range in.Args {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		put("arg:"+k, in.Args[k])
	}
	put("base", in.Base)
	put("base-identity", in.BaseIdentity)
	put("version", in.Version)
	put("jail-abi", fmt.Sprint(in.JailABI))
	return Registry + "/" + RepoPrefix + in.Template + ":" + hex.EncodeToString(h.Sum(nil))[:16]
}

// RepoPrefix starts the repository of every built image.
const RepoPrefix = "build-"

// Repo is the repository name (without a tag) of template's built images.
func Repo(template string) string { return Registry + "/" + RepoPrefix + template }
