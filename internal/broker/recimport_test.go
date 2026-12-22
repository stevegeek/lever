package broker

import (
	"context"
	"errors"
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
	"github.com/stevegeek/lever/internal/wire"
)

// importRow is a row as the 1.x importer writes it into room.
func importRow(t *testing.T, me *identity.Identity, room, source string, from ids.Party, at time.Time, text string) msgstore.Message {
	t.Helper()
	m := msgstore.Message{ID: ids.ImportedMessage(me.ID(), room, source), Room: room, From: from.String(), Text: text, Time: at.UTC(), Imported: true}
	if m.ID == "" {
		t.Fatal("no imported message id")
	}
	m.Sig = me.SignImport(identity.ImportFields{ID: m.ID, Room: m.Room, From: m.From, Time: m.Time, Text: m.Text})
	return m
}

// The importer's record (design 5.3, B2.4): cut and every span at the
// oldest imported row, so each imported row verifies as past and
// imported, never for an agent; a second import keeps the record; a
// store that holds a record the local files do not refuses.
func TestImportDirectRecord(t *testing.T) {
	me := newInstanceKey(t)
	dir := filepath.Join(t.TempDir(), "recs")
	now := time.Now().UTC()
	oldest := now.Add(-48 * time.Hour)
	got, err := ImportDirectRecord(dir, me, identity.RetiredKeys{}, false, "scratch", opLogin, oldest, now)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != ids.Room(me.ID(), ids.DirectSlot("scratch", opLogin)) || got.Record.Rev != 1 || !got.Record.Cut.Equal(signedNow(oldest)) || !got.Since.Equal(got.Record.Cut) {
		t.Fatalf("record %+v", got)
	}
	tr := identity.Trust{Self: me.ID(), SelfKey: me.PublicKey()}
	user := ids.Party{Kind: ids.KindUser, Instance: me.ID(), Name: opLogin}
	agent := ids.Party{Kind: ids.KindAgent, Instance: me.ID(), Name: "scratch"}
	for i, c := range []struct {
		from ids.Party
		at   time.Time
	}{{user, oldest}, {agent, oldest.Add(time.Hour)}, {user, now.Add(-time.Minute)}} {
		v := verifyMessage(got.Record, tr, importRow(t, me, got.ID, string(rune('a'+i)), c.from, c.at, "hi"), now)
		if v.Class != identity.ClassPast || !v.Imported || v.forAgents() {
			t.Fatalf("row %d: %+v", i, v)
		}
	}
	if v := verifyMessage(got.Record, tr, importRow(t, me, got.ID, "z", user, oldest.Add(-time.Second), "hi"), now); v.Class != identity.ClassDropped {
		t.Fatalf("a row before cut: %+v", v)
	}
	// The record is the local truth the broker reads.
	recs, err := openRoomRecords(dir)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := recs.ownRecord(tr, got.ID); err != nil || r == nil || r.Rev != 1 {
		t.Fatalf("local record %v %v", r, err)
	}
	again, err := ImportDirectRecord(dir, me, identity.RetiredKeys{}, true, "scratch", opLogin, oldest.Add(-time.Hour), now.Add(time.Minute))
	if err != nil || again.Record.Rev != 1 || !again.Since.Equal(got.Since) {
		t.Fatalf("again: %+v %v", again, err)
	}
	if _, err := ImportDirectRecord(dir, me, identity.RetiredKeys{}, true, "worker", opLogin, oldest, now); !errors.Is(err, ErrImportServerHolds) {
		t.Fatalf("server holds: %v", err)
	}
	if _, err := ImportDirectRecord(dir, me, identity.RetiredKeys{}, false, "worker", opLogin, now.Add(time.Hour), now); err == nil {
		t.Fatal("a row after now")
	}
}

