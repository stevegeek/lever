// Package msgstore is Lever's record of chat, one log per room: the posts
// people make on the web page and the replies agents send through the
// broker, in order, with each reader's read mark and each post's delivery
// result.
//
// A room is an opaque id here. The store makes no decision about who may
// read or write a room: its only callers are broker handlers that have
// already asked the rooms table. It does not import that package, so it
// cannot drift into a second copy of the rule.
//
// The broker is the only writer and the only reader. The web page reads
// through the broker, never from a file, so what a person sees is only what
// the broker wrote: a post the broker accepted from a verified login, or a
// reply an agent sent through the broker's tool. Nothing an agent types into
// a hub or a pane reaches it.
//
// Layout, under the directory given to Open:
//
//	<hex(sha256(room))[:32]>/
//	    room            the room id, one line
//	    log.jsonl       msg, delivery and read lines
//	    log.jsonl.1     its rotation
//	    imported.jsonl  old hub history, written once
//	    .lock           held across every write and every reload
//
// The hash keeps logins and agent names out of paths. The room file is
// checked on every load, so a directory that holds another room's log is an
// error and never an answer.
//
// The files sit in the host state directory, outside every jail mount, and
// hostledger refuses a file or directory anyone but the host user can write.
// A room keeps its newest 4 to 8 MiB (the log and one rotation); older
// messages, marks and delivery results are dropped at rotation.
package msgstore

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/stevegeek/lever/internal/hostledger"
	"github.com/stevegeek/lever/internal/mention"
)

// MaxText bounds one message, in characters. It matches the limit the chat
// page and the agents already work to.
const MaxText = 16000

// Delivery states of a person's post. Every post that carries a key starts
// pending; the broker records the result once the agent has it or the send
// failed.
const (
	DeliveryPending = "pending"
	DeliveryOK      = "ok"
	DeliveryFailed  = "failed"
)

const (
	label = "message store"

	// maxImport bounds imported.jsonl. Imported rows are read on every load
	// and kept in memory, so they get the budget of the log and its
	// rotation.
	maxImport = 8 << 20
	// maxRoom bounds a room id and a party string, in bytes.
	maxRoom = 400
	// maxHistory is the largest History page.
	maxHistory = 200
	// subBuffer is how many events a slow subscriber may fall behind before
	// the store drops it; its reader then reconnects and reads again.
	subBuffer = 64
)

// MaxUnread caps Summary.Unread; the page shows "99+" past it.
const MaxUnread = 99

// rotateCap is the size at which log.jsonl moves to log.jsonl.1. Reads take
// both, so a room keeps between one and two caps. A variable so tests can
// rotate without writing megabytes.
var rotateCap int64 = 4 << 20

const (
	roomFile     = "room"
	logFile      = "log.jsonl"
	rotatedFile  = "log.jsonl.1"
	importedFile = "imported.jsonl"
	lockFile     = ".lock"
)

// Message is one message of a room.
type Message struct {
	ID   string    `json:"id"`
	Room string    `json:"room"`
	From string    `json:"from"` // a party string: "user:<login>" | "agent:<name>"
	Text string    `json:"text"`
	Time time.Time `json:"time"`
	// Tier is the person's tier when they posted (operator or contact).
	Tier string `json:"tier,omitempty"`
	// Key is the page's idempotency key on a person's post. A post with a
	// key is the kind the broker delivers, so it alone has a delivery state.
	Key string `json:"key,omitempty"`
	// Delivery is set on read from the delivery lines; Add ignores it.
	Delivery string `json:"delivery,omitempty"`
	// Imported marks history copied in from the old hub chat. It is shown
	// and never verifies or reaches an agent.
	Imported bool `json:"imported,omitempty"`
}

// Event tells a subscriber that a room changed. It carries ids only, never
// text: the reader treats it as a hint to read again, and a bug in whatever
// fans it out can then leak at most a name.
type Event struct {
	Kind string `json:"kind"` // "message" | "delivery" | "read" | "import"
	Room string `json:"room"`
	ID   string `json:"id"` // empty for "import"
	// From is the sender of a message, or the reader who moved a mark.
	From string `json:"from,omitempty"`
}

// Stamp names one message and when it was written.
type Stamp struct {
	ID   string    `json:"id"`
	Time time.Time `json:"time"`
}

// Summary is one reader's view of a room.
type Summary struct {
	Unread        int         // messages from others after the reader's mark, not imported, at most 99
	Read          string      // the reader's mark
	LastOwn       *Stamp      // newest message from the reader, not imported
	LastOther     *Stamp      // newest message from anyone else, not imported
	OtherSinceOwn []time.Time // others' messages after LastOwn (all of them when LastOwn is nil)
}

