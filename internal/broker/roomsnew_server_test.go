package broker

import (
	"context"
	"crypto/rand"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
	"github.com/stevegeek/lever/internal/wire"
)

// newInstanceKey is a fresh in-memory instance identity.
func newInstanceKey(t *testing.T) *identity.Identity {
	t.Helper()
	uuid, err := ids.NewInstance()
	if err != nil {
		t.Fatal(err)
	}
	seed := make([]byte, 32)
	_, _ = rand.Read(seed)
	id, err := identity.FromSeed(uuid, seed)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// realChat runs the real keyed chat server with records required: a
// supervises it over the Unix socket, b is a served instance over TCP. It
// answers the clients of both.
func realChat(t *testing.T, a, b *identity.Identity) (*chatclient.Client, *chatclient.Client) {
	t.Helper()
	d, err := os.MkdirTemp("", "lv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	sock, err := chatserver.BindSocket(filepath.Join(d, "chat.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sock.Close() })
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	key, err := identity.NewServerKey()
	if err != nil {
		t.Fatal(err)
	}
	srv, err := chatserver.New(chatserver.Config{Server: key, Local: a.ID(), SupervisorKey: a.PublicKey(),
		Store: filepath.Join(d, "store"), Pins: []identity.Pin{b.Pin()}, RecordsRequired: true},
		chatserver.Listeners{Unix: sock.Listener(), TCP: tcp})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	ca, err := chatclient.NewLocalKeyed(sock.Path(), key.Pin(), a)
	if err != nil {
		t.Fatal(err)
	}
	cb, err := chatclient.NewCentral("https://"+tcp.Addr().String(), key.Pin(), b)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ca.Close(); cb.Close() })
	return ca, cb
}

// onServer is a chat broker whose chat server is c, signing as id, with its
// standing rooms on records.
func onServer(t *testing.T, id *identity.Identity, c *chatclient.Client) *chatFixture {
	t.Helper()
	f := chatBroker(t, func(cfg *Config) {
		cfg.Chat.Server, cfg.Chat.Identity = c, id
		cfg.Chat.Records = &ChatRecords{Dir: filepath.Join(t.TempDir(), "recs"), Server: c}
	})
	stopRecords(t, f.b)
	return f
}

// Two brokers and one server (the real keyed chat server, records
// required): each keeps its standing rooms as its own records on the one
// server, posts and reads its rows through it, and its agents read them;
// neither reaches the other's rooms, and the server takes no row into a
// standing room before its record.
func TestRecordRoomsTwoBrokersOneServer(t *testing.T) {
	idA, idB := newInstanceKey(t), newInstanceKey(t)
	ca, cb := realChat(t, idA, idB)
	a, b := onServer(t, idA, ca), onServer(t, idB, cb)
	key := rooms.DM("scratch", opLogin)
	ctx := context.Background()
	for name, f := range map[string]*chatFixture{"a": a, "b": b} {
		if rec := f.post(t, opLogin, key, "@scratch hello from "+name, "k1"); rec.Code != http.StatusCreated {
			t.Fatalf("%s: post = %d %s", name, rec.Code, rec.Body)
		}
		settle(f.b)
		h, code := f.history(t, opLogin, key)
		if code != http.StatusOK || len(h.Messages) != 1 || h.Messages[0].Text != "@scratch hello from "+name {
			t.Fatalf("%s: history = %d %+v", name, code, h)
		}
		ah, _ := historyAs(t, f.b, "scratch", wire.ChatHistoryRequest{Room: f.id(key)})
		if len(ah.Messages) != 1 {
			t.Fatalf("%s: chat_history = %+v", name, ah)
		}
		if rs, _ := chatRoomsAs(t, f.b, "scratch"); len(rs.Rooms) == 0 {
			t.Fatalf("%s: chat_rooms = %+v", name, rs)
		}
	}
	idOfA, idOfB := a.id(key), b.id(key)
	if idOfA == idOfB {
		t.Fatal("two instances share a standing id")
	}
	// The records are the owners' own, on the server.
	for _, c := range []struct {
		cl *chatclient.Client
		id string
		by *identity.Identity
	}{{ca, idOfA, idA}, {cb, idOfB, idB}} {
		raw, err := c.cl.Record(ctx, c.id)
		if err != nil {
			t.Fatal(err)
		}
		r, _ := identity.ParseRecord(raw)
		if r.Owner() != c.by.ID() || len(r.OpenInstances()) != 1 {
			t.Fatalf("record %+v", r)
		}
	}
	// Neither instance reaches the other's room or writes its record.
	if _, _, err := cb.History(ctx, idOfA, 0, 0, 0); err == nil {
		t.Fatal("b read a's room")
	}
	if _, err := cb.Record(ctx, idOfA); err == nil {
		t.Fatal("b read a's record")
	}
	raw, _ := ca.Record(ctx, idOfA)
	if _, err := cb.PutRecord(ctx, raw); err == nil {
		t.Fatal("b put a's record")
	}
	// Records required: a row in a standing room with no record is refused
	// by the server itself; the broker writes the record first.
	empty := a.id(rooms.DM("worker", opLogin))
	mid, _ := ids.NewMessage(idA.ID())
	m := msgstore.Message{ID: mid, Room: empty, From: ids.Party{Kind: ids.KindUser, Instance: idA.ID(), Name: opLogin}.String(),
		Kind: msgstore.KindMsg, Text: "x", Time: a.b.now().UTC(), Tier: rooms.TierOperator}
	m.Sig = idA.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text})
	if _, err := ca.Post(ctx, m); err == nil {
		t.Fatal("the server took a row into a room with no record")
	}
	if rec := a.post(t, opLogin, rooms.DM("worker", opLogin), "now with a record", "k2"); rec.Code != http.StatusCreated {
		t.Fatalf("post = %d %s", rec.Code, rec.Body)
	}
	// A room never posted in reads as empty, without asking the server.
	if h, code := b.history(t, opLogin, rooms.DM("worker", opLogin)); code != http.StatusOK || len(h.Messages) != 0 {
		t.Fatalf("empty room = %d %+v", code, h)
	}
	// A restart of a (same records, same server): the records still verify,
	// nothing is written again.
	before, _ := ca.Record(ctx, idOfA)
	a.b.recRooms.reconcile(ctx)
	after, _ := ca.Record(ctx, idOfA)
	if string(before) != string(after) {
		t.Fatal("a reconcile with no change wrote the record again")
	}
}
