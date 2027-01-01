// Package workersession is the host's store of workers' named Claude
// sessions (`lever worker session`).
//
// A worker's home holds the transcripts of one session at a time: the one it
// runs. Every other session of the worker is kept here, on the host, outside
// the tree no agent can write: an agent can write anything in its home, so
// with every session there, text in one conversation (a reader's prompt
// injection) could have the agent edit another conversation's record. A
// switch captures the home's transcripts into the session the worker leaves
// and installs those of the session it goes to (package convbackup moves
// them).
//
// Layout, all 0700 directories and 0600 files owned by the host user, none
// followed through a link:
//
//	<Dir>/<worker>/active.json            the session the worker is on
//	<Dir>/<worker>/sessions/<name>/       a convbackup.Store of its saves
package workersession

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/stevegeek/lever/v2/internal/convbackup"
	"github.com/stevegeek/lever/v2/internal/hostledger"
)

// DefaultSession names the conversation a worker had before its first
// switch: it is saved under this name, not lost.
const DefaultSession = "default"

// keepSaves is how many saves of one session are kept: the newest, and the
// one before it should the newest prove unreadable.
const keepSaves = 2

// Names are lower case: on a case-insensitive host filesystem (macOS) "Foo"
// and "foo" would share one directory.
var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// ValidName reports whether s can name a session: 1 to 64 lower-case
// letters, digits, '.', '_' or '-', not starting with a punctuation mark.
func ValidName(s string) bool { return nameRE.MatchString(s) && !strings.Contains(s, "..") }

// ErrUnsafe means a store directory or file is not private to the host user
// (or is a link).
var ErrUnsafe = errors.New("worker sessions: not private")

// ErrNotFound means the worker has no stored session of that name.
var ErrNotFound = errors.New("worker session not found")

// Store is <state>/worker-sessions.
type Store struct{ Dir string }

// Limits bounds one worker's store.
type Limits struct {
	MaxSessions int           // how many sessions
	MaxSize     int64         // one session's compressed transcripts
	MaxTotal    int64         // everything stored for the worker (Usage)
	Expiry      time.Duration // a session not saved for this long is deleted
}

// Info is one stored session.
type Info struct {
	Name   string    `json:"name"`
	Saved  time.Time `json:"saved"`
	Files  int       `json:"files"`
	Bytes  int64     `json:"bytes"`
	Active bool      `json:"active"`
	// Saves is how many saves are kept (keepSaves at most).
	Saves int `json:"saves"`
}

type active struct {
	Session string    `json:"session"`
	Since   time.Time `json:"since"`
	// Switching names the session a switch began to install and did not
	// finish recording: the home may hold it, Session, or a part of
	// either, so the next switch does not save the home as Session.
	Switching string `json:"switching,omitempty"`
}

// Stamp is a time as a session-name part: 20261130t150405z.
func Stamp(t time.Time) string { return strings.ToLower(t.UTC().Format("20060102T150405Z")) }

func (s Store) workerDir(worker string) string { return filepath.Join(s.Dir, worker) }
func (s Store) sessionsDir(worker string) string {
	return filepath.Join(s.workerDir(worker), "sessions")
}

func (s Store) sessionStore(worker, name string) convbackup.Store {
	return convbackup.Store{Dir: filepath.Join(s.sessionsDir(worker), name)}
}

// private checks (creating it 0700 when create and absent) that p is a real
// directory, owned by this user and closed to everyone else.
func private(p string, create bool) error {
	if create {
		if err := os.Mkdir(p, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("worker sessions: %w", err)
		}
	}
	fi, err := os.Lstat(p)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%w: %s is not a directory", ErrUnsafe, p)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%w: %s is %v; it must be 0700", ErrUnsafe, p, fi.Mode().Perm())
	}
	if owner, ok := hostledger.FileOwner(fi); ok && owner != os.Getuid() {
		return fmt.Errorf("%w: %s belongs to uid %d", ErrUnsafe, p, owner)
	}
	return nil
}

