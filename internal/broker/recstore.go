package broker

// The owner's local room records (design 4.1): .lever-state/chat-records/
// own/<id>.json, one verified record per room this instance owns, 0600,
// written by rename. The local file is the truth; the chat server holds a
// replica. Every own record is signed here, so the rev only ever rises and
// cut never moves back. Records of other owners are the floors in joined/
// (roomsjoin.go).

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
	// maxOwnRecords bounds the files in own/: the server keeps at most 256
	// live, 256 retired and 1024 tombstones per owner (3.2); this leaves
	// room for local tombstones that outlive the server's. A new id past
	// it is refused.
	maxOwnRecords = 2048
	// tempPrefix and tempSuffix name writePrivateFile's temporary files.
	tempPrefix, tempSuffix = ".rec-", ".tmp"
)

var (
	// errRecordFile is a local record file that is not a valid own record.
	errRecordFile = errors.New("chat records: a local record is not valid")
	// errServerAhead is a server record newer than the local file, or
	// another record at the local file's rev: a restored or rolled-back
	// state directory (design 4.1, threat 8). Only the operator's choice
	// (lever identity records --keep-local, ownWrite.KeepLocal) signs above
	// it. Match it with errors.Is; the error is a *serverAheadError.
	errServerAhead = errors.New("chat records: the server holds a newer or different record than the local file")
	// errServerUnknown is a write of an id with no local file while the
	// server's record of it is not known: its rev and cut cannot be set
	// safely, so the write waits for the server.
	errServerUnknown = errors.New("chat records: no local record and the server's record is not known")
)

// serverAheadError is errServerAhead for one id, with both revs for the
// caller to show.
type serverAheadError struct {
	ID            string
	Local, Server uint64
}

func (e *serverAheadError) Error() string {
	return fmt.Sprintf("%v: %s is at rev %d here and %d on the server; run lever identity records", errServerAhead, e.ID, e.Local, e.Server)
}

func (e *serverAheadError) Is(target error) bool { return target == errServerAhead }

// serverRec is what the chat server holds for an id, as the caller knows
// it. The zero value is "unknown": a write that needs the server's state
// is then refused, never guessed.
type serverRec struct {
	Known  bool   // the server answered for this id
	Rev    uint64 // 0: it holds no record
	Digest string // the hex digest of its record (Record.DigestHex); "": not fetched
	// Signed says Rev is of a record of this id whose signature this
	// instance's key, or a retired key not forgotten, verified (ownSigned).
	// A first record is signed above the server's rev only then: a number
	// from the list alone, or from a record this instance never signed,
	// could sit at the rev bound and close the id for good (B1 of the W9
	// review).
	Signed bool
}

// errServerUnsigned is a first record of an id the server holds at a rev
// that no record this instance signed carries.
var errServerUnsigned = errors.New("chat records: the server holds this id with no local record, and its rev is not on a record this instance signed; run lever identity records")

// ownSigned is the serverRec of raw, the server's record of id, with
// Signed set when it is a record of id whose signature this instance's
// key or a retired key that is not forgotten verifies. The pins and the
// rest of rule 2.3 are not checked: the question is only whether this
// instance signed that rev.
func ownSigned(t identity.Trust, id string, raw []byte) serverRec {
	rec, err := identity.ParseRecord(raw)
	if err != nil {
		return serverRec{}
	}
	out := serverRec{Known: true, Rev: rec.Rev, Digest: rec.DigestHex()}
	if rec.ID != id {
		return out
	}
	keys := []ed25519.PublicKey{t.SelfKey}
	for _, k := range t.Retired.Keys {
		if !k.Forgotten {
			keys = append(keys, k.Key)
		}
	}
	sb := rec.SigningBytes()
	for _, k := range keys {
		if len(k) == ed25519.PublicKeySize && ed25519.Verify(k, sb, rec.Sig) {
			out.Signed = true
			break
		}
	}
	return out
}

