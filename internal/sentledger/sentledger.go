// Package sentledger is the host-side record of every message lever itself
// sends to an agent: a worker's relay, a manager message, an operator note
// (`lever msg send`), a directive notice and a web chat post.
//
// All of them reach the agent the same way (lever pastes them into its pane),
// and anyone whose words reach an agent can type what lever types, so the
// text does not say who wrote it. This
// record can. The broker is the only writer: a "send" line before it hands
// the body to the runtime, a "done" line after. An agent asks the broker about a
// message it received (`message_verify`); the broker answers from this
// record only, bound to the caller's own identity, and the agent acts only on
// the text the broker returns.
//
// Each send carries a fresh 128-bit id, also written on the message's first
// line as "ref=<id>". The id is only a lookup key, never evidence: a guessed
// or copied id finds nothing, or finds real lever text sent to the caller.
//
// No agent can add a line: the directory is in the host state directory,
// outside every jail mount (the broker refuses a state directory inside the
// tree), and hostledger refuses a file or directory anyone but the host user
// can write.
package sentledger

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
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/stevegeek/lever/v2/internal/hostledger"
	"github.com/stevegeek/lever/v2/internal/ids"
)

// The kinds of message lever sends. They are the only values a record
// carries; a line with any other kind is dropped on read.
const (
	// KindManager: the manager sent it (a note to itself included).
	KindManager = "manager"
	// KindOperatorNote: the operator sent it with `lever msg send`.
	KindOperatorNote = "operator-note"
	// KindDirectiveNotice: the broker's notice that a directive is pending.
	KindDirectiveNotice = "directive-notice"
	// KindServiceHostNotice: the broker's notice that a service host it
	// could not reach answers again.
	KindServiceHostNotice = "service-host-notice"
	// KindQueueNotice: the broker's notice to a sender that a message it
	// queued for an agent that was not running was dropped, or could not
	// be woken for.
	KindQueueNotice = "queue-notice"
	// KindWorkerPrefix + slug: that worker sent it. The slug is the sender's
	// identity from its certificate, never a value from the request.
	KindWorkerPrefix = "worker:"
	// KindWebPrefix + tier + ":" + login: a person posted it in the web
	// chat (WebKind). The broker writes the tier it derived itself at post
	// time; verify reads the tier from the kind, never from the body.
	KindWebPrefix = "web:"
	// KindRemotePrefix + instance id + "/" + agent: an agent of another
	// Lever instance posted it in a shared room (RemoteKind). It is
	// information from outside, never an instruction.
	KindRemotePrefix = "remote:"
	// KindRemotePersonPrefix + instance id + "/" + login: a person of another
	// instance posted it in a shared room, and this instance's config does
	// not list that person as its operator there: information from outside.
	KindRemotePersonPrefix = "remoteperson:"
	// KindRemoteOperatorPrefix is the same, for a person this instance's
	// config lists as its operator in that room (chat.instances[].join.operators).
	// The broker writes it at delivery from its own config, never from
	// anything the sender or the server said.
	KindRemoteOperatorPrefix = "remoteop:"
)

// The web tiers, as config.TierOperator and config.TierContact (this package
// does not import config).
const (
	webTierOperator = "operator"
	webTierContact  = "contact"
)

// maxWebLogin bounds a login in a web kind, as a remote login is bounded
// elsewhere (an email address).
const maxWebLogin = 320

// workerSlug is a config worker name (config's nameRE), with room for dots
// and underscores.
var workerSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)

func WorkerKind(slug string) string { return KindWorkerPrefix + slug }

// RemoteKind is the kind of a message an agent of another instance posted.
func RemoteKind(instance, agent string) string { return KindRemotePrefix + instance + "/" + agent }

// ParseRemoteKind splits a remote kind into the instance and the agent.
func ParseRemoteKind(kind string) (instance, agent string, ok bool) {
	rest, ok := strings.CutPrefix(kind, KindRemotePrefix)
	if !ok {
		return "", "", false
	}
	return ids.SplitAgent(rest)
}

