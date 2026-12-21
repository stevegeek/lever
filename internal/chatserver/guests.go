package chatserver

// Guest bytes (design 3.2, B4): what the posts and marks of other
// instances hold in one owner's store, counted per room and poster in
// guests.json in that store. One poster holds at most guestPosterMax there,
// all posters together at most guestAllMax, so a member can never fill an
// owner's store and the owner always keeps half of it.
//
// The counts only grow between scans, while a room keeps only its newest
// 4 to 8 MiB (msgstore). A scan of the rooms counts what the messages of
// each poster hold now: it runs when guests.json is missing or unreadable,
// and again, at most every guestRescanEvery, when a poster reaches a
// bound, so a share freed by rotation comes back. A scan does not see
// marks; they count again from then on.

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/fsutil"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
)

const (
	guestsFile = "guests.json"
	// maxGuestsFile bounds guests.json: 1536 rooms of 16 posters each.
	maxGuestsFile = 4 << 20
	// guestRescanEvery bounds how often a poster at its bound makes the
	// store scan again.
	guestRescanEvery = 10 * time.Minute
)

// guestBook is the guest bytes of one owner's store. Its writes run under
// the owner's write lock; mu guards it against the totals a read takes.
type guestBook struct {
	path  string
	owner string
	store *msgstore.Store

	mu      sync.Mutex
	rooms   map[string]map[string]int64 // room -> poster instance -> bytes
	scanned time.Time
}

type guestsJSON struct {
	V     int                         `json:"v"`
	Rooms map[string]map[string]int64 `json:"rooms"`
}

// openGuests reads guests.json in storeDir, or scans the rooms of recs
// when it is missing or unreadable.
func openGuests(storeDir, owner string, st *msgstore.Store, recs *recordSet, now time.Time) (*guestBook, error) {
	g := &guestBook{path: filepath.Join(storeDir, guestsFile), owner: owner, store: st, rooms: map[string]map[string]int64{}}
	b, err := fsutil.ReadRegularFile(g.path, maxGuestsFile)
	if err == nil {
		var gj guestsJSON
		if err = json.Unmarshal(b, &gj); err == nil && gj.V == 1 && g.valid(gj.Rooms) {
			for room, ps := range gj.Rooms {
				if recs.has(room) {
					g.rooms[room] = ps
				}
			}
			return g, nil
		}
		slog.Warn("chat server: guests.json is not read; scanning the rooms", "owner", owner)
	} else if !errors.Is(err, os.ErrNotExist) {
		slog.Warn("chat server: guests.json is not read; scanning the rooms", "owner", owner, "err", err)
	}
	if err := g.scan(recs.roomsWithOthers(), now); err != nil {
		return nil, err
	}
	return g, g.save()
}

// valid checks the shape of a read guests.json.
func (g *guestBook) valid(rooms map[string]map[string]int64) bool {
	for room, ps := range rooms {
		if o, ok := ids.RoomOwner(room); !ok || o != g.owner {
			return false
		}
		for p, n := range ps {
			if !ids.ValidInstance(p) || p == g.owner || n < 0 {
				return false
			}
		}
	}
	return true
}

// scan counts the bytes of the messages of other instances in rooms, and
// replaces their counts with it.
func (g *guestBook) scan(rooms []string, now time.Time) error {
	counted := map[string]map[string]int64{}
	for _, room := range rooms {
		var after uint64
		for {
			msgs, more, err := g.store.Page(room, 0, after, MaxPage)
			if err != nil {
				return fmt.Errorf("chatserver: scan guests: %w", err)
			}
			for _, m := range msgs {
				p, ok := ids.ParseParty(m.From)
				if !ok || p.Instance == g.owner {
					continue
				}
				b, err := json.Marshal(m)
				if err != nil {
					continue
				}
				if counted[room] == nil {
					counted[room] = map[string]int64{}
				}
				counted[room][p.Instance] += int64(len(b))
			}
			if !more || len(msgs) == 0 {
				break
			}
			after = msgs[len(msgs)-1].Seq
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, room := range rooms {
		if counted[room] == nil {
			delete(g.rooms, room)
		} else {
			g.rooms[room] = counted[room]
		}
	}
	g.scanned = now
	return nil
}

// totals is poster's bytes and every poster's, in all rooms.
func (g *guestBook) totals(poster string) (mine, all int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, ps := range g.rooms {
		for p, n := range ps {
			all += n
			if p == poster {
				mine += n
			}
		}
	}
	return mine, all
}

// allow reports whether poster may add n bytes, or answers the refusal. At
// a bound it scans the store again first, at most every guestRescanEvery.
// Caller holds the owner's write lock.
func (g *guestBook) allow(w http.ResponseWriter, poster string, n int64, now time.Time) bool {
	fits := func() bool {
		mine, all := g.totals(poster)
		return mine+n <= guestPosterMax && all+n <= guestAllMax
	}
	if fits() {
		return true
	}
	g.mu.Lock()
	again := g.scanned.IsZero() || now.Sub(g.scanned) >= guestRescanEvery || now.Before(g.scanned)
	rooms := make([]string, 0, len(g.rooms))
	for room := range g.rooms {
		rooms = append(rooms, room)
	}
	g.mu.Unlock()
	if again {
		if err := g.scan(rooms, now); err != nil {
			slog.Error("chat server: scan guests", "owner", g.owner, "err", err)
		} else if err := g.save(); err != nil {
			slog.Error("chat server: write guests.json", "owner", g.owner, "err", err)
		}
		if fits() {
			return true
		}
	}
	refuse(w, http.StatusInsufficientStorage, WordQuota, "your share of this owner's store is full")
	return false
}

// add counts n bytes of poster in room and writes guests.json. Caller holds
// the owner's write lock.
func (g *guestBook) add(room, poster string, n int64) {
	g.mu.Lock()
	if g.rooms[room] == nil {
		g.rooms[room] = map[string]int64{}
	}
	g.rooms[room][poster] += n
	g.mu.Unlock()
	if err := g.save(); err != nil {
		slog.Error("chat server: write guests.json", "owner", g.owner, "err", err)
	}
}

// drop forgets a room whose rows are gone.
func (g *guestBook) drop(room string) {
	g.mu.Lock()
	_, there := g.rooms[room]
	delete(g.rooms, room)
	g.mu.Unlock()
	if there {
		if err := g.save(); err != nil {
			slog.Error("chat server: write guests.json", "owner", g.owner, "err", err)
		}
	}
}

func (g *guestBook) save() error {
	g.mu.Lock()
	b, err := json.Marshal(guestsJSON{V: 1, Rooms: g.rooms})
	g.mu.Unlock()
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(g.path, b, 0o600)
}

// has reports whether the set holds a record of id.
func (rs *recordSet) has(id string) bool {
	rs.mu.RLock()
	defer rs.mu.RUnlock()
	return rs.rooms[id] != nil
}

// roomsWithOthers lists the rooms whose record is not a tombstone and has an
// entry of another instance: the only rooms that can hold guest bytes.
func (rs *recordSet) roomsWithOthers() []string {
	rs.mu.RLock()
	defer rs.mu.RUnlock()
	var out []string
	for id, e := range rs.rooms {
		if !e.deleted && e.others {
			out = append(out, id)
		}
	}
	return out
}
