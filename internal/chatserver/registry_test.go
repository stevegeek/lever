package chatserver

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/identity"
)

func cardOf(t *testing.T, name string) (*identity.Identity, []byte) {
	t.Helper()
	id := newIdentity(t)
	return id, id.Card(identity.KindInstance, name, "a test instance").Marshal()
}

func testRegistry(t *testing.T, static ...identity.Pin) (*Registry, func(time.Duration)) {
	t.Helper()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	r, err := openRegistry(t.TempDir(), static, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	return r, func(d time.Duration) { now = now.Add(d) }
}

func TestRegistryRequestApproveRevoke(t *testing.T) {
	r, _ := testRegistry(t)
	a, raw := cardOf(t, "home")
	st, card, err := r.Request(raw, a.Pin().Key, "10.0.0.1")
	if err != nil || st != StatePending {
		t.Fatalf("%q %v", st, err)
	}
	if got := r.State(a.Pin().Key); got != StatePending {
		t.Fatalf("state %q", got)
	}
	if p := r.Pending(); len(p) != 1 || p[0].Name != "home" || p[0].Fingerprint != card.Fingerprint() || p[0].Addr != "10.0.0.1" {
		t.Fatalf("%+v", p)
	}
	// The same key asking again changes nothing but its time.
	if st, _, err := r.Request(raw, a.Pin().Key, "10.0.0.1"); err != nil || st != StatePending || len(r.Pending()) != 1 {
		t.Fatalf("again: %q %v %d", st, err, len(r.Pending()))
	}
	// Not the fingerprint of the request: no approval, and the request stays.
	if _, err := r.Approve(card.ID, "0000 0000 0000 0000 0000 0000 0000 0000"); err != ErrFingerprint {
		t.Fatalf("wrong fingerprint: %v", err)
	}
	if _, err := r.Approve("11111111-1111-4111-8111-111111111111", card.Fingerprint()); err != ErrNoRequest {
		t.Fatalf("no such request: %v", err)
	}
	// Typed with other case and no spaces, as an operator might.
	pin, err := r.Approve(card.ID, strings.ToUpper(strings.ReplaceAll(card.Fingerprint(), " ", "")))
	if err != nil || !pin.Equal(a.Pin()) {
		t.Fatalf("approve: %v %v", pin, err)
	}
	if r.State(a.Pin().Key) != StateApproved || len(r.Pending()) != 0 || len(r.Pins()) != 1 {
		t.Fatal("not approved")
	}
	if st, _, _ := r.Request(raw, a.Pin().Key, "x"); st != StateApproved {
		t.Fatalf("an approved key asking: %q", st)
	}
	if err := r.Revoke(card.ID); err != nil {
		t.Fatal(err)
	}
	if r.State(a.Pin().Key) != StateRevoked || len(r.Pins()) != 0 {
		t.Fatal("not revoked")
	}
	// A revoked key does not queue again until it is forgotten.
	if st, _, _ := r.Request(raw, a.Pin().Key, "x"); st != StateRevoked || len(r.Pending()) != 0 {
		t.Fatalf("revoked asking: %q", st)
	}
	if err := r.Forget(card.ID); err != nil {
		t.Fatal(err)
	}
	if st, _, _ := r.Request(raw, a.Pin().Key, "x"); st != StatePending {
		t.Fatalf("after forget: %q", st)
	}
}

func TestRegistryRefuseAndPersist(t *testing.T) {
	dir := t.TempDir()
	now := func() time.Time { return time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC) }
	r, err := openRegistry(dir, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	a, rawA := cardOf(t, "a")
	b, rawB := cardOf(t, "b")
	c, rawC := cardOf(t, "c")
	_, cardA, _ := r.Request(rawA, a.Pin().Key, "1")
	_, cardB, _ := r.Request(rawB, b.Pin().Key, "2")
	r.Request(rawC, c.Pin().Key, "3")
	if _, err := r.Approve(cardA.ID, cardA.Fingerprint()); err != nil {
		t.Fatal(err)
	}
	if err := r.Refuse(cardB.ID); err != nil {
		t.Fatal(err)
	}
	// A new registry on the same directory sees the same sets.
	r2, err := openRegistry(dir, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if r2.State(a.Pin().Key) != StateApproved || r2.State(b.Pin().Key) != StateRefused || r2.State(c.Pin().Key) != StatePending {
		t.Fatalf("%s %s %s", r2.State(a.Pin().Key), r2.State(b.Pin().Key), r2.State(c.Pin().Key))
	}
	if len(r2.Members()) != 1 || len(r2.Pending()) != 1 {
		t.Fatalf("%+v %+v", r2.Members(), r2.Pending())
	}
}

// A pinned instance is the config's: the registry will not revoke it, and a
// request from its key or with its id is answered or refused, not queued.
func TestRegistryPinnedInstances(t *testing.T) {
	a, rawA := cardOf(t, "pinned")
	r, _ := testRegistry(t, a.Pin())
	if err := r.Revoke(a.Pin().ID); err != ErrPinned {
		t.Fatalf("revoking a pin: %v", err)
	}
	if st, _, err := r.Request(rawA, a.Pin().Key, "x"); err != nil || st != StateApproved {
		t.Fatalf("%q %v", st, err)
	}
	// Another key claiming the pinned instance's id.
	other := newIdentity(t)
	forged := other.Card(identity.KindInstance, "forger", "").Marshal()
	if _, _, err := r.Request(forged, other.Pin().Key, "x"); err != nil {
		// Its own card has its own id: not a claim. The claim is a card of
		// another key naming the pin's id, which a card cannot carry (the id
		// is signed with its own key), so it is a different id: queued.
		t.Fatalf("an unrelated request: %v", err)
	}
}

func TestRegistryRefusesWhatIsNotTheConnections(t *testing.T) {
	r, _ := testRegistry(t)
	a, rawA := cardOf(t, "a")
	b := newIdentity(t)
	// A's card sent over B's connection.
	if _, _, err := r.Request(rawA, b.Pin().Key, "x"); err != ErrCardClaim {
		t.Fatalf("another key's card: %v", err)
	}
	// A server card, text that is no card, a card with a changed byte.
	if _, _, err := r.Request(a.Card(identity.KindServer, "s", "").Marshal(), a.Pin().Key, "x"); err != ErrCardClaim {
		t.Fatalf("a server card: %v", err)
	}
	if _, _, err := r.Request([]byte(`{"v":1}`), a.Pin().Key, "x"); err != ErrCardClaim {
		t.Fatalf("not a card: %v", err)
	}
	tampered := []byte(strings.Replace(string(rawA), `"name": "a"`, `"name": "A"`, 1))
	if _, _, err := r.Request(tampered, a.Pin().Key, "x"); err != ErrCardClaim {
		t.Fatalf("a changed card: %v", err)
	}
	if len(r.Pending()) != 0 {
		t.Fatal("a refused request was queued")
	}
}

func TestRegistryBoundsAndExpiry(t *testing.T) {
	r, tick := testRegistry(t)
	var first []byte
	var firstKey identity.Pin
	for i := 0; i < MaxPending; i++ {
		id, raw := cardOf(t, "n")
		if i == 0 {
			first, firstKey = raw, id.Pin()
		}
		if _, _, err := r.Request(raw, id.Pin().Key, "addr"+string(rune('A'+i%32))+string(rune('a'+i/32))); err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
	}
	extra, rawX := cardOf(t, "extra")
	if _, _, err := r.Request(rawX, extra.Pin().Key, "other"); err != ErrRegistryFull {
		t.Fatalf("over the bound: %v", err)
	}
	// An existing request may ask again at the bound.
	if _, _, err := r.Request(first, firstKey.Key, "addrAa"); err != nil {
		t.Fatalf("again: %v", err)
	}
	// Past the TTL they go, and there is room.
	tick(PendingTTL + time.Hour)
	if n := len(r.Pending()); n != 0 {
		t.Fatalf("%d requests after the TTL", n)
	}
	if _, _, err := r.Request(rawX, extra.Pin().Key, "other"); err != nil {
		t.Fatalf("after expiry: %v", err)
	}
}

func TestRegistryFileMustBeOurs(t *testing.T) {
	dir := t.TempDir()
	if err := writeFile(dir+"/"+registryFile, `{"v":2}`); err != nil {
		t.Fatal(err)
	}
	if _, err := openRegistry(dir, nil, time.Now); err == nil {
		t.Fatal("a registry of another version was read")
	}
}

func writeFile(path, s string) error { return os.WriteFile(path, []byte(s), 0o600) }

// One address holds a few requests: its oldest makes room for a new one, so
// it cannot fill the list; another address is not affected.
func TestRegistryPerAddressCap(t *testing.T) {
	r, tick := testRegistry(t)
	var firstID string
	for i := 0; i < MaxPendingPerAddr+3; i++ {
		id, raw := cardOf(t, "x")
		tick(time.Second)
		if _, c, err := r.Request(raw, id.Pin().Key, "10.0.0.9"); err != nil {
			t.Fatal(err)
		} else if i == 0 {
			firstID = c.ID
		}
	}
	if n := len(r.Pending()); n != MaxPendingPerAddr {
		t.Fatalf("%d requests from one address", n)
	}
	for _, p := range r.Pending() {
		if p.ID == firstID {
			t.Fatal("the oldest request stayed")
		}
	}
	other, raw := cardOf(t, "other")
	if _, _, err := r.Request(raw, other.Pin().Key, "10.0.0.10"); err != nil || len(r.Pending()) != MaxPendingPerAddr+1 {
		t.Fatalf("another address: %v %d", err, len(r.Pending()))
	}
}

// The same card again within a minute writes nothing and refreshes nothing.
func TestRegistryUnchangedAskIsFree(t *testing.T) {
	r, tick := testRegistry(t)
	a, raw := cardOf(t, "a")
	r.Request(raw, a.Pin().Key, "x")
	fi1, _ := os.Stat(r.path)
	tick(10 * time.Second)
	r.Request(raw, a.Pin().Key, "x")
	fi2, _ := os.Stat(r.path)
	if !fi2.ModTime().Equal(fi1.ModTime()) || r.Pending()[0].Last.After(r.Pending()[0].First) {
		t.Fatal("an unchanged ask within a minute wrote or refreshed")
	}
	tick(2 * time.Minute)
	r.Request(raw, a.Pin().Key, "x")
	if !r.Pending()[0].Last.After(r.Pending()[0].First) {
		t.Fatal("an ask after a minute did not refresh")
	}
}

// A refused or revoked key that is not forgotten stays out of the queue, and
// a flood of refusals pushes out refused keys before revoked ones.
func TestRegistryEvictsRefusedBeforeRevoked(t *testing.T) {
	r, _ := testRegistry(t)
	a, rawA := cardOf(t, "revoked")
	_, ca, _ := r.Request(rawA, a.Pin().Key, "1")
	if _, err := r.Approve(ca.ID, ca.Fingerprint()); err != nil {
		t.Fatal(err)
	}
	if err := r.Revoke(ca.ID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < MaxRefused+10; i++ {
		id, raw := cardOf(t, "r")
		_, c, err := r.Request(raw, id.Pin().Key, "addr"+string(rune('a'+i%20)))
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Refuse(c.ID); err != nil {
			t.Fatal(err)
		}
	}
	if r.State(a.Pin().Key) != StateRevoked {
		t.Fatalf("the revoked key was forgotten: %s", r.State(a.Pin().Key))
	}
}

// A failed write changes nothing: the operator may try again.
func TestRegistryFailedSaveRollsBack(t *testing.T) {
	dir := t.TempDir()
	r, err := openRegistry(dir, nil, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	a, raw := cardOf(t, "a")
	_, c, _ := r.Request(raw, a.Pin().Key, "x")
	if _, err := r.Approve(c.ID, c.Fingerprint()); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Skip("cannot make the directory read-only")
	}
	defer os.Chmod(dir, 0o700)
	if f, err := os.CreateTemp(dir, "probe"); err == nil {
		f.Close()
		t.Skip("the directory is writable anyway (running as root?)")
	}
	if err := r.Revoke(c.ID); err == nil {
		t.Fatal("a revoke whose write failed succeeded")
	}
	if r.State(a.Pin().Key) != StateApproved || len(r.Pins()) != 1 {
		t.Fatal("a failed revoke changed the registry")
	}
	os.Chmod(dir, 0o700)
	if err := r.Revoke(c.ID); err != nil {
		t.Fatalf("the retry: %v", err)
	}
}