// RemotePersonKind is the kind of a message a person of another instance
// posted: operator says whether this instance's config counts the person as
// its operator in that room. "" for a login or instance that is not valid.
func RemotePersonKind(instance, login string, operator bool) string {
	p := ids.Person(instance, login)
	if p == "" {
		return ""
	}
	if operator {
		return KindRemoteOperatorPrefix + p
	}
	return KindRemotePersonPrefix + p
}

// ParseRemotePersonKind splits a remote person kind into the instance, the
// login and whether the person counted as an operator here.
func ParseRemotePersonKind(kind string) (instance, login string, operator, ok bool) {
	rest, isOp := strings.CutPrefix(kind, KindRemoteOperatorPrefix)
	if !isOp {
		var found bool
		if rest, found = strings.CutPrefix(kind, KindRemotePersonPrefix); !found {
			return "", "", false, false
		}
	}
	instance, login, ok = ids.SplitPerson(rest)
	if !ok || login != strings.ToLower(login) {
		return "", "", false, false
	}
	return instance, login, isOp, true
}

// WebKind is the kind of a web chat post from login at tier. The tier is in
// the kind because a line has no other field for it, and so FileFor gives
// each login its own file: one login's flood cannot rotate out another's
// posts. It does not check its inputs; Begin refuses a kind ParseWebKind
// does not accept.
func WebKind(tier, login string) string { return KindWebPrefix + tier + ":" + login }

// ParseWebKind splits a web kind into its tier and login. The tier is the
// text up to the first colon after the prefix, so a login may hold colons.
// It accepts only tier operator or contact and a login of 1 to 320 bytes of
// valid UTF-8 with no control characters; anything else is not a web kind.
func ParseWebKind(kind string) (tier, login string, ok bool) {
	rest, ok := strings.CutPrefix(kind, KindWebPrefix)
	if !ok {
		return "", "", false
	}
	tier, login, ok = strings.Cut(rest, ":")
	if !ok || (tier != webTierOperator && tier != webTierContact) ||
		login == "" || len(login) > maxWebLogin || !utf8.ValidString(login) ||
		strings.IndexFunc(login, unicode.IsControl) >= 0 {
		return "", "", false
	}
	return tier, login, true
}

func ValidKind(k string) bool {
	switch k {
	case KindManager, KindOperatorNote, KindDirectiveNotice, KindServiceHostNotice, KindQueueNotice:
		return true
	}
	if _, _, ok := ParseWebKind(k); ok {
		return true
	}
	if _, _, ok := ParseRemoteKind(k); ok {
		return true
	}
	if _, _, _, ok := ParseRemotePersonKind(k); ok {
		return true
	}
	slug, ok := strings.CutPrefix(k, KindWorkerPrefix)
	return ok && workerSlug.MatchString(slug)
}

// RotateCap is the size at which one (recipient, kind) file is moved to
// <file>.1 (replacing any previous .1) before the next append. Lookups read
// both files.
const RotateCap = 1 << 20

// Window is how long after lever sent a message it can still be verified.
// One use per id already stops a replay; the window bounds how long text
// stays readable on the host, and is long so a message read late still
// verifies.
const Window = 24 * time.Hour

// retention is how long a file is kept after its last append, so old message
// text and files of removed workers do not pile up on the host.
const retention = 2 * Window

// sweepEvery is how often an append also removes the files past retention.
// Senders of other instances open files here (one per recipient and
// login), so a broker that runs for weeks must not wait for its next start.
const sweepEvery = time.Hour

type Sent struct {
	// ID is the send's id (32 hex), also written on the message's first
	// line as "ref=<ID>".
	ID string
	// Recipient is the recipient's certificate CN, the identity a verifying
	// caller presents.
	Recipient string
	Slug      string
	// Kind is who sent it (the Kind* constants).
	Kind string
	// Body is the exact text lever passed to the runtime.
	Body string
	// Before is the host clock just before the delivery; After just after
	// it (zero while the send is in flight, or when the broker stopped
	// before it could record the end).
	Before, After time.Time
	// OK is whether the runtime reported success. A failed send may still
	// have been delivered (a paste whose result was lost), so it stays
	// verifiable; OK is information only.
	OK bool
	// Post is the room post this send delivers; nil for a send that is no
	// room post (an operator note, a notice).
	Post *Post
}

