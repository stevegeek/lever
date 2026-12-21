package broker

// The room book (plan 3.9): the rooms made on the page, and the join times
// of agents and contacts in configured rooms. One host file,
// <state>/rooms/book.json, 0600 in a 0700 directory outside the tree, read
// through the hostledger checks and written only by this broker: a new file
// and a rename, under one lock, and the memory copy changes only after the
// write succeeded. Only operator routes change it (operator_rooms.go); no
// agent tool, contact route or host command writes it.
//
// The file is JSON lines: one line for each page room, one for each join
// time, one for each shared page room being made (bookPending). A shared
// page room (SharedID set) holds this instance's operators only: its other
// members are instances, which the central server keeps; the book records
// which instances and agents this hub set there (bookInstance), and posts
// address no others. lever.yaml's rooms and the book's are never merged: a page room
// whose name a configured room has is hidden by the rooms table, not
// changed here.

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/hostledger"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/rooms"
)

const (
	bookFileName = "book.json"
	bookLockName = "book.lock"
	// bookStampName holds the start time of the last broker that opened the
	// directory, written before the book is read: a start whose join sync
	// never reached the book is seen by the next one (syncJoins).
	bookStampName = "started"
	// maxPageRooms and maxPageMembers are 3.9's caps: 64 page rooms beside
	// the 64 configured ones, 64 members a room.
	maxPageRooms   = 64
	maxPageMembers = 64
	// maxPending bounds the shared page rooms being made at one time; a
	// make past it is refused until the reconcile clears the marks.
	maxPending = 16
)

// reservedRoomNames is config.ReservedRoomNames: the page's routes
// /lever/api/rooms/candidates and /lever/api/rooms/instances must never
// read as a room.
var reservedRoomNames = []string{"candidates", "instances"}

// pageNameRE is config's room name rule (nameRE).
var pageNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// pageKeyRE is a page room's key, as newPageKey draws it.
var pageKeyRE = regexp.MustCompile(`^page:[0-9a-f]{32}$`)

// pendingTagRE is a pending shared room's tag, as newPendingTag draws it.
var pendingTagRE = regexp.MustCompile(`^[0-9a-f]{16}$`)

// bookRoom is one page room.
type bookRoom struct {
	Key     string       `json:"key"` // "page:<32 hex>", random, never reused
	Name    string       `json:"name"`
	MadeBy  string       `json:"made_by"`
	MadeAt  time.Time    `json:"made_at"`
	Members []bookMember `json:"members"`
	// SharedID is the central server's id of a shared page room; "" for a
	// room that never leaves this instance.
	SharedID string `json:"shared_id,omitempty"`
	// Instances is what this hub set for the other instances of a shared
	// page room, at the make and at each member change. A post there
	// addresses only these agents, and only while the server's directory
	// lists them too (sharedPageFilter): never one the server alone added.
	Instances []bookInstance `json:"instances,omitempty"`
}

// bookInstance is one other instance of a shared page room and the agents
// of it this hub set.
type bookInstance struct {
	Instance string   `json:"instance"`
	Agents   []string `json:"agents"`
}

// bookMember is one member of a page room. RecordCreated is a spawned
// agent's record creation time at the add: an agent that reuses the name
// is not a member. Tier is a person's tier when it was last checked: an
// operator made a contact joins again (prune).
type bookMember struct {
	Party         rooms.Party `json:"party"`
	AddedBy       string      `json:"added_by"`
	AddedAt       time.Time   `json:"added_at"`
	RecordCreated time.Time   `json:"record_created,omitzero"`
	Tier          string      `json:"tier,omitempty"`
}

// bookJoin is when this broker first saw an agent or a contact in a
// configured room.
type bookJoin struct {
	Room          string      `json:"room"` // "room:<name>"
	Party         rooms.Party `json:"party"`
	At            time.Time   `json:"at"`
	RecordCreated time.Time   `json:"record_created,omitzero"`
}

// bookPending marks a shared page room being made: written before the
// central server is asked to make it, and gone once the room is in the
// book or the server's room is deleted. A server room whose name starts
// with Tag and a space, and whose id the book does not hold, is this hub's
// own leak (a crash or a failure between the two steps): the reconcile
// deletes it (sharedrooms.go).
type bookPending struct {
	Tag string    `json:"tag"` // 16 hex, random
	At  time.Time `json:"at"`
}

// bookLine is one line of the file: one room, one join, one pending
// shared room, or the start whose join sync the book holds (at most one
// line).
type bookLine struct {
	Room    *bookRoom    `json:"room,omitempty"`
	Join    *bookJoin    `json:"join,omitempty"`
	Pending *bookPending `json:"pending,omitempty"`
	Synced  *time.Time   `json:"synced,omitempty"`
}

// memberCheck says whether p may be a member of a page room now, by 3.9's
// table: "" and, for a spawned agent, its record's creation time; or the
// refusal word.
type memberCheck func(p rooms.Party) (created time.Time, word string)

