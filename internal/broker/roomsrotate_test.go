package broker

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/rooms"
)

// newKeyOf is id with a new key: the same instance after lever identity
// rotate.
func newKeyOf(t *testing.T, id *identity.Identity) *identity.Identity {
	t.Helper()
	seed := make([]byte, 32)
	_, _ = rand.Read(seed)
	out, err := identity.FromSeed(id.ID(), seed)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// hubRoom signs, with signer, rev of the hub's room id listing the hub
// (opLogin, hubKeys) and instance a (agent worker, aKeys), cut at cut.
func hubRoom(t *testing.T, signer *identity.Identity, id string, rev uint64, at, cut time.Time, hubKeys []identity.KeySpan, a string, aKeys []identity.KeySpan) []byte {
	t.Helper()
	span := identity.Span{Since: cut}
	members := []identity.Member{
		{Instance: signer.ID(), Span: span, Keys: hubKeys, People: []identity.PartySpan{{Name: opLogin, Span: span}}},
		{Instance: a, Span: span, Keys: aKeys, Agents: []identity.PartySpan{{Name: "worker", Span: span}}},
	}
	slices.SortFunc(members, func(x, y identity.Member) int { return strings.Compare(x.Instance, y.Instance) })
	b, err := signer.SignRoom(identity.Record{ID: id, Rev: rev, Time: at, Cut: cut, Name: "joint", Members: members})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func putRaw(t *testing.T, recs *fakeRecs, raw []byte) {
	t.Helper()
	if _, err := recs.PutRecord(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
}

func openKeyOf(t *testing.T, rec *identity.Record, inst string) []byte {
	t.Helper()
	m, ok := rec.Entry(inst)
	if !ok {
		t.Fatalf("no entry of %s in %+v", inst, rec)
	}
	return m.OpenKey()
}

// The owner's key rotates (S3 and S9.5 of the W9 review). Instance A pins
// the hub by fingerprint with a join. The hub's record signed with its new
// key is refused while A's config holds the old fingerprint (the worker
// leaves); with the new fingerprint, the key is resolved from the hub's
// own entry in its record, the worker joins again, the records loop is
// woken, and A's remote/ room is signed with the hub's new key (the old
// one closed), so the hub takes it. A start whose pins.json lost the key
// resolves it from the unchanged floor.
func TestJoinedOwnerKeyRotation(t *testing.T) {
	hub1 := newInstanceKey(t)
	hub2 := newKeyOf(t, hub1)
	me := newInstanceKey(t)
	recs := newFakeRecs()
	dir := filepath.Join(t.TempDir(), "chat-records")
	ctx := context.Background()
	var mu sync.Mutex
	var hist identity.PinHistory
	start := func(fp string, from identity.PinHistory) *recFixture {
		f := recBroker(t, dir, recs, nil, func(c *Config) {
			c.Chat.Identity = me
			c.Chat.Records.Fingerprints = map[string]string{hub1.ID(): fp}
			c.Chat.Records.Joins = map[string]JoinPolicy{hub1.ID(): {Agents: []string{"worker"}, Operators: []string{opLogin}, MaxRooms: 16}}
			c.Chat.Records.PinHistory = from
			c.Chat.Records.SavePins = func(h identity.PinHistory) error {
				mu.Lock()
				defer mu.Unlock()
				hist = h
				return nil
			}
		})
		f.halt()
		return f
	}
	saved := func() identity.PinHistory {
		mu.Lock()
		defer mu.Unlock()
		return hist
	}
	self := me.ID()
	room := ids.Room(hub1.ID(), ids.PageSlot("00112233445566778899aabbccddeeff"))
	t0 := signedNow(time.Now().Add(-2 * time.Hour))
	rot := t0.Add(time.Hour)
	aKeys := []identity.KeySpan{{Key: me.PublicKey(), Span: identity.Span{Since: t0}}}
	putRaw(t, recs, hubRoom(t, hub1, room, 1, t0, t0, []identity.KeySpan{{Key: hub1.PublicKey(), Span: identity.Span{Since: t0}}}, self, aKeys))

	a := start(hub1.Fingerprint(), identity.PinHistory{})
	a.b.recRooms.joinPass(ctx)
	if !a.b.roomq().May(rooms.Agent("worker"), rooms.Post, joinedKey(room)) {
		t.Fatal("not joined before the rotation")
	}
	a.b.recRooms.reconcile(ctx)
	remote := ids.Room(self, ids.RemoteSlot("worker", hub1.ID()))
	if r := recs.get(t, remote); r == nil || !slices.Equal(openKeyOf(t, r, hub1.ID()), hub1.PublicKey()) {
		t.Fatalf("remote/ room before the rotation: %+v", r)
	}

	// The hub rotates: its record at rev 2 closes the old key and opens
	// the new one, signed with the new key.
	putRaw(t, recs, hubRoom(t, hub2, room, 2, rot, t0, []identity.KeySpan{
		{Key: hub1.PublicKey(), Span: identity.Span{Since: t0, Until: rot}},
		{Key: hub2.PublicKey(), Span: identity.Span{Since: rot}}}, self, aKeys))
	a.b.recRooms.joinPass(ctx)
	if a.b.roomq().May(rooms.Agent("worker"), rooms.Read, joinedKey(room)) {
		t.Fatal("a record signed with a key A does not pin was joined")
	}

	// A's config gets the hub's new fingerprint: a restart.
	a2 := start(hub2.Fingerprint(), saved())
	if _, ok := a2.b.recRooms.trustNow().Pins[hub1.ID()]; ok {
		t.Fatal("the new fingerprint resolved to the old key")
	}
	a2.b.recRooms.joinPass(ctx)
	if !slices.Equal(a2.b.recRooms.trustNow().Pins[hub1.ID()], hub2.PublicKey()) || !a2.b.roomq().May(rooms.Agent("worker"), rooms.Post, joinedKey(room)) {
		t.Fatal("the hub's new key was not resolved from its record, or the worker did not join again")
	}
	if len(a2.b.recRooms.pinWake) != 1 {
		t.Fatal("the resolution did not wake the records loop")
	}
	a2.b.recRooms.reconcile(ctx)
	raw, err := recs.Record(ctx, remote)
	if err != nil {
		t.Fatal(err)
	}
	hubView := identity.Trust{Self: hub1.ID(), SelfKey: hub2.PublicKey(), Pins: map[string]ed25519.PublicKey{}}
	hubView.Pins[self] = me.PublicKey()
	hubView.Retired, _ = identity.RetiredKeys{}.Add(hub1.PublicKey(), t0, rot, false)
	r, err := identity.VerifyRoom(raw, hubView, identity.VerifyCheck{Now: time.Now()})
	if err != nil || !slices.Equal(openKeyOf(t, r, hub1.ID()), hub2.PublicKey()) {
		t.Fatalf("A's remote/ room after the hub's rotation does not verify for the hub: %v", err)
	}

	// A start whose pins.json lost the key: the floor, unchanged on the
	// server, resolves it.
	a3 := start(hub2.Fingerprint(), identity.PinHistory{})
	a3.b.recRooms.joinPass(ctx)
	if !a3.b.roomq().May(rooms.Agent("worker"), rooms.Post, joinedKey(room)) {
		t.Fatal("the unchanged floor did not resolve the key")
	}
}

// A member's key rotates (S9.5 of the W9 review). Instance A pins the hub
// in full. After A's rotation the hub's record, which still holds A's old
// key open, is refused by A (rule 6: its own entry) and the worker leaves;
// A's own remote/ room is signed with its new key, the old one closed, and
// the hub takes it with its pin updated; the hub's record with A's old key
// closed and the new one open is joined again.
func TestJoinedMemberKeyRotation(t *testing.T) {
	hub := newInstanceKey(t)
	a1 := newInstanceKey(t)
	a2 := newKeyOf(t, a1)
	recs := newFakeRecs()
	dir := filepath.Join(t.TempDir(), "chat-records")
	ctx := context.Background()
	start := func(me *identity.Identity, retired identity.RetiredKeys) *recFixture {
		f := recBroker(t, dir, recs, nil, func(c *Config) {
			c.Chat.Identity = me
			c.Chat.Records.Retired = retired
			c.Chat.Records.Pins = []identity.Pin{hub.Pin()}
			c.Chat.Records.Joins = map[string]JoinPolicy{hub.ID(): {Agents: []string{"worker"}, Operators: []string{opLogin}, MaxRooms: 16}}
		})
		f.halt()
		return f
	}
	room := ids.Room(hub.ID(), ids.PageSlot("00112233445566778899aabbccddeeff"))
	t0 := signedNow(time.Now().Add(-2 * time.Hour))
	rot := t0.Add(time.Hour)
	hubKeys := []identity.KeySpan{{Key: hub.PublicKey(), Span: identity.Span{Since: t0}}}
	putRaw(t, recs, hubRoom(t, hub, room, 1, t0, t0, hubKeys, a1.ID(), []identity.KeySpan{{Key: a1.PublicKey(), Span: identity.Span{Since: t0}}}))

	a := start(a1, identity.RetiredKeys{})
	a.b.recRooms.joinPass(ctx)
	if !a.b.roomq().May(rooms.Agent("worker"), rooms.Post, joinedKey(room)) {
		t.Fatal("not joined before the rotation")
	}
	a.b.recRooms.reconcile(ctx)
	remote := ids.Room(a1.ID(), ids.RemoteSlot("worker", hub.ID()))
	if r := recs.get(t, remote); r == nil {
		t.Fatal("no remote/ room")
	}

	// A rotates its key (now: after its remote/ room was made).
	retired, err := identity.RetiredKeys{}.Add(a1.PublicKey(), t0, signedNow(time.Now()), false)
	if err != nil {
		t.Fatal(err)
	}
	b := start(a2, retired)
	b.b.recRooms.joinPass(ctx)
	if b.b.roomq().May(rooms.Agent("worker"), rooms.Read, joinedKey(room)) {
		t.Fatal("a record that holds A's old key open was joined")
	}
	if fails := b.b.recRooms.reconcile(ctx); len(fails) != 0 {
		t.Fatalf("reconcile after the rotation: %v", fails)
	}
	raw, err := recs.Record(ctx, remote)
	if err != nil {
		t.Fatal(err)
	}
	hubView := identity.Trust{Self: hub.ID(), SelfKey: hub.PublicKey(), Pins: map[string]ed25519.PublicKey{}}
	hubView.Pins[a1.ID()] = a2.PublicKey()
	r, err := identity.VerifyRoom(raw, hubView, identity.VerifyCheck{Now: time.Now()})
	if err != nil {
		t.Fatalf("A's remote/ room after its rotation does not verify for the hub: %v", err)
	}
	if m, _ := r.Entry(a1.ID()); len(m.Keys) != 2 || m.Keys[0].Open() || !slices.Equal(m.OpenKey(), a2.PublicKey()) {
		t.Fatalf("A's own key spans %+v", m.Keys)
	}

	// The hub signs A's new key.
	putRaw(t, recs, hubRoom(t, hub, room, 2, rot, t0, hubKeys, a1.ID(), []identity.KeySpan{
		{Key: a1.PublicKey(), Span: identity.Span{Since: t0, Until: rot}},
		{Key: a2.PublicKey(), Span: identity.Span{Since: rot}}}))
	b.b.recRooms.joinPass(ctx)
	if !b.b.roomq().May(rooms.Agent("worker"), rooms.Post, joinedKey(room)) {
		t.Fatal("not joined again with the new key")
	}
}
