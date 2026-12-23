package msgstore

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func cacheRoom(i int) string { return fmt.Sprintf("%s.r%032x", inst, i) }

func (s *Store) holds(room string) bool { return s.cache.get(s, room) != nil }

// TestCacheSharesAcrossStores: past the bound the store that holds the
// most loses its least recently used room; a store of one small room keeps
// it, however many large rooms another reads.
func TestCacheSharesAcrossStores(t *testing.T) {
	dir := t.TempDir()
	big, small := must(Open(filepath.Join(dir, "big"))), must(Open(filepath.Join(dir, "small")))
	fillRoom(t, small, cacheRoom(100), pA, 2, "small")
	for i := range 6 {
		fillRoom(t, big, cacheRoom(i), pA, 200, "big")
	}
	c := NewCache(1 << 20)
	big.ShareCache(c)
	small.ShareCache(c)
	read := func(s *Store, i int) {
		t.Helper()
		if ms, _, err := s.Page(cacheRoom(i), 0, 0, 1); err != nil || len(ms) != 1 {
			t.Fatalf("room %d: %v %v", i, ms, err)
		}
	}
	read(small, 100)
	for range 3 {
		for i := range 6 {
			read(big, i)
			if _, held := c.Held(); held > c.max {
				t.Fatalf("%d bytes held, over %d", held, c.max)
			}
		}
	}
	if !small.holds(cacheRoom(100)) {
		t.Fatal("another store's rooms evicted the small one")
	}
	if big.holds(cacheRoom(0)) || !big.holds(cacheRoom(5)) {
		t.Fatal("the least recently used room is not the one that went")
	}
	// Every store at once, over the bound: each read is right, and nothing
	// stays reserved.
	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := must(Open(big.dir))
			s.ShareCache(c)
			for i := range 6 {
				if ms, _, err := s.Page(cacheRoom((g+i)%6), 0, 0, 1); err != nil || len(ms) != 1 {
					t.Errorf("room %d: %v %v", i, ms, err)
				}
			}
		}()
	}
	wg.Wait()
	if _, held := c.Held(); held > c.max || c.loading != 0 {
		t.Fatalf("%d bytes held, %d loading", held, c.loading)
	}
}

// TestCacheCountsMemory: what the cache counts for a room is not below the
// memory it takes, nor is what a load sets aside, for rows of one
// character, whose cost beside their text is the most, and long ones.
func TestCacheCountsMemory(t *testing.T) {
	heap := func() int64 {
		runtime.GC()
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	for _, text := range []string{"x", strings.Repeat("long ", 400)} {
		s := open(t)
		fillRoom(t, s, pRoom, pA, 2<<20/(500+len(text)), text)
		s.cache.dropStore(s)
		st := must(statFiles(s.roomDir(pRoom)))
		files := st[1].size + st[2].size
		before := heap()
		if _, _, err := s.Page(pRoom, 0, 0, 1); err != nil {
			t.Fatal(err)
		}
		took := heap() - before
		_, counted := s.cache.Held()
		t.Logf("text of %d: files %d, memory %d, counted %d", len(text), files, took, counted)
		if took > counted*105/100 || counted > took*3/2 || took > 2*files {
			t.Errorf("text of %d: files %d, memory %d, counted %d", len(text), files, took, counted)
		}
		runtime.KeepAlive(s)
	}
}
