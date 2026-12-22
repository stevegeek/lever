package broker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
	"github.com/stevegeek/lever/internal/state"
)

// fakeChat is the chat server in memory: a msgstore.Store behind the
// ChatServer interface, as chatserver serves it. fail makes every call
// fail; tamper rewrites every page of history it answers, as a hostile
// server would.
type fakeChat struct {
	st *msgstore.Store
	// gate holds a call against the end of the test: once closed, every
	// call fails, so a delivery still under way writes nothing into a
	// temporary directory being removed.
	gate   sync.RWMutex
	closed bool

	mu     sync.Mutex
	fail   error
	tamper func([]msgstore.Message) []msgstore.Message
	posts  int
	nmarks int
	dir    []chatclient.SharedRoom
	// dirCalls counts the Directory calls answered.
	dirCalls int
	// postCheck, when set, may refuse a post as the server would.
	postCheck func(m msgstore.Message) error
}

func newFakeChat(t *testing.T) *fakeChat {
	t.Helper()
	st, err := msgstore.Open(filepath.Join(t.TempDir(), "chat"))
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeChat{st: st}
	t.Cleanup(func() {
		f.gate.Lock()
		f.closed = true
		f.gate.Unlock()
	})
	return f
}

var errChatClosed = errors.New("the test is over")

// enter holds the gate for one call, or fails once the test is over.
func (f *fakeChat) enter() (func(), error) {
	f.gate.RLock()
	if f.closed {
		f.gate.RUnlock()
		return nil, errChatClosed
	}
	return f.gate.RUnlock, nil
}

func (f *fakeChat) err() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fail
}

func (f *fakeChat) setFail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = err
}

func (f *fakeChat) Post(_ context.Context, m msgstore.Message) (uint64, error) {
	leave, err := f.enter()
	if err != nil {
		return 0, err
	}
	defer leave()
	if err := f.err(); err != nil {
		return 0, err
	}
	f.mu.Lock()
	check := f.postCheck
	f.mu.Unlock()
	if check != nil {
		if err := check(m); err != nil {
			return 0, err
		}
	}
	stored, err := f.st.Post(m)
	if errors.Is(err, msgstore.ErrKeyReused) {
		return 0, &chatclient.Error{Status: 409, Word: chatserver.WordKeyReused, Message: &stored}
	}
	if err != nil {
		return 0, err
	}
	f.mu.Lock()
	f.posts++
	f.mu.Unlock()
	return stored.Seq, nil
}

func (f *fakeChat) History(_ context.Context, room string, before, after uint64, limit int) ([]msgstore.Message, bool, error) {
	leave, err := f.enter()
	if err != nil {
		return nil, false, err
	}
	defer leave()
	if err := f.err(); err != nil {
		return nil, false, err
	}
	msgs, more, err := f.st.Page(room, before, after, limit)
	f.mu.Lock()
	tamper := f.tamper
	f.mu.Unlock()
	if tamper != nil {
		msgs = tamper(msgs)
	}
	return msgs, more, err
}

// Directory is the shared rooms f was given (setDirectory).
func (f *fakeChat) Directory(_ context.Context) ([]chatclient.SharedRoom, error) {
	leave, err := f.enter()
	if err != nil {
		return nil, err
	}
	defer leave()
	if err := f.err(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dirCalls++
	return append([]chatclient.SharedRoom{}, f.dir...), nil
}

func (f *fakeChat) directoryCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.dirCalls
}

func (f *fakeChat) setDirectory(d []chatclient.SharedRoom) {
	f.mu.Lock()
	f.dir = d
	f.mu.Unlock()
}

func (f *fakeChat) Mark(_ context.Context, room string, mk chatclient.Mark) error {
	leave, err := f.enter()
	if err != nil {
		return err
	}
	defer leave()
	if err := f.err(); err != nil {
		return err
	}
	f.mu.Lock()
	f.nmarks++
	f.mu.Unlock()
	if mk.Kind == chatserver.MarkRead {
		return f.st.MarkRead(room, mk.Reader, mk.Upto)
	}
	return f.st.SetState(room, mk.ID, mk.Party, mk.State)
}

// marks counts the mark calls answered.
func (f *fakeChat) marks() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.nmarks
}

