package broker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/msgstore"
	"github.com/stevegeek/lever/v2/internal/rooms"
)

// The doctor's read of the chat state: counts and classes on a sound
// directory; then an own record that does not read, a server copy ahead
// of the local file, a server record with no local file, rows of a room
// with no record, and a row that does not verify.
func TestCheckChatRecords(t *testing.T) {
	me := newInstanceKey(t)
	d := t.TempDir()
	recsDir, storeDir := filepath.Join(d, "recs"), filepath.Join(d, "store")
	now := time.Now().UTC()
	oldest := now.Add(-time.Hour)
	recs, err := openRoomRecords(recsDir)
	if err != nil {
		t.Fatal(err)
	}
	user := userP(me.ID(), opLogin)
	slot := ids.DirectSlot("scratch", opLogin)
	own := sfx{me: me, peer: me, recs: recs}
	rec := own.sign(t, own.write(oldest), rooms.StandingRoom{ID: ids.Room(me.ID(), slot), Slot: slot,
		Members: []ids.Party{agentP(me.ID(), "scratch"), user}})
	st, err := msgstore.Open(storeDir)
	if err != nil {
		t.Fatal(err)
	}
	row := func(room string, at time.Time) msgstore.Message {
		return signedRow(t, me, room, user, msgstore.KindMsg, "", at)
	}
	for _, at := range []time.Time{oldest, oldest.Add(time.Minute)} {
		if _, err := st.Post(row(rec.ID, at)); err != nil {
			t.Fatal(err)
		}
	}
	in := ChatCheckInput{RecordsDir: recsDir, StoreDir: storeDir, Trust: own.trust(), Now: now, Rows: 100}
	rep, err := CheckChatRecords(in)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Live != 1 || rep.Retired != 0 || len(rep.Unreadable) != 0 || len(rep.ServerAhead) != 0 || rep.NotOnServer != 1 ||
		rep.Rows[identity.ClassCurrent] != 2 || rep.Rows[identity.ClassDropped] != 0 || rep.Orphans != 0 || !rep.Known[rec.ID] {
		t.Fatalf("sound: %+v", rep)
	}

	// The server's copy: the same record is in line; one newer is ahead.
	srvDir := filepath.Join(storeDir, serverRecordsDir)
	if err := os.MkdirAll(srvDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srvDir, rec.ID+".json"), rec.Marshal(), 0o600); err != nil {
		t.Fatal(err)
	}
	if rep, _ = CheckChatRecords(in); rep.NotOnServer != 0 || len(rep.ServerAhead) != 0 {
		t.Fatalf("in line: %+v", rep)
	}
	newer := *rec
	newer.Rev, newer.Time = 2, now.Add(time.Second)
	raw, err := me.SignRoom(newer)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srvDir, rec.ID+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	other := ids.Room(me.ID(), ids.DirectSlot("worker", opLogin))
	ghost := identity.Record{V: identity.RecordVersion, ID: other, Rev: 3, Time: now, Cut: newer.Cut, Members: newer.Members}
	if raw, err = me.SignRoom(ghost); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srvDir, other+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	rep, _ = CheckChatRecords(in)
	if len(rep.ServerAhead) != 2 || !strings.Contains(strings.Join(rep.ServerAhead, ";"), "rev 1 here, 2 on the chat server") ||
		!strings.Contains(strings.Join(rep.ServerAhead, ";"), "with no local record") {
		t.Fatalf("server ahead: %+v", rep.ServerAhead)
	}

	// Rows of a room with no record, and a row whose signature fails.
	stray := ids.Room(me.ID(), "named/stray")
	if _, err := st.Post(row(stray, now)); err != nil {
		t.Fatal(err)
	}
	bad := row(rec.ID, oldest.Add(2*time.Minute))
	bad.Text = "changed"
	if _, err := st.Post(bad); err != nil {
		t.Fatal(err)
	}
	rep, _ = CheckChatRecords(in)
	if rep.Orphans != 1 || rep.Rows[identity.ClassDropped] != 1 {
		t.Fatalf("orphans and drops: %+v", rep)
	}

	// An own record that does not read.
	p := filepath.Join(recsDir, roomRecordsOwn, rec.ID+".json")
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	rep, _ = CheckChatRecords(in)
	if len(rep.Unreadable) != 1 || !strings.HasPrefix(rep.Unreadable[0], rec.ID) || rep.Live != 0 {
		t.Fatalf("unreadable: %+v", rep)
	}

	// Nothing at all: an empty report.
	rep, err = CheckChatRecords(ChatCheckInput{RecordsDir: filepath.Join(d, "none"), StoreDir: filepath.Join(d, "nostore"), Trust: in.Trust, Now: now})
	if err != nil || rep.Live+rep.Retired+rep.Orphans != 0 {
		t.Fatalf("empty: %+v %v", rep, err)
	}
}
