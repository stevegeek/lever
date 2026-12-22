package broker

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
	"github.com/stevegeek/lever/internal/state"
)

// Central mode, in process (plan 8, Go integration tests): one real chat
// server on loopback TLS, and two instances' brokers on fake runtimes, each
// with its own identity and a pinned TLS client.

func newInstanceIdentity(t *testing.T) *identity.Identity {
	t.Helper()
	dir := t.TempDir()
	iid, err := state.State{Dir: dir}.EnsureInstanceID()
	if err != nil {
		t.Fatal(err)
	}
	held, err := identity.Lock(identity.Dir(dir))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Unlock()
	id, err := identity.Create(held, iid)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

type centralWorld struct {
	server   *identity.Identity
	stateDir string
	a, b     *chatFixture
	ida, idb *identity.Identity
	ca       *chatclient.Client
}

func centralBrokers(t *testing.T, opts ...configOpt) *centralWorld {
	t.Helper()
	d, err := os.MkdirTemp("", "lv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	w := &centralWorld{server: newInstanceIdentity(t), ida: newInstanceIdentity(t), idb: newInstanceIdentity(t), stateDir: d}
	sock, err := chatserver.BindSocket(filepath.Join(d, "chat.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sock.Close() })
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	// A hub supervises it; the two instances are its served list.
	hub := newInstanceIdentity(t)
	srv, err := chatserver.New(chatserver.Config{Server: w.server, Local: hub.ID(), SupervisorKey: hub.PublicKey(),
		Store: filepath.Join(d, "store"), Pins: []identity.Pin{w.ida.Pin(), w.idb.Pin()}},
		chatserver.Listeners{Unix: sock.Listener(), TCP: tcp})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx); close(done) }()
	// Registered first, so it runs last: the brokers settle before the
	// server stops.
	t.Cleanup(func() { cancel(); <-done })
	url := "https://" + srv.Addr().String()
	client := func(id *identity.Identity) *chatclient.Client {
		c, err := chatclient.NewCentral(url, w.server.Pin(), id)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.Close)
		return c
	}
	w.ca = client(w.ida)
	cb := client(w.idb)
	// The rooms on records on the real server: each broker's record routes
	// are its own client.
	on := func(cl *chatclient.Client, id *identity.Identity) configOpt {
		return func(c *Config) {
			c.Chat.Server, c.Chat.Identity = cl, id
			c.Chat.Records = &ChatRecords{Dir: filepath.Join(t.TempDir(), "recs"), Server: cl}
		}
	}
	w.a = chatBroker(t, append([]configOpt{on(w.ca, w.ida)}, opts...)...)
	w.b = chatBroker(t, append([]configOpt{on(cb, w.idb)}, opts...)...)
	stopRecords(t, w.a.b)
	stopRecords(t, w.b.b)
	return w
}

// store is the server's store of one instance, opened beside the server as
// its operator could.
func (w *centralWorld) store(t *testing.T, id *identity.Identity) *msgstore.Store {
	t.Helper()
	st, err := msgstore.Open(filepath.Join(w.stateDir, "store", id.ID()))
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// TestCentralTwoInstances: two brokers on one central server each post,
// deliver and read their own rooms; neither reaches the other's; the
// stores are apart.
func TestCentralTwoInstances(t *testing.T) {
	w := centralBrokers(t)
	room := rooms.DirectKey("scratch", opLogin)
	for name, f := range map[string]*chatFixture{"A": w.a, "B": w.b} {
		rec := f.post(t, opLogin, room, "hello from "+name, "k1")
		if rec.Code != http.StatusCreated {
			t.Fatalf("%s: post %d %s", name, rec.Code, rec.Body)
		}
		settle(f.b)
		hist, code := f.history(t, opLogin, room)
		if code != 200 || len(hist.Messages) != 1 || hist.Messages[0].Text != "hello from "+name ||
			hist.Messages[0].States["scratch"] != msgstore.StateDelivered {
			t.Fatalf("%s: history %d %+v", name, code, hist)
		}
		if n := len(f.rt.sends()); n != 1 {
			t.Fatalf("%s: %d sends", name, n)
		}
	}
	// The same local room is two rooms on the server: one for each owner.
	if w.a.id(room) == w.b.id(room) {
		t.Fatal("two instances share a room id")
	}
	ctx := context.Background()
	var e *chatclient.Error
	if _, _, err := w.ca.History(ctx, w.b.id(room), 0, 0, 0); !errors.As(err, &e) || e.Status != 404 {
		t.Fatalf("A reads B's room: %v", err)
	}
	mid, _ := ids.NewMessage(w.idb.ID())
	m := msgstore.Message{ID: mid, Room: w.b.id(room), From: "user:" + w.idb.ID() + "/" + opLogin, Kind: msgstore.KindMsg,
		Text: "planted", Time: time.Now().UTC(), Tier: rooms.TierOperator}
	m.Sig = w.ida.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text})
	if _, err := w.ca.Post(ctx, m); !errors.As(err, &e) || e.Status != 404 {
		t.Fatalf("A posts in B's room: %v", err)
	}
	for _, id := range []*identity.Identity{w.ida, w.idb} {
		f := map[*identity.Identity]*chatFixture{w.ida: w.a, w.idb: w.b}[id]
		msgs, _, err := w.store(t, id).Page(f.id(room), 0, 0, 0)
		if err != nil || len(msgs) != 1 {
			t.Fatalf("store of %s: %d %v", id.ID(), len(msgs), err)
		}
	}
}

