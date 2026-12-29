// Package msgstore is the chat server's record of chat, one log per room:
// every signed message in order, each recipient's delivery state and each
// reader's read mark.
//
// A room is an opaque id here. The store makes no decision about who may
// read or write a room and checks only shapes: its one caller is the chat
// server (package chatserver), which decides which instance may touch which
// room, and the broker decides everything inside an instance.
//
// Layout, under the directory given to Open:
//
//	<hex(sha256(room))[:32]>/
//	    room            the room id, one line
//	    log.jsonl       msg, delivery and read lines
//	    log.jsonl.1     its rotation
//	    .lock           held across every write and every reload
//
// The hash keeps logins and agent names out of paths. The room file is
// checked on every load, so a directory that holds another room's log is an
// error and never an answer.
//
// The files sit in the host state directory, outside every jail mount, and
// hostledger refuses a file or directory anyone but the host user can write.
// A room keeps 4 to 8 MiB (the log and one rotation). Rotation drops the
// oldest messages of the instances that hold the most of it (rotate.go), so
// no instance pushes out another's.
package msgstore

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/stevegeek/lever/internal/chatfiles"
	"github.com/stevegeek/lever/internal/hostledger"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/mention"
)

// MaxText bounds one message, in characters. It matches the limit the chat
// page and the agents already work to.
const MaxText = 16000

const (
	label = "message store"

	// maxRoom bounds a room id and a party string, in bytes.
	maxRoom = 400
	// maxHistory is the largest page.
	maxHistory = 200
)

// MaxUnread caps Summary.Unread; the page shows "99+" past it.
const MaxUnread = 99

// rotateCap is the size past which log.jsonl is folded into log.jsonl.1
// (rotate), and the most that file keeps of messages. Reads take both, so a
// room holds up to two caps. A variable so tests can rotate without writing
// megabytes.
var rotateCap int64 = 4 << 20

const (
	roomFile    = "room"
	logFile     = "log.jsonl"
	rotatedFile = "log.jsonl.1"
	lockFile    = ".lock"
)

// Message is one message of a room.
type Message struct {
	ID   string `json:"id"`
	Room string `json:"room"`
	From string `json:"from"` // a party string: "user:<login>" | "agent:<name>"
	// To is the parties the sender addressed; empty means every agent in
	// the room. Set by Post only.
	To []string `json:"to,omitempty"`
	// Seq is the store's number for the message in its room: 1, 2, 3 in the
	// order the room's messages were written, kept across rotation. It is
	// not signed. Rows written before sequence numbers existed have none
	// (0).
	Seq uint64 `json:"seq,omitempty"`
	// Kind is KindMsg or KindSystem; "" on an imported row.
	Kind string    `json:"kind,omitempty"`
	Text string    `json:"text"`
	Time time.Time `json:"time"`
	// Tier is the person's tier when they posted (operator or contact).
	Tier string `json:"tier,omitempty"`
	// Sig is the sending instance's signature over the message (package
	// identity). The store keeps it and checks only its shape.
	Sig string `json:"sig,omitempty"`
	// Key is a person's idempotency key, per sender.
	Key string `json:"key,omitempty"`
	// States is a message Post wrote: one delivery state (State*) for each
	// recipient party. Post takes the first states; SetState moves them.
	// Server state, not signed.
	States map[string]string `json:"states,omitempty"`
	// Imported marks history copied in from the old hub chat by the
	// upgrade: numbered like any row, signed in the import form (package
	// identity), with no kind, tier, key, addressees, states or files. It is shown
	// and never verifies as a delivery or reaches an agent.
	Imported bool `json:"imported,omitempty"`
	// Files are the files of a KindMsg message, signed with it (CheckFiles).
	// Their bytes are the chat server's, never this store's.
	Files []File `json:"files,omitempty"`
}

// File is one file of a message.
type File = identity.File

// Bounds of a message's files.
const (
	MaxFiles = 8
	// MaxFile is the most bytes of one file.
	MaxFile = 100 << 20
)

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
	// ErrConflict is Post's answer to an id the room holds with other
	// content.
	ErrConflict = errors.New("the room holds another message with this id")
	// ErrState is SetState's answer to a move out of a final state.
	ErrState = errors.New("the delivery state is final")
)

// Kinds of a message Post writes.
const (
	KindMsg    = "msg"    // a party's message
	KindSystem = "system" // a line the broker wrote (an agent stopped, an agent was started)
)