// dirs checks the store's directories down to the worker's sessions,
// creating them when create.
func (s Store) dirs(worker string, create bool) error {
	if !ValidName(worker) {
		return fmt.Errorf("worker sessions: bad worker name %q", worker)
	}
	for _, p := range []string{s.Dir, s.workerDir(worker), s.sessionsDir(worker)} {
		if err := private(p, create); err != nil {
			return err
		}
	}
	return nil
}

// Active is the session the worker is on: DefaultSession until its first
// switch.
func (s Store) Active(worker string) (string, error) {
	a, _, err := s.State(worker)
	return a, err
}

// State is the session the worker is on and, when a switch began to install
// another and did not finish, that one's name (see active.Switching).
func (s Store) State(worker string) (session, switching string, err error) {
	if err := s.dirs(worker, false); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return DefaultSession, "", nil
		}
		return "", "", err
	}
	var a active
	err = readPrivateJSON(filepath.Join(s.workerDir(worker), "active.json"), &a)
	if errors.Is(err, fs.ErrNotExist) {
		return DefaultSession, "", nil
	}
	if err != nil {
		return "", "", err
	}
	if !ValidName(a.Session) || a.Switching != "" && !ValidName(a.Switching) {
		return "", "", fmt.Errorf("worker sessions: active.json names %q, %q", a.Session, a.Switching)
	}
	return a.Session, a.Switching, nil
}

// SetActive records that the worker is on name, and no switch is under way.
func (s Store) SetActive(worker, name string, now time.Time) error {
	return s.write(worker, active{Session: name, Since: now.UTC()})
}

// BeginSwitch records, before the home is changed, that the worker on cur is
// being put on target.
func (s Store) BeginSwitch(worker, cur, target string, now time.Time) error {
	if !ValidName(target) {
		return fmt.Errorf("worker sessions: bad session name %q", target)
	}
	return s.write(worker, active{Session: cur, Since: now.UTC(), Switching: target})
}

// HomeReset records that the worker's home was replaced by a fresh one (a
// purge or recycle deletes the record, and its home with it): the
// conversation it starts is a new session, recycled-<stamp>, so no save of
// it lands on a stored session's name. A worker with no store is left as
// it is (its fresh conversation is its default).
func (s Store) HomeReset(worker string, now time.Time) error {
	if err := s.dirs(worker, false); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	return s.SetActive(worker, "recycled-"+Stamp(now), now)
}

func (s Store) write(worker string, a active) error {
	if !ValidName(a.Session) {
		return fmt.Errorf("worker sessions: bad session name %q", a.Session)
	}
	if err := s.dirs(worker, true); err != nil {
		return err
	}
	b, err := json.Marshal(a)
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(s.workerDir(worker), "active.json"), b)
}

// Save stores archive (a capture of the home's .claude/projects, names
// beginning "projects") as the newest save of the worker's session name, and
// keeps the keepSaves newest.
func (s Store) Save(worker, name string, archive io.Reader, m convbackup.Meta) (convbackup.Meta, error) {
	if !ValidName(name) {
		return convbackup.Meta{}, fmt.Errorf("worker sessions: bad session name %q", name)
	}
	if err := s.dirs(worker, true); err != nil {
		return convbackup.Meta{}, err
	}
	st := s.sessionStore(worker, name)
	m.Agent = worker
	m, err := st.Save(m, func(w io.Writer) (convbackup.Stats, error) {
		return convbackup.Copy(w, archive, "projects", convbackup.DefaultLimits)
	})
	if err != nil {
		return m, err
	}
	if _, err := st.Prune(keepSaves, m.ID); err != nil {
		return m, err
	}
	return m, nil
}

// Has reports whether the worker has a stored session name.
func (s Store) Has(worker, name string) (bool, error) {
	_, err := s.latest(worker, name)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

func (s Store) latest(worker, name string) (convbackup.Meta, error) {
	if !ValidName(name) {
		return convbackup.Meta{}, fmt.Errorf("worker sessions: bad session name %q", name)
	}
	if err := s.dirs(worker, false); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return convbackup.Meta{}, ErrNotFound
		}
		return convbackup.Meta{}, err
	}
	list, err := s.sessionStore(worker, name).List()
	if errors.Is(err, fs.ErrNotExist) || err == nil && len(list) == 0 {
		return convbackup.Meta{}, ErrNotFound
	}
	if err != nil {
		return convbackup.Meta{}, err
	}
	return list[0], nil
}

