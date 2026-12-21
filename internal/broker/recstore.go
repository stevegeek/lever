package broker

// The owner's local room records (design 4.1): .lever-state/chat-records/
// own/<id>.json, one verified record per room this instance owns, 0600,
// written by rename. The local file is the truth; the chat server holds a
// replica. Every own record is signed here, so the rev only ever rises and
// cut never moves back. Records of other owners (joined/) come later. Not
// wired yet.

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/stevegeek/lever/internal/hostledger"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
)

const (
	// roomRecordsOwn is the directory of own records under the records
	// directory.
	roomRecordsOwn = "own"
	// ownTombstoneKeep is how long an own tombstone is kept. A new record
	// for an id with no local file takes cut from its own time, so a
	// tombstone removed after this cannot bring rows back.
	ownTombstoneKeep = 30 * 24 * time.Hour
	// resignMargin re-signs a shared room's record this long before it is
	// RecordResign old, so a reader never sees it older than that.
	resignMargin = time.Hour
)

// errRecordFile is a local record file that is not a valid own record.
var errRecordFile = errors.New("chat records: a local record is not valid")

// roomRecords is the records directory. Its methods are safe for
// concurrent use; only this broker writes the directory.
type roomRecords struct {
	mu  sync.Mutex
	own string // <dir>/own
}

// openRoomRecords makes dir and dir/own (0700) when missing and checks
// both: a real directory of this user's that no one else can read.
func openRoomRecords(dir string) (*roomRecords, error) {
	own := filepath.Join(dir, roomRecordsOwn)
	for _, d := range []string{dir, own} {
		if err := os.Mkdir(d, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("chat records: %w", err)
		}
		if err := checkPrivateDir(d); err != nil {
			return nil, err
		}
	}
	return &roomRecords{own: own}, nil
}

func checkPrivateDir(d string) error {
	if err := hostledger.CheckDir(d, "chat records"); err != nil {
		return err
	}
	fi, err := os.Lstat(d)
	if err != nil {
		return fmt.Errorf("chat records: %w", err)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%w: %s is %v (want 0700)", hostledger.ErrUnsafe, d, fi.Mode().Perm())
	}
	return nil
}

func (s *roomRecords) path(id string) string { return filepath.Join(s.own, id+".json") }

// ownRecord reads the local record of id; nil, nil when there is none. A
// file is accepted only when it is a regular 0600 file of this user's, a
// record by ParseRecord (rules 1 to 3) of id, owned by t.Self, and signed
// by its key or one of its retired keys: the signature is checked, the
// pins are not (a record whose member's pin changed is still the truth, to
// be signed again).
func (s *roomRecords) ownRecord(t identity.Trust, id string) (*identity.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.read(t, id)
}

func (s *roomRecords) read(t identity.Trust, id string) (*identity.Record, error) {
	if owner, ok := ids.RoomOwner(id); !ok || owner != t.Self {
		return nil, fmt.Errorf("chat records: %q is not a room of this instance", id)
	}
	b, err := readPrivateFile(s.path(id), identity.MaxRecordBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r, err := identity.ParseRecord(b)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", errRecordFile, id, err)
	}
	if r.ID != id || !signedByOwn(t, r) {
		return nil, fmt.Errorf("%w: %s: not this instance's record of that id", errRecordFile, id)
	}
	return r, nil
}

// signedByOwn reports whether r's signature verifies with t's own key or a
// retired one.
func signedByOwn(t identity.Trust, r *identity.Record) bool {
	keys := []ed25519.PublicKey{t.SelfKey}
	for _, k := range t.Retired.Keys {
		keys = append(keys, k.Key)
	}
	sb := r.SigningBytes()
	for _, k := range keys {
		if len(k) == ed25519.PublicKeySize && ed25519.Verify(k, sb, r.Sig) {
			return true
		}
	}
	return false
}