// roomBook is the book in memory, over its file.
type roomBook struct {
	dir  string
	path string
	lock string
	// since is when the book was opened: the first time this broker could
	// see anyone in a room.
	since time.Time
	now   func() time.Time
	// member is the broker's check of a member (bookMember); nil refuses
	// every member.
	member memberCheck
	// configured reports a configured room's name.
	configured func(name string) bool
	// tier is a login's tier now (rooms.Table.Tier); nil: none.
	tier func(login string) string
	// writeFile replaces the file (writeBookFile); a test seam.
	writeFile func(dir, path string, data []byte) error

	// adminMu orders this hub's changes of shared page rooms on the central
	// server (sharedrooms.go): a make, a member change, a delete and the
	// reconcile run one at a time, from the server's answer to the book's
	// write. Taken before mu, never while mu is held, and never held while
	// waiting on anything but the server.
	adminMu sync.Mutex

	mu      sync.Mutex
	rooms   []bookRoom
	joins   []bookJoin
	pending []bookPending
	// synced is the start whose join sync the file holds; clean is whether
	// that was the start before this one (the stamp it left), so every
	// join the book keeps was checked against the rooms of the last run.
	synced time.Time
	clean  bool
}

// openBook opens the book in dir, creating dir 0700 when it is missing. A
// directory or file that is a link, not private to this user, or owned by
// another is refused with hostledger.ErrUnsafe; a line that does not parse
// is refused too, so a book nobody can read is never taken for an empty one.
func openBook(dir string) (*roomBook, error) {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("room book: %w", err)
	}
	if err := checkPrivate(dir, true); err != nil {
		return nil, err
	}
	k := &roomBook{dir: dir, path: filepath.Join(dir, bookFileName), lock: filepath.Join(dir, bookLockName),
		since: time.Now().UTC().Round(0), now: time.Now, writeFile: writeBookFile}
	// The stamp is read and replaced before the book is read, so a start
	// whose book does not open still leaves its mark.
	prev, stampErr := readStamp(dir)
	if err := writeStamp(dir, k.since); err != nil && stampErr == nil {
		stampErr = err
	}
	if _, err := os.Lstat(k.path); err == nil {
		if err := checkPrivate(k.path, false); err != nil {
			return nil, err
		}
	}
	rs, js, ps, synced, err := readBookAll(k.path)
	if err != nil {
		return nil, err
	}
	k.rooms, k.joins, k.pending, k.synced = rs, js, ps, synced
	k.clean = stampErr == nil && prev.Equal(synced)
	return k, nil
}

// readStamp is the start time the last broker left in dir; zero when there
// is none.
func readStamp(dir string) (time.Time, error) {
	p := filepath.Join(dir, bookStampName)
	if _, err := os.Lstat(p); errors.Is(err, os.ErrNotExist) {
		return time.Time{}, nil
	}
	if err := checkPrivate(p, false); err != nil {
		return time.Time{}, err
	}
	var at time.Time
	var bad error
	n := 0
	err := hostledger.ReadFile(p, "room book stamp", func(line []byte) {
		n++
		t, err := time.Parse(time.RFC3339Nano, string(line))
		if err != nil {
			bad = cmpErr(bad, fmt.Errorf("room book stamp: %w", err))
		}
		at = t
	})
	if err != nil {
		return time.Time{}, err
	}
	if bad == nil && n != 1 {
		bad = errors.New("room book stamp: not one line")
	}
	return at, bad
}

// writeStamp replaces dir's stamp with at.
func writeStamp(dir string, at time.Time) error {
	return writeBookFile(dir, filepath.Join(dir, bookStampName), []byte(at.Format(time.RFC3339Nano)+"\n"))
}

// checkPrivate refuses a path that is a link, of the wrong type, open to
// group or others, or owned by another user.
func checkPrivate(p string, dir bool) error {
	fi, err := os.Lstat(p)
	if err != nil {
		return fmt.Errorf("room book: %w", err)
	}
	switch {
	case fi.Mode()&os.ModeSymlink != 0:
		return fmt.Errorf("%w: %s is a link", hostledger.ErrUnsafe, p)
	case dir != fi.IsDir(), !dir && !fi.Mode().IsRegular():
		return fmt.Errorf("%w: %s is not a %s", hostledger.ErrUnsafe, p, map[bool]string{true: "directory", false: "regular file"}[dir])
	case fi.Mode().Perm()&0o077 != 0:
		return fmt.Errorf("%w: %s is %v, not private", hostledger.ErrUnsafe, p, fi.Mode().Perm())
	}
	if owner, ok := hostledger.FileOwner(fi); ok && owner != os.Getuid() {
		return fmt.Errorf("%w: %s belongs to uid %d", hostledger.ErrUnsafe, p, owner)
	}
	return nil
}

// readBook is readBookAll without the pending shared rooms.
func readBook(p string) ([]bookRoom, []bookJoin, time.Time, error) {
	rs, js, _, synced, err := readBookAll(p)
	return rs, js, synced, err
}

