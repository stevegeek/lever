package broker

import (
	"sync"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/rooms"
)

// The feed starts when chat is central, with no configured shared room:
// shared page rooms and hub rooms come and go while the broker runs. A
// configured shared room starts it too; with no chat it never starts.
func TestSharedFeedStartsWithNoConfiguredRoom(t *testing.T) {
	cf := chatBroker(t)
	if len(cf.b.rooms.SharedRooms()) != 0 || cf.b.runsSharedFeed() {
		t.Fatal("the feed runs with no central chat and no shared room")
	}
	central := chatBroker(t, func(c *Config) { c.Chat.Central = true })
	if !central.b.central || !central.b.runsSharedFeed() {
		t.Fatal("central chat with no configured shared room does not start the feed")
	}
	if x := startShared(t); x.b.central || !x.b.runsSharedFeed() {
		t.Fatal("a configured shared room does not start the feed")
	}
	off := chatBroker(t, func(c *Config) { c.Chat.Central, c.Chat.Server = true, nil })
	if off.b.runsSharedFeed() {
		t.Fatal("the feed runs with no chat server")
	}
}

// hubBroker is the chat fixture with chat.hub: the server srv pinned, the
// hub instance pinned, and the worker allowed to join.
func hubBroker(t *testing.T) (cf *chatFixture, srv, hub string) {
	t.Helper()
	srv, hub = newPeerIdentity(t).ID(), newPeerIdentity(t).ID()
	cf = chatBroker(t, func(c *Config) {
		c.Chat.Central = true
		c.Dispatch.Rooms.SharedServer = srv
		c.Dispatch.Rooms.Pins = map[string]string{hub: "0123456789abcdef0123456789abcdef"}
		c.Dispatch.Rooms.Hub = &rooms.HubPin{Instance: hub, Agents: []string{"worker"}, MaxRooms: 4}
	})
	if cf.b.rooms == nil {
		t.Fatal("no rooms table")
	}
	return cf, srv, hub
}

// The rooms table reads the hub rooms from the snapshot alone: sharedStatus
// holds the feed's lock while it asks the table, and must not wait on it.
// A snapshot older than hubSnapshotMaxAge is no room. Run with -race.
func TestHubRoomsSnapshotTakesNoFeedLock(t *testing.T) {
	cf, srv, _ := hubBroker(t)
	b := cf.b
	// The start's sweep reads the clock: let it finish before the swap.
	b.sweepJob.Wait()
	settle(b)
	var mu sync.Mutex
	now := time.Now()
	b.clock = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	id := srv + ".r0123456789abcdef0123456789abcdef"
	key := rooms.HubKey(id)
	if b.rooms.SharedSource(key) != "" {
		t.Fatal("a hub room before any snapshot")
	}
	b.setHubRooms([]rooms.HubRoom{{ID: id, Agents: []string{"worker"}}})
	if m, ok := b.rooms.Members(key); !ok || len(m) != 1 || m[0] != rooms.Agent("worker") {
		t.Fatalf("Members = %v %v", m, ok)
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				b.setHubRooms([]rooms.HubRoom{{ID: id, Agents: []string{"worker"}}})
			}
		}
	}()
	done := make(chan []ChatSharedStatus)
	go func() {
		var st []ChatSharedStatus
		for range 50 {
			st = b.sharedStatus()
		}
		done <- st
	}()
	var st []ChatSharedStatus
	select {
	case st = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("sharedStatus waits: the table took the feed's lock")
	}
	close(stop)
	wg.Wait()
	if len(st) != 1 || st[0].Source != rooms.SourceHub || st[0].Room != rooms.HubName(key) {
		t.Fatalf("status %+v", st)
	}

	// The snapshot is the copy's owner: changing an answer changes nothing.
	got := b.hubRooms.load(b.now())
	got[0].Agents[0] = "assistant"
	if m, _ := b.rooms.Members(key); len(m) != 1 || m[0] != rooms.Agent("worker") {
		t.Fatalf("Members after a caller's change = %v", m)
	}

	mu.Lock()
	now = now.Add(hubSnapshotMaxAge)
	mu.Unlock()
	if _, ok := b.rooms.Members(key); ok || len(b.rooms.SharedRooms()) != 0 {
		t.Fatal("a stale snapshot is still a room")
	}
	mu.Lock()
	now = now.Add(-2 * hubSnapshotMaxAge)
	mu.Unlock()
	if _, ok := b.rooms.Members(key); ok {
		t.Fatal("a snapshot from the future is a room")
	}
}

// refresh makes the next pass ask the server for the directory again, and
// the last answer stays fresh for posts until then.
func TestSharedFeedRefresh(t *testing.T) {
	x := startShared(t)
	n := x.chat.directoryCalls()
	x.pass()
	if x.chat.directoryCalls() != n {
		t.Fatal("the directory was read again within a minute")
	}
	x.b.shared.refresh()
	if _, ok := x.b.sharedRecipients(x.roomID); !ok {
		t.Fatal("a refresh made the directory unknown")
	}
	x.pass()
	if x.chat.directoryCalls() != n+1 {
		t.Fatalf("directory calls %d, want %d", x.chat.directoryCalls(), n+1)
	}
	x.pass()
	if x.chat.directoryCalls() != n+1 {
		t.Fatal("a refresh asked more than once")
	}
}