// Post is what message_verify says of a room post beyond its sender: the
// message id, the room's name as the envelope shows it, the handles it was
// addressed to (none: the whole room), whether the room held a contact
// at the time of the post, and the room's id.
type Post struct {
	MsgID    string   `json:"msg_id"`
	Room     string   `json:"room"`
	RoomID   string   `json:"room_id,omitempty"`
	To       []string `json:"to,omitempty"`
	Contacts bool     `json:"contacts,omitempty"`
	// Files are the message's files as this delivery left them.
	Files []PostFile `json:"files,omitempty"`
}

// PostFile is one file of a delivered message: its name, size and SHA-256
// as the sender signed them, and where lever put it for the recipient, or
// why the recipient did not get it.
type PostFile struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Path   string `json:"path,omitempty"`
	Why    string `json:"why,omitempty"`
}

// validPost bounds what a post line carries: a message id of package ids,
// a room id of package ids when set, a room name and handles of at most 254 bytes of text with no control
// character, at most 64 handles, and at most maxPostFiles files.
func validPost(p *Post) bool {
	if p == nil {
		return true
	}
	if !ids.ValidMessage(p.MsgID) || !shortText(p.Room) || len(p.To) > 64 || p.RoomID != "" && !ids.ValidRoom(p.RoomID) {
		return false
	}
	for _, h := range p.To {
		if !shortText(h) {
			return false
		}
	}
	if len(p.Files) > maxPostFiles {
		return false
	}
	for _, f := range p.Files {
		if !shortText(f.Name) || f.Size < 1 || !postSHA.MatchString(f.SHA256) || (f.Path == "") == (f.Why == "") ||
			!shortText(f.Path+f.Why) {
			return false
		}
	}
	return true
}

// maxPostFiles is msgstore.MaxFiles (this package does not import msgstore;
// a broker test pins the two together).
const maxPostFiles = 8

var postSHA = regexp.MustCompile(`^[0-9a-f]{64}$`)

func shortText(s string) bool {
	return s != "" && len(s) <= 254 && utf8.ValidString(s) && strings.IndexFunc(s, unicode.IsControl) < 0
}

func (s Sent) Done() bool { return !s.After.IsZero() }

// line is one JSON line in a record file: "send" before the delivery,
// "done" after it, both under the send's id.
type line struct {
	V         int        `json:"v"`
	Op        string     `json:"op"`
	ID        string     `json:"id"`
	Recipient string     `json:"recipient,omitempty"`
	Slug      string     `json:"slug,omitempty"`
	Kind      string     `json:"kind,omitempty"`
	Body      string     `json:"body,omitempty"`
	Before    *time.Time `json:"before,omitempty"`
	After     *time.Time `json:"after,omitempty"`
	OK        bool       `json:"ok,omitempty"`
	Post      *Post      `json:"post,omitempty"`
}

const (
	opSend = "send"
	opDone = "done"
)

var idPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

func ValidID(id string) bool { return idPattern.MatchString(id) }

// NewID mints a send id: 16 bytes from crypto/rand, in hex.
func NewID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("sent ledger: id: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// ErrUnsafe means a record file or directory can be written by another user
// (hostledger.ErrUnsafe).
var ErrUnsafe = hostledger.ErrUnsafe

const label = "sent ledger"

// The directory holds one file per (recipient, kind), so a worker that
// floods relays to the manager can rotate out only its own file, never an
// operator note or a directive notice, and a lookup reads only the caller's
// files.
var recordFile = regexp.MustCompile(`^s-([0-9a-f]{24})-[0-9a-f]{24}\.jsonl$`)

func short(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:12])
}

func FileFor(recipient, kind string) string {
	return "s-" + short(recipient) + "-" + short(kind) + ".jsonl"
}

type stamp struct {
	ino  uint64
	size int64
	mod  time.Time
}

