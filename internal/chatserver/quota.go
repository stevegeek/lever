package chatserver

import (
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/stevegeek/lever/v2/internal/msgstore"
)

// Quota is what one instance may use of a central server (plan 3.6), set
// for each served instance (chat.serve.instances). Posts and Bytes are per hour;
// Bytes counts the request bodies of posts and marks. Store bounds the bytes
// of the instance's store's files; Rooms bounds its own rooms that are not
// deleted, under the records' bound (MaxLiveRecords). Conns bounds its
// connections at once.
//
// A store that reaches Store refuses posts for good: nothing ages out of
// it, and only its operator can make room. Every accepted write is charged,
// a client's retry and a post that reuses an earlier key included.
//
// FilesStore bounds the files in the instance's rooms, whoever put them, and
// FilesBytes the file bytes the instance puts in an hour. A file counts as
// at least minCharge in both. They are apart from Store and Bytes: files
// never take the room of messages.
type Quota struct {
	Posts int
	Bytes int64
	Rooms int
	Store int64
	Conns int

	FilesStore int64
	FilesBytes int64
}

// DefaultQuota is an instance's quota when its entry sets none. Rooms
// counts live and retired rooms alike, so its default is MaxLiveRecords:
// a broker keeps its live rooms and up to 256 retired ones.
var DefaultQuota = Quota{Posts: 2000, Bytes: 16 << 20, Rooms: 512, Store: 256 << 20, Conns: 4,
	FilesStore: 2 << 30, FilesBytes: 1 << 30}

// Check refuses a quota with a value below one.
func (q Quota) Check() error {
	if q.Posts < 1 || q.Bytes < 1 || q.Rooms < 1 || q.Store < 1 || q.Conns < 1 || q.FilesStore < 1 || q.FilesBytes < 1 {
		return fmt.Errorf("chatserver: every quota must be at least 1")
	}
	return nil
}

// usageEvery is how often a tenant reads its store's size from disk. In
// between it adds what it charged.
const usageEvery = 30 * time.Second

// tenant is one instance's store on a server, and its quota (nil in local
// mode: one instance, no quota). A room is stored in its owner's store,
// with its record (recs) and the bytes other instances hold in it (guests).
type tenant struct {
	instance string
	store    *msgstore.Store
	quota    *Quota
	recs     *recordSet // nil for a store that holds no records
	guests   *guestBook
	files    *fileStore
	presence presence

	// write is the lock of every room of the owner: a record write and a
	// post, a mark or a guest count run under it, so none races another.
	write sync.Mutex

	mu        sync.Mutex
	buckets   hour      // posts and bytes, one bucket a minute, the last hour
	recWrites hour      // record writes (in posts), the last hour
	reads     hour      // reads of other owners' rooms (in posts), this minute counts
	fileBytes hour      // file bytes put, the last hour
	transfers int       // file transfers under way
	bytes     int64     // the store's bytes, as last read plus those charged since
	read      time.Time // when bytes were last read from disk
}

type bucket struct {
	minute int64 // Unix minutes; a bucket of another minute is stale
	posts  int
	bytes  int64
}