// Delivery states of one recipient of a message Post wrote. Pending and
// queued may move; the other four are final.
const (
	StatePending   = "pending"
	StateQueued    = "queued"
	StateDelivered = "delivered"
	StateFailed    = "failed"
	StateExpired   = "expired"
	StateSkipped   = "skipped"
)

// ValidState reports whether s is a delivery state of a recipient.
func ValidState(s string) bool {
	switch s {
	case StatePending, StateQueued, StateDelivered, StateFailed, StateExpired, StateSkipped:
		return true
	}
	return false
}

// finalState reports a state SetState never moves out of.
func finalState(s string) bool { return s != StatePending && s != StateQueued }

// MaxParties bounds a message's To and its States: the parties one message
// names.
const MaxParties = 64

// maxSig bounds a signature: an Ed25519 signature in padded base64 is 88
// bytes.
const maxSig = 128

var (
	keyRE    = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
	tierRE   = regexp.MustCompile(`^[a-z]{1,32}$`)
	sha256RE = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ValidRoom reports whether room can name a room: 1 to 400 bytes of valid
// UTF-8 with no control or hidden characters (see ids.Hidden). Leading or trailing white space is
// refused too, so the room file (read back trimmed) always compares exactly.
func ValidRoom(room string) bool { return validName(room) }

// validName is ValidRoom's rule; it also bounds a party string.
func validName(s string) bool {
	if s == "" || len(s) > maxRoom || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || ids.Hidden(r) {
			return false
		}
	}
	first, _ := utf8.DecodeRuneInString(s)
	last, _ := utf8.DecodeLastRuneInString(s)
	return !unicode.IsSpace(first) && !unicode.IsSpace(last)
}

// ValidID reports whether id has the shape of a message id of package ids
// ("<instance>.<32 hex>"). The store does not check whose id it is; the
// chat server does.
func ValidID(id string) bool { return ids.ValidMessage(id) }

// ValidKey reports whether key can be an idempotency key: 1 to 64 of
// [A-Za-z0-9-].
func ValidKey(key string) bool { return keyRE.MatchString(key) }