// readBookAll reads the file through hostledger.ReadFile's checks. A
// missing file is an empty book. Every line must parse and hold one thing;
// a line too long to read, a key not of newPageKey's shape, a name that
// breaks the room name rule, a pending tag not of newPendingTag's shape,
// more than maxPending of them, and a room, a member, a join, a tag, a
// shared id or a sync stamp twice are refused, so a book that was not
// written by this broker is not used.
func readBookAll(p string) ([]bookRoom, []bookJoin, []bookPending, time.Time, error) {
	var rs []bookRoom
	var js []bookJoin
	var ps []bookPending
	var synced time.Time
	var bad error
	fail := func(err error) { bad = cmpErr(bad, err) }
	keys, names, joins, tags, sharedIDs := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	err := hostledger.ReadFileStrict(p, "room book", func(line []byte) {
		var l bookLine
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&l); err != nil {
			fail(fmt.Errorf("room book: a line does not parse: %w", err))
			return
		}
		n := 0
		for _, set := range []bool{l.Room != nil, l.Join != nil, l.Pending != nil, l.Synced != nil} {
			if set {
				n++
			}
		}
		if n != 1 {
			fail(errors.New("room book: a line holds not exactly one room, join, pending room or stamp"))
			return
		}
		switch {
		case l.Room != nil:
			r := *l.Room
			switch {
			case !pageKeyRE.MatchString(r.Key):
				fail(errors.New("room book: a room key is not a page key"))
			case !pageNameRE.MatchString(r.Name) || slices.Contains(reservedRoomNames, r.Name):
				fail(errors.New("room book: a room name breaks the rule"))
			case keys[r.Key] || names[r.Name]:
				fail(errors.New("room book: a room is there twice"))
			case len(r.Members) > maxPageMembers:
				fail(errors.New("room book: a room has too many members"))
			case r.SharedID != "" && !ids.ValidRoom(r.SharedID):
				fail(errors.New("room book: a shared id is not a room id"))
			case r.SharedID != "" && sharedIDs[r.SharedID]:
				fail(errors.New("room book: a shared id is there twice"))
			case !validBookInstances(r):
				fail(errors.New("room book: a shared room's instances break the rule"))
			}
			keys[r.Key], names[r.Name] = true, true
			if r.SharedID != "" {
				sharedIDs[r.SharedID] = true
			}
			seen := map[rooms.Party]bool{}
			for _, m := range r.Members {
				if seen[m.Party] {
					fail(errors.New("room book: a member is there twice"))
				}
				seen[m.Party] = true
			}
			rs = append(rs, r)
		case l.Join != nil:
			j := *l.Join
			id := j.Room + "\n" + j.Party.String()
			if !strings.HasPrefix(j.Room, "room:") || joins[id] {
				fail(errors.New("room book: a join is not of a configured room, or is there twice"))
			}
			joins[id] = true
			js = append(js, j)
		case l.Pending != nil:
			pd := *l.Pending
			if !pendingTagRE.MatchString(pd.Tag) || tags[pd.Tag] {
				fail(errors.New("room book: a pending shared room's tag is malformed, or there twice"))
			}
			tags[pd.Tag] = true
			ps = append(ps, pd)
		default:
			if !synced.IsZero() {
				fail(errors.New("room book: two sync stamps"))
			}
			synced = *l.Synced
		}
	})
	if err != nil {
		return nil, nil, nil, time.Time{}, err
	}
	if bad != nil {
		return nil, nil, nil, time.Time{}, bad
	}
	if len(rs) > maxPageRooms {
		return nil, nil, nil, time.Time{}, errors.New("room book: too many rooms")
	}
	if len(ps) > maxPending {
		return nil, nil, nil, time.Time{}, errors.New("room book: too many pending shared rooms")
	}
	return rs, js, ps, synced, nil
}

// validBookInstances is true when r's instances are of a shared room, at
// most maxSharedPageMembers-1, each an instance id once, with at most
// maxSharedPageAgents agent names, each once.
func validBookInstances(r bookRoom) bool {
	if len(r.Instances) == 0 {
		return true
	}
	if r.SharedID == "" || len(r.Instances) > maxSharedPageMembers-1 {
		return false
	}
	seen := map[string]bool{}
	for _, in := range r.Instances {
		if !ids.ValidInstance(in.Instance) || seen[in.Instance] || checkInstanceAgents(in.Agents) != nil {
			return false
		}
		seen[in.Instance] = true
	}
	return true
}

func cmpErr(a, b error) error {
	if a != nil {
		return a
	}
	return b
}

