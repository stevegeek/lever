package broker

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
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

// The importer's record: cut and every span at the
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
// chat_history has none. Converted before the start, the rows are ordinary
// messages: unmarked, read, and in the agent's chat_history, but for what a
// contact wrote while the agent may not read contacts.
func TestImportedHistoryOnTheRealServer(t *testing.T) {
	t.Run("imported", func(t *testing.T) { testImportedHistory(t, false, false) })
	t.Run("converted", func(t *testing.T) { testImportedHistory(t, true, false) })
	t.Run("converted, of a contact", func(t *testing.T) { testImportedHistory(t, true, true) })
}

func testImportedHistory(t *testing.T, convert, contact bool) {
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
		importRow(t, me, imp.ID, "s1", user, oldest.Add(time.Minute), "an old question"),
		importRow(t, me, imp.ID, "s2", agent, oldest.Add(time.Hour), "an old answer"),
	} {
		if _, err := st.Post(r); err != nil {
			t.Fatalf("row %d: %v", i, err)
		}
	}

	if convert {
		got, err := ConvertImportedRows(recsDir, st, t.TempDir(), me, identity.RetiredKeys{}, func(string) bool { return contact }, now)
		if err != nil || len(got.Rooms) != 1 || got.Rooms[0].Rows != 2 {
			t.Fatalf("converted %+v %v", got, err)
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
		Store: storeDir},
		chatserver.Listeners{Unix: sock.Listener()})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	c, err := chatclient.NewUnix(sock.Path(), key.Pin(), me)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)

	f := chatBroker(t, func(cfg *Config) {
		cfg.Chat.Server, cfg.Chat.Identity = c, me
		cfg.Chat.Records = &ChatRecords{Dir: recsDir, Server: c}
	})
	if contact {
		f.b.contactSession = func(string) error { return errors.New("stale") }
	}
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
	if code != http.StatusOK || len(h.Messages) != 2 || h.Messages[0].Imported == convert || h.Messages[1].Imported == convert ||
		h.Messages[0].Text != "an old question" {
		t.Fatalf("operator history = %d %+v", code, h)
	}
	ah, _ := historyAs(t, f.b, "scratch", wire.ChatHistoryRequest{Room: imp.ID})
	want := 0
	switch {
	case contact:
		want = 1 // its own answer
	case convert:
		want = 2
	}
	if len(ah.Messages) != want {
		t.Fatalf("the agent sees %d rows, want %d: %+v", len(ah.Messages), want, ah)
	}
	for _, p := range []rooms.Party{rooms.Agent("scratch"), rooms.User(opLogin)} {
		if s, err := c.Summary(ctx, f.b.fullParty(p), []string{imp.ID}); err != nil || s[imp.ID].Unread != 0 {
			t.Fatalf("%s has unread rows: %+v %v", p, s, err)
		}
	}
	if l := f.b.missedLine(ctx, key0, rooms.Agent("scratch"), 0); l != "" {
		t.Fatalf("the agent is told it missed something: %q", l)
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

// The one-off conversion: the imported rows become ordinary messages with
// the same id, sender, time and text, the page shows them unmarked and
// read, a post after them keeps its place, and a run again does nothing.
func TestConvertImportedRows(t *testing.T) {
	me := newInstanceKey(t)
	d := t.TempDir()
	recs := filepath.Join(d, "recs")
	now := time.Now().UTC()
	oldest := now.Add(-72 * time.Hour)
	imp, err := ImportDirectRecord(recs, me, identity.RetiredKeys{}, false, "scratch", opLogin, oldest, now)
	if err != nil {
		t.Fatal(err)
	}
	st, err := msgstore.Open(filepath.Join(d, "store"))
	if err != nil {
		t.Fatal(err)
	}
	user := ids.Party{Kind: ids.KindUser, Instance: me.ID(), Name: opLogin}
	agent := ids.Party{Kind: ids.KindAgent, Instance: me.ID(), Name: "scratch"}
	unseen := importRow(t, me, imp.ID, "s0", user, oldest.Add(-time.Hour), "before the cut")
	rows := []msgstore.Message{unseen,
		importRow(t, me, imp.ID, "s1", user, oldest, "an old question"),
		importRow(t, me, imp.ID, "s2", agent, oldest.Add(time.Hour), "an old answer")}
	later := msgstore.Message{ID: ids.ImportedMessage(me.ID(), imp.ID, "later"), Room: imp.ID, From: agent.String(), Kind: msgstore.KindMsg,
		Text: "a new answer", Time: now}
	later.Sig = me.SignMessage(identity.MessageFields{ID: later.ID, Room: later.Room, From: later.From, Kind: later.Kind, Time: later.Time, Text: later.Text})
	for _, r := range append(rows, later) {
		if _, err := st.Post(r); err != nil {
			t.Fatal(err)
		}
	}
	tr := identity.Trust{Self: me.ID(), SelfKey: me.PublicKey()}
	backup := t.TempDir()
	// A record that cannot be read is named, and stops no other room.
	bad := ids.Room(me.ID(), ids.DirectSlot("worker", opLogin))
	if err := os.WriteFile(filepath.Join(recs, roomRecordsOwn, bad+".json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tier := range []string{"", rooms.TierContact} {
		m, ok, err := convertRow(rows[1], imp.Record, tr, me, func(string) bool { return tier != "" }, now)
		if err != nil || !ok || m.Tier != tier {
			t.Fatalf("tier %q: %+v %v %v", tier, m, ok, err)
		}
	}
	convert := func(k *identity.Identity, r identity.RetiredKeys, dir string) (ConvertReport, error) {
		return ConvertImportedRows(recs, st, dir, k, r, func(string) bool { return false }, now)
	}
	got, err := convert(me, identity.RetiredKeys{}, backup)
	if err != nil || len(got.Rooms) != 1 || got.Rooms[0] != (ConvertedRoom{ID: imp.ID, Agent: "scratch", Login: opLogin, Rows: 2, Left: 1}) {
		t.Fatalf("converted %+v %v", got, err)
	}
	if len(got.Unreadable) != 1 || !strings.HasPrefix(got.Unreadable[0], bad) {
		t.Fatalf("unreadable %q", got.Unreadable)
	}
	page, _, err := st.Page(imp.ID, 0, 0, 0)
	if err != nil || len(page) != 4 {
		t.Fatalf("page %+v %v", page, err)
	}
	for i, m := range page {
		if m.Seq != uint64(i+1) || m.Imported != (i == 0) {
			t.Fatalf("row %d: %+v", i, m)
		}
		if i == 0 {
			continue
		}
		if v := verifyMessage(imp.Record, tr, m, now); v.Class != identity.ClassCurrent || v.Imported || v.Tier != "" {
			t.Fatalf("row %d: %+v", i, v)
		}
		if want := append(rows, later)[i]; m.ID != want.ID || m.From != want.From || m.Text != want.Text || !m.Time.Equal(want.Time) {
			t.Fatalf("row %d changed: %+v", i, m)
		}
	}
	// Only the answer posted since is unread.
	if s, err := st.Summary(imp.ID, user.String()); err != nil || s.Unread != 1 {
		t.Fatalf("unread %+v %v", s, err)
	}
	if ents, err := os.ReadDir(backup); err != nil || len(ents) != 1 {
		t.Fatalf("backup %v %v", ents, err)
	}
	if again, err := convert(me, identity.RetiredKeys{}, t.TempDir()); err != nil || len(again.Rooms) != 1 || again.Rooms[0].Rows != 0 || again.Rooms[0].Left != 1 {
		t.Fatalf("again: %+v %v", again, err)
	}
}

// Rows signed by a key rotated out since cannot be signed again: the run
// refuses and writes nothing.
func TestConvertImportedRowsAfterARotation(t *testing.T) {
	dir := identity.Dir(t.TempDir())
	held, err := identity.Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	me, err := identity.LoadOrCreate(held, "0123456789abcdef0123456789abcdef")
	held.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	recs := filepath.Join(t.TempDir(), "recs")
	now := time.Now().UTC()
	imp, err := ImportDirectRecord(recs, me, identity.RetiredKeys{}, false, "scratch", opLogin, now.Add(-time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	st, err := msgstore.Open(filepath.Join(t.TempDir(), "store"))
	if err != nil {
		t.Fatal(err)
	}
	user := ids.Party{Kind: ids.KindUser, Instance: me.ID(), Name: opLogin}
	if _, err := st.Post(importRow(t, me, imp.ID, "s1", user, now.Add(-time.Hour), "old")); err != nil {
		t.Fatal(err)
	}
	next, err := identity.Rotate(dir, "0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	retired, err := identity.ReadRetired(dir)
	if err != nil {
		t.Fatal(err)
	}
	backup := t.TempDir()
	if _, err := ConvertImportedRows(recs, st, backup, next, retired, func(string) bool { return false }, now); err == nil || !strings.Contains(err.Error(), "rotated") {
		t.Fatalf("after a rotation: %v", err)
	}
	if page, _, err := st.Page(imp.ID, 0, 0, 0); err != nil || len(page) != 1 || !page[0].Imported {
		t.Fatalf("changed: %+v %v", page, err)
	}
	if ents, _ := os.ReadDir(backup); len(ents) != 0 {
		t.Fatalf("backup %v", ents)
	}
}