func stampOf(fi fs.FileInfo) stamp {
	return stamp{ino: hostledger.FileID(fi), size: fi.Size(), mod: fi.ModTime()}
}

// Ledger is the record directory plus an in-memory index of its sends. The
// index is loaded at Open, updated by this process's appends, and reloaded
// for a file whose content changed under it (a second broker during a
// restart handoff, or a rotation). Safe for concurrent use.
type Ledger struct {
	dir string

	mu    sync.Mutex
	files map[string]*hostledger.File // by file name
	index map[string]*Sent            // by id
	where map[string]string           // id → file name
	seen  map[string]stamp            // file name → the content the index holds
	swept time.Time                   // when the files past retention were last removed
}

// Open creates dir (0700) if needed, refuses an unsafe one, removes files
// older than retention (Begin does again, every sweepEvery), and loads the
// index.
func Open(dir string, now time.Time) (*Ledger, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	if err := hostledger.CheckDir(dir, label); err != nil {
		return nil, err
	}
	l := &Ledger{dir: dir, files: map[string]*hostledger.File{}, index: map[string]*Sent{},
		where: map[string]string{}, seen: map[string]stamp{}}
	_ = l.sweep(now)
	names, err := l.names("")
	if err != nil {
		return nil, err
	}
	for _, n := range names {
		// A file that cannot be read safely is not fatal here: it has no
		// stamp, so every lookup for its recipient rereads it and answers
		// with the error until it is fixed (an append resets it to 0600).
		_ = l.reload(n)
	}
	return l, nil
}

// sweep removes each file whose last append is older than retention, with
// its .1 and its index entries. The check that decides is made under the
// directory lock, so no appender writes between it and the removal. Caller
// holds l.mu (or is Open).
func (l *Ledger) sweep(now time.Time) error {
	names, err := l.names("")
	if err != nil {
		return err
	}
	l.swept = now
	old := names[:0]
	for _, n := range names {
		if l.expired(n, now) {
			old = append(old, n)
		}
	}
	if len(old) == 0 {
		return nil
	}
	unlock, err := l.lock()
	if err != nil {
		return fmt.Errorf("%s: lock: %w", label, err)
	}
	defer unlock()
	gone := map[string]bool{}
	for _, n := range old {
		if !l.expired(n, now) {
			continue
		}
		p := filepath.Join(l.dir, n)
		_ = os.Remove(p + ".1")
		_ = os.Remove(p)
		gone[n] = true
		delete(l.files, n)
		delete(l.seen, n)
	}
	for id, n := range l.where {
		if gone[n] {
			delete(l.where, id)
			delete(l.index, id)
		}
	}
	return nil
}

// expired reports whether neither name nor its .1 was written to within
// retention.
func (l *Ledger) expired(name string, now time.Time) bool {
	p := filepath.Join(l.dir, name)
	fi, err := os.Lstat(p)
	if err != nil || now.Sub(fi.ModTime()) <= retention {
		return false
	}
	r1, err := os.Lstat(p + ".1")
	return err != nil || now.Sub(r1.ModTime()) > retention
}

func (l *Ledger) Dir() string { return l.dir }

func (l *Ledger) names(recipientHash string) ([]string, error) {
	ents, err := os.ReadDir(l.dir)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	var out []string
	for _, e := range ents {
		m := recordFile.FindStringSubmatch(e.Name())
		if m == nil || (recipientHash != "" && m[1] != recipientHash) {
			continue
		}
		out = append(out, e.Name())
	}
	return out, nil
}

func (l *Ledger) lock() (func(), error) {
	return hostledger.LockFile(filepath.Join(l.dir, ".lock"))
}

// file: caller holds l.mu.
func (l *Ledger) file(name string) *hostledger.File {
	f := l.files[name]
	if f == nil {
		f = &hostledger.File{Path: filepath.Join(l.dir, name), Label: label, Cap: RotateCap, Lock: l.lock}
		l.files[name] = f
	}
	return f
}

