package broker

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/msgstore"
)

// renumbering is the real chat client with its numbers moved down by off
// and its epoch moved by bump: the room as a reader sees it after its
// numbering started again (gate A S2).
type renumbering struct {
	*chatclient.Client
	off, bump atomic.Uint64
}

func (r *renumbering) HistoryPage(ctx context.Context, room string, before, after uint64, limit int) (chatserver.Page, error) {
	off := r.off.Load()
	if before > 0 {
		before += off
	}
	p, err := r.Client.HistoryPage(ctx, room, before, after+off, limit)
	if err != nil {
		return p, err
	}
	var keep []msgstore.Message
	for _, m := range p.Messages {
		if m.Seq > off {
			m.Seq -= off
			keep = append(keep, m)
		}
	}
	p.Messages = keep
	if p.Epoch != 0 {
		p.Epoch += r.bump.Load()
	}
	return p, nil
}

func (r *renumbering) History(ctx context.Context, room string, before, after uint64, limit int) ([]msgstore.Message, bool, error) {
	p, err := r.HistoryPage(ctx, room, before, after, limit)
	return p.Messages, p.More, err
}

// Gate C S10: the feed's cursor follows a new numbering of the room. Once
// the epoch changes, rows numbered at or below the old cursor are read and
// delivered (a first look again); rows handled before are left.
func TestJoinedFeedFollowsANewNumbering(t *testing.T) {
	x := newJoinFx(t, JoinPolicy{Agents: []string{"worker"}, Operators: []string{opLogin}, MaxRooms: 16})
	ctx := context.Background()
	joint := x.create(t, "joint")
	var rn *renumbering
	a := x.start(func(c *Config) {
		rn = &renumbering{Client: c.Chat.Server.(*chatclient.Client)}
		c.Chat.Server = rn
	})
	a.b.recRooms.joinPass(ctx)
	a.b.roomsFeedPass(ctx)
	x.post(t, opLogin, joint, "one", "k1")
	x.post(t, opLogin, joint, "two", "k2")
	a.b.roomsFeedPass(ctx)
	settle(a.b)
	if n := len(a.rt.sends()); n != 2 {
		t.Fatalf("before the new numbering: %d sends", n)
	}
	a.b.shared.mu.Lock()
	cur := a.b.shared.cursor[joint]
	if a.b.shared.cursor[feedEpochPrefix+joint] == 0 {
		t.Error("no epoch kept for the room")
	}
	a.b.shared.mu.Unlock()
	// The numbering starts again: the next row is number 1, below the
	// cursor.
	rn.off.Store(cur)
	rn.bump.Store(1)
	x.post(t, opLogin, joint, "three", "k3")
	a.b.roomsFeedPass(ctx)
	settle(a.b)
	s := a.rt.sends()
	if len(s) != 3 {
		t.Fatalf("after the new numbering: %d sends %+v", len(s), s)
	}
	x.post(t, opLogin, joint, "four", "k4")
	a.b.roomsFeedPass(ctx)
	a.b.roomsFeedPass(ctx)
	settle(a.b)
	if n := len(a.rt.sends()); n != 4 {
		t.Fatalf("the next row in the new numbering: %d sends", n)
	}
}