var (
	ErrInvalid   = errors.New("invalid message")
	ErrKeyReused = errors.New("the key was used for another text")
	ErrImported  = errors.New("the room is already imported")
)

var (
	idRE   = regexp.MustCompile(`^[0-9a-f]{32}$`)
	keyRE  = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
	tierRE = regexp.MustCompile(`^[a-z]{1,32}$`)
)

// ValidRoom reports whether room can name a room: 1 to 400 bytes of valid
// UTF-8 with no control or hidden characters (see hidden). Leading or trailing white space is
// refused too, so the room file (read back trimmed) always compares exactly.
func ValidRoom(room string) bool { return validName(room) }

// validName is ValidRoom's rule; it also bounds a party string.
func validName(s string) bool {
	if s == "" || len(s) > maxRoom || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || hidden(r) {
			return false
		}
	}
	first, _ := utf8.DecodeRuneInString(s)
	last, _ := utf8.DecodeLastRuneInString(s)
	return !unicode.IsSpace(first) && !unicode.IsSpace(last)
}

// ValidID reports whether id has the shape of a message id (the shape of a
// sent-ledger ref, so a web post's ref can be its id).
func ValidID(id string) bool { return idRE.MatchString(id) }

// ValidKey reports whether key can be an idempotency key: 1 to 64 of
// [A-Za-z0-9-].
func ValidKey(key string) bool { return keyRE.MatchString(key) }

// NewID is a fresh random message id: 16 bytes from crypto/rand, in hex.
func NewID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("%s: id: %w", label, err)
	}
	return hex.EncodeToString(b[:]), nil
}

// CheckText refuses text the store will not record: empty or white space
// only, more than max characters (or max itself out of 1..MaxText), invalid
// UTF-8, a control character other than newline and tab, an invisible
// character (see hidden), or, after leading white space, a first character
// that mention.Invisible reports (a mark, a joiner, a variation selector or
// another default-ignorable character: nothing a text can start with, and
// a way to hide a first mention). The error wraps ErrInvalid. Text is
// refused, never cut.
func CheckText(text string, max int) error {
	if max < 1 || max > MaxText {
		return fmt.Errorf("%w: the text limit %d is not in 1..%d", ErrInvalid, max, MaxText)
	}
	if !utf8.ValidString(text) {
		return fmt.Errorf("%w: text is not valid UTF-8", ErrInvalid)
	}
	for _, r := range text {
		if r != '\n' && r != '\t' && unicode.IsControl(r) || hidden(r) {
			return fmt.Errorf("%w: text holds an invisible or control character", ErrInvalid)
		}
	}
	if r, _ := utf8.DecodeRuneInString(strings.TrimLeftFunc(text, unicode.IsSpace)); mention.Invisible(r) {
		return fmt.Errorf("%w: text starts with an invisible character", ErrInvalid)
	}
	if strings.TrimSpace(text) == "" {
		return fmt.Errorf("%w: text is empty", ErrInvalid)
	}
	if n := utf8.RuneCountInString(text); n > max {
		return fmt.Errorf("%w: text is %d characters, over %d", ErrInvalid, n, max)
	}
	return nil
}

// The words TextReason answers with; the broker's routes and tools refuse
// text with them.
const (
	ReasonBadText = "bad-text" // invalid UTF-8, an invisible or control character, or an invisible first character
	ReasonEmpty   = "empty"    // empty or white space only
	ReasonTooLong = "too-long" // over the limit
)

// TextReason is "" for text CheckText(text, max) accepts, else the word
// for why it refuses it.
func TextReason(text string, max int) string {
	if CheckText(text, max) == nil {
		return ""
	}
	switch {
	case !utf8.ValidString(text):
		return ReasonBadText
	case strings.TrimSpace(text) == "":
		return ReasonEmpty
	case utf8.RuneCountInString(text) > max:
		return ReasonTooLong
	}
	return ReasonBadText
}

// hidden reports the characters that are not control characters but still
// make text read differently from what it holds: every format character
// (Unicode category Cf: bidi embeddings, overrides, isolates and marks, the
// zero-width space, the word joiner and the invisible operators, the soft
// hyphen, the byte order mark and the tag characters, so an emoji tag
// sequence is refused too), the line and paragraph separators (a line break
// the page and a pane treat differently) and the Hangul fillers, which draw
// as blank. The joiners U+200C and U+200D stay allowed, since emoji and
// several scripts need them.
func hidden(r rune) bool {
	switch {
	case r == 0x200C, r == 0x200D:
		return false
	case unicode.Is(unicode.Cf, r),
		r == 0x2028, r == 0x2029,
		r == 0x115F, r == 0x1160, r == 0x3164, r == 0xFFA0:
		return true
	}
	return false
}