// TestCentralHostileStore: what the server's operator writes into an
// instance's store (a changed text, tier or kind, an unsigned imported
// row, a message signed by another pinned instance) is dropped and
// counted; the read path never delivers, however often a message is shown.
func TestCentralHostileStore(t *testing.T) {
	w := centralBrokers(t)
	room := rooms.DirectKey("scratch", opLogin)
	if rec := w.a.post(t, opLogin, room, "genuine", "k1"); rec.Code != http.StatusCreated {
		t.Fatalf("post %d", rec.Code)
	}
	settle(w.a.b)
	st := w.store(t, w.ida)
	id := w.a.id(room)
	stored, _, err := st.Page(id, 0, 0, 0)
	if err != nil || len(stored) != 1 {
		t.Fatalf("stored %d %v", len(stored), err)
	}
	orig := stored[0]
	plant := func(change func(*msgstore.Message)) {
		m := orig
		m.ID, _ = ids.NewMessage(w.ida.ID())
		m.Seq, m.States, m.Key = 0, nil, ""
		change(&m)
		if _, err := st.Post(m); err != nil {
			t.Fatal(err)
		}
	}
	plant(func(m *msgstore.Message) { m.Text = "changed" })
	plant(func(m *msgstore.Message) { m.Tier = rooms.TierContact })
	plant(func(m *msgstore.Message) { m.Kind, m.From, m.Tier = msgstore.KindSystem, "system:"+w.ida.ID(), "" })
	plant(func(m *msgstore.Message) {
		m.Text = "signed by B"
		m.Sig = w.idb.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text})
	})
	imp, _ := ids.NewMessage(w.ida.ID())
	// An imported row whose signature is not in the import form: planted
	// by the server, it must be dropped like the rest.
	if _, err := st.Post(msgstore.Message{ID: imp, Room: id, From: orig.From, Text: "old hub line", Time: orig.Time.Add(-time.Hour), Imported: true, Sig: orig.Sig}); err != nil {
		t.Fatal(err)
	}
	sends := len(w.a.rt.sends())
	for range 3 {
		hist, code := w.a.history(t, opLogin, room)
		if code != 200 || len(hist.Messages) != 1 || hist.Messages[0].ID != orig.ID {
			t.Fatalf("history %d %+v", code, hist)
		}
	}
	settle(w.a.b)
	if n := len(w.a.rt.sends()); n != sends {
		t.Fatalf("reading history sent %d messages", n-sends)
	}
	if n := w.a.b.dropped.all()[id]; n < 5 {
		t.Fatalf("dropped %d, want at least 5", n)
	}
}

