package broker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/rooms"
)

// countRecs counts the record fetches and list calls of fakeRecs.
type countRecs struct {
	*fakeRecs
	fetches, lists atomic.Int64
}

func (c *countRecs) Record(ctx context.Context, id string) ([]byte, error) {
	c.fetches.Add(1)
	return c.fakeRecs.Record(ctx, id)
}

func (c *countRecs) Rooms(ctx context.Context, owner, after string) ([]chatclient.RoomTriple, bool, error) {
	c.lists.Add(1)
	return c.fakeRecs.Rooms(ctx, owner, after)
}

// The join pass's bounds (S5 and S9.6 of the W9 review), against a hub
// with records that do not verify listed first: at most maxJoinFetches
// fetches of one owner a pass, a refused record is not fetched again
// until its triple changes, an unchanged floor is not written again,
// join.max_rooms counts by id order, an owner whose list fails is read
// again only after a backoff with its rooms kept, the 64 live rooms of an
// owner are the first by id, and an old floor no list names is removed.
func TestJoinPassBounds(t *testing.T) {
	hub, me := newInstanceKey(t), newInstanceKey(t)
	forger := newKeyOf(t, hub) // the hub's id, another key: rule 4
	recs := &countRecs{fakeRecs: newFakeRecs()}
	dir := filepath.Join(t.TempDir(), "chat-records")
	ctx := context.Background()
	start := func(maxRooms int) *recFixture {
		f := recBroker(t, dir, recs.fakeRecs, nil, func(c *Config) {
			c.Chat.Identity = me
			c.Chat.Records.Server = recs
			c.Chat.Records.Pins = []identity.Pin{hub.Pin()}
			c.Chat.Records.Joins = map[string]JoinPolicy{hub.ID(): {Agents: []string{"worker"}, Operators: []string{opLogin}, MaxRooms: maxRooms}}
		})
		f.halt()
		return f
	}
	at := signedNow(time.Now())
	span := []identity.KeySpan{{Key: hub.PublicKey(), Span: identity.Span{Since: at}}}
	aKeys := []identity.KeySpan{{Key: me.PublicKey(), Span: identity.Span{Since: at}}}
	// Room ids are a hash of their slots: the order below is by id.
	room := func(prefix string, i int) string {
		return ids.Room(hub.ID(), ids.PageSlot(fmt.Sprintf("%s%030x", prefix, i)))
	}
	for i := range 80 {
		putRaw(t, recs.fakeRecs, hubRoom(t, forger, room("00", i), 1, at, at, []identity.KeySpan{{Key: forger.PublicKey(), Span: identity.Span{Since: at}}}, me.ID(), aKeys))
	}
	var good []string
	for i := range 5 {
		good = append(good, room("ff", i))
		putRaw(t, recs.fakeRecs, hubRoom(t, hub, good[i], 1, at, at, span, me.ID(), aKeys))
	}
	a := start(3)
	pass := func() (int64, JoinedOwner) {
		recs.fetches.Store(0)
		a.b.recRooms.joinPass(ctx)
		js := a.b.JoinedRooms()
		if len(js) != 1 {
			t.Fatalf("owners %+v", js)
		}
		return recs.fetches.Load(), js[0]
	}
	slices.Sort(good)
	if n, o := pass(); n != maxJoinFetches || o.Refused["fetch budget"] != 85-maxJoinFetches {
		t.Fatalf("pass 1: %d fetches, %+v", n, o)
	}
	if n, o := pass(); n != 85-maxJoinFetches || o.Refused["rule 4"] != 80 || o.Joined != 3 || o.Refused["max_rooms"] != 2 {
		t.Fatalf("pass 2: %d fetches, %+v", n, o)
	}
	for i, id := range good {
		if joined := a.b.roomq().May(rooms.Agent("worker"), rooms.Post, joinedKey(id)); joined != (i < 3) {
			t.Fatalf("room %d joined %v: max_rooms is not by id order", i, joined)
		}
	}
	floor := filepath.Join(dir, roomRecordsJoined, good[0]+".json")
	before, err := os.Stat(floor)
	if err != nil {
		t.Fatal(err)
	}
	if n, o := pass(); n != 0 || o.Joined != 3 {
		t.Fatalf("pass 3: %d fetches, %+v", n, o)
	}
	if after, err := os.Stat(floor); err != nil || !os.SameFile(before, after) {
		t.Fatal("an unchanged floor was written again")
	}

	// The server fails: the owner's rooms stay; it is not read again until
	// its backoff has passed.
	recs.mu.Lock()
	recs.fail = errors.New("down")
	recs.mu.Unlock()
	recs.lists.Store(0)
	if _, o := pass(); o.Error == "" || o.Joined != 0 || !a.b.roomq().May(rooms.Agent("worker"), rooms.Post, joinedKey(good[0])) {
		t.Fatalf("a failed list: %+v", o)
	}
	recs.mu.Lock()
	recs.fail = nil
	recs.mu.Unlock()
	pass()
	if n := recs.lists.Load(); n != 1 {
		t.Fatalf("listed %d times inside the backoff", n)
	}
	later := time.Now().Add(joinBackoffFirst + time.Second)
	a.b.clock = func() time.Time { return later }
	if _, o := pass(); o.Error != "" || o.Joined != 3 || recs.lists.Load() != 2 {
		t.Fatalf("after the backoff: %+v, %d lists", o, recs.lists.Load())
	}
	a.b.clock = nil

	// 66 live rooms with max_rooms 64: the first 64 by id; and a floor
	// nobody lists, 8 days old, is removed.
	for i := 5; i < 66; i++ {
		good = append(good, room("ff", i))
		putRaw(t, recs.fakeRecs, hubRoom(t, hub, good[i], 1, at, at, span, me.ID(), aKeys))
	}
	slices.Sort(good)
	old := room("aa", 0)
	oldAt := at.Add(-8 * 24 * time.Hour)
	raw := hubRoom(t, hub, old, 1, oldAt, oldAt, []identity.KeySpan{{Key: hub.PublicKey(), Span: identity.Span{Since: oldAt}}},
		me.ID(), []identity.KeySpan{{Key: me.PublicKey(), Span: identity.Span{Since: oldAt}}})
	if err := writeJoined(filepath.Join(dir, roomRecordsJoined), old, raw, nil); err != nil {
		t.Fatal(err)
	}
	b := start(64)
	a = b
	pass() // a new start fetches the refused records again, 64 a pass
	pass()
	_, o := pass()
	if o.Joined != 64 || o.Refused["cap"] != 2 {
		t.Fatalf("64 rooms: %+v", o)
	}
	if b.b.roomq().May(rooms.Agent("worker"), rooms.Read, joinedKey(good[65])) || !b.b.roomq().May(rooms.Agent("worker"), rooms.Read, joinedKey(good[63])) {
		t.Fatal("the cap of 64 is not by id order")
	}
	if _, err := os.Stat(filepath.Join(dir, roomRecordsJoined, old+".json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an old floor nobody lists was kept: %v", err)
	}
}

