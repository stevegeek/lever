package host

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/state"
)

// chatStateFixture is an instance with its identity, the format file, and
// one direct room: its record and two rows in the local store.
type chatStateFixture struct {
	app  *config.App
	st   state.State
	id   *identity.Identity
	room string
}

func newChatStateFixture(t *testing.T) chatStateFixture {
	t.Helper()
	app, st := messageStoreFixture(t, "op@example.com")
	iid, err := st.EnsureInstanceID()
	if err != nil {
		t.Fatal(err)
	}
	held, err := identity.Lock(identity.Dir(st.Dir))
	if err != nil {
		t.Fatal(err)
	}
	id, err := identity.LoadOrCreate(held, iid)
	held.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteChatFormat(); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	since := now.Add(-time.Hour)
	span := identity.Span{Since: since}
	room := ids.Room(id.ID(), ids.DirectSlot("w1", "op@example.com"))
	raw, err := id.SignRoom(identity.Record{V: identity.RecordVersion, ID: room, Rev: 1, Time: since, Cut: since, Members: []identity.Member{{
		Instance: id.ID(), Span: span,
		Keys:   []identity.KeySpan{{Key: id.PublicKey(), Span: span}},
		Agents: []identity.PartySpan{{Name: "w1", Span: span}},
		People: []identity.PartySpan{{Name: "op@example.com", Span: span}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	own := filepath.Join(st.ChatRecords(), "own")
	if err := os.MkdirAll(own, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(own, room+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	f := chatStateFixture{app: app, st: st, id: id, room: room}
	for i := range 2 {
		f.post(t, room, since.Add(time.Duration(i)*time.Minute))
	}
	return f
}

// post writes a message of op@example.com into room.
func (f chatStateFixture) post(t *testing.T, room string, at time.Time) {
	t.Helper()
	store, err := msgstore.Open(f.st.ChatStore())
	if err != nil {
		t.Fatal(err)
	}
	from := ids.Party{Kind: ids.KindUser, Instance: f.id.ID(), Name: "op@example.com"}.String()
	id, err := ids.NewMessage(f.id.ID())
	if err != nil {
		t.Fatal(err)
	}
	m := msgstore.Message{ID: id, Room: room, From: from, Kind: msgstore.KindMsg, Text: "hi", Time: at}
	m.Sig = f.id.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, Kind: m.Kind, Time: m.Time, Text: m.Text})
	if _, err := store.Post(m); err != nil {
		t.Fatal(err)
	}
}

func (f chatStateFixture) rows() (checkResult, checkResult, checkResult) {
	rep, why := chatRecordsReport(f.app, f.st)
	return checkChatRooms(f.st, rep, why, nil), checkChatMessages(f.st, rep), checkQueuedMessages(f.app, f.st, rep)
}

// queue writes one queued message for agent w1; a room post when room is
// not "".
func (f chatStateFixture) queue(t *testing.T, n int, room string) {
	t.Helper()
	dir := filepath.Join(f.st.MessageQueue(), "w1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("%016x", 0xa0+n)
	body := `{"v":1,"id":"` + id + `","recipient":"w1","slug":"w1","sender":"user:op@example.com","to":"w1","kind":"operator","phase":"suspended","body":"x","queued_at":"2026-12-01T10:00:00Z"`
	if room != "" {
		body += `,"room":{"room":"` + room + `","msg_id":"m","from":"user:op@example.com","marker":"[x]","post":{}}`
	}
	if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%020d-%s.msg", n, id)), []byte(body+"}"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCheckChatStateRow(t *testing.T) {
	app, st := messageStoreFixture(t, "op@example.com")
	if r := checkChatState(app, st); !r.ok || !strings.Contains(r.detail, "no chat state yet") {
		t.Fatalf("new: %+v", r)
	}
	if err := st.WriteChatFormat(); err != nil {
		t.Fatal(err)
	}
	if r := checkChatState(app, st); !r.ok || !strings.Contains(r.detail, "format 2") {
		t.Fatalf("current: %+v", r)
	}
	// Format mismatch.
	if err := os.WriteFile(st.ChatFormat(), []byte("7\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := checkChatState(app, st); r.ok || !strings.Contains(r.detail, `says format "7"`) {
		t.Fatalf("other format: %+v", r)
	}
	// An earlier pre-release: the refusal's own line, with the count.
	app, st = messageStoreFixture(t, "op@example.com")
	if err := os.MkdirAll(st.ChatStore(), 0o700); err != nil {
		t.Fatal(err)
	}
	f := chatStateFixture{app: app, st: st}
	f.queue(t, 1, "dm:w1/op@example.com")
	r := checkChatState(app, st)
	if r.ok || !strings.Contains(r.detail, "earlier 2.0 pre-release") || !strings.Contains(r.detail, "1 queued chat messages will be dropped") {
		t.Fatalf("earlier: %+v", r)
	}
	// The fix names what is there: chat/ alone here.
	if !strings.Contains(r.fix, st.ChatDir()) || strings.Contains(r.fix, st.RoomBook()) {
		t.Fatalf("earlier store fix: %q", r.fix)
	}
	// A current store and a room book: only rooms/ is moved, never the
	// current store.
	app, st = messageStoreFixture(t, "op@example.com")
	if err := st.WriteChatFormat(); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(st.RoomBook(), 0o700); err != nil {
		t.Fatal(err)
	}
	if r := checkChatState(app, st); r.ok || r.fix != "move "+st.RoomBook()+" away, then lever up" {
		t.Fatalf("rooms only: %+v", r)
	}
	// Inside the tree: no row.
	app.Tree = filepath.Dir(st.Dir)
	if r := checkChatState(app, st); r.name != "" {
		t.Fatalf("inside the tree: %+v", r)
	}
}

func TestDoctorChatRowsPass(t *testing.T) {
	f := newChatStateFixture(t)
	f.queue(t, 1, f.room)
	f.queue(t, 2, "")
	rooms, msgs, queue := f.rows()
	if !rooms.ok || rooms.fix != "" || !strings.Contains(rooms.detail, "1 live, 0 retired") || !strings.Contains(rooms.detail, "1 not on the chat server yet") {
		t.Fatalf("chat rooms: %+v", rooms)
	}
	if !msgs.ok || msgs.fix != "" || !strings.Contains(msgs.detail, "2 current, 0 past (0 imported), 0 unverified, 0 dropped") {
		t.Fatalf("chat messages: %+v", msgs)
	}
	if !queue.ok || queue.fix != "" || queue.detail != "2 waiting (1 room posts, 1 notes)" {
		t.Fatalf("message queue: %+v", queue)
	}
}

// The chat rooms row with the running broker's answer: its record puts of
// the hour, rooms whose records are failed (warn), and no rooms at all
// (fail). The answer is read once for the rows that use it.
func TestDoctorChatRoomsLive(t *testing.T) {
	f := newChatStateFixture(t)
	rep, why := chatRecordsReport(f.app, f.st)
	asks := 0
	answer := func(resp broker.ChatDroppedResponse) func(*broker.ChatDroppedResponse) error {
		return onceChatLive(func(out *broker.ChatDroppedResponse) error { asks++; *out = resp; return nil })
	}
	live := answer(broker.ChatDroppedResponse{On: true, RecordPuts: 12})
	r := checkChatRooms(f.st, rep, why, live)
	if !r.ok || r.fix != "" || !strings.Contains(r.detail, fmt.Sprintf("12 record puts in the last hour, of the chat server's %d", chatserver.MaxRecordWrites)) {
		t.Fatalf("puts: %+v", r)
	}
	_ = checkChatLive(live)
	if asks != 1 {
		t.Fatalf("the broker was asked %d times", asks)
	}
	r = checkChatRooms(f.st, rep, why, answer(broker.ChatDroppedResponse{On: true, RecordPuts: 3,
		RecordFailures: []broker.RecordFailure{{ID: f.room, Room: "room:core", Kind: broker.FailureAhead, Error: "the server is ahead"}}}))
	if r.fix == "" || !strings.Contains(r.detail, "1 room(s) whose records are not in line") || !strings.Contains(r.detail, "room:core") ||
		!strings.Contains(r.detail, "3 record puts") {
		t.Fatalf("failed rooms: %+v", r)
	}
	r = checkChatRooms(f.st, rep, why, answer(broker.ChatDroppedResponse{On: true, RoomsOff: "rooms: a bad room"}))
	if r.ok || !strings.Contains(r.detail, "the broker has no rooms") || !strings.Contains(r.detail, "a bad room") {
		t.Fatalf("no rooms: %+v", r)
	}
	// No broker, or no answer: the files alone.
	r = checkChatRooms(f.st, rep, why, onceChatLive(func(*broker.ChatDroppedResponse) error { return errors.New("refused") }))
	if !r.ok || strings.Contains(r.detail, "record puts") {
		t.Fatalf("no answer: %+v", r)
	}
}

func TestDoctorChatRowsFail(t *testing.T) {
	t.Run("unreadable own record", func(t *testing.T) {
		f := newChatStateFixture(t)
		if err := os.Chmod(filepath.Join(f.st.ChatRecords(), "own", f.room+".json"), 0o644); err != nil {
			t.Fatal(err)
		}
		if r, _, _ := f.rows(); r.ok || !strings.Contains(r.detail, "do not read") {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("server ahead", func(t *testing.T) {
		f := newChatStateFixture(t)
		raw, err := os.ReadFile(filepath.Join(f.st.ChatRecords(), "own", f.room+".json"))
		if err != nil {
			t.Fatal(err)
		}
		rec, err := identity.ParseRecord(raw)
		if err != nil {
			t.Fatal(err)
		}
		rec.Rev, rec.Time = 5, rec.Time.Add(time.Second)
		if raw, err = f.id.SignRoom(*rec); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(f.st.ChatStore(), "records")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, f.room+".json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if r, _, _ := f.rows(); r.ok || !strings.Contains(r.detail, "rev 1 here, 5 on the chat server") {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("orphan rows", func(t *testing.T) {
		f := newChatStateFixture(t)
		f.post(t, ids.Room(f.id.ID(), "dm:w1/op@example.com"), time.Now().UTC())
		if _, r, _ := f.rows(); r.ok || !strings.Contains(r.detail, "1 room(s) in the chat store have rows and no record") {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("a queue entry for an unknown room", func(t *testing.T) {
		f := newChatStateFixture(t)
		f.queue(t, 1, ids.Room(f.id.ID(), "named/gone"))
		if _, _, r := f.rows(); r.ok || !strings.Contains(r.detail, "1 for a room this instance does not have (to w1, queued 2026-12-01T10:00:00Z)") {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("a queue entry of an earlier pre-release", func(t *testing.T) {
		f := newChatStateFixture(t)
		f.queue(t, 1, "dm:w1/op@example.com")
		if _, _, r := f.rows(); !r.ok || !strings.Contains(r.detail, "1 queued by an earlier 2.0 pre-release") {
			t.Fatalf("%+v", r)
		}
	})
}

// A central chat server keeps the rooms: no record rows, a plain line.
func TestDoctorChatRowsCentral(t *testing.T) {
	f := newChatStateFixture(t)
	f.app.Chat.Server.URL = "https://relay.example.com:7443"
	rooms, msgs, queue := f.rows()
	if !rooms.ok || !strings.Contains(rooms.detail, "a central chat server") || msgs.name != "" || !queue.ok {
		t.Fatalf("%+v %+v %+v", rooms, msgs, queue)
	}
}

// lever up, apply and reload refuse chat state of an earlier pre-release
// in their checks before anything starts, with the one line.
func TestPreBringupChecksRefuseAnEarlierChatState(t *testing.T) {
	app, st := messageStoreFixture(t, "op@example.com")
	if err := os.MkdirAll(st.RoomBook(), 0o700); err != nil {
		t.Fatal(err)
	}
	err := preBringupChecks(&cobra.Command{}, app, st)
	if err == nil || !strings.HasPrefix(err.Error(), ".lever-state holds rooms/, the room book of an earlier 2.0 pre-release") {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Lstat(st.ChatFormat()); err == nil {
		t.Fatal("a format file was written")
	}
}