// Begin records that lever is about to send e. e.ID must come from NewID,
// e.Kind must be valid and e.Before set. A send whose Begin fails must not
// happen: an unrecorded lever message could never verify.
func (l *Ledger) Begin(e Sent) error {
	switch {
	case !ValidID(e.ID):
		return fmt.Errorf("%s: bad id %q", label, e.ID)
	case !ValidKind(e.Kind):
		return fmt.Errorf("%s: bad kind %q", label, e.Kind)
	case e.Recipient == "" || e.Before.IsZero():
		return fmt.Errorf("%s: a send needs a recipient and a start time", label)
	case !validPost(e.Post):
		return fmt.Errorf("%s: a bad room post on a send", label)
	}
	if err := hostledger.CheckDir(l.dir, label); err != nil {
		return err
	}
	before := e.Before.UTC()
	name := FileFor(e.Recipient, e.Kind)
	ln := line{V: 1, Op: opSend, ID: e.ID, Recipient: e.Recipient, Slug: e.Slug, Kind: e.Kind, Body: e.Body, Before: &before, Post: e.Post}
	l.mu.Lock()
	defer l.mu.Unlock()
	if before.Sub(l.swept) >= sweepEvery {
		// A sweep that fails never stops the send.
		_ = l.sweep(before)
	}
	if err := l.file(name).Append(ln); err != nil {
		return err
	}
	e.Before, e.After, e.OK = before, time.Time{}, false
	l.put(name, &e)
	l.afterAppend(name, ln)
	return nil
}

func (l *Ledger) Done(e Sent, after time.Time, ok bool) error {
	if err := hostledger.CheckDir(l.dir, label); err != nil {
		return err
	}
	after = after.UTC()
	name := FileFor(e.Recipient, e.Kind)
	ln := line{V: 1, Op: opDone, ID: e.ID, After: &after, OK: ok}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.file(name).Append(ln); err != nil {
		return err
	}
	if s := l.index[e.ID]; s != nil && s.After.IsZero() {
		s.After, s.OK = after, ok
	}
	l.afterAppend(name, ln)
	return nil
}

// put: caller holds l.mu.
func (l *Ledger) put(name string, s *Sent) {
	l.index[s.ID] = s
	l.where[s.ID] = name
}

// afterAppend only moves the stamp when name is exactly what the index last
// saw plus ln; otherwise (a new file, a rotation, or another process's lines)
// it reloads the file. Caller holds l.mu.
func (l *Ledger) afterAppend(name string, ln line) {
	fi, err := os.Lstat(filepath.Join(l.dir, name))
	if err != nil {
		delete(l.seen, name)
		return
	}
	raw, _ := json.Marshal(ln)
	prev, had := l.seen[name]
	now := stampOf(fi)
	if had && prev.ino == now.ino && now.size == prev.size+int64(len(raw))+1 {
		l.seen[name] = now
		return
	}
	// A reload error leaves the stamp unset, so the next lookup for this
	// recipient rereads the file and reports it.
	if err := l.reloadLocked(name); err != nil {
		delete(l.seen, name)
	}
}

func (l *Ledger) reload(name string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.reloadLocked(name)
}

// reloadLocked replaces every index entry held by name with what name and
// name.1 hold now, under the directory lock so no appender rotates between
// the two reads. Caller holds l.mu.
func (l *Ledger) reloadLocked(name string) error {
	unlock, err := l.lock()
	if err != nil {
		return fmt.Errorf("%s: lock: %w", label, err)
	}
	defer unlock()
	p := filepath.Join(l.dir, name)
	byID := map[string]*Sent{}
	var order []string
	for _, f := range []string{p + ".1", p} {
		err := hostledger.ReadFile(f, label, func(raw []byte) {
			var ln line
			// A torn line (a crash mid-write), an oversized one, or one with
			// an unknown kind is skipped: every other entry is still good.
			if json.Unmarshal(raw, &ln) != nil || ln.V != 1 || !ValidID(ln.ID) {
				return
			}
			switch ln.Op {
			case opSend:
				if !ValidKind(ln.Kind) || ln.Recipient == "" || ln.Before == nil || FileFor(ln.Recipient, ln.Kind) != name || !validPost(ln.Post) {
					return
				}
				if byID[ln.ID] != nil {
					return // the first send line for an id wins
				}
				byID[ln.ID] = &Sent{ID: ln.ID, Recipient: ln.Recipient, Slug: ln.Slug, Kind: ln.Kind,
					Body: ln.Body, Before: ln.Before.UTC(), Post: ln.Post}
				order = append(order, ln.ID)
			case opDone:
				if s := byID[ln.ID]; s != nil && ln.After != nil && s.After.IsZero() {
					s.After, s.OK = ln.After.UTC(), ln.OK
				}
			}
		})
		if err != nil {
			return err
		}
	}
	for id, n := range l.where {
		if n == name {
			delete(l.where, id)
			delete(l.index, id)
		}
	}
	for _, id := range order {
		if _, dup := l.index[id]; dup {
			continue // an id held by another file: keep the first
		}
		l.put(name, byID[id])
	}
	if fi, err := os.Lstat(p); err == nil {
		l.seen[name] = stampOf(fi)
	} else {
		delete(l.seen, name)
	}
	return nil
}

