package chatserver

import (
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/msgstore"
)

// Quota is what one instance may use of a central server (plan 3.6), set
// for each instance in chat-server.yaml. Posts and Bytes are per hour;
// Bytes counts the request bodies of posts and marks. Rooms and Store bound
// the instance's store: its rooms, and the bytes of their files. Conns
// bounds its connections at once.
//
// A store that reaches Store or Rooms refuses posts for good: nothing ages
// out of it, and only its operator can make room. Every accepted write is
// charged, a client's retry and a post that reuses an earlier key included.
type Quota struct {
	Posts int
	Bytes int64
	Rooms int
	Store int64
	Conns int
}

// DefaultQuota is an instance's quota when chat-server.yaml sets none.
var DefaultQuota = Quota{Posts: 2000, Bytes: 16 << 20, Rooms: 256, Store: 256 << 20, Conns: 4}

// DefaultSharedStore is the size of the shared rooms' store when
// chat-server.yaml sets none (shared.store_mib).
const DefaultSharedStore int64 = 1 << 30

// sharedQuotaFor bounds the one store of the shared rooms: its rooms and
// its bytes (store; 0 is DefaultSharedStore). Deleting a room deletes its
// messages, so the room bound is twice MaxSharedRooms. Each instance's post
// rate is held in its own quota; this one's rate limits are out of reach.
func sharedQuotaFor(store int64) Quota {
	if store <= 0 {
		store = DefaultSharedStore
	}
	return Quota{Posts: 1 << 30, Bytes: 1 << 50, Rooms: 2 * MaxSharedRooms, Store: store, Conns: 1}
}

// sharedStoreDir is the shared rooms' store, in the state directory.
const sharedStoreDir = "shared"

// Check refuses a quota with a value below one.
func (q Quota) Check() error {
	if q.Posts < 1 || q.Bytes < 1 || q.Rooms < 1 || q.Store < 1 || q.Conns < 1 {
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

	// write serialises a post's room check, charge and store, so racing
	// first posts cannot pass the rooms quota together. With records it is
	// the lock of every room of the owner: a record write and a post, a
	// mark or a guest count run under it, so none races another.
	write sync.Mutex

	mu        sync.Mutex
	buckets   hour      // posts and bytes, one bucket a minute, the last hour
	recWrites hour      // record writes (in posts), the last hour
	reads     hour      // reads of other owners' rooms (in posts), this minute counts
	rooms     int       // the store's rooms, as last read plus those made since
	bytes     int64     // the store's bytes, as last read plus those charged since
	read      time.Time // when rooms and bytes were last read from disk
}

type bucket struct {
	minute int64 // Unix minutes; a bucket of another minute is stale
	posts  int
	bytes  int64
}

// charge counts one write of n body bytes (a post when post is set; newRoom
// when it makes the room), or answers the refusal and reports false. A
// refused write counts nothing; an accepted one counts even when the store
// then refuses it, so a client cannot probe past the quota with bad writes.
func (t *tenant) charge(w http.ResponseWriter, now time.Time, post bool, n int64, newRoom bool) bool {
	if t.quota == nil {
		return true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.fitsLocked(w, now, newRoom) || !t.rateLocked(w, now, post, n) {
		return false
	}
	t.bytes += n
	if newRoom {
		t.rooms++
	}
	return true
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
	return t.fitsLocked(w, now, false)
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

func (t *tenant) fitsLocked(w http.ResponseWriter, now time.Time, newRoom bool) bool {
	q := *t.quota
	if t.read.IsZero() || now.Sub(t.read) >= usageEvery || now.Before(t.read) {
		rooms, bytes, err := t.store.Usage()
		if err != nil {
			slog.Error("chat server: read a store's size", "instance", t.instance, "err", err)
			refuse(w, http.StatusInternalServerError, WordStore, "")
			return false
		}
		t.rooms, t.bytes, t.read = rooms, bytes, now
	}
	if newRoom && t.rooms >= q.Rooms {
		refuse(w, http.StatusInsufficientStorage, WordFull, fmt.Sprintf("the instance has its %d rooms", q.Rooms))
		return false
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

// Bounds of the records of one owner (design 3.2). They hold in local and
// central mode alike.
const (
	// MaxLiveRecords bounds an owner's records that are not tombstones:
	// 256 live and 256 retired rooms. The server cannot tell the two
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

// The guest bounds of one owner's store (design 3.2, B4): the bytes posts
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
