package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/chatclient"
	"github.com/stevegeek/lever/v2/internal/chatserver"
	"github.com/stevegeek/lever/v2/internal/msgstore"
)

// The seen set drops no id that could be served again inside the skew: full
// of such ids it takes no more, and the ids past it make room.
func TestFirstSightKeepsTheWindow(t *testing.T) {
	f := &sharedFeed{}
	now := time.Now()
	if f.firstSight("first", now) != sightNew || f.firstSight("first", now) != sightRepeat {
		t.Fatal("the first id")
	}
	for i := 0; len(f.seen) < sharedSeenMax; i++ {
		f.seen[fmt.Sprint(i)] = now.Add(time.Minute)
	}
	at := now.Add(sharedSeenKeep)
	if got := f.firstSight("new", at); got != sightFull {
		t.Fatalf("a full set answered %d", got)
	}
	if f.firstSight("first", at) != sightRepeat {
		t.Fatal("an id inside the window was dropped to make room")
	}
	if got := f.firstSight("new", at.Add(time.Second)); got != sightNew {
		t.Fatalf("with an id past the window: %d", got)
	}
}

// One row to n agents uses n of its sender's rate; one over the rate on its
// own goes through an unused window only.
func TestFeedRateCountsEachAgent(t *testing.T) {
	now := time.Now()
	for name, ok := range map[string]func(f *sharedFeed, size, agents int) bool{
		"instance": func(f *sharedFeed, size, agents int) bool { return f.peerOK("i", size, agents, now) },
		"operator": func(f *sharedFeed, size, agents int) bool { return f.operatorOK("i", "l", size, agents, now) },
	} {
		f := &sharedFeed{}
		if !ok(f, 1, 20) || ok(f, 1, 11) || !ok(f, 1, 10) || ok(f, 1, 1) {
			t.Errorf("%s: the count of deliveries", name)
		}
		f = &sharedFeed{}
		if !ok(f, 16<<10, 3) || ok(f, 16<<10, 2) || !ok(f, 16<<10, 1) {
			t.Errorf("%s: the bytes of deliveries", name)
		}
		f = &sharedFeed{}
		if !ok(f, 1, sharedPeerPerMin+1) || ok(f, 1, 1) {
			t.Errorf("%s: a row over the rate on its own", name)
		}
	}
}

// The feed charges a row for each agent of this instance it goes to.
func TestRecordFeedChargesTheFanOut(t *testing.T) {
	x := newJoinFx(t, JoinPolicy{Agents: []string{"worker", "scratch"}, Operators: []string{opLogin}, MaxRooms: 16})
	ctx := context.Background()
	raw, _ := json.Marshal(RoomCreateRequest{Login: opLogin, Name: "joint", People: []string{op2Login}, Shared: []RoomInstance{{Instance: x.a.ID(), Agents: []string{"worker", "scratch"}}}})
	rec := callOperator(t, x.hb, http.MethodPost, PathOperatorRoomsCreate, string(raw))
	var cr ChatRoom
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &cr) != nil {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	a := x.start()
	a.b.recRooms.joinPass(ctx)
	a.b.roomsFeedPass(ctx)
	x.post(t, op2Login, cr.ID, "to both", "k1")
	x.post(t, opLogin, cr.ID, "to both, an operator's", "k2")
	a.b.roomsFeedPass(ctx)
	settle(a.b)
	if n := len(a.rt.sends()); n != 4 {
		t.Fatalf("%d sends, want 4", n)
	}
	f := &a.b.shared
	f.mu.Lock()
	defer f.mu.Unlock()
	if w := f.peers[x.hub.ID()]; w == nil || w.n != 2 || w.bytes != 2*len("to both") {
		t.Errorf("the instance's window %+v", w)
	}
	if w := f.operators[[2]string{x.hub.ID(), opLogin}]; w == nil || w.n != 2 || w.bytes != 2*len("to both, an operator's") {
		t.Errorf("the operator's window %+v", w)
	}
}