// ownIDs lists the ids of the local records, sorted. A file whose name is
// not "<room id of t.Self>.json" is skipped.
func (s *roomRecords) ownIDs(self string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ents, err := os.ReadDir(s.own)
	if err != nil {
		return nil, fmt.Errorf("chat records: %w", err)
	}
	var out []string
	for _, e := range ents {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if owner, valid := ids.RoomOwner(id); ok && valid && owner == self && e.Type().IsRegular() {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out, nil
}

// ownWrite is what signOwn needs besides the record.
type ownWrite struct {
	Me    *identity.Identity
	Trust identity.Trust // Self and SelfKey are Me's
	// ServerRev is the rev the chat server holds for the id (0: none). The
	// new rev is above both it and the local file's.
	ServerRev uint64
	Now       time.Time
	// IsContact names the contacts of this instance: a record that lists
	// one and another member instance is refused.
	IsContact func(login string) bool
}

// signOwn signs r as the next record of its id and writes it to the local
// file before it returns, so the caller puts it on the server only after
// the truth is on disk. It sets Rev above the local file's and the
// server's, and Time to now. With no local file and a server that holds
// the id, cut is now: a tombstone forgotten here cannot bring old rows
// back. The result passes identity.VerifyRoom with the local record as its
// floor, so rev rises and cut never moves back.
func (s *roomRecords) signOwn(w ownWrite, r identity.Record) (*identity.Record, []byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w.Me == nil || w.Trust.Self != w.Me.ID() || !bytes.Equal(w.Trust.SelfKey, w.Me.PublicKey()) {
		return nil, nil, errors.New("chat records: the trust is not this identity's")
	}
	now := signedNow(w.Now)
	prev, err := s.read(w.Trust, r.ID)
	if err != nil {
		return nil, nil, err
	}
	base := w.ServerRev
	if prev != nil {
		base = max(base, prev.Rev)
	} else if w.ServerRev > 0 && r.Cut.Before(now) {
		return nil, nil, fmt.Errorf("chat records: %s has no local record but the server holds rev %d: cut must be now", r.ID, w.ServerRev)
	}
	if base >= identity.MaxRev {
		return nil, nil, fmt.Errorf("chat records: %s: rev at its bound; the room must be made again", r.ID)
	}
	r.Rev, r.Time = base+1, now
	if w.IsContact != nil && contactWithOthers(&r, w.Trust.Self, w.IsContact) {
		return nil, nil, fmt.Errorf("chat records: %s lists a contact and another instance", r.ID)
	}
	b, err := w.Me.SignRoom(r)
	if err != nil {
		return nil, nil, err
	}
	out, err := identity.VerifyRoom(b, w.Trust, identity.VerifyCheck{Now: now, Floor: prev})
	if err != nil {
		return nil, nil, err
	}
	if err := writePrivateFile(s.own, s.path(r.ID), b); err != nil {
		return nil, nil, err
	}
	return out, b, nil
}

// deleteOwn signs and writes the tombstone of id: the owner's entry only,
// cut at its time (2.1).
func (s *roomRecords) deleteOwn(w ownWrite, id string) (*identity.Record, []byte, error) {
	if w.Me == nil {
		return nil, nil, errors.New("chat records: no identity")
	}
	return s.signOwn(w, identity.NewTombstone(id, 1, signedNow(w.Now), w.Me.PublicKey()))
}

// resignDue lists the own records to sign again now (same content, a new
// rev and time): a live room with another member instance whose record is
// nearly RecordResign old. A tombstone and an unshared room are never
// re-signed. The caller spaces the writes under the server's write rate.
func (s *roomRecords) resignDue(t identity.Trust, now time.Time) ([]string, error) {
	return s.filter(t, func(r *identity.Record) bool {
		return !r.Deleted && len(r.OpenInstances()) > 1 && !now.Before(r.Time.Add(identity.RecordResign-resignMargin))
	})
}

// expiredTombstones lists own tombstones older than ownTombstoneKeep.
func (s *roomRecords) expiredTombstones(t identity.Trust, now time.Time) ([]string, error) {
	return s.filter(t, func(r *identity.Record) bool {
		return r.Deleted && now.Sub(r.Time) > ownTombstoneKeep
	})
}

// filter lists the ids of the own records keep says yes to. An unreadable
// record is an error: the truth must not be skipped silently.
func (s *roomRecords) filter(t identity.Trust, keep func(*identity.Record) bool) ([]string, error) {
	all, err := s.ownIDs(t.Self)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, id := range all {
		r, err := s.ownRecord(t, id)
		if err != nil {
			return nil, err
		}
		if r != nil && keep(r) {
			out = append(out, id)
		}
	}
	return out, nil
}

// removeOwn removes the local file of an expired tombstone. It refuses any
// other record.
func (s *roomRecords) removeOwn(t identity.Trust, id string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.read(t, id)
	if err != nil || r == nil {
		return err
	}
	if !r.Deleted || now.Sub(r.Time) <= ownTombstoneKeep {
		return fmt.Errorf("chat records: %s is not an expired tombstone", id)
	}
	if err := os.Remove(s.path(id)); err != nil {
		return fmt.Errorf("chat records: %w", err)
	}
	return nil
}

// signedNow is t in the signed form's precision, in UTC, with no monotonic
// reading.
func signedNow(t time.Time) time.Time { return t.UTC().Round(0) }

// readPrivateFile reads p without following a symlink: a regular file of
// this user's, 0600 or tighter, at most limit bytes.
func readPrivateFile(p string, limit int) ([]byte, error) {
	f, err := os.OpenFile(p, os.O_RDONLY|hostledger.ONoFollow|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		return nil, fmt.Errorf("chat records: %w", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("chat records: %w", err)
	}
	switch {
	case !fi.Mode().IsRegular():
		return nil, fmt.Errorf("%w: %s is not a regular file", hostledger.ErrUnsafe, p)
	case fi.Mode().Perm()&0o077 != 0:
		return nil, fmt.Errorf("%w: %s is %v (want 0600)", hostledger.ErrUnsafe, p, fi.Mode().Perm())
	}
	if owner, ok := hostledger.FileOwner(fi); ok && owner != os.Getuid() {
		return nil, fmt.Errorf("%w: %s belongs to uid %d", hostledger.ErrUnsafe, p, owner)
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, fmt.Errorf("chat records: %w", err)
	}
	if len(b) > limit {
		return nil, fmt.Errorf("%w: %s is over %d bytes", errRecordFile, p, limit)
	}
	return b, nil
}

// writePrivateFile replaces p with b: a 0600 temporary file in dir,
// synced, renamed over p, then dir synced. A reader sees the old file or
// the new one, never a torn one.
func writePrivateFile(dir, p string, b []byte) error {
	f, err := os.CreateTemp(dir, ".rec-*.tmp")
	if err != nil {
		return fmt.Errorf("chat records: %w", err)
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	werr := f.Chmod(0o600)
	if werr == nil {
		_, werr = f.Write(b)
	}
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp, p)
	}
	if werr != nil {
		return fmt.Errorf("chat records: write %s: %w", filepath.Base(p), werr)
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