// writeBookFile replaces path with data: a new 0600 file in dir, synced,
// then renamed over path, then dir synced.
func writeBookFile(dir, path string, data []byte) error {
	f, err := os.CreateTemp(dir, ".book-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// saveLocked writes rs and js, and only then makes them the memory copy.
// k.mu is held.
func (k *roomBook) saveLocked(rs []bookRoom, js []bookJoin) error {
	return k.saveAllLocked(rs, js, slices.Clone(k.pending))
}

// saveAllLocked is saveLocked that also replaces the pending shared rooms.
// k.mu is held.
func (k *roomBook) saveAllLocked(rs []bookRoom, js []bookJoin, ps []bookPending) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for i := range rs {
		if err := enc.Encode(bookLine{Room: &rs[i]}); err != nil {
			return err
		}
	}
	for i := range js {
		if err := enc.Encode(bookLine{Join: &js[i]}); err != nil {
			return err
		}
	}
	for i := range ps {
		if err := enc.Encode(bookLine{Pending: &ps[i]}); err != nil {
			return err
		}
	}
	if !k.synced.IsZero() {
		if err := enc.Encode(bookLine{Synced: &k.synced}); err != nil {
			return err
		}
	}
	unlock, err := hostledger.LockFile(k.lock)
	if err != nil {
		return fmt.Errorf("room book: lock: %w", err)
	}
	defer unlock()
	// The directory is checked again at each write: it must still be this
	// user's private directory, not a link put in its place.
	if err := checkPrivate(k.dir, true); err != nil {
		return err
	}
	if err := k.writeFile(k.dir, k.path, buf.Bytes()); err != nil {
		return fmt.Errorf("room book: %w", err)
	}
	k.rooms, k.joins, k.pending = rs, js, ps
	return nil
}

// cloneRooms is a deep copy, so a change is made on a copy and the memory
// copy changes only after the write.
func cloneRooms(rs []bookRoom) []bookRoom {
	out := make([]bookRoom, len(rs))
	for i, r := range rs {
		r.Members = slices.Clone(r.Members)
		r.Instances = slices.Clone(r.Instances)
		for j := range r.Instances {
			r.Instances[j].Agents = slices.Clone(r.Instances[j].Agents)
		}
		out[i] = r
	}
	return out
}

// The refusals of the book and its routes, in ReasonHeader and the body's
// "reason". The page shows each as one word.
const (
	ReasonRoomNotAllowed     = "not-allowed"         // 403: the login is not an operator
	ReasonRoomNoRoom         = "no-room"             // 404: no such page room (a room of two answers the same)
	ReasonRoomConfig         = "config-room"         // 409: the room is set in lever.yaml
	ReasonRoomBadName        = "bad-name"            // 400: the name does not match the room name rule, or is reserved
	ReasonRoomNameTaken      = "name-taken"          // 409: a configured or page room has the name
	ReasonRoomBadMember      = "bad-member"          // 400: no such agent or login, or one that may not be in a room
	ReasonRoomContactBarred  = "contact-not-allowed" // 403: a contact that remote.room_contacts does not list
	ReasonRoomAlreadyMember  = "already-member"      // 409
	ReasonRoomNotMember      = "not-member"          // 409
	ReasonRoomTooMany        = "too-many-rooms"      // 409: 64 page rooms
	ReasonRoomTooManyMembers = "too-many-members"    // 409: 64 members
	ReasonRoomRate           = "rate"                // 429: 60 changes an hour for the login
	ReasonRoomConfirm        = "confirm"             // 409: a contact gains reach; the note names who gains what
	ReasonRoomUnavailable    = "unavailable"         // 503: no book, or the write failed; nothing changed
)

func roomRefusal(status int, word, note string) *refusal {
	return &refusal{status: status, word: word, note: note}
}

var (
	refusedNoPageRoom = roomRefusal(http.StatusNotFound, ReasonRoomNoRoom, "no such room")
	refusedBookWrite  = roomRefusal(http.StatusServiceUnavailable, ReasonRoomUnavailable, "the room book could not be written; nothing changed")
)

// newPageKey draws a page room's key: 128 random bits, never reused.
func newPageKey() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "page:" + hex.EncodeToString(b[:]), nil
}

// bookChange is what a route adds to a change of the book, both run under
// the book's lock: last, after the book's own checks and before the write
// (the rate and the confirm; nil: none), with the room as it would be; and
// commit, only once the write succeeded (the rate's count; nil: none).
type bookChange struct {
	last   func(r bookRoom) *refusal
	commit func()
}

func (c bookChange) check(r bookRoom) *refusal {
	if c.last == nil {
		return nil
	}
	return c.last(r)
}

func (c bookChange) done() {
	if c.commit != nil {
		c.commit()
	}
}

// tierOf is login's tier now, or "".
func (k *roomBook) tierOf(p rooms.Party) string {
	if p.Kind != rooms.KindUser || k.tier == nil {
		return ""
	}
	return k.tier(p.Name)
}

// checkMember is k.member, refusing all when unset.
func (k *roomBook) checkMember(p rooms.Party) (time.Time, string) {
	if k.member == nil {
		return time.Time{}, ReasonRoomBadMember
	}
	return k.member(p)
}

func memberRefusal(p rooms.Party, word string) *refusal {
	if word == ReasonRoomContactBarred {
		return roomRefusal(http.StatusForbidden, word, "this contact is not on remote.room_contacts: the instance does not let it into rooms")
	}
	return roomRefusal(http.StatusBadRequest, ReasonRoomBadMember, "no such member, or it may not be in a room: "+boundedLogin(p.String()))
}

// nameFreeLocked refuses a name that breaks the rule or that a configured
// or page room (hidden ones too) has. k.mu is held.
func (k *roomBook) nameFreeLocked(name string) *refusal {
	if !pageNameRE.MatchString(name) || slices.Contains(reservedRoomNames, name) {
		return roomRefusal(http.StatusBadRequest, ReasonRoomBadName, "a room name is 1 to 63 of a-z, 0-9 and -, starting with a letter or digit")
	}
	if (k.configured != nil && k.configured(name)) || slices.ContainsFunc(k.rooms, func(r bookRoom) bool { return r.Name == name }) {
		return roomRefusal(http.StatusConflict, ReasonRoomNameTaken, "a room is already called "+name)
	}
	return nil
}

