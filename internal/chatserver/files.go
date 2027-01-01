package chatserver

// The bytes of the files messages name. A file is kept in the store of the
// room's owner, under the room and the instance that put it there:
//
//	files/<room id>/<instance>.<sha256>   one file, its time the last put
//	files/tmp/                            uploads under way, emptied at start
//
// One instance never learns what another stored: a put answers for the
// caller's own files only, and a get names a message the caller may read,
// whose poster says where the file lies.
//
// Nothing beside the files is recorded. When a file goes is read from the
// room's messages (sweepRoom): keepFiles after the newest message that names
// it, or stagedKeep after its last put when none does. A post and a sweep
// both hold the owner's write lock, so a file a post was checked for is
// never removed before the post names it. No bytes move under that lock.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stevegeek/lever/v2/internal/fsutil"
	"github.com/stevegeek/lever/v2/internal/hostledger"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/msgstore"
)

const (
	filesDir    = "files"
	filesTmpDir = "tmp"

	// keepFiles is how long the files of a message are served and kept.
	keepFiles = 30 * 24 * time.Hour
	// stagedKeep is how long a file no message names is kept after its put.
	stagedKeep = time.Hour
	// sweepEvery is how often the server looks for files to remove.
	sweepEvery = time.Hour

	// maxTransfers bounds the puts and gets of one instance at once.
	maxTransfers = 4
	// minCharge is the least a file counts against a quota, so the number
	// of files is bounded too, not only their bytes.
	minCharge = 64 << 10
)

// minFree is the disk space a put leaves for messages. A variable for tests.
var minFree uint64 = 1 << 30

// TransferTime is how long one put or get of size bytes may take: a minute,
// and the time the bytes take at 128 KiB a second.
func TransferTime(size int64) time.Duration {
	return time.Minute + time.Duration(size/(128<<10))*time.Second
}

func charge(size int64) int64 { return max(size, minCharge) }

// fileStore is the files of one owner's rooms. Every call but open runs
// under the owner's write lock.
type fileStore struct {
	dir string // <store>/files, made at the first put
	// used is what each instance's files count for, those being put
	// included.
	used map[string]int64
}

// openFiles counts the files in storeDir and drops what uploads left when
// the server last stopped.
func openFiles(storeDir string) (*fileStore, error) {
	b := &fileStore{dir: filepath.Join(storeDir, filesDir), used: map[string]int64{}}
	if _, err := os.Lstat(b.dir); errors.Is(err, fs.ErrNotExist) {
		return b, nil
	}
	if err := hostledger.CheckDir(b.dir, "chat files"); err != nil {
		return nil, err
	}
	if err := os.RemoveAll(filepath.Join(b.dir, filesTmpDir)); err != nil {
		return nil, fmt.Errorf("chatserver: files: %w", err)
	}
	rooms, err := b.rooms()
	if err != nil {
		return nil, err
	}
	for _, room := range rooms {
		fs, err := b.list(room)
		if err != nil {
			return nil, err
		}
		for _, f := range fs {
			b.used[f.Poster] += charge(f.size)
		}
	}
	return b, nil
}