// TestCentralNoServer: while the central server is not proved, chat is
// off: nothing is posted or delivered.
func TestCentralNoServer(t *testing.T) {
	srv, a := newInstanceIdentity(t), newInstanceIdentity(t)
	c, err := chatclient.NewCentral("https://127.0.0.1:1", srv.Pin(), a)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	f := chatBroker(t, func(cfg *Config) {
		cfg.Chat.Server, cfg.Chat.Identity = c, a
		cfg.Chat.Ready = func() bool { return false }
	})
	room := rooms.DirectKey("scratch", opLogin)
	if rec := f.post(t, opLogin, room, "nobody keeps this", "k1"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("post %d %s", rec.Code, rec.Body)
	}
	settle(f.b)
	if n := len(f.rt.sends()); n != 0 {
		t.Fatalf("%d sends", n)
	}
}

// A server that hides an agent's own posts in a room with a contact does
// not loosen the reply rule: the broker counts the posts it stored.
func TestContactRuleCountsHiddenOwnPosts(t *testing.T) {
	f := chatBroker(t)
	room := rooms.DirectKey("scratch", contactLogin)
	f.seed(t, room, rooms.User(contactLogin), time.Now().Add(-time.Hour), nil)
	for i := range contactRepliesPerPost {
		if out := f.chatSend(t, "scratch", contactLogin, "answer"); !out.OK {
			t.Fatalf("answer %d: %+v", i, out)
		}
	}
	scratch := f.b.fullParty(rooms.Agent("scratch"))
	f.chat.mu.Lock()
	f.chat.tamper = func(msgs []msgstore.Message) []msgstore.Message {
		var out []msgstore.Message
		for _, m := range msgs {
			if m.From != scratch {
				out = append(out, m)
			}
		}
		return out
	}
	f.chat.mu.Unlock()
	if out := f.chatSend(t, "scratch", contactLogin, "a fourth"); out.OK || out.Reason != refuseLimit {
		t.Fatalf("a fourth answer with the answers hidden: %+v", out)
	}
}

// A server that moves the contact's post to the end of the page does not
// reopen the answers: the rule reads signed times, not the server's order.
func TestContactRuleIgnoresServerOrder(t *testing.T) {
	f := chatBroker(t)
	room := rooms.DirectKey("scratch", contactLogin)
	f.seed(t, room, rooms.User(contactLogin), time.Now().Add(-time.Hour), nil)
	for i := range contactRepliesPerPost {
		if out := f.chatSend(t, "scratch", contactLogin, "answer"); !out.OK {
			t.Fatalf("answer %d: %+v", i, out)
		}
	}
	scratch := f.b.fullParty(rooms.Agent("scratch"))
	f.chat.mu.Lock()
	f.chat.tamper = func(msgs []msgstore.Message) []msgstore.Message {
		var own, rest []msgstore.Message
		for _, m := range msgs {
			if m.From == scratch {
				own = append(own, m)
			} else {
				rest = append(rest, m)
			}
		}
		out := append(own, rest...)
		for i := range out {
			out[i].Seq = uint64(i + 1)
		}
		return out
	}
	f.chat.mu.Unlock()
	for i := range 5 {
		if out := f.chatSend(t, "scratch", contactLogin, "more"); out.OK {
			t.Fatalf("answer %d past the cap of %d with the contact's post moved last", i, contactRepliesPerPost)
		}
	}
}

// A server that replays an older contact post last does not reset the
// count: the newest contact post by signed time decides.
func TestContactRuleIgnoresReplayedOlderPost(t *testing.T) {
	f := chatBroker(t)
	room := rooms.DirectKey("scratch", contactLogin)
	older := f.seed(t, room, rooms.User(contactLogin), time.Now().Add(-2*time.Hour), nil)
	f.seed(t, room, rooms.User(contactLogin), time.Now().Add(-time.Hour), nil)
	for i := range contactRepliesPerPost {
		if out := f.chatSend(t, "scratch", contactLogin, "answer"); !out.OK {
			t.Fatalf("answer %d: %+v", i, out)
		}
	}
	f.chat.mu.Lock()
	f.chat.tamper = func(msgs []msgstore.Message) []msgstore.Message {
		var out []msgstore.Message
		for _, m := range msgs {
			if m.ID != older.ID {
				out = append(out, m)
			}
		}
		replay := older
		replay.Seq = uint64(len(out) + 1)
		return append(out, replay)
	}
	f.chat.mu.Unlock()
	if out := f.chatSend(t, "scratch", contactLogin, "more"); out.OK || out.Reason != refuseLimit {
		t.Fatalf("an answer past the cap with an older contact post replayed last: %+v", out)
	}
}