// create makes a page room of members, the caller first.
func (k *roomBook) create(login, name string, members []rooms.Party, ch bookChange) (bookRoom, *refusal) {
	return k.createRoom(login, name, members, "", "", nil, ch)
}

// createShared makes a shared page room whose central server id is id, and
// drops the pending mark tag in the same write. Its members are this
// instance's operators only (sharedMemberWord); insts is the other
// instances this hub put in it.
func (k *roomBook) createShared(login, name string, members []rooms.Party, id, tag string, insts []bookInstance, ch bookChange) (bookRoom, *refusal) {
	return k.createRoom(login, name, members, id, tag, insts, ch)
}

// precheck runs every check of a create but the write, the key and
// ch.done: a shared room is asked of the server only after it passes, and
// is made in the book after that, with the same checks again.
func (k *roomBook) precheck(login, name string, members []rooms.Party, shared bool, ch bookChange) *refusal {
	k.mu.Lock()
	defer k.mu.Unlock()
	_, rf := k.newRoomLocked(login, name, members, shared, ch)
	return rf
}

func (k *roomBook) createRoom(login, name string, members []rooms.Party, id, tag string, insts []bookInstance, ch bookChange) (bookRoom, *refusal) {
	k.mu.Lock()
	defer k.mu.Unlock()
	r, rf := k.newRoomLocked(login, name, members, id != "", ch)
	if rf != nil {
		return bookRoom{}, rf
	}
	if id != "" && slices.ContainsFunc(k.rooms, func(o bookRoom) bool { return o.SharedID == id }) {
		return bookRoom{}, refusedBookWrite
	}
	key, err := newPageKey()
	if err != nil {
		return bookRoom{}, refusedBookWrite
	}
	r.Key, r.SharedID = key, id
	if id != "" {
		r.Instances = insts
	}
	r = cloneRooms([]bookRoom{r})[0]
	next := append(cloneRooms(k.rooms), r)
	ps := slices.DeleteFunc(slices.Clone(k.pending), func(p bookPending) bool { return tag != "" && p.Tag == tag })
	if err := k.saveAllLocked(next, slices.Clone(k.joins), ps); err != nil {
		return bookRoom{}, refusedBookWrite
	}
	ch.done()
	return r, nil
}

// newRoomLocked is a new room as create would write it, with no key, or
// the refusal; ch.check has run on it. k.mu is held.
func (k *roomBook) newRoomLocked(login, name string, members []rooms.Party, shared bool, ch bookChange) (bookRoom, *refusal) {
	if rf := k.nameFreeLocked(name); rf != nil {
		return bookRoom{}, rf
	}
	now := k.now().UTC()
	r := bookRoom{Name: name, MadeBy: strings.ToLower(login), MadeAt: now}
	for _, p := range append([]rooms.Party{rooms.User(login)}, members...) {
		if slices.ContainsFunc(r.Members, func(m bookMember) bool { return m.Party == p }) {
			continue
		}
		if shared {
			if word := k.sharedMemberWord(p); word != "" {
				return bookRoom{}, sharedMemberRefusal(p, word)
			}
		}
		created, word := k.checkMember(p)
		if word != "" {
			return bookRoom{}, memberRefusal(p, word)
		}
		r.Members = append(r.Members, bookMember{Party: p, AddedBy: r.MadeBy, AddedAt: now, RecordCreated: created, Tier: k.tierOf(p)})
	}
	if len(k.rooms) >= maxPageRooms {
		return bookRoom{}, roomRefusal(http.StatusConflict, ReasonRoomTooMany, fmt.Sprintf("there are %d page rooms, the most allowed; delete one first", maxPageRooms))
	}
	if len(r.Members) > maxPageMembers {
		return bookRoom{}, roomRefusal(http.StatusConflict, ReasonRoomTooManyMembers, fmt.Sprintf("a room holds at most %d members", maxPageMembers))
	}
	if rf := ch.check(r); rf != nil {
		return bookRoom{}, rf
	}
	return r, nil
}

// sharedMemberWord is the refusal word for p as a member of a shared page
// room, or "": such a room holds this instance's operators only, never an
// agent of it and never a contact.
func (k *roomBook) sharedMemberWord(p rooms.Party) string {
	switch {
	case p.Kind != rooms.KindUser:
		return ReasonRoomBadMember
	case k.tierOf(p) == rooms.TierContact:
		return ReasonRoomContactBarred
	case k.tierOf(p) != rooms.TierOperator:
		return ReasonRoomBadMember
	}
	return ""
}

func sharedMemberRefusal(p rooms.Party, word string) *refusal {
	if word == ReasonRoomContactBarred {
		return roomRefusal(http.StatusForbidden, word, "a room shared with other instances holds this instance's operators only, never a contact")
	}
	return roomRefusal(http.StatusBadRequest, ReasonRoomBadMember, "a room shared with other instances holds this instance's operators only, never its agents: "+boundedLogin(p.String()))
}