// Open reads the newest save of the worker's session name: its archive
// (names relative to projects) and meta.
func (s Store) Open(worker, name string) (io.ReadCloser, convbackup.Meta, error) {
	m, err := s.latest(worker, name)
	if err != nil {
		return nil, m, err
	}
	rc, err := s.sessionStore(worker, name).Open(m.ID)
	return rc, m, err
}

// Opener is Open fixed to the save that is newest now, for a reader that
// opens it more than once (Export): a save in between does not mix two.
func (s Store) Opener(worker, name string) (func() (io.ReadCloser, error), error) {
	m, err := s.latest(worker, name)
	if err != nil {
		return nil, err
	}
	st := s.sessionStore(worker, name)
	return func() (io.ReadCloser, error) { return st.Open(m.ID) }, nil
}

// List is the worker's stored sessions, the most recently saved first. The
// active session is listed (with no save) even before its first save.
func (s Store) List(worker string) ([]Info, error) {
	act, err := s.Active(worker)
	if err != nil {
		return nil, err
	}
	var out []Info
	if err := s.dirs(worker, false); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	} else if err == nil {
		ents, err := os.ReadDir(s.sessionsDir(worker))
		if err != nil {
			return nil, fmt.Errorf("worker sessions: %w", err)
		}
		for _, e := range ents {
			if !ValidName(e.Name()) {
				continue
			}
			list, err := s.sessionStore(worker, e.Name()).List()
			if err != nil {
				return nil, err
			}
			if len(list) == 0 {
				continue
			}
			out = append(out, Info{Name: e.Name(), Saved: list[0].Created, Files: list[0].Files, Bytes: list[0].Bytes,
				Active: e.Name() == act, Saves: len(list)})
		}
	}
	if !slices.ContainsFunc(out, func(i Info) bool { return i.Active }) {
		out = append(out, Info{Name: act, Active: true})
	}
	slices.SortFunc(out, func(a, b Info) int { return b.Saved.Compare(a.Saved) })
	return out, nil
}

