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
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/stevegeek/lever/internal/fsutil"
)

// A spawned agent's workspace is <tree>/<dir_root>/<name>. The tree is
// agent-writable (the manager mounts all of it) and the broker acts there
// as the operator, so every step below reaches the directory with no
// symbolic link on its path, through an os.Root held open, and checks it is
// the directory spawn created (its device and inode, kept in the record).

// errDirSwapped: the workspace is not the directory spawn created.
var errDirSwapped = errors.New("the workspace is not the directory spawn created (replaced, moved or a link)")

// errDirIdentityChanged: the workspace has the inode spawn recorded, but
// the record's device number no longer matches. A record from before 2.0.0
// alpha.3 holds st_dev, which btrfs draws again at every mount, so a host
// reboot changes it (T2033). It is refused like a swap until the operator
// checks it and runs `lever agent rebind`.
var errDirIdentityChanged = errors.New("the workspace has the inode spawn recorded but its device number changed, as a host reboot on btrfs does; if it is the agent's own directory, run `lever agent rebind`")

// dirIdentity is the identity spawn records for the directory name in
// parent, whose Lstat is fi: "fs:<f_fsid>:<ino>", or "dev:<st_dev>:<ino>"
// on a filesystem with no f_fsid. Unlike st_dev, f_fsid survives a reboot.
func dirIdentity(parent *os.Root, name string, fi fs.FileInfo) (string, error) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return "", errors.New("no inode information")
	}
	f, err := parent.OpenFile(name, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if fst, err := f.Stat(); err != nil || !os.SameFile(fst, fi) {
		return "", errDirSwapped
	}
	fsid, err := fsutil.FSID(f)
	if err != nil {
		return "", err
	}
	if fsid == 0 {
		return fmt.Sprintf("dev:%d:%d", st.Dev, st.Ino), nil
	}
	return fmt.Sprintf("fs:%016x:%d", fsid, st.Ino), nil
}

// legacyDirIdentity is the "dev:ino" records held before alpha.3.
func legacyDirIdentity(fi fs.FileInfo) string {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%d:%d", st.Dev, st.Ino)
}

// isLegacyDirID: id is a pre-alpha.3 "dev:ino".
func isLegacyDirID(id string) bool {
	return !strings.HasPrefix(id, "fs:") && !strings.HasPrefix(id, "dev:")
}

// dirIDInode is the inode an identity of either form records.
func dirIDInode(id string) (uint64, bool) {
	i := strings.LastIndexByte(id, ':')
	if i < 0 {
		return 0, false
	}
	n, err := strconv.ParseUint(id[i+1:], 10, 64)
	return n, err == nil
}

func splitAgentDir(rel string) (root, name string) {
	root, name = path.Split(path.Clean(rel))
	return strings.TrimSuffix(root, "/"), name
}

// createAgentDir creates the new agent's workspace, exclusively: the name is
// fresh, so an entry already there was planted and refuses the spawn. The
// files are written through a handle on the directory just made, each
// created exclusively, so nothing outside it is reached whatever is
// swapped meanwhile. It returns the directory's identity.
func (b *Broker) createAgentDir(rel string, files map[string][]byte) (string, error) {
	if b.tree == "" {
		return "", errors.New("no instance tree is wired")
	}
	root, name := splitAgentDir(rel)
	parent, err := fsutil.MkdirInTreeNoLinks(b.tree, root, 0o755)
	if err != nil {
		return "", fmt.Errorf("dir_root %s: %w", root, err)
	}
	defer parent.Close()
	if err := parent.Mkdir(name, 0o755); err != nil {
		return "", fmt.Errorf("creating %s: %w", rel, err)
	}
	fi, err := parent.Lstat(name)
	if err != nil {
		return "", err
	}
	if fi.Mode()&fs.ModeSymlink != 0 || !fi.IsDir() {
		return "", fmt.Errorf("%s: %w", rel, errDirSwapped)
	}
	dir, err := parent.OpenRoot(name)
	if err != nil {
		return "", err
	}
	defer dir.Close()
	if st, err := dir.Stat("."); err != nil || !os.SameFile(st, fi) {
		return "", fmt.Errorf("%s: %w", rel, errDirSwapped)
	}
	for p, data := range files {
		if err := writeNewFile(dir, p, data); err != nil {
			// The directory is the one just made: remove it through its
			// own handle, as destroy would.
			if rerr := removeAgentDir(parent, dir, name); rerr != nil {
				err = fmt.Errorf("%w (and removing it: %v)", err, rerr)
			}
			return "", fmt.Errorf("%s/%s: %w", rel, p, err)
		}
	}
	return dirIdentity(parent, name, fi)
}