// addPending writes a new pending shared room mark and answers its tag.
func (k *roomBook) addPending() (string, *refusal) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.pending) >= maxPending {
		return "", roomRefusal(http.StatusServiceUnavailable, ReasonRoomUnavailable, "too many shared rooms are being made or cleaned up; try again in a few minutes")
	}
	tag, err := newPendingTag()
	if err != nil {
		return "", refusedBookWrite
	}
	ps := append(slices.Clone(k.pending), bookPending{Tag: tag, At: k.now().UTC()})
	if err := k.saveAllLocked(cloneRooms(k.rooms), slices.Clone(k.joins), ps); err != nil {
		return "", refusedBookWrite
	}
	return tag, nil
}

// dropPending removes the pending mark tag.
func (k *roomBook) dropPending(tag string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	ps := slices.DeleteFunc(slices.Clone(k.pending), func(p bookPending) bool { return p.Tag == tag })
	if len(ps) == len(k.pending) {
		return nil
	}
	return k.saveAllLocked(cloneRooms(k.rooms), slices.Clone(k.joins), ps)
}

// pendingTags is the tags of the pending shared rooms.
func (k *roomBook) pendingTags() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	out := make([]string, 0, len(k.pending))
	for _, p := range k.pending {
		out = append(out, p.Tag)
	}
	return out
}

// holdsSharedID reports whether a page room of the book has the central
// server's id id.
func (k *roomBook) holdsSharedID(id string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.ContainsFunc(k.rooms, func(r bookRoom) bool { return r.SharedID == id })
}

// setSharedInstance records that this hub set instance inst of the shared
// page room id to agents (remove: took it out). The server's change comes
// first; a write that fails leaves the record as it was, so for an add
// the hub addresses fewer agents than the server lists, never more than it
// set (a removed instance is dropped anyway: the directory no longer lists
// it).
func (k *roomBook) setSharedInstance(id, inst string, agents []string, remove bool) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	i := slices.IndexFunc(k.rooms, func(r bookRoom) bool { return r.SharedID == id })
	if i < 0 {
		return errors.New("room book: no shared room of that id")
	}
	next := cloneRooms(k.rooms)
	insts := slices.DeleteFunc(next[i].Instances, func(in bookInstance) bool { return in.Instance == inst })
	if !remove {
		insts = append(insts, bookInstance{Instance: inst, Agents: slices.Clone(agents)})
	}
	next[i].Instances = insts
	if err := k.saveLocked(next, slices.Clone(k.joins)); err != nil {
		return fmt.Errorf("room book: %w", err)
	}
	return nil
}

// sharedInstances is the record of what this hub set for the other
// instances of the shared page room id, by instance id; ok is false when
// the book holds no shared page room of that id.
func (k *roomBook) sharedInstances(id string) (map[string][]string, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	i := slices.IndexFunc(k.rooms, func(r bookRoom) bool { return r.SharedID == id })
	if i < 0 {
		return nil, false
	}
	out := map[string][]string{}
	for _, in := range k.rooms[i].Instances {
		out[in.Instance] = slices.Clone(in.Agents)
	}
	return out, true
}

// newPendingTag draws a pending shared room's tag: 64 random bits.
func newPendingTag() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// roomIndexLocked is the index of the page room key, or -1.
func (k *roomBook) roomIndexLocked(key string) int {
	return slices.IndexFunc(k.rooms, func(r bookRoom) bool { return r.Key == key })
}

// add adds p to the page room key.
func (k *roomBook) add(login, key string, p rooms.Party, ch bookChange) *refusal {
	k.mu.Lock()
	defer k.mu.Unlock()
	i := k.roomIndexLocked(key)
	if i < 0 {
		return refusedNoPageRoom
	}
	if slices.ContainsFunc(k.rooms[i].Members, func(m bookMember) bool { return m.Party == p }) {
		return roomRefusal(http.StatusConflict, ReasonRoomAlreadyMember, "already a member of this room")
	}
	if k.rooms[i].SharedID != "" {
		if word := k.sharedMemberWord(p); word != "" {
			return sharedMemberRefusal(p, word)
		}
	}
	created, word := k.checkMember(p)
	if word != "" {
		return memberRefusal(p, word)
	}
	if len(k.rooms[i].Members) >= maxPageMembers {
		return roomRefusal(http.StatusConflict, ReasonRoomTooManyMembers, fmt.Sprintf("a room holds at most %d members", maxPageMembers))
	}
	next := cloneRooms(k.rooms)
	next[i].Members = append(next[i].Members, bookMember{Party: p, AddedBy: strings.ToLower(login), AddedAt: k.now().UTC(), RecordCreated: created,
		Tier: k.tierOf(p)})
	if rf := ch.check(next[i]); rf != nil {
		return rf
	}
	if err := k.saveLocked(next, slices.Clone(k.joins)); err != nil {
		return refusedBookWrite
	}
	ch.done()
	return nil
}