// CheckText refuses text the store will not record: empty or white space
// only, more than max characters (or max itself out of 1..MaxText), invalid
// UTF-8, a control character other than newline and tab, an invisible
// character (see ids.Hidden), or, after leading white space, a first character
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
		if r != '\n' && r != '\t' && unicode.IsControl(r) || ids.Hidden(r) {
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

// CheckFiles refuses a list of files the store will not record: more than
// MaxFiles, a name chatfiles.SanitizeName would change, a size outside 1 to
// MaxFile, a SHA-256 that is not 64 lower-case hex digits, or a name or a
// SHA-256 listed twice.
func CheckFiles(files []File) error {
	if len(files) > MaxFiles {
		return fmt.Errorf("%w: more than %d files", ErrInvalid, MaxFiles)
	}
	for i, f := range files {
		switch {
		case f.Name == "" || chatfiles.SanitizeName(f.Name) != f.Name:
			return fmt.Errorf("%w: file name", ErrInvalid)
		case f.Size < 1 || f.Size > MaxFile:
			return fmt.Errorf("%w: a file is 1 to %d bytes", ErrInvalid, MaxFile)
		case !ValidSHA256(f.SHA256):
			return fmt.Errorf("%w: file sha256", ErrInvalid)
		}
		for _, g := range files[:i] {
			if g.Name == f.Name || g.SHA256 == f.SHA256 {
				return fmt.Errorf("%w: a file listed twice", ErrInvalid)
			}
		}
	}
	return nil
}

// ValidSHA256 reports whether s is 64 lower-case hex digits.
func ValidSHA256(s string) bool { return sha256RE.MatchString(s) }

// CheckBody checks a message's text and files together: CheckText at
// MaxText, but a message with files may have no text at all.
func CheckBody(text string, files []File) error {
	if err := CheckFiles(files); err != nil {
		return err
	}
	if text == "" && len(files) > 0 {
		return nil
	}
	return CheckText(text, MaxText)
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

// line is one record line. K is "msg", "delivery" or "read". Every line
// names its room, and a line naming another room is skipped on load.
//
// Seq is a msg line's sequence number, or on a read line the number of the
// message Upto names, which places the mark once that message is gone. Top,
// on every other line, is the room's highest sequence number when the line
// was written, so the next number survives a rotation that leaves no msg
// line in either file.
type line struct {
	K        string            `json:"k"`
	Room     string            `json:"room"`
	ID       string            `json:"id,omitempty"`
	From     string            `json:"from,omitempty"`
	To       []string          `json:"to,omitempty"`
	Seq      uint64            `json:"seq,omitempty"`
	Top      uint64            `json:"top,omitempty"`
	Kind     string            `json:"kind,omitempty"`
	Text     string            `json:"text,omitempty"`
	Time     *time.Time        `json:"time,omitempty"`
	Tier     string            `json:"tier,omitempty"`
	Sig      string            `json:"sig,omitempty"`
	Key      string            `json:"key,omitempty"`
	Imported bool              `json:"imported,omitempty"`
	Files    []File            `json:"files,omitempty"`
	States   map[string]string `json:"states,omitempty"` // msg: the first state of each recipient
	Party    string            `json:"party,omitempty"`  // delivery: the recipient whose state moves
	State    string            `json:"state,omitempty"`  // delivery: a State* of Party
	By       string            `json:"by,omitempty"`     // read: the reader
	Upto     string            `json:"upto,omitempty"`   // read: the newest message read
}

func msgLine(m Message) line {
	t := m.Time
	return line{K: "msg", Room: m.Room, ID: m.ID, From: m.From, To: m.To, Seq: m.Seq, Kind: m.Kind,
		Text: m.Text, Time: &t, Tier: m.Tier, Sig: m.Sig, Key: m.Key, Imported: m.Imported, Files: m.Files, States: m.States}
}

// checkPosted checks the fields Post adds: the kind, To, the states, that
// only a party's message has files, and the signature's shape.
func checkPosted(kind string, to []string, states map[string]string, files []File, sig string) error {
	switch {
	case kind != KindMsg && kind != KindSystem:
		return fmt.Errorf("%w: kind", ErrInvalid)
	case kind == KindSystem && len(files) != 0:
		return fmt.Errorf("%w: a system message has no files", ErrInvalid)
	case len(to) > MaxParties:
		return fmt.Errorf("%w: more than %d addressed parties", ErrInvalid, MaxParties)
	case len(states) > MaxParties:
		return fmt.Errorf("%w: more than %d recipients", ErrInvalid, MaxParties)
	case sig == "" || len(sig) > maxSig || !sigRE.MatchString(sig):
		return fmt.Errorf("%w: signature", ErrInvalid)
	}
	seen := make(map[string]bool, len(to))
	for _, p := range to {
		if !validName(p) || strings.Contains(p, ",") || seen[p] {
			return fmt.Errorf("%w: addressed party", ErrInvalid)
		}
		seen[p] = true
	}
	for p, st := range states {
		if !validName(p) || !ValidState(st) {
			return fmt.Errorf("%w: recipient state", ErrInvalid)
		}
	}
	return nil
}

// checkImported checks what an imported row may carry: no kind, tier, key,
// addressees, states or files, and a signature of the right shape.
func checkImported(kind, tier, key string, to []string, states map[string]string, files []File, sig string) error {
	switch {
	case kind != "":
		return fmt.Errorf("%w: an imported row has no kind", ErrInvalid)
	case tier != "" || key != "" || len(to) != 0 || len(states) != 0 || len(files) != 0:
		return fmt.Errorf("%w: an imported row has no tier, key, addressees, states or files", ErrInvalid)
	case sig == "" || len(sig) > maxSig || !sigRE.MatchString(sig):
		return fmt.Errorf("%w: signature", ErrInvalid)
	}
	return nil
}

// sigRE is the alphabet of standard base64.
var sigRE = regexp.MustCompile(`^[A-Za-z0-9+/]+=*$`)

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

// stamps of the room, rotated and log files, in that order.
type stamps [3]fileStamp

var stampFiles = [3]string{roomFile, rotatedFile, logFile}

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
	stamps stamps
	top    uint64         // the highest sequence number any line names
	msgs   []Message      // log.jsonl.1, then log.jsonl
	index  map[string]int // id -> position in msgs
	keys   map[string]int // postKey -> position in msgs
	marks  map[string]mark
	names  map[string]string // one copy of each party, kind, tier and state
	mem    int64             // about what the room takes in memory
}

// mark is one reader's read mark: the message's id, and its number (0 for
// a message with none), which places the mark once the message is gone.
type mark struct {
	id  string
	seq uint64
}

// What a room and a row take in memory beyond their text, for
// roomState.mem: rounded up from the sizes of the structures and maps
// (TestCacheCountsMemory).
const (
	roomMem  = 2 << 10
	rowMem   = 384
	stateMem = 340 // the map of up to 8 states
	fileMem  = 160 // a file beside its name
)

// name is the room's own copy of s, so the names every row repeats are held
// once.
func (rs *roomState) name(s string) string {
	if s == "" {
		return ""
	}
	n, ok := rs.names[s]
	if !ok {
		n = strings.Clone(s)
		rs.names[n] = n
		rs.mem += int64(len(n)) + 64
	}
	return n
}

// markAt is the position in msgs of the newest message reader's mark
// covers, or -1 for none: that of the message it names, or when that is
// gone, of the newest one left that was written before it.
func (rs *roomState) markAt(reader string) int {
	mk := rs.marks[reader]
	if i, ok := rs.index[mk.id]; ok {
		return i
	}
	if mk.seq == 0 {
		return -1
	}
	return sort.Search(len(rs.msgs), func(i int) bool { return rs.msgs[i].Seq > mk.seq }) - 1
}

// postKey indexes a posted message's key per sender, so one sender's key
// never answers with another sender's message. A key holds no newline.
func postKey(from, key string) string { return from + "\n" + key }

func newRoomState() *roomState {
	return &roomState{index: map[string]int{}, keys: map[string]int{}, marks: map[string]mark{},
		names: map[string]string{}, mem: roomMem}
}

// apply adds one parsed line to the room. Anything malformed is skipped,
// so one bad line hides itself and nothing else.
func (rs *roomState) apply(room string, l line) {
	if l.Room != room {
		return
	}
	if l.K != "msg" && l.Top > rs.top {
		rs.top = l.Top
	}
	switch l.K {
	case "msg":
		// Every numbered line raises the top before any check, so a number
		// a skipped line holds is never handed out again.
		prevTop := rs.top
		if l.Seq > rs.top {
			rs.top = l.Seq
		}
		if l.Time == nil || !ValidID(l.ID) || !validName(l.From) ||
			CheckBody(l.Text, l.Files) != nil || (l.Tier != "" && !tierRE.MatchString(l.Tier)) {
			return
		}
		// A sequence number is new and only grows; a line that breaks the
		// order is not the store's and is skipped. Stage 1 rows have none.
		if l.Seq != 0 && l.Seq <= prevTop {
			return
		}
		// An unnumbered row only comes before every numbered one (stage 1
		// wrote them; Post numbers every row), so numbers never step back
		// through msgs.
		if l.Seq == 0 && prevTop != 0 {
			return
		}
		posted := l.Kind != ""
		switch {
		case l.Imported:
			if l.Seq == 0 || checkImported(l.Kind, l.Tier, l.Key, l.To, l.States, l.Files, l.Sig) != nil {
				return
			}
		case posted:
			if l.Seq == 0 || checkPosted(l.Kind, l.To, l.States, l.Files, l.Sig) != nil {
				return
			}
		}
		if _, dup := rs.index[l.ID]; dup {
			return // the first line for an id wins
		}
		m := Message{ID: l.ID, Room: rs.name(room), From: rs.name(l.From), Seq: l.Seq, Text: l.Text, Time: l.Time.UTC(),
			Tier: rs.name(l.Tier), Imported: l.Imported}
		if l.Imported {
			m.Sig = l.Sig
		}
		if posted {
			m.Kind, m.Sig, m.Files = rs.name(l.Kind), l.Sig, l.Files
			for _, f := range l.Files {
				rs.mem += int64(len(f.Name)) + fileMem
			}
			for _, p := range l.To {
				m.To = append(m.To, rs.name(p))
			}
			m.States = make(map[string]string, len(l.States))
			for p, st := range l.States {
				m.States[rs.name(p)] = rs.name(st)
			}
		}
		if !l.Imported && l.Key != "" {
			if !ValidKey(l.Key) {
				return
			}
			k := l.Key
			if posted {
				k = postKey(l.From, l.Key)
			}
			if _, dup := rs.keys[k]; dup {
				return
			}
			m.Key = l.Key
			rs.keys[k] = len(rs.msgs)
			rs.mem += int64(len(k)+len(l.Key)) + 64
		}
		rs.index[l.ID] = len(rs.msgs)
		rs.msgs = append(rs.msgs, m)
		rs.mem += rowMem + int64(len(m.ID)+len(m.Text)+len(m.Sig)+32*len(m.To)+stateMem*((len(m.States)+7)/8))
	case "delivery":
		i, ok := rs.index[l.ID]
		if !ok {
			return
		}
		// One recipient of a posted message: only a recipient it was posted
		// with, never out of a final state.
		cur, isRecipient := rs.msgs[i].States[l.Party]
		if !isRecipient || !ValidState(l.State) || finalState(cur) || cur == StateQueued && l.State == StatePending {
			return
		}
		rs.msgs[i].States[rs.name(l.Party)] = rs.name(l.State)
	case "read":
		if !validName(l.By) || !ValidID(l.Upto) {
			return
		}
		mk := mark{id: l.Upto, seq: l.Seq}
		if i, ok := rs.index[l.Upto]; ok {
			mk.seq = rs.msgs[i].Seq
		}
		if _, ok := rs.marks[l.By]; !ok {
			rs.mem += int64(len(l.By)) + 128
		}
		rs.marks[l.By] = mk
	}
}

// Store is one instance's rooms. Safe for concurrent use; one mutex
// serialises every call, which keeps a key check and its append atomic in
// this process. Across processes (a second broker during a restart
// handoff) each write and each reload holds the room's .lock.
type Store struct {
	dir string
	now func() time.Time

	mu      sync.Mutex
	cache   *Cache          // the parsed rooms, each valid while its stamps match
	rotated map[string]bool // the rooms rotated since Rotated last said so
}

// ShareCache makes the store keep its parsed rooms in c, which other stores
// use too, so the memory of all of them has one bound. Call it before the
// store is used.
func (s *Store) ShareCache(c *Cache) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cache.dropStore(s)
	s.cache = c
}

