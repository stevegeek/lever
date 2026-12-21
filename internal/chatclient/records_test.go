package chatclient

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
)

// recordsServer is a central server with records required for pins.
func recordsServer(t *testing.T, self *identity.Identity, pins ...identity.Pin) string {
	t.Helper()
	srv, err := chatserver.Listen(chatserver.Config{StateDir: t.TempDir(), Listen: "127.0.0.1:0", Server: self, Pins: pins, RecordsRequired: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return "https://" + srv.Addr().String()
}

func member(id *identity.Identity, since time.Time, agents ...string) identity.Member {
	m := identity.Member{Instance: id.ID(), Span: identity.Span{Since: since},
		Keys: []identity.KeySpan{{Key: id.PublicKey(), Span: identity.Span{Since: since}}}}
	for _, a := range agents {
		m.Agents = append(m.Agents, identity.PartySpan{Name: a, Span: identity.Span{Since: since}})
	}
	return m
}

func signRoom(t *testing.T, owner *identity.Identity, id string, rev uint64, at time.Time, ms ...identity.Member) []byte {
	t.Helper()
	if len(ms) == 2 && ms[0].Instance > ms[1].Instance {
		ms[0], ms[1] = ms[1], ms[0]
	}
	b, err := owner.SignRoom(identity.Record{ID: id, Rev: rev, Time: at, Cut: at, Members: ms})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestRecordsRoundTrip: an owner writes a record, a member lists and
// fetches it byte for byte and posts in the room; a stranger sees nothing;
// an older record is a 409.
func TestRecordsRoundTrip(t *testing.T) {
	srvID, o, m, x := newIdentity(t), newIdentity(t), newIdentity(t), newIdentity(t)
	url := recordsServer(t, srvID, o.Pin(), m.Pin(), x.Pin())
	client := func(id *identity.Identity) *Client {
		c, err := NewCentral(url, srvID.Pin(), id)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.Close)
		return c
	}
	co, cm, cx := client(o), client(m), client(x)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	room := ids.Room(o.ID(), ids.NamedSlot("plans"))
	rev1 := signRoom(t, o, room, 1, now, member(o, now, "alpha"), member(m, now, "beta"))
	if rev, err := co.PutRecord(ctx, rev1); err != nil || rev != 1 {
		t.Fatalf("put = %d %v", rev, err)
	}
	got, more, err := cm.Rooms(ctx, o.ID(), "")
	if err != nil || more || len(got) != 1 || got[0].ID != room || got[0].Rev != 1 {
		t.Fatalf("rooms = %+v %v %v", got, more, err)
	}
	b, err := cm.Record(ctx, room)
	if err != nil || !bytes.Equal(b, rev1) {
		t.Fatalf("record = %v", err)
	}
	if r, _ := identity.ParseRecord(b); r.DigestHex() != got[0].Hash {
		t.Fatal("the list's hash is not the record's")
	}
	mid, _ := ids.NewMessage(m.ID())
	msg := msgstore.Message{ID: mid, Room: room, From: "agent:" + m.ID() + "/beta", Kind: msgstore.KindMsg, Text: "hi", Time: time.Now().UTC()}
	msg.Sig = m.SignMessage(identity.MessageFields{ID: msg.ID, Room: msg.Room, From: msg.From, Kind: msg.Kind, Time: msg.Time, Text: msg.Text})
	if _, err := cm.Post(ctx, msg); err != nil {
		t.Fatalf("member post = %v", err)
	}
	if got, _, err := cx.Rooms(ctx, o.ID(), ""); err != nil || len(got) != 0 {
		t.Fatalf("a stranger lists %+v %v", got, err)
	}
	var e *Error
	if _, err := cx.Record(ctx, room); !errors.As(err, &e) || e.Status != 404 {
		t.Fatalf("a stranger fetches: %v", err)
	}
	rev2 := signRoom(t, o, room, 2, now, member(o, now, "alpha"))
	if _, err := co.PutRecord(ctx, rev2); err != nil {
		t.Fatal(err)
	}
	if _, err := co.PutRecord(ctx, rev1); !errors.As(err, &e) || e.Status != 409 {
		t.Fatalf("an older record = %v", err)
	}
	if _, err := cm.PutRecord(ctx, rev2); !errors.As(err, &e) || e.Status != 403 {
		t.Fatalf("a member's put = %v", err)
	}
	if _, err := co.Status(ctx); !errors.As(err, &e) || e.Status != 404 {
		t.Fatalf("status over TCP = %v", err)
	}
}

// TestRecordsBreaches: a list out of order, of another owner or over the
// bound, a record of another room or not a record, and a put answered
// with another rev are breaches.
func TestRecordsBreaches(t *testing.T) {
	owner := newIdentity(t)
	room := ids.Room(owner.ID(), ids.NamedSlot("a"))
	room2 := ids.Room(owner.ID(), ids.NamedSlot("b"))
	lo, hi := min(room, room2), max(room, room2)
	hash := strings.Repeat("ab", 32)
	tri := func(id string) string { return fmt.Sprintf(`{"id":%q,"rev":1,"hash":%q}`, id, hash) }
	now := time.Now().UTC()
	rec := signRoom(t, owner, room, 1, now, member(owner, now, "alpha"))
	for _, c := range []struct {
		name string
		body string
		call func(c *Client) error
	}{
		{"a list out of order", `{"rooms":[` + tri(hi) + `,` + tri(lo) + `],"more":false}`, func(c *Client) error { _, _, err := c.Rooms(context.Background(), owner.ID(), ""); return err }},
		{"a room of another owner", `{"rooms":[` + tri(ids.Room(inst, "x")) + `],"more":false}`, func(c *Client) error { _, _, err := c.Rooms(context.Background(), owner.ID(), ""); return err }},
		{"a bad hash", `{"rooms":[{"id":"` + lo + `","rev":1,"hash":"AB"}],"more":false}`, func(c *Client) error { _, _, err := c.Rooms(context.Background(), owner.ID(), ""); return err }},
		{"more with nothing", `{"rooms":[],"more":true}`, func(c *Client) error { _, _, err := c.Rooms(context.Background(), owner.ID(), ""); return err }},
		{"a record of another room", string(rec), func(c *Client) error { _, err := c.Record(context.Background(), room2); return err }},
		{"not a record", `{"v":1}`, func(c *Client) error { _, err := c.Record(context.Background(), room); return err }},
		{"another rev", `{"rev":7}`, func(c *Client) error { _, err := c.PutRecord(context.Background(), rec); return err }},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t)
			cl := NewLocal(f.sock)
			t.Cleanup(cl.Close)
			f.answer(c.body)
			if err := c.call(cl); !errors.Is(err, ErrBreach) {
				t.Fatalf("%s = %v", c.name, err)
			}
		})
	}
}