// remove takes p out of the page room key. An operator may remove itself.
func (k *roomBook) remove(login, key string, p rooms.Party, ch bookChange) *refusal {
	k.mu.Lock()
	defer k.mu.Unlock()
	i := k.roomIndexLocked(key)
	if i < 0 {
		return refusedNoPageRoom
	}
	j := slices.IndexFunc(k.rooms[i].Members, func(m bookMember) bool { return m.Party == p })
	if j < 0 {
		return roomRefusal(http.StatusConflict, ReasonRoomNotMember, "not a member of this room")
	}
	next := cloneRooms(k.rooms)
	next[i].Members = slices.Delete(next[i].Members, j, j+1)
	if rf := ch.check(next[i]); rf != nil {
		return rf
	}
	if err := k.saveLocked(next, slices.Clone(k.joins)); err != nil {
		return refusedBookWrite
	}
	ch.done()
	return nil
}

// delete removes the page room key. Its key is never drawn again, so a new
// room of the same name is empty.
func (k *roomBook) delete(key string, ch bookChange) *refusal {
	k.mu.Lock()
	defer k.mu.Unlock()
	i := k.roomIndexLocked(key)
	if i < 0 {
		return refusedNoPageRoom
	}
	if rf := ch.check(k.rooms[i]); rf != nil {
		return rf
	}
	next := slices.Delete(cloneRooms(k.rooms), i, i+1)
	if err := k.saveLocked(next, slices.Clone(k.joins)); err != nil {
		return refusedBookWrite
	}
	ch.done()
	return nil
}

// keyOfID is the key of the page room whose chat id is id (roomID), hidden
// rooms included, or "". roomID is called without k.mu: it may read the
// rooms table, which reads the book.
func (k *roomBook) keyOfID(id string, roomID func(key string) string) string {
	k.mu.Lock()
	keys := make([]string, len(k.rooms))
	for i, r := range k.rooms {
		keys[i] = r.Key
	}
	k.mu.Unlock()
	for _, key := range keys {
		if roomID(key) == id {
			return key
		}
	}
	return ""
}

// room is the page room key as the book holds it.
func (k *roomBook) room(key string) (bookRoom, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if i := k.roomIndexLocked(key); i >= 0 {
		return cloneRooms(k.rooms[i : i+1])[0], true
	}
	return bookRoom{}, false
}

// name is the name of the page room key.
func (k *roomBook) name(key string) (string, bool) {
	r, ok := k.room(key)
	return r.Name, ok
}

// PageRooms is the rooms.Book: every page room, with the members that pass
// the broker's check now and, for a spawned agent, whose record is the one
// that was added. The table hides a room a configured room's name takes.
func (k *roomBook) PageRooms() []rooms.PageRoom {
	k.mu.Lock()
	rs := cloneRooms(k.rooms)
	k.mu.Unlock()
	out := make([]rooms.PageRoom, 0, len(rs))
	checks := memberChecks{}
	for _, r := range rs {
		pr := rooms.PageRoom{Key: r.Key, Name: r.Name}
		if r.SharedID != "" {
			pr.Shared = &rooms.Shared{ID: r.SharedID}
		}
		for _, m := range r.Members {
			if k.stillMember(m, r.SharedID != "", checks) {
				pr.Members = append(pr.Members, m.Party)
			}
		}
		out = append(out, pr)
	}
	return out
}

// memberChecks memoises checkMember within one look at the book: a party
// is checked once however many rooms hold it.
type memberChecks map[rooms.Party]memberAnswer

type memberAnswer struct {
	created time.Time
	word    string
}

// stillMember checks m by 3.9's table again: the party may be a member,
// and a spawned agent is the record that was added; in a shared room, it
// is an operator (sharedMemberWord). checks may be nil.
func (k *roomBook) stillMember(m bookMember, shared bool, checks memberChecks) bool {
	if shared && k.sharedMemberWord(m.Party) != "" {
		return false
	}
	a, ok := checks[m.Party]
	if !ok {
		a.created, a.word = k.checkMember(m.Party)
		if checks != nil {
			checks[m.Party] = a
		}
	}
	return a.word == "" && a.created.Equal(m.RecordCreated)
}

// joined is when p joined room: the add, for a page room; the first time
// this broker saw it there, for a configured room. Only agents and contacts
// are asked (bookJoins); rooms of two have no bound. A party with no
// record in a configured room is recorded now (a spawned agent at its
// record's creation, or when the book was opened if later), and a page
// room's non-member is bounded at now: the table refuses it anyway.
func (k *roomBook) joined(room string, p rooms.Party) (time.Time, bool) {
	switch {
	case strings.HasPrefix(room, "page:"):
		k.mu.Lock()
		defer k.mu.Unlock()
		if i := k.roomIndexLocked(room); i >= 0 {
			for _, m := range k.rooms[i].Members {
				if m.Party == p && k.stillMember(m, k.rooms[i].SharedID != "", nil) {
					return m.AddedAt, true
				}
			}
		}
		return k.now(), true
	case strings.HasPrefix(room, "room:"):
		return k.configuredJoin(room, p), true
	}
	return time.Time{}, false
}

// firstSeen is when a party first seen now joined a configured room: a
// spawned agent (created set) at its record's creation, or when the book
// was opened if that is later; anyone else now. k.mu is held.
func (k *roomBook) firstSeen(created time.Time) time.Time {
	if created.IsZero() {
		return k.now().UTC()
	}
	if created.Before(k.since) {
		return k.since.UTC()
	}
	return created.UTC()
}