// writeNewFile creates p (and its parents) inside dir, exclusively and
// with no link at its leaf.
func writeNewFile(dir *os.Root, p string, data []byte) error {
	if d := path.Dir(p); d != "." {
		if err := dir.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	f, err := dir.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// openAgentDir opens the workspace of rec as an os.Root, refusing anything
// but the directory spawn created. The caller closes both.
func (b *Broker) openAgentDir(rec AgentRecord) (parent, dir *os.Root, err error) {
	if b.tree == "" {
		return nil, nil, errors.New("no instance tree is wired")
	}
	root, name := splitAgentDir(rec.Dir)
	if name == "" || rec.DirID == "" {
		return nil, nil, fmt.Errorf("%s: %w", rec.Dir, errDirSwapped)
	}
	parent, err = fsutil.OpenDirInTreeNoLinks(b.tree, root)
	if err != nil {
		return nil, nil, err
	}
	fi, err := parent.Lstat(name)
	if err != nil {
		parent.Close()
		return nil, nil, err
	}
	if fi.Mode()&fs.ModeSymlink != 0 || !fi.IsDir() {
		parent.Close()
		return nil, nil, fmt.Errorf("%s: %w", rec.Dir, errDirSwapped)
	}
	if err := b.checkDirIdentity(rec, parent, name, fi); err != nil {
		parent.Close()
		return nil, nil, fmt.Errorf("%s: %w", rec.Dir, err)
	}
	dir, err = parent.OpenRoot(name)
	if err != nil {
		parent.Close()
		return nil, nil, err
	}
	if st, err := dir.Stat("."); err != nil || !os.SameFile(st, fi) {
		dir.Close()
		parent.Close()
		return nil, nil, fmt.Errorf("%s: %w", rec.Dir, errDirSwapped)
	}
	return parent, dir, nil
}

// checkDirIdentity checks that fi, the Lstat of name in parent, is the
// directory rec's spawn created. A record of the pre-alpha.3 form that still
// matches is rewritten in the new form, which a reboot does not change.
func (b *Broker) checkDirIdentity(rec AgentRecord, parent *os.Root, name string, fi fs.FileInfo) error {
	id, err := dirIdentity(parent, name, fi)
	switch {
	case err != nil:
		return fmt.Errorf("%w: %w", errDirSwapped, err)
	case id == rec.DirID:
		return nil
	case isLegacyDirID(rec.DirID) && legacyDirIdentity(fi) == rec.DirID:
		if _, uerr := b.workers.update(rec.Name, func(r *AgentRecord) {
			if r.DirID == rec.DirID {
				r.DirID = id
			}
		}); uerr != nil {
			b.audit("agent", "broker", "error", rec.Name+": recording its workspace identity in the new form: "+uerr.Error())
		}
		return nil
	}
	if want, ok := dirIDInode(rec.DirID); ok {
		if got, ok := dirIDInode(id); ok && got == want && isLegacyDirID(rec.DirID) {
			return errDirIdentityChanged
		}
	}
	return errDirSwapped
}

// Archive limits: past any, the archive is refused and the workspace kept.
const (
	archiveMaxBytes = 8 << 30
	archiveMaxFiles = 200_000
	archiveTimeout  = 15 * time.Minute
	// archiveMaxDepth bounds nesting: each level holds an open directory.
	archiveMaxDepth = 256
	// archiveReadBatch is how many entries of a directory are read at once.
	archiveReadBatch = 256
	// An archive starts only with archiveMinFree free where it is written,
	// and stops (keeping the workspace) once less than archiveStopFree is
	// left, checked every archiveFreeEvery bytes read: a spawner that fills
	// workspaces and destroys them cannot fill the host's disk.
	archiveMinFree   = 2 << 30
	archiveStopFree  = 1 << 30
	archiveFreeEvery = 256 << 20
)

// freeBytes is fsutil.FreeBytes, a seam for tests.
var freeBytes = fsutil.FreeBytes

var errArchiveLimit = errors.New("the workspace is past the archive limits")

// archiveDir writes dir as a gzip tar to out. Links are stored as links,
// never followed; only regular files are read, each opened with no link at
// its leaf and checked against the walk's Lstat; FIFOs, devices and sockets
// are skipped. The walk descends only into what its own Lstat found to be a
// directory, through a handle checked to be that directory, so an entry
// swapped meanwhile is never archived as a link with files "under" it.
// Directories are read in batches, so a huge one is refused at the entry
// limit, not read whole first.
func archiveDir(ctx context.Context, dir *os.Root, out io.Writer) (files int, skipped int, err error) {
	return archiveDirFree(ctx, dir, out, nil)
}

// archiveDirFree is archiveDir that also asks roomLeft every
// archiveFreeEvery bytes read (nil: never).
func archiveDirFree(ctx context.Context, dir *os.Root, out io.Writer, roomLeft func() error) (files int, skipped int, err error) {
	ctx, cancel := context.WithTimeout(ctx, archiveTimeout)
	defer cancel()
	gz := gzip.NewWriter(out)
	tw := tar.NewWriter(gz)
	var total int64
	var walk func(p string, depth int) error
	visit := func(p string, depth int) error {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		fi, err := dir.Lstat(p)
		if err != nil {
			return err
		}
		if files++; files > archiveMaxFiles {
			return fmt.Errorf("%w (more than %d entries)", errArchiveLimit, archiveMaxFiles)
		}
		switch {
		case fi.IsDir():
			if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: p + "/", Mode: int64(fi.Mode().Perm()), ModTime: fi.ModTime()}); err != nil {
				return err
			}
			if depth >= archiveMaxDepth {
				return fmt.Errorf("%w (nested more than %d deep)", errArchiveLimit, archiveMaxDepth)
			}
			return walk(p, depth+1)
		case fi.Mode()&fs.ModeSymlink != 0:
			target, err := dir.Readlink(p)
			if err != nil {
				return err
			}
			return tw.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: p, Linkname: target, Mode: 0o777, ModTime: fi.ModTime()})
		case fi.Mode().IsRegular():
		default:
			skipped++
			return nil
		}
		before := total
		if total += fi.Size(); total > archiveMaxBytes {
			return fmt.Errorf("%w (more than %d GiB)", errArchiveLimit, archiveMaxBytes>>30)
		}
		if roomLeft != nil && total/archiveFreeEvery != before/archiveFreeEvery {
			if err := roomLeft(); err != nil {
				return err
			}
		}
		f, err := dir.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return err
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return err
		}
		if !st.Mode().IsRegular() || !os.SameFile(st, fi) {
			return fmt.Errorf("%s changed while it was archived", p)
		}
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: p, Size: st.Size(), Mode: int64(st.Mode().Perm()), ModTime: st.ModTime()}); err != nil {
			return err
		}
		// A file that grows meanwhile is cut at its size in the header.
		n, err := io.Copy(tw, io.LimitReader(f, st.Size()))
		if err != nil {
			return err
		}
		if n < st.Size() {
			return fmt.Errorf("%s shrank while it was archived", p)
		}
		return nil
	}
	walk = func(p string, depth int) error {
		want, err := dir.Lstat(p)
		if err != nil {
			return err
		}
		d, err := dir.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
		if err != nil {
			return err
		}
		defer d.Close()
		if st, err := d.Stat(); err != nil || !st.IsDir() || !os.SameFile(st, want) {
			return fmt.Errorf("%s changed while it was archived", p)
		}
		for {
			ents, err := d.ReadDir(archiveReadBatch)
			for _, e := range ents {
				child := e.Name()
				if p != "." {
					child = p + "/" + e.Name()
				}
				if verr := visit(child, depth); verr != nil {
					return verr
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
	if err := walk(".", 0); err != nil {
		return files, skipped, err
	}
	if err := tw.Close(); err != nil {
		return files, skipped, err
	}
	return files, skipped, gz.Close()
}

// archiveAgentDir packs rec's workspace into its archive directory as
// <name>/workspace.tar.gz (0600, created exclusively, synced) and returns
// its path.
func (b *Broker) archiveAgentDir(ctx context.Context, dir *os.Root, rec AgentRecord) (string, error) {
	adir, err := b.agentArchiveDir(rec.Name, true)
	if err != nil {
		return "", err
	}
	roomLeft := func(floor uint64) error {
		free, err := freeBytes(b.archiveDir)
		if err != nil {
			return fmt.Errorf("reading the free space for the archive: %w", err)
		}
		if free < floor {
			return fmt.Errorf("%w (less than %d GiB free in %s)", errArchiveLimit, floor>>30, b.archiveDir)
		}
		return nil
	}
	if err := roomLeft(archiveMinFree); err != nil {
		return "", err
	}
	dst := path.Join(adir, archiveWorkspaceFile)
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return "", err
	}
	_, _, err = archiveDirFree(ctx, dir, f, func() error { return roomLeft(archiveStopFree) })
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(dst)
		return "", err
	}
	return dst, nil
}

// removeAgentDir empties the opened workspace through its own handle, so
// nothing outside it is reached whatever is renamed meanwhile, then removes
// the empty directory from its parent.
func removeAgentDir(parent, dir *os.Root, name string) error {
	// In batches, from the top each time (removing shifts what a read
	// returns), so a huge directory is never read whole. Bounded: entries
	// that keep coming back (a writer still at work) fail the removal.
	for round := 0; ; round++ {
		if round > archiveMaxFiles/archiveReadBatch+2 {
			return errors.New("the workspace kept filling while it was removed")
		}
		d, err := dir.Open(".")
		if err != nil {
			return err
		}
		ents, err := d.ReadDir(archiveReadBatch)
		d.Close()
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if len(ents) == 0 {
			break
		}
		for _, e := range ents {
			if err := dir.RemoveAll(e.Name()); err != nil {
				return err
			}
		}
	}
	return parent.Remove(name)
}