// roomFailure is one room a pass could not handle. The pass goes on with
// the other rooms; the caller audits each failure and fails closed for the
// rooms named (W7: a spawn whose rooms failed is refused).
type roomFailure struct {
	ID  string
	Err error
}

// roomRecords is the records directory. Its methods are safe for
// concurrent use; only this broker writes the directory.
type roomRecords struct {
	mu  sync.Mutex
	own string // <dir>/own
}

// openRoomRecords makes dir and dir/own (0700) when missing and checks
// both: a real directory of this user's that no one else can read. It
// removes the temporary files a crash left in own/.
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
	ents, err := os.ReadDir(own)
	if err != nil {
		return nil, fmt.Errorf("chat records: %w", err)
	}
	for _, e := range ents {
		n := e.Name()
		if strings.HasPrefix(n, tempPrefix) && strings.HasSuffix(n, tempSuffix) && e.Type().IsRegular() {
			_ = os.Remove(filepath.Join(own, n))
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
// retired one, forgotten or not: a record signed before a rotate --forget
// must still read as the truth so it can be signed again. The directory is
// 0700 and written only by this broker.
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
	// Server is the chat server's record of the id. The new rev is above
	// the local file's; with no local file, above the server's.
	Server serverRec
	// KeepLocal signs above a server record that is newer than the local
	// file or differs from it at its rev. It is the operator's choice:
	// only lever identity records --keep-local sets it.
	KeepLocal bool
	// ImportCut, when set, is the cut of an id's first record: the 1.x
	// importer's oldest imported row. Otherwise a first record's cut is
	// now. It is refused when the server holds the id.
	ImportCut time.Time
	// Page says r is a room made on the page. A page room always has a
	// name and a standing room never has one: reconcile tells them apart
	// by it, so signOwn refuses a write that breaks the rule. A tombstone
	// has no name either way.
	Page bool
	Now  time.Time
	// IsContact names the contacts of this instance: a record that lists
	// one and another member instance is refused.
	IsContact func(login string) bool
}

// signOwn signs r as the next record of its id and writes it to the local
// file before it returns, so the caller puts it on the server only after
// the truth is on disk. It sets Rev one above the local file's and Time to
// now (never before the local file's time: a clock that went back).
//
// A server record newer than the local file, or another one at its rev,
// is refused with a *serverAheadError unless w.KeepLocal. With no local
// file the server's record must be known; the rev goes above it and cut is
// set to now (or w.ImportCut), whatever r says: a tombstone forgotten here
// cannot bring old rows back, and a server that hides its record cannot
// move cut back. The result passes identity.VerifyRoom with the local
// record as its floor, so rev rises and cut never moves back.
func (s *roomRecords) signOwn(w ownWrite, r identity.Record) (*identity.Record, []byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w.Me == nil || w.Trust.Self != w.Me.ID() || !bytes.Equal(w.Trust.SelfKey, w.Me.PublicKey()) {
		return nil, nil, errors.New("chat records: the trust is not this identity's")
	}
	switch {
	case w.Page && r.Name == "" && !r.Deleted:
		return nil, nil, fmt.Errorf("chat records: %s: a room made on the page needs a name", r.ID)
	case !w.Page && r.Name != "":
		return nil, nil, fmt.Errorf("chat records: %s: a standing room has no name", r.ID)
	}
	now := signedNow(w.Now)
	prev, err := s.read(w.Trust, r.ID)
	if err != nil {
		return nil, nil, err
	}
	srv := w.Server
	var base uint64
	if prev != nil {
		base = prev.Rev
		if now.Before(prev.Time) {
			now = prev.Time
		}
		ahead := srv.Known && (srv.Rev > prev.Rev || srv.Rev == prev.Rev && srv.Digest != "" && srv.Digest != prev.DigestHex())
		switch {
		case ahead && !w.KeepLocal:
			return nil, nil, &serverAheadError{ID: r.ID, Local: prev.Rev, Server: srv.Rev}
		case ahead:
			base = max(base, srv.Rev)
		}
	} else {
		if !srv.Known {
			return nil, nil, fmt.Errorf("%w: %s", errServerUnknown, r.ID)
		}
		if srv.Rev > 0 && !srv.Signed {
			return nil, nil, fmt.Errorf("%w: %s at rev %d", errServerUnsigned, r.ID, srv.Rev)
		}
		base = srv.Rev
		r.Cut = now
		if !w.ImportCut.IsZero() {
			if srv.Rev > 0 || w.ImportCut.After(now) {
				return nil, nil, fmt.Errorf("chat records: %s: an import cut on an id the server holds, or in the future", r.ID)
			}
			r.Cut = signedNow(w.ImportCut)
		}
		if n, err := s.countFiles(); err != nil {
			return nil, nil, err
		} else if n >= maxOwnRecords {
			return nil, nil, fmt.Errorf("chat records: %d local records, the most kept (%d); a deleted room's record is removed %v after its delete, then a new room can be written",
				n, maxOwnRecords, ownTombstoneKeep)
		}
	}
	if r.Deleted {
		// The tombstone at the time it is signed at (never before the local
		// file's: a clock that went back), so its cut, its time and its
		// spans agree (2.1).
		r = identity.NewTombstone(r.ID, 1, now, w.Trust.SelfKey)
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

// countFiles counts the record files in own/. The caller holds s.mu.
func (s *roomRecords) countFiles() (int, error) {
	ents, err := os.ReadDir(s.own)
	if err != nil {
		return 0, fmt.Errorf("chat records: %w", err)
	}
	n := 0
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".json") {
			n++
		}
	}
	return n, nil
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
func (s *roomRecords) resignDue(t identity.Trust, now time.Time) ([]string, []roomFailure, error) {
	return s.filter(t, func(r *identity.Record) bool {
		return !r.Deleted && len(r.OpenInstances()) > 1 && !now.Before(r.Time.Add(identity.RecordResign-resignMargin))
	})
}

// expiredTombstones lists own tombstones older than ownTombstoneKeep.
func (s *roomRecords) expiredTombstones(t identity.Trust, now time.Time) ([]string, []roomFailure, error) {
	return s.filter(t, func(r *identity.Record) bool {
		return r.Deleted && now.Sub(r.Time) > ownTombstoneKeep
	})
}

// filter lists the ids of the own records keep says yes to. An unreadable
// record is a failure for the caller to report, never skipped silently;
// the other records are still listed. The error is the directory's.
func (s *roomRecords) filter(t identity.Trust, keep func(*identity.Record) bool) ([]string, []roomFailure, error) {
	all, err := s.ownIDs(t.Self)
	if err != nil {
		return nil, nil, err
	}
	var out []string
	var failed []roomFailure
	for _, id := range all {
		r, err := s.ownRecord(t, id)
		if err != nil {
			failed = append(failed, roomFailure{ID: id, Err: err})
			continue
		}
		if r != nil && keep(r) {
			out = append(out, id)
		}
	}
	return out, failed, nil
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
	syncDir(s.own)
	return nil
}

// discardOwn removes the local file of a live record at rev 1: a room
// made on the page whose first record the chat server refused, so it
// never held the id. It reports whether it removed one; any other record
// is left.
func (s *roomRecords) discardOwn(t identity.Trust, id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.read(t, id)
	if err != nil || r == nil || r.Deleted || r.Rev != 1 {
		return false, err
	}
	if err := os.Remove(s.path(id)); err != nil {
		return false, fmt.Errorf("chat records: %w", err)
	}
	syncDir(s.own)
	return true, nil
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
	f, err := os.CreateTemp(dir, tempPrefix+"*"+tempSuffix)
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
	syncDir(dir)
	return nil
}

// syncDir syncs a directory after a rename or remove in it.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}
