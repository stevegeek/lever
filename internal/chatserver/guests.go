package chatserver

// Guest bytes (design 3.2, B4): what the posts and marks of other
// instances hold in one owner's store, counted per room and poster in
// guests.json in that store. One poster holds at most a share of the
// owner's store there, all posters together at most another
// (tenant.guestBounds), so a member can never fill an owner's store and the
// owner always keeps half of it.
//
// Every write of a guest adds its bytes. A scan counts the bytes of every
// line of a room on disk to the instance whose party it names (a message,
// a delivery state and a read mark alike, msgstore.PartyBytes), so a scan
// never forgets a mark. It runs at start when guests.json is missing,
// unreadable or was not written by a clean stop; for a room whose rows a
// raised cut removed; and, at most every guestRescanEvery, when a poster
// reaches a bound, so a share freed by rotation comes back.
//
// guests.json is written at most every guestSaveEvery, and at Close with
// clean set; a start after a crash finds it not clean and scans.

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
	// guestSaveEvery bounds how often guests.json is written.
	guestSaveEvery = 5 * time.Second
	// maxGuestCount bounds one count read from guests.json, far above any
	// store, so a sum of them cannot overflow.
	maxGuestCount = 1 << 40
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
	dirty   bool
	saved   time.Time
}

type guestsJSON struct {
	V int `json:"v"`
	// Clean: written by Close, nothing counted since.
	Clean bool                        `json:"clean"`
	Rooms map[string]map[string]int64 `json:"rooms"`
}

// openGuests reads guests.json in storeDir, or scans the rooms of recs
// when it is missing, unreadable or not clean. A store with no records and
// no guests.json is left without one.
func openGuests(storeDir, owner string, st *msgstore.Store, recs *recordSet, now time.Time) (*guestBook, error) {
	g := &guestBook{path: filepath.Join(storeDir, guestsFile), owner: owner, store: st, rooms: map[string]map[string]int64{}}
	b, err := fsutil.ReadRegularFile(g.path, maxGuestsFile)
	if errors.Is(err, os.ErrNotExist) && recs.empty() {
		return g, nil
	}
	ok := false
	if err == nil {
		var gj guestsJSON
		if err = json.Unmarshal(b, &gj); err == nil && gj.V == 1 && gj.Clean && g.valid(gj.Rooms) {
			for room, ps := range gj.Rooms {
				if recs.has(room) {
					g.rooms[room] = ps
				}
			}
			ok = true
		}
	}
	if !ok {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("chat server: guests.json is not read or was not written at a clean stop; scanning the rooms", "owner", owner, "err", err)
		}
		if err := g.scan(recs.liveRooms(), now); err != nil {
			return nil, err
		}
	}
	// From now on the file is not clean until Close writes it.
	return g, g.save(false, now)
}

// valid checks the shape of a read guests.json.
func (g *guestBook) valid(rooms map[string]map[string]int64) bool {
	for room, ps := range rooms {
		if o, ok := ids.RoomOwner(room); !ok || o != g.owner {
			return false
		}
		for p, n := range ps {
			if !ids.ValidInstance(p) || p == g.owner || n < 0 || n > maxGuestCount {
				return false
			}
		}
	}
	return true
}

// scan counts the bytes of every line of rooms that names a party of
// another instance, and replaces their counts with it.
func (g *guestBook) scan(rooms []string, now time.Time) error {
	counted := map[string]map[string]int64{}
	for _, room := range rooms {
		by, err := g.store.PartyBytes(room)
		if err != nil {
			return fmt.Errorf("chatserver: scan guests: %w", err)
		}
		for party, n := range by {
			p, ok := ids.ParseParty(party)
			if !ok || p.Instance == g.owner || !ids.ValidInstance(p.Instance) {
				continue
			}
			if counted[room] == nil {
				counted[room] = map[string]int64{}
			}
			counted[room][p.Instance] += n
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
	g.dirty = true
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

// allow reports whether poster may add n bytes under the bounds of one
// poster and of all, or answers the refusal. At a bound it scans the store
// again first, at most every guestRescanEvery. Caller holds the owner's
// write lock.
func (g *guestBook) allow(w http.ResponseWriter, poster string, n int64, now time.Time, posterMax, allMax int64) bool {
	fits := func() bool {
		mine, all := g.totals(poster)
		return mine+n <= posterMax && all+n <= allMax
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
	if again {
		g.scanned = now
	}
	g.mu.Unlock()
	if again {
		if err := g.scan(rooms, now); err != nil {
			slog.Error("chat server: scan guests", "owner", g.owner, "err", err)
		}
		g.saveSoon(now)
		if fits() {
			return true
		}
	}
	refuse(w, http.StatusInsufficientStorage, WordFull, "your share of this owner's store is full")
	return false
}

// add counts n bytes of poster in room. Caller holds the owner's write
// lock.
func (g *guestBook) add(room, poster string, n int64, now time.Time) {
	g.mu.Lock()
	if g.rooms[room] == nil {
		g.rooms[room] = map[string]int64{}
	}
	g.rooms[room][poster] += n
	g.dirty = true
	g.mu.Unlock()
	g.saveSoon(now)
}

// drop forgets a room whose rows are gone.
func (g *guestBook) drop(room string, now time.Time) {
	g.mu.Lock()
	_, there := g.rooms[room]
	delete(g.rooms, room)
	g.dirty = g.dirty || there
	g.mu.Unlock()
	g.saveSoon(now)
}

// saveSoon writes guests.json when it changed and was last written
// guestSaveEvery ago or more. Caller holds the owner's write lock.
func (g *guestBook) saveSoon(now time.Time) {
	g.mu.Lock()
	due := g.dirty && (now.Sub(g.saved) >= guestSaveEvery || now.Before(g.saved))
	g.mu.Unlock()
	if !due {
		return
	}
	if err := g.save(false, now); err != nil {
		slog.Error("chat server: write guests.json", "owner", g.owner, "err", err)
	}
}

// close writes guests.json, clean; a store that never had one and counted
// nothing is left without one. Caller holds the owner's write lock.
func (g *guestBook) close(now time.Time) {
	g.mu.Lock()
	never := g.saved.IsZero() && !g.dirty
	g.mu.Unlock()
	if never {
		return
	}
	if err := g.save(true, now); err != nil {
		slog.Error("chat server: write guests.json", "owner", g.owner, "err", err)
	}
}

func (g *guestBook) save(clean bool, now time.Time) error {
	g.mu.Lock()
	b, err := json.Marshal(guestsJSON{V: 1, Clean: clean, Rooms: g.rooms})
	g.dirty, g.saved = false, now
	g.mu.Unlock()
	if err == nil {
		err = fsutil.WriteFileAtomic(g.path, b, 0o600)
	}
	if err != nil {
		g.mu.Lock()
		g.dirty = true
		g.mu.Unlock()
	}
	return err
}

// has reports whether the set holds a record of id.
func (rs *recordSet) has(id string) bool {
	rs.mu.RLock()
	defer rs.mu.RUnlock()
	return rs.rooms[id] != nil
}

// liveRooms lists the rooms whose record is not a tombstone: every room
// that can hold guest bytes, one whose guests' entries were dropped from
// its record included.
func (rs *recordSet) liveRooms() []string {
	rs.mu.RLock()
	defer rs.mu.RUnlock()
	var out []string
	for id, e := range rs.rooms {
		if !e.deleted {
			out = append(out, id)
		}
	}
	return out
}

// empty reports whether the set holds no record.
func (rs *recordSet) empty() bool {
	rs.mu.RLock()
	defer rs.mu.RUnlock()
	return len(rs.rooms) == 0
}