// A server that serves a delivered information row again with its states
// taken off, to a broker started anew, does not have it delivered twice.
func TestRecordFeedRepeatAfterRestart(t *testing.T) {
	x := newJoinFx(t, JoinPolicy{Agents: []string{"worker"}, Operators: []string{opLogin}, MaxRooms: 16})
	ctx := context.Background()
	joint := x.create(t, "joint")
	dir := filepath.Join(t.TempDir(), "sent")
	ledger := func(c *Config) { c.Chat.SentLedgerDir = dir }
	a := x.start(ledger)
	a.b.recRooms.joinPass(ctx)
	a.b.roomsFeedPass(ctx)
	x.post(t, op2Login, joint, "for your information", "k1")
	a.b.roomsFeedPass(ctx)
	settle(a.b)
	if n := len(a.rt.sends()); n != 1 {
		t.Fatalf("%d sends", n)
	}
	a2 := x.start(ledger)
	a2.b.recRooms.joinPass(ctx)
	fr := feedRoom{key: joinedKey(joint), id: joint, rec: a2.b.recRooms.joinedRecord(joint)}
	if fr.rec == nil {
		t.Fatal("A did not join the room")
	}
	row := x.row(t, joint, "for your information")
	row.States = nil
	a2.b.handleRecordRow(ctx, fr, row, true)
	settle(a2.b)
	if n := len(a2.rt.sends()); n != 0 {
		t.Fatalf("delivered again after a restart: %d", n)
	}
	// A row not delivered before still is.
	x.post(t, op2Login, joint, "a new one", "k2")
	a2.b.handleRecordRow(ctx, fr, x.row(t, joint, "a new one"), true)
	settle(a2.b)
	if n := len(a2.rt.sends()); n != 1 {
		t.Fatalf("a new row: %d sends", n)
	}
}

// withholding is the real chat client that leaves out the rows with the
// texts in hide, as a room that rotated them out or a server that keeps
// them back.
type withholding struct {
	*chatclient.Client
	hide map[string]bool
}

func (w *withholding) HistoryPage(ctx context.Context, room string, before, after uint64, limit int) (chatserver.Page, error) {
	p, err := w.Client.HistoryPage(ctx, room, before, after, limit)
	var keep []msgstore.Message
	for _, m := range p.Messages {
		if !w.hide[m.Text] {
			keep = append(keep, m)
		}
	}
	p.Messages = keep
	return p, err
}

// The feed counts the numbers it never saw, by room, and doctor's route
// answers them.
func TestRecordFeedCountsMissedRows(t *testing.T) {
	x := newJoinFx(t, JoinPolicy{Agents: []string{"worker"}, Operators: []string{opLogin}, MaxRooms: 16})
	ctx := context.Background()
	joint := x.create(t, "joint")
	x.post(t, op2Login, joint, "before the first look", "k0")
	a := x.start(func(c *Config) {
		c.Chat.Server = &withholding{Client: c.Chat.Server.(*chatclient.Client), hide: map[string]bool{"two": true, "three": true}}
	})
	a.b.recRooms.joinPass(ctx)
	a.b.roomsFeedPass(ctx)
	missed := func() uint64 {
		rec := callOperator(t, a.b, http.MethodGet, PathOperatorChatDropped, "")
		var out ChatDroppedResponse
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		return out.Feed[joint][FeedMissed]
	}
	x.post(t, op2Login, joint, "one", "k1")
	a.b.roomsFeedPass(ctx)
	if n := missed(); n != 0 {
		t.Fatalf("%d missed with no gap", n)
	}
	for i, text := range []string{"two", "three", "four"} {
		x.post(t, op2Login, joint, text, fmt.Sprintf("m%d", i))
	}
	a.b.roomsFeedPass(ctx)
	a.b.roomsFeedPass(ctx)
	settle(a.b)
	if n := missed(); n != 2 {
		t.Fatalf("%d missed, want 2", n)
	}
}