// Delete removes the worker's stored session name. The active session is
// refused: the worker's home holds it, so it would be saved again at the
// next switch.
func (s Store) Delete(worker, name string) error {
	dir := s.sessionStore(worker, name).Dir
	if _, err := s.latest(worker, name); errors.Is(err, ErrNotFound) {
		// No save that reads, but what is there takes space (Usage).
		if _, serr := os.Lstat(dir); serr != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	act, err := s.Active(worker)
	if err != nil {
		return err
	}
	if act == name {
		return fmt.Errorf("worker sessions: %s is the session worker %s is on; switch it to another first", name, worker)
	}
	return removeSession(dir)
}

// Remove deletes everything stored for the worker (every session, and which
// is active) and answers the bytes it held; dryRun only counts. A worker with
// no store is not an error. The store must be private to the host user
// (private), and the worker's directory a real directory, not a link.
func (s Store) Remove(worker string, dryRun bool) (int64, error) {
	if !ValidName(worker) {
		return 0, fmt.Errorf("worker sessions: bad worker name %q", worker)
	}
	dir := s.workerDir(worker)
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err := private(s.Dir, false); err != nil {
		return 0, err
	}
	if err := private(dir, false); err != nil {
		return 0, err
	}
	size, err := treeSize(dir)
	if err != nil {
		return 0, err
	}
	if dryRun {
		return size, nil
	}
	if err := os.RemoveAll(dir); err != nil {
		return 0, fmt.Errorf("worker sessions: %w", err)
	}
	return size, nil
}

// Usage is the bytes stored for the worker: every save of every session,
// whatever made it. A worker with no store uses none.
func (s Store) Usage(worker string) (int64, error) { return s.Remove(worker, true) }

// Sweep removes what saves that were cut short left in the worker's
// sessions (more than an hour ago), and session directories left empty: no
// list shows them, and Usage counts them.
func (s Store) Sweep(worker string) error {
	if err := s.dirs(worker, false); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	ents, err := os.ReadDir(s.sessionsDir(worker))
	if err != nil {
		return fmt.Errorf("worker sessions: %w", err)
	}
	for _, e := range ents {
		if !ValidName(e.Name()) {
			continue
		}
		st := s.sessionStore(worker, e.Name())
		if _, err := st.Prune(math.MaxInt); err != nil {
			return err
		}
		_ = os.Remove(st.Dir) // only an empty directory goes
	}
	return nil
}

// UsageOnSave is what Usage would be with another save of the session name,
// that save itself not counted: Save drops the oldest past keepSaves.
func (s Store) UsageOnSave(worker, name string) (int64, error) {
	size, err := s.Usage(worker)
	if err != nil || size == 0 {
		return 0, err
	}
	if !ValidName(name) {
		return 0, fmt.Errorf("worker sessions: bad session name %q", name)
	}
	st := s.sessionStore(worker, name)
	list, err := st.List()
	if errors.Is(err, fs.ErrNotExist) {
		return size, nil
	}
	if err != nil {
		return 0, err
	}
	for _, m := range list[min(len(list), keepSaves-1):] {
		n, err := treeSize(st.Path(m.ID))
		if err != nil {
			return 0, err
		}
		size -= n
	}
	return size, nil
}

// treeSize is the bytes of the files under dir; a link in it is refused.
func treeSize(dir string) (size int64, err error) {
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s is a link", ErrUnsafe, p)
		}
		if !d.IsDir() {
			fi, err := d.Info()
			if err != nil {
				return err
			}
			size += fi.Size()
		}
		return nil
	})
	return size, err
}

// Workers lists the workers that have a store directory, sorted.
func (s Store) Workers() ([]string, error) {
	ents, err := os.ReadDir(s.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("worker sessions: %w", err)
	}
	var out []string
	for _, e := range ents {
		if e.IsDir() && ValidName(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// Expire removes the worker's sessions last saved before now-expiry, never
// the active one or one named in protect, and returns their names.
func (s Store) Expire(worker string, now time.Time, expiry time.Duration, protect ...string) ([]string, error) {
	list, err := s.List(worker)
	if err != nil {
		return nil, err
	}
	var gone []string
	for _, i := range list {
		if i.Active || i.Saved.IsZero() || slices.Contains(protect, i.Name) || !i.Saved.Before(now.Add(-expiry)) {
			continue
		}
		if err := removeSession(s.sessionStore(worker, i.Name).Dir); err != nil {
			return gone, err
		}
		gone = append(gone, i.Name)
	}
	return gone, nil
}

// removeSession deletes one session directory after checking it is a
// private directory, never following a link.
func removeSession(dir string) error {
	if err := private(dir, false); err != nil {
		return err
	}
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("worker sessions: %w", err)
	}
	return nil
}

func readPrivateJSON(p string, v any) error {
	var data []byte
	err := hostledger.ReadFile(p, "worker sessions", func(line []byte) { data = append(data, line...) })
	if err != nil {
		return err
	}
	if data == nil {
		if _, err := os.Lstat(p); err != nil {
			return err
		}
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("worker sessions: %s: %w", p, err)
	}
	return nil
}

// writeAtomic writes b to p (0600) through a temporary file and a rename.
func writeAtomic(p string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(p), ".tmp-active-*")
	if err != nil {
		return fmt.Errorf("worker sessions: %w", err)
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(b); err != nil {
		f.Close()
		return fmt.Errorf("worker sessions: %w", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("worker sessions: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("worker sessions: %w", err)
	}
	if err := os.Rename(tmp, p); err != nil {
		return fmt.Errorf("worker sessions: %w", err)
	}
	ok = true
	return nil
}
