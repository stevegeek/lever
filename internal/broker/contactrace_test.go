package broker

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
)

// gateHistory holds each read of a room until want reads wait together, so
// every post passes its first look before any is stored. A read that waits
// gateWait in vain opens the gate: posts the broker keeps apart never all
// wait together.
type gateHistory struct {
	*fakeChat
	n    *atomic.Int32
	want int32
	once *sync.Once
	gate chan struct{}
}

const gateWait = 300 * time.Millisecond

func (s gateHistory) History(ctx context.Context, room string, before, after uint64, limit int) ([]msgstore.Message, bool, error) {
	msgs, more, err := s.fakeChat.History(ctx, room, before, after, limit)
	if s.n.Add(1) >= s.want {
		s.once.Do(func() { close(s.gate) })
	}
	select {
	case <-s.gate:
	case <-time.After(gateWait):
		s.once.Do(func() { close(s.gate) })
	}
	return msgs, more, err
}

// Twenty posts of one agent after one contact post, all past the first
// look at the room at once: the per-agent room lock holds each from its
// contact rules to its post, so no more than the rules allow are stored.
func TestRoomPostContactRulesRace(t *testing.T) {
	f := roomBroker(t, "running")
	f.b.sweepJob.Wait()
	if code, _ := f.postAs(t, "c@x", "room:club", "@worker question", "k1", false); code != http.StatusCreated {
		t.Fatalf("contact post %d", code)
	}
	settle(f.b)
	const N = 20

	f.b.chat = gateHistory{fakeChat: chatOf(t, f.b), n: &atomic.Int32{}, want: N, once: &sync.Once{}, gate: make(chan struct{})}
	var ok atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < N; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, rf := f.b.postRoom(context.Background(), rooms.Agent("worker"), "room:club", "answer", "", postOpts{}); rf == nil {
				ok.Add(1)
			}
		}()
	}
	wg.Wait()
	settle(f.b)
	t.Logf("accepted %d posts; contactRepliesPerPost = %d", ok.Load(), contactRepliesPerPost)
	if int(ok.Load()) > contactRepliesPerPost {
		t.Errorf("race: %d answers accepted, rule allows %d", ok.Load(), contactRepliesPerPost)
	}
}

// swapBook is a page room book a test changes during a post.
type swapBook struct {
	rooms atomic.Pointer[[]rooms.PageRoom]
}

func (s *swapBook) PageRooms() []rooms.PageRoom { return *s.rooms.Load() }

// hookRuntime runs hook at the phase read, between the post's first look
// at the room and its locks.
type hookRuntime struct {
	WorkerRuntime
	hook func()
}

func (h hookRuntime) List(ctx context.Context, project string) ([]agentrt.Agent, error) {
	h.hook()
	return h.WorkerRuntime.List(ctx, project)
}

// A contact added to the room between the post's first look and its locks:
// the contact rules were skipped, so the post is refused and nothing is
// stored.
func TestRoomPostContactAddedDuringPost(t *testing.T) {
	f := roomBroker(t, "running")
	f.b.sweepJob.Wait()
	settle(f.b)
	key := "page:" + strings.Repeat("ab", 16)
	plain := []rooms.PageRoom{{Key: key, Name: "pg", Members: []rooms.Party{rooms.Agent("worker"), rooms.Agent("scratch"), rooms.User("op@x")}}}
	withContact := []rooms.PageRoom{{Key: key, Name: "pg", Members: append(slices.Clone(plain[0].Members), rooms.User("c@x"))}}
	book := &swapBook{}
	book.rooms.Store(&plain)
	c := rooms.Config{Manager: f.b.managerSlug, Workers: []string{"scratch", "worker"}, Operators: []string{"op@x"}, Contacts: map[string][]string{"c@x": {"worker"}},
		RoomContacts: []string{"c@x"}, Handles: map[string]string{"op@x": "op", "c@x": "cee"}}
	tbl, err := rooms.New(c, spawnedRegistry{f.b}, book, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.b.rooms = tbl
	if f.b.rooms.HoldsContact(key) {
		t.Fatal("the room holds a contact before the post")
	}
	f.b.runtime = hookRuntime{WorkerRuntime: f.b.runtime, hook: func() { book.rooms.Store(&withContact) }}
	_, rf := f.b.postRoom(context.Background(), rooms.Agent("worker"), key, "@scratch hello", "", postOpts{})
	if rf == nil || rf.word != ReasonChatUnavailable {
		t.Fatalf("post with a contact added during it: %v", rf)
	}
	settle(f.b)
	if msgs := chatOf(t, f.b).all(t, f.b.roomID(key)); len(msgs) != 0 {
		t.Fatalf("stored %d messages", len(msgs))
	}
}