// Section 9, the upgrade row: the importer on this version (record and
// rows written with no server running), then the broker starts on the
// real local chat server with records required: its repair puts the record, the
// operator's history shows the imported rows, marked, and the agent's
// chat_history has none.
func TestImportedHistoryOnTheRealServer(t *testing.T) {
	me := newInstanceKey(t)
	d, err := os.MkdirTemp("", "lv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	recsDir, storeDir := filepath.Join(d, "recs"), filepath.Join(d, "store")
	now := time.Now().UTC()
	oldest := now.Add(-72 * time.Hour)
	imp, err := ImportDirectRecord(recsDir, me, identity.RetiredKeys{}, false, "scratch", opLogin, oldest, now)
	if err != nil {
		t.Fatal(err)
	}
	st, err := msgstore.Open(storeDir)
	if err != nil {
		t.Fatal(err)
	}
	user := ids.Party{Kind: ids.KindUser, Instance: me.ID(), Name: opLogin}
	agent := ids.Party{Kind: ids.KindAgent, Instance: me.ID(), Name: "scratch"}
	for i, r := range []msgstore.Message{
		importRow(t, me, imp.ID, "s1", user, oldest, "an old question"),
		importRow(t, me, imp.ID, "s2", agent, oldest.Add(time.Hour), "an old answer"),
	} {
		if _, err := st.Post(r); err != nil {
			t.Fatalf("row %d: %v", i, err)
		}
	}

	sock, err := chatserver.BindSocket(filepath.Join(d, "chat.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sock.Close() })
	key, err := identity.NewServerKey()
	if err != nil {
		t.Fatal(err)
	}
	srv, err := chatserver.New(chatserver.Config{Server: key, Local: me.ID(), SupervisorKey: me.PublicKey(),
		Store: storeDir, RecordsRequired: true},
		chatserver.Listeners{Unix: sock.Listener()})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	c, err := chatclient.NewLocalKeyed(sock.Path(), key.Pin(), me)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)

	f := chatBroker(t, func(cfg *Config) {
		cfg.Chat.Server, cfg.Chat.Identity = c, me
		cfg.Chat.Records = &ChatRecords{Dir: recsDir, Server: c}
	})
	stopRecords(t, f.b)
	f.b.recRooms.reconcile(ctx)
	raw, err := c.Record(ctx, imp.ID)
	if err != nil {
		t.Fatalf("the repair did not put the imported record: %v", err)
	}
	if r, _ := identity.ParseRecord(raw); r == nil || !r.Cut.Equal(imp.Record.Cut) {
		t.Fatalf("server record %+v", r)
	}
	key0 := rooms.DirectKey("scratch", opLogin)
	if f.id(key0) != imp.ID {
		t.Fatalf("the broker's direct id %s, the importer's %s", f.id(key0), imp.ID)
	}
	h, code := f.history(t, opLogin, key0)
	if code != http.StatusOK || len(h.Messages) != 2 || !h.Messages[0].Imported || !h.Messages[1].Imported ||
		h.Messages[0].Text != "an old question" {
		t.Fatalf("operator history = %d %+v", code, h)
	}
	ah, _ := historyAs(t, f.b, "scratch", wire.ChatHistoryRequest{Room: imp.ID})
	if len(ah.Messages) != 0 {
		t.Fatalf("the agent sees imported rows: %+v", ah)
	}
	// The room goes on: a new post lands after the imported rows, and the
	// reconcile kept the importer's spans.
	if rec := f.post(t, opLogin, key0, "@scratch new", "k1"); rec.Code != http.StatusCreated {
		t.Fatalf("post = %d %s", rec.Code, rec.Body)
	}
	settle(f.b)
	raw, _ = c.Record(ctx, imp.ID)
	r, _ := identity.ParseRecord(raw)
	if m, ok := r.Entry(me.ID()); !ok || len(m.Agents) != 1 || !m.Agents[0].Since.Equal(imp.Record.Cut) {
		t.Fatalf("spans after the reconcile %+v", r)
	}
}
