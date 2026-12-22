package msgstore

import (
	"container/list"
	"sync"
)

// Cache holds the parsed rooms of one or more stores and bounds the memory
// they take together. Past the bound it drops the least recently used room
// of the store that holds the most, so one instance that reads many large
// rooms evicts its own and never the few rooms of another. A dropped room
// is read again from its files when next asked for. Safe for concurrent
// use; a store calls it with its own lock held, never the other way round.
type Cache struct {
	mu      sync.Mutex
	loaded  sync.Cond // a read ended
	max     int64
	bytes   int64            // what the rooms held take, by roomState.mem
	loading int64            // what the rooms being read now may take (reserve)
	reading map[*Store]int64 // loading, by the store that reads
	stores  map[*Store]*cached
}

// cached is one store's rooms in a Cache.
type cached struct {
	bytes int64
	rooms map[string]*list.Element
	used  *list.List // of *entry, the least recently used first
}

type entry struct {
	room string
	rs   *roomState
	mem  int64 // rs.mem when last put
}

// NewCache is a cache of at most max bytes of parsed rooms, those being
// read included. One room is always kept, whatever its size.
func NewCache(max int64) *Cache {
	c := &Cache{max: max, stores: map[*Store]*cached{}, reading: map[*Store]int64{}}
	c.loaded.L = &c.mu
	return c
}

// defaultCache bounds a store that shares no cache: about ten full rooms.
// A variable so tests can evict.
var defaultCache int64 = 128 << 20

// get is s's parsed room, nil when it is not held.
func (c *Cache) get(s *Store, room string) *roomState {
	c.mu.Lock()
	defer c.mu.Unlock()
	h := c.stores[s]
	if h == nil || h.rooms[room] == nil {
		return nil
	}
	h.used.MoveToBack(h.rooms[room])
	return h.rooms[room].Value.(*entry).rs
}

// put holds rs as s's room, at its size now, and makes room for it.
func (c *Cache) put(s *Store, room string, rs *roomState) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.removeLocked(s, room)
	h := c.stores[s]
	if h == nil {
		h = &cached{rooms: map[string]*list.Element{}, used: list.New()}
		c.stores[s] = h
	}
	e := &entry{room: room, rs: rs, mem: rs.mem}
	h.rooms[room] = h.used.PushBack(e)
	h.bytes += e.mem
	c.bytes += e.mem
	c.evictLocked(e)
}

// drop forgets s's room.
func (c *Cache) drop(s *Store, room string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.removeLocked(s, room)
}

// dropStore forgets every room of s.
func (c *Cache) dropStore(s *Store) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if h := c.stores[s]; h != nil {
		c.bytes -= h.bytes
		delete(c.stores, s)
	}
}

// reserve sets n bytes aside for a room s reads, and answers the call that
// frees them. They count as s's when a room must go. It drops rooms to make space and, while other reads hold
// the space, waits: so many stores reading at once stay in the bound too. A
// caller reserves once at a time, or two would wait for each other.
func (c *Cache) reserve(s *Store, n int64) (release func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for c.loading > 0 && c.loading+n > c.max {
		c.loaded.Wait()
	}
	c.loading += n
	c.reading[s] += n
	c.evictLocked(nil)
	return func() {
		c.mu.Lock()
		c.loading -= n
		if c.reading[s] -= n; c.reading[s] == 0 {
			delete(c.reading, s)
		}
		c.mu.Unlock()
		c.loaded.Broadcast()
	}
}

func (c *Cache) removeLocked(s *Store, room string) {
	h := c.stores[s]
	if h == nil || h.rooms[room] == nil {
		return
	}
	e := h.used.Remove(h.rooms[room]).(*entry)
	h.bytes -= e.mem
	c.bytes -= e.mem
	delete(h.rooms, room)
	if len(h.rooms) == 0 {
		delete(c.stores, s)
	}
}

// evictLocked drops rooms until the bound holds, never keep.
func (c *Cache) evictLocked(keep *entry) {
	for c.bytes+c.loading > c.max {
		var from *Store
		var room string
		var most int64
		for s, h := range c.stores {
			old := h.used.Front()
			if old.Value.(*entry) == keep {
				old = old.Next()
			}
			if holds := h.bytes + c.reading[s]; old != nil && (from == nil || holds > most) {
				from, room, most = s, old.Value.(*entry).room, holds
			}
		}
		if from == nil {
			return
		}
		c.removeLocked(from, room)
	}
}

// Held is how many parsed rooms the cache holds and about how many bytes
// of memory they take.
func (c *Cache) Held() (rooms int, bytes int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, h := range c.stores {
		rooms += len(h.rooms)
	}
	return rooms, c.bytes
}