// line is one record line. K is "msg", "delivery" or "read". Every line
// names its room, and a line naming another room is skipped on load.
type line struct {
	K        string     `json:"k"`
	Room     string     `json:"room"`
	ID       string     `json:"id,omitempty"`
	From     string     `json:"from,omitempty"`
	Text     string     `json:"text,omitempty"`
	Time     *time.Time `json:"time,omitempty"`
	Tier     string     `json:"tier,omitempty"`
	Key      string     `json:"key,omitempty"`
	Imported bool       `json:"imported,omitempty"`
	State    string     `json:"state,omitempty"` // delivery: ok or failed
	By       string     `json:"by,omitempty"`    // read: the reader
	Upto     string     `json:"upto,omitempty"`  // read: the newest message read
}

func msgLine(m Message) line {
	t := m.Time
	return line{K: "msg", Room: m.Room, ID: m.ID, From: m.From, Text: m.Text, Time: &t,
		Tier: m.Tier, Key: m.Key, Imported: m.Imported}
}

// fileStamp is what a file looked like when the cache read it. Files are
// only appended to or renamed, so an unchanged inode, size and mtime mean
// unchanged content. Mode and owner are in it too: a chmod or chown moves
// neither size nor mtime, and a file another user can now write must be
// read again, so the read refuses it.
type fileStamp struct {
	ok    bool
	ino   uint64
	size  int64
	mod   time.Time
	mode  fs.FileMode
	owner int
}

// stamps of the room, imported, rotated and log files, in that order.
type stamps [4]fileStamp

var stampFiles = [4]string{roomFile, importedFile, rotatedFile, logFile}

func statFiles(d string) (stamps, error) {
	var st stamps
	for i, n := range stampFiles {
		fi, err := os.Lstat(filepath.Join(d, n))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return st, fmt.Errorf("%s: %w", label, err)
		}
		owner, _ := hostledger.FileOwner(fi)
		st[i] = fileStamp{ok: true, ino: hostledger.FileID(fi), size: fi.Size(), mod: fi.ModTime(),
			mode: fi.Mode(), owner: owner}
	}
	return st, nil
}

// roomState is one room as parsed from its files.
type roomState struct {
	stamps   stamps
	msgs     []Message      // imported, then log.jsonl.1, then log.jsonl
	index    map[string]int // id -> position in msgs
	keys     map[string]int // key -> position in msgs
	marks    map[string]string
	imported bool
}

func newRoomState() *roomState {
	return &roomState{index: map[string]int{}, keys: map[string]int{}, marks: map[string]string{}}
}

// apply adds one parsed line to the room. imported says which file it came
// from: imported.jsonl holds imported msg lines only, and the log holds no
// imported row. Anything malformed is skipped, so one bad line hides
// itself and nothing else.
func (rs *roomState) apply(room string, l line, imported bool) {
	if l.Room != room {
		return
	}
	switch l.K {
	case "msg":
		if l.Imported != imported || l.Time == nil || !ValidID(l.ID) || !validName(l.From) ||
			CheckText(l.Text, MaxText) != nil || (l.Tier != "" && !tierRE.MatchString(l.Tier)) {
			return
		}
		if _, dup := rs.index[l.ID]; dup {
			return // the first line for an id wins
		}
		m := Message{ID: l.ID, Room: room, From: l.From, Text: l.Text, Time: l.Time.UTC(),
			Tier: l.Tier, Imported: imported}
		if !imported && l.Key != "" {
			if !ValidKey(l.Key) {
				return
			}
			if _, dup := rs.keys[l.Key]; dup {
				return
			}
			m.Key, m.Delivery = l.Key, DeliveryPending
			rs.keys[l.Key] = len(rs.msgs)
		}
		rs.index[l.ID] = len(rs.msgs)
		rs.msgs = append(rs.msgs, m)
	case "delivery":
		i, ok := rs.index[l.ID]
		if imported || !ok || rs.msgs[i].Key == "" || (l.State != DeliveryOK && l.State != DeliveryFailed) {
			return
		}
		rs.msgs[i].Delivery = l.State
	case "read":
		if imported || !validName(l.By) || !ValidID(l.Upto) {
			return
		}
		rs.marks[l.By] = l.Upto
	}
}

// Store is one instance's rooms. Safe for concurrent use; one mutex
// serialises every call, which keeps a key check and its append atomic in
// this process. Across processes (a second broker during a restart
// handoff) each write and each reload holds the room's .lock.
type Store struct {
	dir string
	now func() time.Time

	mu    sync.Mutex
	rooms map[string]*roomState // room id -> parsed room, valid while its stamps match
	subs  map[chan Event]struct{}
}