// HasRoom reports whether room has a directory: whether a write made it. A
// malformed room id has none.
func (s *Store) HasRoom(room string) (bool, error) {
	if !ValidRoom(room) {
		return false, nil
	}
	_, err := os.Lstat(s.roomDir(room))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("%s: %w", label, err)
	}
	return true, nil
}

// Usage counts the store's rooms (its directories named as a room's) and
// the bytes of the files in every directory, a room's or not (a chat
// server keeps its records in one). It reads the directory itself, not the
// cache; a quota calls it now and then, never on every write.
func (s *Store) Usage() (rooms int, bytes int64, err error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return 0, 0, fmt.Errorf("%s: %w", label, err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if roomDirName(e.Name()) {
			rooms++
		}
		files, err := os.ReadDir(filepath.Join(s.dir, e.Name()))
		if err != nil {
			return 0, 0, fmt.Errorf("%s: %w", label, err)
		}
		for _, f := range files {
			if fi, err := f.Info(); err == nil && fi.Mode().IsRegular() {
				bytes += fi.Size()
			}
		}
	}
	return rooms, bytes, nil
}

// Open opens (creating 0700) the store in dir.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	if err := hostledger.CheckDir(dir, label); err != nil {
		return nil, err
	}
	return &Store{dir: dir, now: time.Now, cache: NewCache(defaultCache), rotated: map[string]bool{}}, nil
}