// A stale record (design 2.3 rule 9) is not joined, and the room returns
// with the next fresh record the owner signs, not by itself (S9.8 of the
// W9 review): a record withheld past the age bound leaves the room until
// a fresh one is read.
func TestJoinedStaleReturnsWithAFreshRecord(t *testing.T) {
	hub, me := newInstanceKey(t), newInstanceKey(t)
	recs := newFakeRecs()
	ctx := context.Background()
	f := recBroker(t, filepath.Join(t.TempDir(), "chat-records"), recs, nil, func(c *Config) {
		c.Chat.Identity = me
		c.Chat.Records.Pins = []identity.Pin{hub.Pin()}
		c.Chat.Records.Joins = map[string]JoinPolicy{hub.ID(): {Agents: []string{"worker"}, MaxRooms: 4}}
	})
	f.halt()
	room := ids.Room(hub.ID(), ids.PageSlot("0123456789abcdef0123456789abcdef"))
	cut := signedNow(time.Now().Add(-identity.RecordMaxAge - time.Hour))
	keys := func(id *identity.Identity) []identity.KeySpan {
		return []identity.KeySpan{{Key: id.PublicKey(), Span: identity.Span{Since: cut}}}
	}
	sign := func(rev uint64, at time.Time) {
		putRaw(t, recs, hubRoom(t, hub, room, rev, at, cut, keys(hub), me.ID(), keys(me)))
	}
	joined := func() bool { return f.b.roomq().May(rooms.Agent("worker"), rooms.Post, joinedKey(room)) }
	sign(1, cut)
	f.b.recRooms.joinPass(ctx)
	if joined() || f.b.JoinedRooms()[0].Refused["rule 9"] != 1 {
		t.Fatalf("a stale record was joined: %+v", f.b.JoinedRooms())
	}
	sign(2, signedNow(time.Now()))
	f.b.recRooms.joinPass(ctx)
	if !joined() {
		t.Fatal("the fresh record did not bring the room back")
	}
	// The server withholds every later record: past the age bound the
	// room is left, and a pass that reads the same record changes nothing.
	later := time.Now().Add(identity.RecordMaxAge + time.Hour)
	f.b.clock = func() time.Time { return later }
	f.b.recRooms.joinPass(ctx)
	if joined() {
		t.Fatal("a withheld record past the age bound is still joined")
	}
	sign(3, signedNow(later))
	f.b.recRooms.joinPass(ctx)
	if !joined() {
		t.Fatal("the next fresh record did not bring the room back")
	}
	f.b.clock = nil
}