// rooms lists the rooms that have a directory of files.
func (b *fileStore) rooms() ([]string, error) {
	entries, err := os.ReadDir(b.dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("chatserver: files: %w", err)
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && ids.ValidRoom(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// storedFile is one file of a room as the directory shows it.
type storedFile struct {
	msgstore.NamedFile
	size int64
	put  time.Time
}

// list is the files of room.
func (b *fileStore) list(room string) ([]storedFile, error) {
	entries, err := os.ReadDir(filepath.Join(b.dir, room))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("chatserver: files: %w", err)
	}
	var out []storedFile
	for _, e := range entries {
		inst, sha, _ := strings.Cut(e.Name(), ".")
		if !ids.ValidInstance(inst) || !msgstore.ValidSHA256(sha) {
			continue
		}
		if fi, err := e.Info(); err == nil && fi.Mode().IsRegular() {
			out = append(out, storedFile{msgstore.NamedFile{Poster: inst, SHA256: sha}, fi.Size(), fi.ModTime()})
		}
	}
	return out, nil
}

// path is where a file lies. Its parts are checked ids and a checked hash.
func (b *fileStore) path(room string, f msgstore.NamedFile) string {
	return filepath.Join(b.dir, room, f.Poster+"."+f.SHA256)
}

// has reports whether room holds f with size bytes.
func (b *fileStore) has(room string, f msgstore.NamedFile, size int64) (bool, error) {
	fi, err := os.Lstat(b.path(room, f))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("chatserver: files: %w", err)
	}
	return fi.Mode().IsRegular() && fi.Size() == size, nil
}

// touch starts f's time without a message again.
func (b *fileStore) touch(room string, f msgstore.NamedFile, now time.Time) error {
	return os.Chtimes(b.path(room, f), now, now)
}

// remove deletes a file of room and what it counted for.
func (b *fileStore) remove(room string, f storedFile) error {
	if err := os.Remove(b.path(room, f.NamedFile)); err != nil {
		return err
	}
	b.used[f.Poster] -= charge(f.size)
	return nil
}

// tempFile is a new file for an upload, on the store's filesystem.
func (b *fileStore) tempFile() (*os.File, error) {
	dir := filepath.Join(b.dir, filesTmpDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return os.OpenFile(filepath.Join(dir, rand.Text()), os.O_CREATE|os.O_EXCL|os.O_WRONLY|hostledger.ONoFollow, 0o600)
}

// keep moves the finished upload tmp into room as f.
func (b *fileStore) keep(room string, f msgstore.NamedFile, tmp string) error {
	dir := filepath.Join(b.dir, room)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Rename(tmp, b.path(room, f)); err != nil {
		return err
	}
	// The names are on disk before a message can name the file.
	for _, p := range []string{dir, b.dir} {
		if d, err := os.Open(p); err == nil {
			_ = d.Sync()
			d.Close()
		}
	}
	return nil
}

// transfer takes one of the instance's transfer slots, or answers the
// refusal. The caller calls release when no more bytes move.
func (t *tenant) transfer(w http.ResponseWriter) (release func(), ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.transfers >= maxTransfers {
		refuse(w, http.StatusTooManyRequests, WordBusy, fmt.Sprintf("the instance has %d file transfers under way", maxTransfers))
		return nil, false
	}
	t.transfers++
	return func() {
		t.mu.Lock()
		t.transfers--
		t.mu.Unlock()
	}, true
}

// fileRoom checks, for a put of n counted bytes by ten in t's store, the
// disk, the store's bound, a guest's share and the poster's hourly bytes,
// in that order, or answers the refusal. A put is counted against the hour
// when it starts and is not given back: the bytes were moved. Caller holds
// t's write lock.
func (t *tenant) fileRoom(w http.ResponseWriter, ten *tenant, n int64, now time.Time) bool {
	store := DefaultQuota.FilesStore
	if t.quota != nil {
		store = t.quota.FilesStore
	}
	var all int64
	for _, u := range t.files.used {
		all += u
	}
	mine, guests := t.files.used[ten.instance], all-t.files.used[t.instance]
	free, err := fsutil.FreeBytes(filepath.Dir(t.files.dir))
	switch {
	case err == nil && free < minFree+uint64(n):
		refuse(w, http.StatusInsufficientStorage, WordFull, "the chat server's disk is full")
		return false
	case all+n > store:
		refuse(w, http.StatusInsufficientStorage, WordFull, "the files of the owner's rooms are at their bound: its store is full")
		return false
	case ten != t && (mine+n > store/8 || guests+n > store/2):
		refuse(w, http.StatusInsufficientStorage, WordFull, "your share of this owner's file store is full")
		return false
	}
	if ten.quota == nil {
		return true
	}
	ten.mu.Lock()
	defer ten.mu.Unlock()
	minute := now.Unix() / 60
	if _, used := ten.fileBytes.sum(minute); used+n > ten.quota.FilesBytes {
		refuse(w, http.StatusTooManyRequests, WordQuota, "the instance's file bytes this hour are used")
		return false
	}
	ten.fileBytes.at(minute).bytes += n
	return true
}

func filesErr(w http.ResponseWriter, what string, err error) {
	slog.Error("chat server: files", "what", what, "err", err)
	refuse(w, http.StatusInternalServerError, WordStore, "")
}

// putFile answers PUT /v1/rooms/{room}/files/{sha256}: it stores the body
// as a file of the caller in the room, for a message the caller posts next.
// The caller must be one that may post in the room when the put starts and
// again when it ends. A file the caller already has there is not stored
// again; its body is not read.
func (s *Server) putFile(w http.ResponseWriter, r *http.Request) {
	who, ten, ok := s.tenantOf(w, r)
	if !ok {
		return
	}
	id, size := r.PathValue("room"), r.ContentLength
	owner, ok := s.ownerOf(w, id)
	if !ok {
		return
	}
	f := msgstore.NamedFile{Poster: who.Instance, SHA256: r.PathValue("sha256")}
	switch {
	case !msgstore.ValidSHA256(f.SHA256):
		refuse(w, http.StatusBadRequest, WordBadRequest, "a file is named by its sha256, 64 lower-case hex digits")
		return
	case size < 1:
		refuse(w, http.StatusBadRequest, WordBadRequest, "a file needs a Content-Length of at least 1")
		return
	case size > msgstore.MaxFile:
		refuse(w, http.StatusRequestEntityTooLarge, WordTooLarge, fmt.Sprintf("a file is at most %d bytes", msgstore.MaxFile))
		return
	}
	if !s.chargeRoomRead(w, who, ten, owner.instance) {
		return
	}
	release, ok := ten.transfer(w)
	if !ok {
		return
	}
	defer release()
	b := owner.files
	// held answers a put of a file the caller already has in the room.
	held := func() (done bool) {
		there, err := b.has(id, f, size)
		if err == nil && there {
			err = b.touch(id, f, s.now())
		}
		if err != nil {
			filesErr(w, "put", err)
			return true
		}
		if there {
			writeJSON(w, struct{}{})
		}
		return there
	}
	start := func() bool {
		owner.write.Lock()
		defer owner.write.Unlock()
		if _, ok := s.resolve(w, id, who, true); !ok || held() || !owner.fileRoom(w, ten, charge(size), s.now()) {
			return false
		}
		b.used[who.Instance] += charge(size)
		return true
	}
	if !start() {
		return
	}
	var tmp string
	stored := false
	defer func() {
		if stored {
			return
		}
		if tmp != "" {
			_ = os.Remove(tmp)
		}
		owner.write.Lock()
		b.used[who.Instance] -= charge(size)
		owner.write.Unlock()
	}()
	transferDeadline(w, size)
	file, err := b.tempFile()
	if err != nil {
		filesErr(w, "put", err)
		return
	}
	tmp = file.Name()
	h := sha256.New()
	dst := &fileWriter{w: file}
	n, err := io.Copy(io.MultiWriter(dst, h), io.LimitReader(r.Body, size))
	if dst.err == nil && err == nil {
		dst.err = file.Sync()
	}
	if cerr := file.Close(); dst.err == nil {
		dst.err = cerr
	}
	switch {
	case dst.err != nil:
		filesErr(w, "put", dst.err)
		return
	case err != nil || n != size:
		refuse(w, http.StatusBadRequest, WordBadRequest, "the body could not be read")
		return
	case hex.EncodeToString(h.Sum(nil)) != f.SHA256:
		refuse(w, http.StatusBadRequest, WordBadRequest, "the body is not the file named: its sha256 is another")
		return
	}
	owner.write.Lock()
	defer owner.write.Unlock()
	// The room may have changed while the bytes moved, and another put of
	// the same file may have ended first.
	if _, ok := s.resolve(w, id, who, true); !ok || held() {
		return
	}
	if err := b.keep(id, f, tmp); err == nil {
		stored = true
		err = b.touch(id, f, s.now())
	}
	if err != nil {
		filesErr(w, "put", err)
		return
	}
	writeJSON(w, struct{}{})
}

// fileWriter keeps the first write error, so a full disk is told from a
// body that could not be read.
type fileWriter struct {
	w   io.Writer
	err error
}

func (f *fileWriter) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if err != nil {
		f.err = err
	}
	return n, err
}

// transferDeadline replaces the server's timeouts, which are for small
// bodies, with those of a file of size bytes.
func transferDeadline(w http.ResponseWriter, size int64) {
	// The connection's deadlines are the machine's clock, not s.now.
	end := time.Now().Add(TransferTime(size))
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(end)
	_ = rc.SetWriteDeadline(end)
}

// fileQuery is the message a get names: that one key, once.
func fileQuery(u *url.URL) (string, bool) {
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(q) != 1 || len(q["message"]) != 1 {
		return "", false
	}
	id := q["message"][0]
	return id, ids.ValidMessage(id)
}

// getFile answers GET /v1/rooms/{room}/files/{sha256}?message=<id>: the
// bytes of a file of a message the caller may read, by the rule of the
// history. Every other case is the same 404, so the answer never tells
// whether a room, a message or a file exists. A message older than
// keepFiles answers 410, whatever is still stored: that a later message,
// perhaps one the caller may not read, named the same file is not for the
// caller to learn.
func (s *Server) getFile(w http.ResponseWriter, r *http.Request) {
	who, ten, ok := s.tenantOf(w, r)
	if !ok || !noBody(w, r) {
		return
	}
	id, sha := r.PathValue("room"), r.PathValue("sha256")
	mid, ok := fileQuery(r.URL)
	if !ok || !msgstore.ValidSHA256(sha) {
		refuse(w, http.StatusBadRequest, WordBadRequest, "a file is named by its sha256 and the query's message, once")
		return
	}
	if owner, ok := ids.RoomOwner(id); ok && !s.chargeRoomRead(w, who, ten, owner) {
		return
	}
	release, ok := ten.transfer(w)
	if !ok {
		return
	}
	defer release()
	rv, ok := s.resolve(w, id, who, false)
	if !ok {
		return
	}
	m, there, err := rv.owner.store.Message(id, mid)
	if err != nil {
		storeErr(w, "file", err)
		return
	}
	var want identity.File
	if keep := readable(rv, who.Instance); there && keep != nil && keep(m) {
		for _, f := range m.Files {
			if f.SHA256 == sha {
				want = f
			}
		}
	}
	if want.SHA256 == "" {
		refuse(w, http.StatusNotFound, WordNotFound, "")
		return
	}
	gone := func() { refuse(w, http.StatusGone, WordGone, "the file is no longer kept") }
	if s.now().Sub(m.Time) >= keepFiles {
		gone()
		return
	}
	poster, _ := ids.MessageInstance(m.ID)
	file, err := os.OpenFile(rv.owner.files.path(id, msgstore.NamedFile{Poster: poster, SHA256: sha}), os.O_RDONLY|hostledger.ONoFollow, 0)
	if errors.Is(err, fs.ErrNotExist) {
		gone()
		return
	}
	if err != nil {
		filesErr(w, "get", err)
		return
	}
	defer file.Close()
	if fi, err := file.Stat(); err != nil || !fi.Mode().IsRegular() || fi.Size() != want.Size {
		filesErr(w, "get", errors.New("a stored file does not have the size of its message"))
		return
	}
	transferDeadline(w, want.Size)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", fmt.Sprint(want.Size))
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, file)
}