// fits reports whether the store has room for a write (with records: the
// owner's store, whoever posts), or answers the refusal. It counts nothing:
// a write that passes the poster's rate then calls grow.
func (t *tenant) fits(w http.ResponseWriter, now time.Time) bool {
	if t.quota == nil {
		return true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.fitsLocked(w, now)
}

// grow adds n bytes to the store's size, as last read.
func (t *tenant) grow(n int64) {
	t.mu.Lock()
	t.bytes += n
	t.mu.Unlock()
}

// rate counts one write of n bytes against the hourly posts and bytes of
// the instance that makes it, or answers the refusal and reports false.
func (t *tenant) rate(w http.ResponseWriter, now time.Time, post bool, n int64) bool {
	if t.quota == nil {
		return true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.rateLocked(w, now, post, n)
}

func (t *tenant) fitsLocked(w http.ResponseWriter, now time.Time) bool {
	q := *t.quota
	if t.read.IsZero() || now.Sub(t.read) >= usageEvery || now.Before(t.read) {
		_, bytes, err := t.store.Usage()
		if err != nil {
			slog.Error("chat server: read a store's size", "instance", t.instance, "err", err)
			refuse(w, http.StatusInternalServerError, WordStore, "")
			return false
		}
		t.bytes, t.read = bytes, now
	}
	if t.bytes >= q.Store {
		refuse(w, http.StatusInsufficientStorage, WordFull, "the instance's store is full")
		return false
	}
	return true
}

func (t *tenant) rateLocked(w http.ResponseWriter, now time.Time, post bool, n int64) bool {
	q := *t.quota
	minute := now.Unix() / 60
	posts, bytes := t.buckets.sum(minute)
	if post && posts >= q.Posts {
		refuse(w, http.StatusTooManyRequests, WordQuota, fmt.Sprintf("the instance's %d posts this hour are used", q.Posts))
		return false
	}
	if bytes+n > q.Bytes {
		refuse(w, http.StatusTooManyRequests, WordQuota, "the instance's bytes this hour are used")
		return false
	}
	b := t.buckets.at(minute)
	if post {
		b.posts++
	}
	b.bytes += n
	return true
}

// hour is one bucket a minute for the last hour.
type hour [60]bucket

// sum is the posts and bytes of the hour that ends at minute.
func (h *hour) sum(minute int64) (posts int, bytes int64) {
	for _, b := range h {
		if b.minute > minute-60 && b.minute <= minute {
			posts += b.posts
			bytes += b.bytes
		}
	}
	return posts, bytes
}

// at is minute's bucket, emptied if it held another minute.
func (h *hour) at(minute int64) *bucket {
	b := &h[minute%60]
	if b.minute != minute {
		*b = bucket{minute: minute}
	}
	return b
}

// Bounds of the records of one owner. They hold in local and central
// mode alike.
const (
	// MaxLiveRecords bounds an owner's records that are not tombstones,
	// live and retired rooms together: the server cannot tell the two
	// apart, so it bounds their sum.
	MaxLiveRecords = 512
	// MaxTombstones bounds an owner's tombstones, counted on their own.
	MaxTombstones = 1024
	// TombstoneKeep is how long after its time a tombstone is kept.
	TombstoneKeep = 30 * 24 * time.Hour
	// MaxRecordWrites bounds an owner's record writes an hour.
	MaxRecordWrites = 600
)

// The bounds above as the server applies them: variables, so a test
// reaches them with fewer writes.
var (
	liveRecordsMax  = MaxLiveRecords
	tombstonesMax   = MaxTombstones
	recordWritesMax = MaxRecordWrites
)

// The guest bounds of one owner's store: the bytes posts
// and marks of other instances hold there, for the default store of
// 256 MiB. Variables for tests.
var (
	// guestPosterMax is one poster instance's share.
	guestPosterMax int64 = 32 << 20
	// guestAllMax is the share of all posters together, so the owner
	// always keeps half of its store for its own posts.
	guestAllMax int64 = 128 << 20
)

// guestBounds is the share of one poster and of all posters together in
// t's store: the bounds above, and for a store configured smaller, an
// eighth and a half of it, so the owner always keeps half.
func (t *tenant) guestBounds() (poster, all int64) {
	poster, all = guestPosterMax, guestAllMax
	if t.quota != nil {
		poster, all = min(poster, t.quota.Store/8), min(all, t.quota.Store/2)
	}
	return poster, all
}

// chargeRecord counts one record write of the owner, or answers the
// refusal and reports false.
// guestReadsPerMinute bounds the reads of one instance in rooms other
// instances own: each room of a summary, each history page, record and
// list. Each read takes the owner's store lock (a summary scans the whole
// room, at most a room's 8 MiB), so without a bound one member could slow
// an owner's every post. A member's broker polls each room it reads every
// few seconds; this is many times that for a member of a hundred rooms.
const guestReadsPerMinute = 3000

// chargeReads counts n reads by t in other owners' rooms, or answers the
// refusal and reports false. An instance with no quota (the supervising
// one) is not bounded.
func (t *tenant) chargeReads(w http.ResponseWriter, now time.Time, n int) bool {
	if t.quota == nil || n == 0 {
		return true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	b := t.reads.at(now.Unix() / 60)
	if b.posts+n > guestReadsPerMinute {
		refuse(w, http.StatusTooManyRequests, WordQuota, fmt.Sprintf("the instance's %d reads a minute in other instances' rooms are used", guestReadsPerMinute))
		return false
	}
	b.posts += n
	return true
}

// chargeRoomRead is chargeReads of one read of room id by who's tenant t,
// counted only when another instance owns it.
func (s *Server) chargeRoomRead(w http.ResponseWriter, who Caller, t *tenant, owner string) bool {
	if owner == who.Instance {
		return true
	}
	return t.chargeReads(w, s.now(), 1)
}

func (t *tenant) chargeRecord(w http.ResponseWriter, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	minute := now.Unix() / 60
	if n, _ := t.recWrites.sum(minute); n >= recordWritesMax {
		refuse(w, http.StatusTooManyRequests, WordQuota, fmt.Sprintf("the instance's %d record writes this hour are used", recordWritesMax))
		return false
	}
	t.recWrites.at(minute).posts++
	return true
}