// Open opens (creating 0700) the store in dir.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	if err := hostledger.CheckDir(dir, label); err != nil {
		return nil, err
	}
	return &Store{dir: dir, now: time.Now, rooms: map[string]*roomState{}, subs: map[chan Event]struct{}{}}, nil
}

// roomDir is the room's directory: a hash of its id, so any id is one safe
// path word that holds no login or name.
func (s *Store) roomDir(room string) string {
	h := sha256.Sum256([]byte(room))
	return filepath.Join(s.dir, hex.EncodeToString(h[:])[:32])
}

func lockRoom(d string) (func(), error) {
	unlock, err := hostledger.LockFile(filepath.Join(d, lockFile))
	if err != nil {
		return nil, fmt.Errorf("%s: lock: %w", label, err)
	}
	return unlock, nil
}

// view is the room for a read. A room with no directory is empty and
// nothing is created. Caller holds s.mu.
func (s *Store) view(room string) (*roomState, error) {
	if !ValidRoom(room) {
		return nil, fmt.Errorf("%w: room", ErrInvalid)
	}
	if err := hostledger.CheckDir(s.dir, label); err != nil {
		return nil, err
	}
	d := s.roomDir(room)
	if _, err := os.Lstat(d); errors.Is(err, fs.ErrNotExist) {
		delete(s.rooms, room)
		return newRoomState(), nil
	} else if err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	if err := hostledger.CheckDir(d, label); err != nil {
		return nil, err
	}
	st, err := statFiles(d)
	if err != nil {
		return nil, err
	}
	if rs := s.rooms[room]; rs != nil && rs.stamps == st {
		return rs, nil
	}
	unlock, err := lockRoom(d)
	if err != nil {
		return nil, err
	}
	defer unlock()
	return s.reload(room, d)
}

// reload parses the room's files into the cache. Caller holds s.mu and the
// room's lock, so no appender rotates between the reads.
func (s *Store) reload(room, d string) (*roomState, error) {
	delete(s.rooms, room)
	st, err := statFiles(d)
	if err != nil {
		return nil, err
	}
	rs := newRoomState()
	if !st[0].ok {
		// No room file: only a directory a writer made and has not yet
		// claimed is allowed to lack one. Logs without it name no room.
		if st[1].ok || st[2].ok || st[3].ok {
			return nil, fmt.Errorf("%s: %s holds logs but no room file", label, d)
		}
		rs.stamps = st
		s.rooms[room] = rs
		return rs, nil
	}
	if err := checkRoomFile(d, room); err != nil {
		return nil, err
	}
	for _, f := range []struct {
		name     string
		imported bool
	}{{importedFile, true}, {rotatedFile, false}, {logFile, false}} {
		err := hostledger.ReadFile(filepath.Join(d, f.name), label, func(raw []byte) {
			var l line
			if json.Unmarshal(raw, &l) != nil {
				return // a torn line
			}
			rs.apply(room, l, f.imported)
		})
		if err != nil {
			return nil, err
		}
	}
	rs.imported = st[1].ok
	rs.stamps = st
	s.rooms[room] = rs
	return rs, nil
}

func checkRoomFile(d, room string) error {
	var lines []string
	if err := hostledger.ReadFile(filepath.Join(d, roomFile), label, func(raw []byte) {
		lines = append(lines, string(raw))
	}); err != nil {
		return err
	}
	if len(lines) != 1 || lines[0] != room {
		return fmt.Errorf("%s: %s belongs to another room", label, d)
	}
	return nil
}

// writeOnce creates p holding data, or fails with fs.ErrExist. The data goes
// to a private temporary file first and is linked into place, so a crash
// never leaves a half-written p.
func writeOnce(p string, data []byte) error {
	id, err := NewID()
	if err != nil {
		return err
	}
	tmp := p + ".tmp-" + id
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY|hostledger.ONoFollow, 0o600)
	if err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	defer os.Remove(tmp)
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	if err := os.Link(tmp, p); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	return nil
}