// Gate B, S6: the joined file keeps the first-seen time only of own spans
// the record still holds, so an owner that adds this instance again and
// again cannot grow it past its bound.
func TestJoinedFileKeepsOnlyHeldSpans(t *testing.T) {
	hub, me := newInstanceKey(t), newInstanceKey(t)
	recs := newFakeRecs()
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "chat-records")
	f := recBroker(t, dir, recs, nil, func(c *Config) {
		c.Chat.Identity = me
		c.Chat.Records.Pins = []identity.Pin{hub.Pin()}
		c.Chat.Records.Joins = map[string]JoinPolicy{hub.ID(): {Agents: []string{"worker"}, MaxRooms: 4}}
	})
	f.halt()
	room := ids.Room(hub.ID(), ids.PageSlot("0123456789abcdef0123456789abcdef"))
	at := signedNow(time.Now())
	putRaw(t, recs, hubRoom(t, hub, room, 1, at, at, []identity.KeySpan{{Key: hub.PublicKey(), Span: identity.Span{Since: at}}},
		me.ID(), []identity.KeySpan{{Key: me.PublicKey(), Span: identity.Span{Since: at}}}))
	f.b.recRooms.joinPass(ctx)
	jdir := filepath.Join(dir, roomRecordsJoined)
	_, raw, first, err := readJoined(jdir, room)
	if err != nil || raw == nil {
		t.Fatalf("no joined file: %v", err)
	}
	worker := spanKey(ids.Party{Kind: ids.KindAgent, Instance: me.ID(), Name: "worker"}, at)
	if len(first) != 1 || first[worker].IsZero() {
		t.Fatalf("first seen %v", first)
	}
	// Spans the record no longer holds (an earlier add, taken out since).
	for i := range 3 {
		first[spanKey(ids.Party{Kind: ids.KindAgent, Instance: me.ID(), Name: "worker"}, at.Add(-time.Duration(i+1)*time.Hour))] = at
	}
	if err := writeJoined(jdir, room, raw, first); err != nil {
		t.Fatal(err)
	}
	f.b.recRooms.joinPass(ctx)
	_, _, first, err = readJoined(jdir, room)
	if err != nil || len(first) != 1 || first[worker].IsZero() {
		t.Fatalf("first seen after the pass: %v %v", first, err)
	}
}