// filesHeld refuses a post that names a file its poster has not put in the
// room, or with another size. Caller holds the owner's write lock, and
// keeps it until the post is stored.
func (s *Server) filesHeld(w http.ResponseWriter, rv roomView, who Caller, files []msgstore.File) bool {
	for _, f := range files {
		there, err := rv.owner.files.has(rv.id, msgstore.NamedFile{Poster: who.Instance, SHA256: f.SHA256}, f.Size)
		if err != nil {
			filesErr(w, "post", err)
			return false
		}
		if !there {
			refuse(w, http.StatusConflict, WordNoFile, "the message names a file this instance has not put in the room")
			return false
		}
	}
	return true
}

// sweepRoom removes the files of room that are kept no longer: all of them
// for a deleted room; one whose newest message is keepFiles old; one no
// message names, stagedKeep after its put, or at once when it was put
// before the room's cut. Files stay when the messages cannot be read.
// Caller holds the owner's write lock.
func (s *Server) sweepRoom(t *tenant, room string) {
	files, err := t.files.list(room)
	if err != nil {
		slog.Error("chat server: sweep a room's files", "room", room, "err", err)
		return
	}
	cut, deleted := t.recs.cutOf(room)
	var named map[msgstore.NamedFile]time.Time
	if len(files) > 0 && !deleted {
		if named, err = t.store.NamedFiles(room, cut); err != nil {
			slog.Error("chat server: sweep a room's files", "room", room, "err", err)
			return
		}
	}
	now := s.now()
	for _, f := range files {
		last, ok := named[f.NamedFile]
		switch {
		case deleted:
		case ok && now.Sub(last) < keepFiles:
			continue
		case now.Sub(f.put) < stagedKeep && !f.put.Before(cut):
			continue
		}
		if err := t.files.remove(room, f); err != nil {
			slog.Error("chat server: remove a file", "room", room, "err", err)
		}
	}
	_ = os.Remove(filepath.Join(t.files.dir, room)) // only when it is empty
}