// write runs fn on the room's current state with the room's lock held,
// making the room's directory and room file first if create is set. A
// write that cannot succeed on an empty room (a read mark, a delivery
// result) passes create false, so a refused call leaves nothing on disk.
// fn returns
// the line to append (nil for none: nothing changed, or fn wrote a file
// itself and the stamps will show it) and the event to publish after it.
// Caller holds s.mu.
func (s *Store) write(room string, create bool, fn func(rs *roomState, d string) (*line, *Event, error)) error {
	if !ValidRoom(room) {
		return fmt.Errorf("%w: room", ErrInvalid)
	}
	if err := hostledger.CheckDir(s.dir, label); err != nil {
		return err
	}
	d := s.roomDir(room)
	if !create {
		if _, err := os.Lstat(d); errors.Is(err, fs.ErrNotExist) {
			_, _, err := fn(newRoomState(), d)
			if err == nil {
				err = fmt.Errorf("%w: the room holds no messages", ErrInvalid)
			}
			return err
		}
	}
	if err := os.Mkdir(d, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%s: %w", label, err)
	}
	if err := hostledger.CheckDir(d, label); err != nil {
		return err
	}
	unlock, err := lockRoom(d)
	if err != nil {
		return err
	}
	defer unlock()
	st, err := statFiles(d)
	if err != nil {
		return err
	}
	if !st[0].ok {
		if st[1].ok || st[2].ok || st[3].ok {
			return fmt.Errorf("%s: %s holds logs but no room file", label, d)
		}
		if !create {
			return fmt.Errorf("%w: the room holds no messages", ErrInvalid)
		}
		if err := writeOnce(filepath.Join(d, roomFile), []byte(room+"\n")); err != nil {
			return err
		}
		if st, err = statFiles(d); err != nil {
			return err
		}
	}
	rs := s.rooms[room]
	if rs == nil || rs.stamps != st {
		if rs, err = s.reload(room, d); err != nil {
			return err
		}
	}
	l, ev, err := fn(rs, d)
	if err != nil {
		return err
	}
	if l != nil {
		if err := s.appendLine(room, d, rs, *l); err != nil {
			return err
		}
	}
	if ev != nil {
		s.publish(*ev)
	}
	return nil
}

// appendLine appends l to the room's log and brings the cache up to date:
// in place when the log grew by exactly this line (one more byte when the
// append first ended a torn line), otherwise by a reload. Caller holds s.mu
// and the room's lock.
func (s *Store) appendLine(room, d string, rs *roomState, l line) error {
	raw, err := json.Marshal(l)
	if err != nil {
		return err
	}
	prev := rs.stamps[3]
	// No File.Lock: the caller already holds the room's lock, and a second
	// flock on another descriptor of the same file would wait on itself.
	f := &hostledger.File{Path: filepath.Join(d, logFile), Label: label, Cap: rotateCap}
	if err := f.Append(l); err != nil {
		delete(s.rooms, room)
		return err
	}
	st, err := statFiles(d)
	if err != nil {
		delete(s.rooms, room)
		return err
	}
	cur := st[3]
	grown := cur.size - prev.size
	if prev.ok && cur.ok && cur.ino == prev.ino &&
		st[0] == rs.stamps[0] && st[1] == rs.stamps[1] && st[2] == rs.stamps[2] &&
		(grown == int64(len(raw))+1 || grown == int64(len(raw))+2) {
		rs.apply(room, l, false)
		rs.stamps = st
		return nil
	}
	if _, err := s.reload(room, d); err != nil {
		return err
	}
	return nil
}