// DeleteRoom removes room and every message, mark and state in it. A room
// with no directory is already gone and is not an error. It holds the
// store's lock and the room's, so no write of this store runs across it;
// a caller that checks a room's existence before a write (a chat server's
// shared rooms) holds its own lock across that check and this call.
func (s *Store) DeleteRoom(room string) error {
	if !ValidRoom(room) {
		return fmt.Errorf("%w: room", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cache.drop(s, room)
	if err := hostledger.CheckDir(s.dir, label); err != nil {
		return err
	}
	d := s.roomDir(room)
	if _, err := os.Lstat(d); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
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
	if err := os.RemoveAll(d); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	return nil
}

// Prune removes every room directory whose room file was read cleanly and
// names a room keep refuses, and every directory that holds no room file
// at all. A directory whose room file cannot be read (a mode, an owner or
// a link the checks refuse, an I/O error) or does not name the room of
// that directory is kept and counted in unread: messages are never removed
// on a doubt. It is for a store whose rooms another list decides (a chat
// server's shared rooms), run when the store is opened, before any write.
func (s *Store) Prune(keep func(room string) bool) (removed, unread int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := hostledger.CheckDir(s.dir, label); err != nil {
		return 0, 0, err
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return 0, 0, fmt.Errorf("%s: %w", label, err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		d := filepath.Join(s.dir, e.Name())
		rf := filepath.Join(d, roomFile)
		if _, lerr := os.Lstat(rf); lerr != nil && !errors.Is(lerr, fs.ErrNotExist) {
			unread++
			continue
		} else if lerr == nil {
			var lines []string
			rerr := hostledger.ReadFile(rf, label, func(raw []byte) {
				lines = append(lines, string(raw))
			})
			if rerr != nil || len(lines) != 1 || d != s.roomDir(lines[0]) {
				unread++
				continue
			}
			if keep(lines[0]) {
				continue
			}
		}
		if err := os.RemoveAll(d); err != nil {
			return removed, unread, fmt.Errorf("%s: %w", label, err)
		}
		removed++
	}
	s.cache.dropStore(s)
	return removed, unread, nil
}

// roomDir is the room's directory: a hash of its id, so any id is one safe
// path word that holds no login or name.
func (s *Store) roomDir(room string) string {
	h := sha256.Sum256([]byte(room))
	return filepath.Join(s.dir, hex.EncodeToString(h[:])[:32])
}

// roomDirName reports whether name has the form of roomDir's last element.
func roomDirName(name string) bool {
	if len(name) != 32 {
		return false
	}
	_, err := hex.DecodeString(name)
	return err == nil && strings.ToLower(name) == name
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
		s.cache.drop(s, room)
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
	if rs := s.cache.get(s, room); rs != nil && rs.stamps == st {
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
	s.cache.drop(s, room)
	st, err := statFiles(d)
	if err != nil {
		return nil, err
	}
	rs := newRoomState()
	if !st[0].ok {
		// No room file: only a directory a writer made and has not yet
		// claimed is allowed to lack one. Logs without it name no room.
		if st[1].ok || st[2].ok {
			return nil, fmt.Errorf("%s: %s holds logs but no room file", label, d)
		}
		rs.stamps = st
		s.cache.put(s, room, rs)
		return rs, nil
	}
	if err := checkRoomFile(d, room); err != nil {
		return nil, err
	}
	// A parsed room takes up to about twice its files (TestCacheCountsMemory).
	release := s.cache.reserve(s, 2*(st[1].size+st[2].size))
	for _, name := range []string{rotatedFile, logFile} {
		err := hostledger.ReadFile(filepath.Join(d, name), label, func(raw []byte) {
			var l line
			if json.Unmarshal(raw, &l) != nil {
				return // a torn line
			}
			rs.apply(room, l)
		})
		if err != nil {
			release()
			return nil, err
		}
	}
	release()
	rs.stamps = st
	s.cache.put(s, room, rs)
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
	var rnd [16]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	tmp := p + ".tmp-" + hex.EncodeToString(rnd[:])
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
// itself and the stamps will show it).
// Caller holds s.mu.
func (s *Store) write(room string, create bool, fn func(rs *roomState, d string) (*line, error)) error {
	if !ValidRoom(room) {
		return fmt.Errorf("%w: room", ErrInvalid)
	}
	if err := hostledger.CheckDir(s.dir, label); err != nil {
		return err
	}
	d := s.roomDir(room)
	if !create {
		if _, err := os.Lstat(d); errors.Is(err, fs.ErrNotExist) {
			_, err := fn(newRoomState(), d)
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
		if st[1].ok || st[2].ok {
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
	rs := s.cache.get(s, room)
	if rs == nil || rs.stamps != st {
		if rs, err = s.reload(room, d); err != nil {
			return err
		}
	}
	l, err := fn(rs, d)
	if err != nil {
		return err
	}
	if l != nil {
		if err := s.appendLine(room, d, rs, *l); err != nil {
			return err
		}
	}
	return nil
}

// appendLine appends l to the room's log and brings the cache up to date:
// in place when the log grew by exactly this line (one more byte when the
// append first ended a torn line), otherwise by a reload. A log past its cap
// is rotated first. Caller holds s.mu and the room's lock.
func (s *Store) appendLine(room, d string, rs *roomState, l line) error {
	raw, err := json.Marshal(l)
	if err != nil {
		return err
	}
	prev := rs.stamps[2]
	if prev.size > rotateCap {
		err := s.rotate(room, d, rs)
		s.cache.drop(s, room)
		if err != nil {
			return err
		}
		rs = nil // the files changed: read again below, with this one freed
	}
	// No File.Lock: the caller already holds the room's lock, and a second
	// flock on another descriptor of the same file would wait on itself.
	// It never rotates here: rotate has.
	f := &hostledger.File{Path: filepath.Join(d, logFile), Label: label, Cap: math.MaxInt64}
	if err := f.Append(l); err != nil {
		s.cache.drop(s, room)
		return err
	}
	st, err := statFiles(d)
	if err != nil {
		s.cache.drop(s, room)
		return err
	}
	cur := st[2]
	grown := cur.size - prev.size
	if rs != nil && prev.ok && cur.ok && cur.ino == prev.ino &&
		st[0] == rs.stamps[0] && st[1] == rs.stamps[1] &&
		(grown == int64(len(raw))+1 || grown == int64(len(raw))+2) {
		rs.apply(room, l)
		rs.stamps = st
		s.cache.put(s, room, rs)
		return nil
	}
	if _, err := s.reload(room, d); err != nil {
		return err
	}
	return nil
}

// Post records m, a signed message, in room m.Room with the first delivery
// state of each recipient (m.States), and returns it as stored, with its
// sequence number. It is idempotent on the id: an id the room already holds
// with the same content (every field but Seq and States) answers the
// stored message, and with other content ErrConflict. A key the room holds
// the same sender used on another id is ErrKeyReused, answered with the
// message that holds it; keys are per sender. An imported row (Imported
// set) is posted the same way and numbered the same way; it carries no
// kind, tier, key, addressees, states or files.
//
// The store checks shapes only: the id, the room, the parties and the
// signature are opaque here. The chat server checks whose they are and,
// when it holds the sender's key, the signature.
func (s *Store) Post(m Message) (Message, error) {
	if err := CheckBody(m.Text, m.Files); err != nil {
		return Message{}, err
	}
	check := checkPosted(m.Kind, m.To, m.States, m.Files, m.Sig)
	if m.Imported {
		check = checkImported(m.Kind, m.Tier, m.Key, m.To, m.States, m.Files, m.Sig)
	}
	if check != nil {
		return Message{}, check
	}
	switch {
	case !ValidRoom(m.Room):
		return Message{}, fmt.Errorf("%w: room", ErrInvalid)
	case !ValidID(m.ID):
		return Message{}, fmt.Errorf("%w: id", ErrInvalid)
	case !validName(m.From):
		return Message{}, fmt.Errorf("%w: sender", ErrInvalid)
	case m.Key != "" && !ValidKey(m.Key):
		return Message{}, fmt.Errorf("%w: key", ErrInvalid)
	case m.Tier != "" && !tierRE.MatchString(m.Tier):
		return Message{}, fmt.Errorf("%w: tier", ErrInvalid)
	case m.Time.IsZero():
		return Message{}, fmt.Errorf("%w: a posted message needs its time", ErrInvalid)
	case m.Time.UTC().Year() < 1 || m.Time.UTC().Year() > 9999:
		// JSON (RFC 3339) holds years 1 to 9999 only: refused here, before
		// the room's directory is made, not when the line fails to encode.
		return Message{}, fmt.Errorf("%w: the time is outside the years 1 to 9999", ErrInvalid)
	case m.Seq != 0:
		return Message{}, fmt.Errorf("%w: the store numbers a message", ErrInvalid)
	}
	m.Time = m.Time.UTC()
	m.To = slices.Clone(m.To)
	m.Files = slices.Clone(m.Files)
	m.States = maps.Clone(m.States)
	if m.States == nil && !m.Imported {
		m.States = map[string]string{}
	}
	var out Message
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.write(m.Room, true, func(rs *roomState, _ string) (*line, error) {
		if i, dup := rs.index[m.ID]; dup {
			if !samePost(rs.msgs[i], m) {
				return nil, ErrConflict
			}
			out = rs.msgs[i].clone()
			return nil, nil
		}
		if i, dup := rs.keys[postKey(m.From, m.Key)]; m.Key != "" && dup {
			out = rs.msgs[i].clone()
			return nil, ErrKeyReused
		}
		if rs.top == math.MaxUint64 {
			return nil, fmt.Errorf("%w: the room's sequence numbers are used up", ErrInvalid)
		}
		m.Seq = rs.top + 1
		out = m.clone()
		l := msgLine(m)
		return &l, nil
	})
	if err != nil && !errors.Is(err, ErrKeyReused) {
		return Message{}, err
	}
	return out, err
}

// samePost reports whether a stored message and a retried post have the
// same content: every field but the store's own (Seq, the states).
func samePost(a, b Message) bool {
	return a.ID == b.ID && a.Room == b.Room && a.From == b.From && slices.Equal(a.To, b.To) &&
		a.Kind == b.Kind && a.Text == b.Text && a.Time.Equal(b.Time) && a.Tier == b.Tier &&
		a.Sig == b.Sig && a.Key == b.Key && a.Imported == b.Imported && slices.Equal(a.Files, b.Files)
}

// clone is m with its own To, Files and States, so a caller cannot change the
// cache and a later state cannot change what a caller holds.
func (m Message) clone() Message {
	m.To = slices.Clone(m.To)
	m.Files = slices.Clone(m.Files)
	if m.States != nil {
		m.States = maps.Clone(m.States)
	}
	return m
}

// SetState moves the delivery state of the recipient party of the posted
// message id to state. Only a recipient the message was posted with has a
// state. A state already at state is left as it is; a final state (any but
// pending and queued) never moves, and a move out of one, or from queued
// back to pending, is ErrState.
func (s *Store) SetState(room, id, party, state string) error {
	if !ValidState(state) {
		return fmt.Errorf("%w: delivery state %q", ErrInvalid, state)
	}
	if !ValidID(id) {
		return fmt.Errorf("%w: id", ErrInvalid)
	}
	if !validName(party) {
		return fmt.Errorf("%w: recipient", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.write(room, false, func(rs *roomState, _ string) (*line, error) {
		i, ok := rs.index[id]
		if !ok {
			return nil, fmt.Errorf("%w: the room holds no message %s", ErrInvalid, id)
		}
		cur, ok := rs.msgs[i].States[party]
		if !ok {
			return nil, fmt.Errorf("%w: %s is not a recipient of %s", ErrInvalid, party, id)
		}
		if cur == state {
			return nil, nil
		}
		if finalState(cur) || cur == StateQueued && state == StatePending {
			return nil, fmt.Errorf("%w: %s is %s", ErrState, party, cur)
		}
		t := s.now().UTC()
		return &line{K: "delivery", Room: room, ID: id, Party: party, State: state, Top: rs.top, Time: &t}, nil
	})
}

// Page is up to limit messages (at most 200; 0 or less means 200) of room
// by sequence number, oldest first, and whether more lie beyond the page in
// the direction it was read.
//
// With after set and before 0 the page reads forward: the oldest messages
// numbered over after, and more says newer ones exist. Otherwise it reads
// back: the newest messages numbered under before (every message when
// before is 0) and over after, and more says older ones exist in that
// range. Messages with no number (rows written before numbers existed) are
// not paged: no cursor could reach past them. Imported rows are numbered
// like any other.
func (s *Store) Page(room string, before, after uint64, limit int) ([]Message, bool, error) {
	if limit <= 0 || limit > maxHistory {
		limit = maxHistory
	}
	if before != 0 && before <= after+1 {
		return nil, false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs, err := s.view(room)
	if err != nil {
		return nil, false, err
	}
	// Numbers only grow through msgs, unnumbered rows first, so a search
	// finds each end, and lo is past every unnumbered row.
	lo := sort.Search(len(rs.msgs), func(i int) bool { return rs.msgs[i].Seq > after })
	hi := len(rs.msgs)
	if before != 0 {
		hi = sort.Search(len(rs.msgs), func(i int) bool { return rs.msgs[i].Seq >= before })
	}
	if lo >= hi {
		return nil, false, nil
	}
	start, end := lo, hi
	var more bool
	if after != 0 && before == 0 {
		end = min(hi, lo+limit)
		more = end < hi
	} else {
		start = max(lo, hi-limit)
		more = start > lo
	}
	out := make([]Message, 0, end-start)
	for _, m := range rs.msgs[start:end] {
		out = append(out, m.clone())
	}
	return out, more, nil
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
	return s.write(room, false, func(rs *roomState, _ string) (*line, error) {
		i, ok := rs.index[id]
		if !ok {
			return nil, fmt.Errorf("%w: the room holds no message %s", ErrInvalid, id)
		}
		if i < rs.markAt(reader) {
			return nil, fmt.Errorf("%w: the read mark cannot move back", ErrInvalid)
		}
		if rs.marks[reader].id == id || rs.msgs[i].Seq <= rs.marks[reader].seq {
			return nil, nil // the marked message may be gone: its number stays
		}
		t := s.now().UTC()
		return &line{K: "read", Room: room, By: reader, Upto: id, Seq: rs.msgs[i].Seq, Top: rs.top, Time: &t}, nil
	})
}

// Summary is reader's view of room: what it has not read, and the newest
// message on each side. Imported rows count for none of it.
func (s *Store) Summary(room, reader string) (Summary, error) {
	return s.SummaryWhere(room, reader, nil)
}

// SummaryWhere is Summary over the messages keep takes (every message when
// keep is nil): a message keep refuses counts for no field, so a reader
// never learns how many lie outside what it may read.
func (s *Store) SummaryWhere(room, reader string, keep func(Message) bool) (Summary, error) {
	if !validName(reader) {
		return Summary{}, fmt.Errorf("%w: reader", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs, err := s.view(room)
	if err != nil {
		return Summary{}, err
	}
	sum := Summary{Read: rs.marks[reader].id}
	// A mark that was never set, or is before every message left, is -1: all
	// of the others' messages count. Read is the newest message left that the
	// mark covers (the marked one may have been rotated out), or the marked one
	// when none is left.
	mark := rs.markAt(reader)
	if mark >= 0 {
		sum.Read = rs.msgs[mark].ID
	}
	for i, m := range rs.msgs {
		if m.Imported || keep != nil && !keep(m) {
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
