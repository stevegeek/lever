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
// mode: one instance, no quota).
type tenant struct {
	instance string
	store    *msgstore.Store
	quota    *Quota

	// write serialises a post's room check, charge and store, so racing
	// first posts cannot pass the rooms quota together.
	write sync.Mutex

	mu      sync.Mutex
	buckets [60]bucket // one a minute, the last hour
	rooms   int        // the store's rooms, as last read plus those made since
	bytes   int64      // the store's bytes, as last read plus those charged since
	read    time.Time  // when rooms and bytes were last read from disk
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
	q := *t.quota
	t.mu.Lock()
	defer t.mu.Unlock()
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
	minute := now.Unix() / 60
	posts, bytes := 0, int64(0)
	for _, b := range t.buckets {
		if b.minute > minute-60 && b.minute <= minute {
			posts += b.posts
			bytes += b.bytes
		}
	}
	if post && posts >= q.Posts {
		refuse(w, http.StatusTooManyRequests, WordQuota, fmt.Sprintf("the instance's %d posts this hour are used", q.Posts))
		return false
	}
	if bytes+n > q.Bytes {
		refuse(w, http.StatusTooManyRequests, WordQuota, "the instance's bytes this hour are used")
		return false
	}
	b := &t.buckets[minute%60]
	if b.minute != minute {
		*b = bucket{minute: minute}
	}
	if post {
		b.posts++
	}
	b.bytes += n
	t.bytes += n
	if newRoom {
		t.rooms++
	}
	return true
}