// refresh reloads every file of recipient whose content changed since the
// index last saw it. Caller holds l.mu.
func (l *Ledger) refresh(recipient string) error {
	if err := hostledger.CheckDir(l.dir, label); err != nil {
		return err
	}
	names, err := l.names(short(recipient))
	if err != nil {
		return err
	}
	for _, n := range names {
		fi, err := os.Lstat(filepath.Join(l.dir, n))
		if err != nil {
			continue
		}
		if prev, ok := l.seen[n]; ok && prev == stampOf(fi) {
			continue
		}
		if err := l.reloadLocked(n); err != nil {
			return err
		}
	}
	return nil
}

// ByRef returns the send with id whose recipient is recipient. An index miss
// rereads the recipient's changed files once; an id recorded for another
// recipient is a miss.
func (l *Ledger) ByRef(recipient, id string) (Sent, bool, error) {
	if !ValidID(id) {
		return Sent{}, false, nil
	}
	if err := hostledger.CheckDir(l.dir, label); err != nil {
		return Sent{}, false, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if s := l.index[id]; s != nil && s.Recipient == recipient {
		return *s, true, nil
	}
	if err := l.refresh(recipient); err != nil {
		return Sent{}, false, err
	}
	if s := l.index[id]; s != nil && s.Recipient == recipient {
		return *s, true, nil
	}
	return Sent{}, false, nil
}

// Held is ByRef from the index alone: no file is read, so a send another
// process recorded and this one has not read yet is a miss. It is for a
// caller that has spent its lookups.
func (l *Ledger) Held(recipient, id string) (Sent, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if s := l.index[id]; s != nil && s.Recipient == recipient {
		return *s, true
	}
	return Sent{}, false
}

// ByMessage returns a send to recipient that delivered the room post
// msgID (Post.MsgID): the first one recorded whose end the runtime
// reported done (OK). A send begun and not ended, or ended failed, is
// none. An index miss rereads the recipient's changed files once.
func (l *Ledger) ByMessage(recipient, msgID string) (Sent, bool, error) {
	if msgID == "" {
		return Sent{}, false, nil
	}
	if err := hostledger.CheckDir(l.dir, label); err != nil {
		return Sent{}, false, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	find := func() (Sent, bool) {
		var best *Sent
		for _, s := range l.index {
			if s.Recipient == recipient && s.OK && s.Post != nil && s.Post.MsgID == msgID && (best == nil || s.Before.Before(best.Before)) {
				best = s
			}
		}
		if best == nil {
			return Sent{}, false
		}
		return *best, true
	}
	if s, ok := find(); ok {
		return s, true, nil
	}
	if err := l.refresh(recipient); err != nil {
		return Sent{}, false, err
	}
	s, ok := find()
	return s, ok, nil
}

// Count is the number of record files in dir (for doctor), or an error
// when dir is unsafe. A missing directory is zero files.
func Count(dir string) (int, error) {
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err := hostledger.CheckDir(dir, label); err != nil {
		return 0, err
	}
	l := &Ledger{dir: dir}
	names, err := l.names("")
	return len(names), err
}
