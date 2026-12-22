package broker

import (
	"crypto/ed25519"
	"slices"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/identity"
)

// A fingerprint pin (design 1.5, the W4 TODO): a key is taken only when
// its fingerprint matches the pin in full, never a low-order key, never a
// second key once one is pinned; it is written to pins.json, and a pin
// pins.json already holds is resolved at start. Trust never comes from a
// record of an instance config does not pin.
func TestPinSetResolvesFingerprints(t *testing.T) {
	self, hub, other := newInstanceKey(t), newInstanceKey(t), newInstanceKey(t)
	now := time.Now().UTC().Round(0)
	clock := func() time.Time { return now }
	var saved []identity.PinHistory
	save := func(h identity.PinHistory) error { saved = append(saved, h); return nil }
	base := identity.Trust{Self: self.ID(), SelfKey: self.PublicKey()}
	fp := identity.Fingerprint(hub.ID(), hub.PublicKey())
	p := newPinSet(base, nil, map[string]string{hub.ID(): fp}, nil, save, clock)
	if _, ok := p.trust().Pins[hub.ID()]; ok || !p.pinned(hub.ID()) || p.pinned(other.ID()) {
		t.Fatal("pinned before the key was seen, or an unpinned instance counts")
	}
	// Another key, a low-order key, a key offered for another instance.
	if p.learn(hub.ID(), other.PublicKey()) || p.learn(hub.ID(), make(ed25519.PublicKey, ed25519.PublicKeySize)) ||
		p.learn(other.ID(), other.PublicKey()) {
		t.Fatal("a key that does not match the fingerprint was taken")
	}
	// A fingerprint that matches only in part.
	part := newPinSet(base, nil, map[string]string{hub.ID(): fp[:len(fp)-4] + "0000"}, nil, nil, clock)
	if part.learn(hub.ID(), hub.PublicKey()) {
		t.Fatal("a partial fingerprint match was taken")
	}
	if !p.learn(hub.ID(), hub.PublicKey()) || !slices.Equal(p.trust().Pins[hub.ID()], hub.PublicKey()) {
		t.Fatal("the matching key was not taken")
	}
	if p.learn(hub.ID(), other.PublicKey()) {
		t.Fatal("a second key replaced the pin")
	}
	if len(saved) < 2 || !saved[len(saved)-1].Known(hub.ID(), hub.PublicKey()) {
		t.Fatalf("pins.json %+v", saved)
	}
	// A new start finds the key in pins.json.
	base.PinHistory = saved[len(saved)-1]
	again := newPinSet(base, nil, map[string]string{hub.ID(): fp}, nil, nil, clock)
	if !slices.Equal(again.trust().Pins[hub.ID()], hub.PublicKey()) {
		t.Fatal("a resolved pin was not taken from pins.json at start")
	}
	// A changed fingerprint: the old key is past, not pinned.
	moved := newPinSet(base, nil, map[string]string{hub.ID(): identity.Fingerprint(hub.ID(), other.PublicKey())}, nil, nil, clock)
	if _, ok := moved.trust().Pins[hub.ID()]; ok || !moved.trust().PinHistory.Known(hub.ID(), hub.PublicKey()) {
		t.Fatal("a pin whose fingerprint changed kept the old key, or forgot it as past")
	}
	if moved.name(hub.ID()) != instanceDigits(hub.ID()) {
		t.Fatal("an unnamed pin is not named by its id's digits")
	}
}