// configuredJoin is p's join of the configured room, recorded at the
// first look. A failed write still keeps it in memory: the bound does not
// move with each look, and a look does not write again.
func (k *roomBook) configuredJoin(room string, p rooms.Party) time.Time {
	created, _ := k.checkMember(p)
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, j := range k.joins {
		if j.Room == room && j.Party == p && j.RecordCreated.Equal(created) {
			return j.At
		}
	}
	at := k.firstSeen(created)
	js := slices.DeleteFunc(slices.Clone(k.joins), func(j bookJoin) bool { return j.Room == room && j.Party == p })
	js = append(js, bookJoin{Room: room, Party: p, At: at, RecordCreated: created})
	if err := k.saveLocked(cloneRooms(k.rooms), js); err != nil {
		k.joins = js
	}
	return at
}

// syncJoins records, at start, a join for every agent and contact now in
// a configured room (members: room key -> its members), and forgets the
// joins of parties no longer there: one that is added again joins again
// and does not read the gap. When the start before this one did not leave
// its sync in the book (its book did not open, or the write failed), a
// party may have left and come back unseen: every kept join is raised to
// now. A failed write still changes the memory copy.
func (k *roomBook) syncJoins(members map[string][]rooms.Party) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	now := k.now().UTC()
	var js []bookJoin
	for _, j := range k.joins {
		if slices.Contains(members[j.Room], j.Party) {
			if !k.clean && j.At.Before(now) {
				j.At = now
			}
			js = append(js, j)
		}
	}
	for _, room := range sortedKeys(members) {
		for _, p := range members[room] {
			if slices.ContainsFunc(js, func(j bookJoin) bool { return j.Room == room && j.Party == p }) {
				continue
			}
			created, _ := k.checkMember(p)
			js = append(js, bookJoin{Room: room, Party: p, At: k.firstSeen(created), RecordCreated: created})
		}
	}
	old := k.synced
	k.synced = k.since
	if err := k.saveLocked(cloneRooms(k.rooms), js); err != nil {
		k.synced, k.joins = old, js
		return err
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// prune checks every member of every page room by 3.9's table, at start,
// and removes the ones that fail. It returns one audit line for each. A
// room left with fewer than two parties stays. A person whose tier was
// operator and is now contact joins again now: it does not read what was
// said while it was an operator (rejoined lists them, by room key).
func (k *roomBook) prune() (lines []string, rejoined map[string][]rooms.Party, err error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	now := k.now().UTC()
	changed := false
	checks := memberChecks{}
	next := cloneRooms(k.rooms)
	for i := range next {
		next[i].Members = slices.DeleteFunc(next[i].Members, func(m bookMember) bool {
			if k.stillMember(m, next[i].SharedID != "", checks) {
				return false
			}
			lines = append(lines, "pruned "+boundedLogin(m.Party.String())+" from page room "+next[i].Name)
			return true
		})
		for j := range next[i].Members {
			m := &next[i].Members[j]
			t := k.tierOf(m.Party)
			if t == m.Tier {
				continue
			}
			if t == rooms.TierContact {
				m.AddedAt = now
				if rejoined == nil {
					rejoined = map[string][]rooms.Party{}
				}
				rejoined[next[i].Key] = append(rejoined[next[i].Key], m.Party)
				lines = append(lines, "rejoined "+boundedLogin(m.Party.String())+" in page room "+next[i].Name+": now a contact")
			}
			m.Tier = t
			changed = true
		}
	}
	if len(lines) == 0 && !changed {
		return nil, nil, nil
	}
	if err := k.saveLocked(next, slices.Clone(k.joins)); err != nil {
		// The table checks members itself; the new join times are kept.
		k.rooms = next
		return lines, rejoined, err
	}
	return lines, rejoined, nil
}

// dropAgent removes a destroyed agent from every page room and every join.
func (k *roomBook) dropAgent(name string) error {
	p := rooms.Agent(name)
	k.mu.Lock()
	defer k.mu.Unlock()
	next := cloneRooms(k.rooms)
	changed := false
	for i := range next {
		n := len(next[i].Members)
		next[i].Members = slices.DeleteFunc(next[i].Members, func(m bookMember) bool { return m.Party == p })
		changed = changed || len(next[i].Members) != n
	}
	js := slices.DeleteFunc(slices.Clone(k.joins), func(j bookJoin) bool { return j.Party == p })
	if !changed && len(js) == len(k.joins) {
		return nil
	}
	return k.saveLocked(next, js)
}

// hidden lists the page rooms whose name a configured room has: nobody
// reads or posts in them until the configured room is removed.
func (k *roomBook) hidden() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	var out []string
	for _, r := range k.rooms {
		if k.configured != nil && k.configured(r.Name) {
			out = append(out, r.Name)
		}
	}
	return out
}

// ReadRoomBookNames lists the page room names of the book in dir, for
// doctor; it creates nothing. A missing book is no rooms.
func ReadRoomBookNames(dir string) ([]string, error) {
	p := filepath.Join(dir, bookFileName)
	if _, err := os.Lstat(p); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err := checkPrivate(dir, true); err != nil {
		return nil, err
	}
	if err := checkPrivate(p, false); err != nil {
		return nil, err
	}
	rs, _, _, err := readBook(p)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.Name)
	}
	return out, nil
}