func (f *fakeChat) Summary(_ context.Context, reader string, rooms []string) (map[string]chatclient.Summary, error) {
	leave, err := f.enter()
	if err != nil {
		return nil, err
	}
	defer leave()
	if err := f.err(); err != nil {
		return nil, err
	}
	out := map[string]chatclient.Summary{}
	for _, r := range rooms {
		s, err := f.st.Summary(r, reader)
		if err != nil {
			return nil, err
		}
		out[r] = chatclient.Summary{Unread: s.Unread, Read: s.Read, LastOwn: s.LastOwn, LastOther: s.LastOther, OtherSinceOwn: s.OtherSinceOwn}
	}
	return out, nil
}

// all is every message room holds, as stored.
func (f *fakeChat) all(t *testing.T, room string) []msgstore.Message {
	t.Helper()
	msgs, _, err := f.st.Page(room, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	return msgs
}

var (
	testIDOnce sync.Once
	testID     *identity.Identity
)

// testIdentity is one instance identity for every test: its key lives in
// memory only.
func testIdentity(t *testing.T) *identity.Identity {
	t.Helper()
	testIDOnce.Do(func() {
		dir, err := os.MkdirTemp("", "lever-id")
		if err != nil {
			panic(err)
		}
		defer os.RemoveAll(dir)
		st := state.State{Dir: dir}
		inst, err := st.EnsureInstanceID()
		if err != nil {
			panic(err)
		}
		held, err := identity.Lock(identity.Dir(dir))
		if err != nil {
			panic(err)
		}
		defer held.Unlock()
		if testID, err = identity.Create(held, inst); err != nil {
			panic(err)
		}
	})
	return testID
}

// withChat wires f as the broker's chat server, with the test identity and
// every contact's session fresh.
func withChat(f *fakeChat) configOpt {
	return func(c *Config) {
		c.Chat.Server, c.Chat.Identity = f, testID
		c.Chat.ContactSession = func(string) error { return nil }
	}
}

// withoutChat leaves the broker with no chat server.
func withoutChat() configOpt {
	return func(c *Config) { c.Chat.Server, c.Chat.Identity = nil, nil }
}

// settle waits for every in-memory delivery, state write and queue notice
// to finish.
func settle(b *Broker) {
	b.webQueue.jobs.Wait()
	b.queueJobs.Wait()
	b.webQueue.jobs.Wait()
}

// chatOf is the fake chat server a test broker was built with.
func chatOf(t *testing.T, b *Broker) *fakeChat {
	t.Helper()
	f, ok := b.chat.(*fakeChat)
	if !ok {
		t.Fatal("the broker has no fake chat server")
	}
	return f
}

// The tests of the code W11 deletes (the rooms table, the room book, the
// hub rooms, the directory feed) run it on a broker whose config sets no
// Records (withoutRecords): such a broker gets the rooms table and the
// room book of before W9 here. Production builds neither (gate B, S2).
func init() {
	oldRoomsForTests = func(b *Broker, c Config, d DispatchConfig) {
		if c.Chat.Records != nil || c.Chat.Server == nil || c.Chat.Identity == nil {
			return
		}
		b.openRoomBook(c.Chat.RoomBookDir)
		b.rooms = b.newRooms(d.Rooms)
		b.joins = hubJoins{book: bookJoins{b}, b: b}
		b.startRoomBook()
	}
}

// withoutRecords runs the broker on the old rooms table (oldRoomsForTests).
func withoutRecords() configOpt {
	return func(c *Config) { c.Chat.Records = nil }
}

// oldOnly sets no Records on a config that uses what only the old rooms
// table has (a central server's directory, the room book, a room shared
// by config, chat.hub, the rooms admin): the tests of that code run it
// (oldRoomsForTests).
func oldOnly(c *Config) {
	shared := slices.ContainsFunc(c.Dispatch.Rooms.Named, func(n rooms.Named) bool { return n.Shared != nil })
	if c.Chat.Central || c.Chat.RoomBookDir != "" || c.Chat.RoomsAdmin != nil || c.Dispatch.Rooms.Hub != nil || shared {
		c.Chat.Records = nil
	}
}