// Add records m in room m.Room and tells subscribers. An empty ID gets a
// fresh one and a zero Time gets now. A message with a Key is a person's
// post and is stored pending. Bad text, a bad id, key, sender or tier, an
// id the room already holds, or an Imported message is ErrInvalid; a key
// the room already holds is ErrKeyReused, whatever the text. The caller is
// expected to have asked ByKey first under its own lock, to answer a replay
// with the first record.
func (s *Store) Add(m Message) (Message, error) {
	if err := CheckText(m.Text, MaxText); err != nil {
		return Message{}, err
	}
	switch {
	case !ValidRoom(m.Room):
		return Message{}, fmt.Errorf("%w: room", ErrInvalid)
	case !validName(m.From):
		return Message{}, fmt.Errorf("%w: sender", ErrInvalid)
	case m.Key != "" && !ValidKey(m.Key):
		return Message{}, fmt.Errorf("%w: key", ErrInvalid)
	case m.Tier != "" && !tierRE.MatchString(m.Tier):
		return Message{}, fmt.Errorf("%w: tier", ErrInvalid)
	case m.Imported:
		return Message{}, fmt.Errorf("%w: Add does not take imported rows", ErrInvalid)
	}
	if m.ID == "" {
		id, err := NewID()
		if err != nil {
			return Message{}, err
		}
		m.ID = id
	} else if !ValidID(m.ID) {
		return Message{}, fmt.Errorf("%w: id", ErrInvalid)
	}
	if m.Time.IsZero() {
		m.Time = s.now()
	}
	m.Time = m.Time.UTC()
	m.Delivery = ""
	if m.Key != "" {
		m.Delivery = DeliveryPending
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.write(m.Room, true, func(rs *roomState, _ string) (*line, *Event, error) {
		if _, dup := rs.index[m.ID]; dup {
			return nil, nil, fmt.Errorf("%w: the room already holds id %s", ErrInvalid, m.ID)
		}
		if _, dup := rs.keys[m.Key]; m.Key != "" && dup {
			return nil, nil, ErrKeyReused
		}
		l := msgLine(m)
		return &l, &Event{Kind: "message", Room: m.Room, ID: m.ID, From: m.From}, nil
	})
	if err != nil {
		return Message{}, err
	}
	return m, nil
}

// ByKey is the room's post with the idempotency key key, if it holds one.
func (s *Store) ByKey(room, key string) (Message, bool, error) {
	if !ValidKey(key) {
		return Message{}, false, fmt.Errorf("%w: key", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs, err := s.view(room)
	if err != nil {
		return Message{}, false, err
	}
	i, ok := rs.keys[key]
	if !ok {
		return Message{}, false, nil
	}
	return rs.msgs[i], true, nil
}

// SetDelivery records the delivery result (DeliveryOK or DeliveryFailed) of
// the post id. Only a post the room holds that carries a key has one.
func (s *Store) SetDelivery(room, id, state string) error {
	_, err := s.setDelivery(room, id, state, false)
	return err
}

// setDelivery is SetDelivery; onlyPending leaves a post that already has a
// result as it is. done reports whether a line was written.
func (s *Store) setDelivery(room, id, state string, onlyPending bool) (done bool, err error) {
	if state != DeliveryOK && state != DeliveryFailed {
		return false, fmt.Errorf("%w: delivery state %q", ErrInvalid, state)
	}
	if !ValidID(id) {
		return false, fmt.Errorf("%w: id", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	err = s.write(room, false, func(rs *roomState, _ string) (*line, *Event, error) {
		i, ok := rs.index[id]
		if !ok || rs.msgs[i].Key == "" {
			return nil, nil, fmt.Errorf("%w: no post %s to deliver", ErrInvalid, id)
		}
		if rs.msgs[i].Delivery == state || onlyPending && rs.msgs[i].Delivery != DeliveryPending {
			return nil, nil, nil
		}
		done = true
		t := s.now().UTC()
		return &line{K: "delivery", Room: room, ID: id, State: state, Time: &t},
			&Event{Kind: "delivery", Room: room, ID: id}, nil
	})
	return done && err == nil, err
}

// FailPending marks failed every post still pending that was written
// before before, in the rooms of the store, and returns how many it
// marked. The broker calls it when it starts: its delivery queue is in
// memory, so a post an earlier broker left pending will never be
// delivered, and the page must not show it as on its way. A post marked ok
// or failed meanwhile is left as it is.
//
// dirs names the room directories to sweep, as an earlier call returned
// them; nil sweeps every room. A room or a post that cannot be read or
// written is skipped and named in the error, and its directory is in
// failed, so a later call can sweep only those; the others are still
// swept. When the store directory itself cannot be read, failed is dirs.
func (s *Store) FailPending(before time.Time, dirs []string) (n int, failed []string, err error) {
	if err := hostledger.CheckDir(s.dir, label); err != nil {
		return 0, dirs, err
	}
	var entries []os.DirEntry
	if dirs == nil {
		if entries, err = os.ReadDir(s.dir); err != nil {
			return 0, dirs, fmt.Errorf("%s: %w", label, err)
		}
	} else {
		for _, d := range dirs {
			fi, err := os.Lstat(filepath.Join(s.dir, d))
			if errors.Is(err, fs.ErrNotExist) {
				continue // gone: nothing left to sweep
			}
			if err != nil {
				return 0, dirs, fmt.Errorf("%s: %w", label, err)
			}
			entries = append(entries, fs.FileInfoToDirEntry(fi))
		}
	}
	var errs []error
	for _, e := range entries {
		if !e.IsDir() || !roomDirRE.MatchString(e.Name()) {
			continue
		}
		room, err := s.roomOf(filepath.Join(s.dir, e.Name()))
		if err != nil {
			errs, failed = append(errs, err), append(failed, e.Name())
			continue
		}
		if room == "" {
			continue // a directory a writer made and has not claimed yet
		}
		s.mu.Lock()
		var ids []string
		rs, err := s.view(room)
		if err == nil {
			for _, m := range rs.msgs {
				if m.Key != "" && m.Delivery == DeliveryPending && m.Time.Before(before) {
					ids = append(ids, m.ID)
				}
			}
		}
		s.mu.Unlock()
		if err != nil {
			errs, failed = append(errs, err), append(failed, e.Name())
			continue
		}
		bad := false
		for _, id := range ids {
			done, err := s.setDelivery(room, id, DeliveryFailed, true)
			if err != nil {
				errs, bad = append(errs, err), true
				continue
			}
			if done {
				n++
			}
		}
		if bad {
			failed = append(failed, e.Name())
		}
	}
	return n, failed, errors.Join(errs...)
}

// roomDirRE is the name of a room's directory (roomDir).
var roomDirRE = regexp.MustCompile(`^[0-9a-f]{32}$`)

// roomOf reads the room id a room directory names: "" when it has no room
// file yet. A room file whose id does not hash to its directory is an
// error.
func (s *Store) roomOf(d string) (string, error) {
	if _, err := os.Lstat(filepath.Join(d, roomFile)); errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	var lines []string
	if err := hostledger.ReadFile(filepath.Join(d, roomFile), label, func(raw []byte) {
		lines = append(lines, string(raw))
	}); err != nil {
		return "", err
	}
	if len(lines) != 1 || !ValidRoom(lines[0]) || s.roomDir(lines[0]) != d {
		return "", fmt.Errorf("%s: %s holds a room file that does not name it", label, d)
	}
	return lines[0], nil
}

// MarkRead moves reader's mark in room to the message id. Marks are per
// reader. The id must be one the room holds and at or after the reader's
// current mark, so a stale tab cannot move it back and an unknown id cannot
// make every message unread. A mark already at id is left as it is.
func (s *Store) MarkRead(room, reader, id string) error {
	if !validName(reader) {
		return fmt.Errorf("%w: reader", ErrInvalid)
	}
	if !ValidID(id) {
		return fmt.Errorf("%w: id", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.write(room, false, func(rs *roomState, _ string) (*line, *Event, error) {
		i, ok := rs.index[id]
		if !ok {
			return nil, nil, fmt.Errorf("%w: the room holds no message %s", ErrInvalid, id)
		}
		if cur, ok := rs.index[rs.marks[reader]]; ok {
			if i < cur {
				return nil, nil, fmt.Errorf("%w: the read mark cannot move back", ErrInvalid)
			}
			if i == cur {
				return nil, nil, nil
			}
		}
		t := s.now().UTC()
		return &line{K: "read", Room: room, By: reader, Upto: id, Time: &t},
			&Event{Kind: "read", Room: room, ID: id, From: reader}, nil
	})
}

// History is up to limit messages (at most 200; 0 or less means 200) of
// room before the message before (the newest when before is empty), oldest
// first, and whether older ones exist. An id the room no longer holds gives
// an empty page.
func (s *Store) History(room, before string, limit int) ([]Message, bool, error) {
	if before != "" && !ValidID(before) {
		return nil, false, fmt.Errorf("%w: id", ErrInvalid)
	}
	if limit <= 0 || limit > maxHistory {
		limit = maxHistory
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs, err := s.view(room)
	if err != nil {
		return nil, false, err
	}
	end := len(rs.msgs)
	if before != "" {
		i, ok := rs.index[before]
		if !ok {
			return nil, false, nil
		}
		end = i
	}
	start := max(end-limit, 0)
	// A copy: the cache must not change under the caller, nor the caller
	// change the cache.
	return append([]Message(nil), rs.msgs[start:end]...), start > 0, nil
}

// Summary is reader's view of room: what it has not read, and the newest
// message on each side. Imported rows count for none of it.
func (s *Store) Summary(room, reader string) (Summary, error) {
	if !validName(reader) {
		return Summary{}, fmt.Errorf("%w: reader", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs, err := s.view(room)
	if err != nil {
		return Summary{}, err
	}
	sum := Summary{Read: rs.marks[reader]}
	// A mark that rotated away (or was never set) is before every message,
	// so all of the others' messages count.
	mark := -1
	if i, ok := rs.index[sum.Read]; ok {
		mark = i
	}
	for i, m := range rs.msgs {
		if m.Imported {
			continue
		}
		if m.From == reader {
			sum.LastOwn = &Stamp{ID: m.ID, Time: m.Time}
			sum.OtherSinceOwn = nil
			continue
		}
		sum.LastOther = &Stamp{ID: m.ID, Time: m.Time}
		sum.OtherSinceOwn = append(sum.OtherSinceOwn, m.Time)
		if i > mark && sum.Unread < MaxUnread {
			sum.Unread++
		}
	}
	return sum, nil
}

// Unread is the ids, of ids, that reader has not read in room: messages
// from someone else after reader's mark, not imported (as Summary counts
// them). An id the room does not hold is left out.
func (s *Store) Unread(room, reader string, ids []string) (map[string]bool, error) {
	if !validName(reader) {
		return nil, fmt.Errorf("%w: reader", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs, err := s.view(room)
	if err != nil {
		return nil, err
	}
	mark := -1
	if i, ok := rs.index[rs.marks[reader]]; ok {
		mark = i
	}
	out := map[string]bool{}
	for _, id := range ids {
		i, ok := rs.index[id]
		if !ok || i <= mark {
			continue
		}
		if m := rs.msgs[i]; m.From != reader && !m.Imported {
			out[id] = true
		}
	}
	return out, nil
}

// Import writes msgs to the room's imported.jsonl, once. They are stored
// with Imported set, no key and no delivery state, in time order (stable,
// so equal times keep the order given). Every message must be valid and
// have a time; an empty ID gets a fresh one. If the rows exceed the room's
// budget the oldest are dropped, as rotation would drop them. An empty
// import still marks the room done. A second import is ErrImported.
func (s *Store) Import(room string, msgs []Message) error {
	if !ValidRoom(room) {
		return fmt.Errorf("%w: room", ErrInvalid)
	}
	rows := make([]Message, len(msgs))
	seen := map[string]bool{}
	for i, m := range msgs {
		if m.Room != "" && m.Room != room {
			return fmt.Errorf("%w: a message of another room", ErrInvalid)
		}
		if err := CheckText(m.Text, MaxText); err != nil {
			return err
		}
		switch {
		case !validName(m.From):
			return fmt.Errorf("%w: sender", ErrInvalid)
		case m.Tier != "" && !tierRE.MatchString(m.Tier):
			return fmt.Errorf("%w: tier", ErrInvalid)
		case m.Time.IsZero():
			return fmt.Errorf("%w: an imported row needs its time", ErrInvalid)
		}
		if m.ID == "" {
			id, err := NewID()
			if err != nil {
				return err
			}
			m.ID = id
		} else if !ValidID(m.ID) {
			return fmt.Errorf("%w: id", ErrInvalid)
		}
		if seen[m.ID] {
			return fmt.Errorf("%w: id %s twice", ErrInvalid, m.ID)
		}
		seen[m.ID] = true
		rows[i] = Message{ID: m.ID, Room: room, From: m.From, Text: m.Text, Time: m.Time.UTC(),
			Tier: m.Tier, Imported: true}
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Time.Before(rows[j].Time) })
	enc := make([][]byte, len(rows))
	for i, m := range rows {
		raw, err := json.Marshal(msgLine(m))
		if err != nil {
			return err
		}
		enc[i] = append(raw, '\n')
	}
	// Keep the newest rows that fit.
	first, size := len(enc), 0
	for first > 0 && size+len(enc[first-1]) <= maxImport {
		first--
		size += len(enc[first])
	}
	data := make([]byte, 0, size)
	for _, b := range enc[first:] {
		data = append(data, b...)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.write(room, true, func(rs *roomState, d string) (*line, *Event, error) {
		if rs.imported {
			return nil, nil, ErrImported
		}
		for _, m := range rows[first:] {
			if _, dup := rs.index[m.ID]; dup {
				return nil, nil, fmt.Errorf("%w: the room already holds id %s", ErrInvalid, m.ID)
			}
		}
		err := writeOnce(filepath.Join(d, importedFile), data)
		if errors.Is(err, fs.ErrExist) {
			return nil, nil, ErrImported
		}
		if err != nil {
			return nil, nil, err
		}
		// An open page reads the room again and shows the old rows.
		return nil, &Event{Kind: "import", Room: room}, nil
	})
}

// Imported reports whether room has been imported.
func (s *Store) Imported(room string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rs, err := s.view(room)
	if err != nil {
		return false, err
	}
	return rs.imported, nil
}

// Subscribe returns a channel of every room's events and its cancel. The
// channel is closed on cancel, or when the subscriber falls subBuffer
// events behind.
func (s *Store) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, subBuffer)
	s.mu.Lock()
	s.subs[ch] = struct{}{}
	s.mu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			s.mu.Lock()
			if _, ok := s.subs[ch]; ok {
				delete(s.subs, ch)
				close(ch)
			}
			s.mu.Unlock()
		})
	}
}

// publish never blocks: a full subscriber is dropped. Caller holds s.mu.
func (s *Store) publish(e Event) {
	for ch := range s.subs {
		select {
		case ch <- e:
		default:
			delete(s.subs, ch)
			close(ch)
		}
	}
}