// sweepRotated sweeps rv's room when the write before it dropped old
// messages from its log. Caller holds the owner's write lock.
func (s *Server) sweepRotated(rv roomView) {
	if rv.owner.store.Rotated(rv.id) {
		s.sweepRoom(rv.owner, rv.id)
	}
}

// sweepFiles sweeps every room with files, each under its owner's lock on
// its own, so a post waits for one room at most.
func (s *Server) sweepFiles(ctx context.Context) {
	s.tenantsMu.RLock()
	var all []*tenant
	for _, t := range s.tenants {
		all = append(all, t)
	}
	s.tenantsMu.RUnlock()
	for _, t := range all {
		rooms, err := t.files.rooms()
		if err != nil {
			slog.Error("chat server: sweep files", "instance", t.instance, "err", err)
		}
		for _, room := range rooms {
			if ctx.Err() != nil {
				return
			}
			t.write.Lock()
			s.sweepRoom(t, room)
			t.write.Unlock()
		}
	}
}

// sweepLoop sweeps now and every sweepEvery until ctx ends.
func (s *Server) sweepLoop(ctx context.Context) {
	tick := time.NewTicker(sweepEvery)
	defer tick.Stop()
	for {
		s.sweepFiles(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// cutOf is the cut of room's record, and whether it is a tombstone. A room
// with no record has neither.
func (rs *recordSet) cutOf(room string) (cut time.Time, deleted bool) {
	rs.mu.RLock()
	defer rs.mu.RUnlock()
	if e := rs.rooms[room]; e != nil {
		return e.cut, e.deleted
	}
	return time.Time{}, false
}
