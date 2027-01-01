package broker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/stevegeek/lever/v2/internal/fsutil"
)

// A spawn's input (--input NAME) is a directory directly under the
// template's input_root, a host directory outside the tree the operator
// declares. The broker copies it into the new workspace as InputDir, and the
// runtime binds that copy over itself read-only at every start, so a resume
// sees what the spawn gave. The operator's directory is only ever read:
// destroy and archive act on the copy.
//
// What lies there may come from anywhere (a checkout of someone's branch),
// so the copy runs nothing on it (no git) and follows no link:
//
//   - the name is one plain path component, opened as a real directory;
//   - each directory is entered through a handle checked to be what its
//     parent listed, and each file opened with no link followed, so a path
//     swapped meanwhile is refused and nothing outside the input is read;
//   - a symbolic link is written as a link, and only when it is relative and
//     stays inside the input; any other link, a device, a FIFO or a socket
//     refuses the input;
//   - the whole is held to inputLimits, never cut short;
//   - the copy is its owner's only (InputDir is 0700), and no file or
//     directory in it is open to more than its source, or writable by others.

// InputDir is where a spawned agent finds its input, in its workspace.
const InputDir = "input"

// inputNameRE is one path component: no separator, no leading dot or dash.
var inputNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// ValidInputName reports whether s may be a spawn's --input.
func ValidInputName(s string) bool { return inputNameRE.MatchString(s) }

// inputLimits bound one input. maxDepth also bounds the open directories.
type inputLimits struct {
	maxBytes   int64
	maxEntries int
	maxDepth   int
	// freeEvery is how many bytes are copied between two looks at the free
	// space.
	freeEvery int64
}

var defaultInputLimits = inputLimits{maxBytes: 2 << 30, maxEntries: 100_000, maxDepth: 64, freeEvery: 64 << 20}

// inputTimeout bounds the check and the copy together with the spawn's ctx.
const inputTimeout = 5 * time.Minute

// beforeInputOpen is a test seam: it runs between the look at an entry of an
// input and its open.
var beforeInputOpen = func(name string) {}

// errInputRefused wraps every reason an input is refused.
var errInputRefused = errors.New("the input was refused")

func inputRefused(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errInputRefused, fmt.Sprintf(format, args...))
}

// spawnInput is an input checked whole and held open from the check to the
// copy, so the copy is of the directory that was checked.
type spawnInput struct {
	dir  *os.Root
	room func(need int64) error
}

func (in *spawnInput) close() {
	if in != nil {
		in.dir.Close()
	}
}

// checkInputName refuses what needs no look at the disk to refuse.
func checkInputName(root, name string) error {
	if root == "" {
		return inputRefused("the template takes no input (it sets no input_root)")
	}
	if !ValidInputName(name) {
		return inputRefused("the name is not a plain directory name")
	}
	return nil
}

// refuseInput answers an input error, what it left behind in tail: bad-input
// for a refused input, which the same spawn would meet again, and
// runtime-error for the host's own trouble. Only the first one's text is the
// input's and safe to send.
func (b *Broker) refuseInput(w http.ResponseWriter, err error, tail string) {
	switch {
	case errors.Is(err, errInputRefused):
		refuse(w, ReasonBadInput, err.Error()+"; "+tail, http.StatusBadRequest)
	case errors.Is(err, errInputNoRoom):
		refuse(w, ReasonRuntimeError, "the host has too little free space to copy the input; "+tail, http.StatusInsufficientStorage)
	default:
		refuse(w, ReasonRuntimeError, "runtime error: the input could not be copied; "+tail, http.StatusInternalServerError)
	}
}

// errInputNoRoom: a copy would leave the tree's disk less than
// archiveStopFree.
var errInputNoRoom = errors.New("too little free space for the input")

// inputRoom fails unless the tree's disk has need bytes beside the
// floor.
func (b *Broker) inputRoom(need int64) error {
	free, err := freeBytes(b.tree)
	if err != nil {
		return fmt.Errorf("reading the free space: %w", err)
	}
	if free < archiveStopFree+uint64(need) {
		return errInputNoRoom
	}
	return nil
}

// openInput opens and checks the directory name under root. Nothing is
// written. Errors that wrap errInputRefused hold no path but the input's
// own.
func (b *Broker) openInput(ctx context.Context, root, name string) (*spawnInput, error) {
	if err := checkInputName(root, name); err != nil {
		return nil, err
	}
	// The config load refused a root in the tree or around it; it may have
	// been replaced since.
	for _, p := range [][2]string{{root, b.tree}, {b.tree, root}} {
		if in, err := fsutil.InsideByIdentity(p[0], p[1]); err != nil || in {
			return nil, inputRefused("the template's input_root and the tree overlap, or cannot be told apart")
		}
	}
	parent, err := os.OpenRoot(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, inputRefused("the template's input_root is not there")
	}
	if err != nil {
		return nil, fmt.Errorf("opening input_root: %w", err)
	}
	defer parent.Close()
	dir, err := openInputDir(parent, name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, inputRefused("there is no input %s", name)
		}
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, inputTimeout)
	defer cancel()
	total, err := copyInput(ctx, dir, nil, defaultInputLimits, nil)
	if err == nil {
		err = b.inputRoom(total)
	}
	if err != nil {
		dir.Close()
		return nil, err
	}
	return &spawnInput{dir: dir, room: b.inputRoom}, nil
}

