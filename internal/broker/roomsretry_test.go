package broker

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/chatclient"
	"github.com/stevegeek/lever/v2/internal/rooms"
)

// listFails is a chat server that answers, but whose list of rooms fails
// the first calls.
type listFails struct {
	*fakeRecs
	left atomic.Int64
}

func (l *listFails) Rooms(ctx context.Context, owner, after string) ([]chatclient.RoomTriple, bool, error) {
	if l.left.Add(-1) >= 0 {
		return nil, false, errors.New("busy")
	}
	return l.fakeRecs.Rooms(ctx, owner, after)
}

// Chat is up right after the start pass, which could not read the list of
// rooms: no room was compared with the server, so the loop looks again after
// recordWaitEvery and not at the next repair (recordRepairEvery, a minute).
func TestRecordsLoopWaitsForTheList(t *testing.T) {
	dir, recs, chat := filepath.Join(t.TempDir(), "recs"), &listFails{fakeRecs: newFakeRecs()}, newFakeChat(t)
	team := func(members ...string) configOpt {
		return withNamed(rooms.Named{Name: "team", Members: members, People: []string{opLogin}})
	}
	before := recBroker(t, dir, recs.fakeRecs, chat, team("assistant", "worker"))
	before.halt()
	if out := chatSendAs(t, before.b, "worker", before.id(rooms.NamedKey("team")), "first"); !out.OK {
		t.Fatalf("send %+v", out)
	}
	settle(before.b)
	// The restart: the room's members changed, so its record must too.
	recs.left.Store(1 << 40)
	f := recBroker(t, dir, recs.fakeRecs, chat, team("assistant", "worker", "scratch"), func(c *Config) { c.Chat.Records.Server = recs })
	f.halt()
	if len(f.b.FailedRooms()) == 0 {
		t.Fatal("no room failed without the list")
	}
	recs.left.Store(1) // the start pass
	f.b.recStop = make(chan struct{})
	f.b.recJob.Add(1)
	go f.b.runRecords()
	t.Cleanup(func() {
		close(f.b.recStop)
		f.b.recJob.Wait()
	})
	for end := time.Now().Add(5 * recordWaitEvery); len(f.b.FailedRooms()) != 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("not in line after the list reads: %+v", f.b.FailedRooms())
		}
	}
	id := f.id(rooms.NamedKey("team"))
	if local, held := f.localRecord(t, rooms.NamedKey("team")), recs.get(t, id); local.Rev < 2 || held.Rev != local.Rev {
		t.Fatalf("the server holds rev %d, the local record is rev %d", held.Rev, local.Rev)
	}
}