// copyTo writes the input into the new workspace ws as InputDir, which must
// not be there yet.
func (in *spawnInput) copyTo(ctx context.Context, ws *os.Root) error {
	if err := ws.Mkdir(InputDir, 0o700); err != nil {
		return err
	}
	dst, err := openInputDir(ws, InputDir)
	if err != nil {
		return err
	}
	defer dst.Close()
	ctx, cancel := context.WithTimeout(ctx, inputTimeout)
	defer cancel()
	_, err = copyInput(ctx, in.dir, dst, defaultInputLimits, func() error { return in.room(0) })
	return err
}

// openInputDir opens the directory name of parent, refusing a link and
// anything swapped in meanwhile.
func openInputDir(parent *os.Root, name string) (*os.Root, error) {
	fi, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, inputRefused("%q is not a directory", name)
	}
	beforeInputOpen(name)
	dir, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	if st, err := dir.Stat("."); err != nil || !os.SameFile(st, fi) {
		dir.Close()
		return nil, inputRefused("%q changed while it was read", name)
	}
	return dir, nil
}

// copyInput copies src into dst, or with dst nil only checks it, and
// returns the bytes it takes: its files' and inputEntryCost for each entry.
// Other spawns copy at the same time, so roomLeft (nil: never) is asked when
// the copy starts and again every freeEvery of them.
func copyInput(ctx context.Context, src, dst *os.Root, lim inputLimits, roomLeft func() error) (int64, error) {
	var total, files, asked int64
	entries := 0
	if roomLeft != nil {
		if err := roomLeft(); err != nil {
			return 0, err
		}
	}
	grow := func(n int64) error {
		if total += n; roomLeft == nil || total-asked < lim.freeEvery {
			return nil
		}
		asked = total
		return roomLeft()
	}
	var walk func(src, dst *os.Root, rel string, depth int) error
	one := func(src, dst *os.Root, name, rel string, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if entries++; entries > lim.maxEntries {
			return inputRefused("it has more than %d entries", lim.maxEntries)
		}
		if err := grow(inputEntryCost); err != nil {
			return err
		}
		fi, err := src.Lstat(name)
		if err != nil {
			return err
		}
		switch {
		case fi.IsDir():
			if depth >= lim.maxDepth {
				return inputRefused("it is nested more than %d deep", lim.maxDepth)
			}
			sub, err := openInputDir(src, name)
			if err != nil {
				return err
			}
			defer sub.Close()
			var out *os.Root
			if dst != nil {
				if err := dst.Mkdir(name, 0o700|fi.Mode()&0o055); err != nil {
					return err
				}
				if out, err = openInputDir(dst, name); err != nil {
					return err
				}
				defer out.Close()
			}
			return walk(sub, out, rel, depth+1)
		case fi.Mode()&fs.ModeSymlink != 0:
			target, err := src.Readlink(name)
			if err != nil {
				return err
			}
			if !linkStaysInside(rel, target) {
				return inputRefused("%q is a link that may lead out of it", rel)
			}
			if dst != nil {
				return dst.Symlink(target, name)
			}
			return nil
		case !fi.Mode().IsRegular():
			return inputRefused("%q is not a file, a directory or a link", rel)
		}
		if fi.Size() > lim.maxBytes-files {
			return inputRefused("it is larger than %d bytes", lim.maxBytes)
		}
		files += fi.Size()
		if err := copyInputFile(src, dst, name, rel, fi, grow); err != nil {
			return err
		}
		return nil
	}
	walk = func(src, dst *os.Root, rel string, depth int) error {
		d, err := src.Open(".")
		if err != nil {
			return err
		}
		defer d.Close()
		for {
			ents, err := d.ReadDir(archiveReadBatch)
			for _, e := range ents {
				if err := one(src, dst, e.Name(), path.Join(rel, e.Name()), depth); err != nil {
					return err
				}
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
		}
	}
	err := walk(src, dst, "", 0)
	if dst == nil && errors.Is(err, fs.ErrPermission) {
		err = inputRefused("part of it cannot be read")
	}
	return total, err
}

// inputEntryCost is what one entry is taken to cost on disk beside its
// bytes, so that many small files count.
const inputEntryCost = 4 << 10

// copyInputFile copies one regular file listed as fi, exclusively, and tells
// grow of its bytes. With dst nil it only opens it, so a file the broker
// cannot read is refused by the check.
func copyInputFile(src, dst *os.Root, name, rel string, fi fs.FileInfo, grow func(int64) error) error {
	beforeInputOpen(name)
	f, err := src.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || !os.SameFile(st, fi) {
		return inputRefused("%q changed while it was read", rel)
	}
	if dst == nil {
		return grow(fi.Size())
	}
	out, err := dst.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600|st.Mode()&0o155)
	if err != nil {
		return err
	}
	// One byte past its size tells a file that grew.
	n, err := io.Copy(growWriter{out, grow}, io.LimitReader(f, fi.Size()+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && n != fi.Size() {
		err = inputRefused("%q changed while it was read", rel)
	}
	return err
}

// growWriter writes to w and tells grow of every write first.
type growWriter struct {
	w    io.Writer
	grow func(int64) error
}

func (g growWriter) Write(p []byte) (int, error) {
	if err := g.grow(int64(len(p))); err != nil {
		return 0, err
	}
	return g.w.Write(p)
}

// linkStaysInside reports whether the link at rel (input-relative) with this
// target stays in the input. The target may climb only at its front: a ".."
// after another component would be resolved from wherever that component's
// own link leads.
func linkStaysInside(rel, target string) bool {
	if target == "" || path.IsAbs(target) || path.Clean(target) != strings.TrimSuffix(target, "/") {
		return false
	}
	to := path.Join(path.Dir(rel), target)
	return to != ".." && !strings.HasPrefix(to, "../")
}
