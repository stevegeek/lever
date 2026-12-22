package identity

import (
	"bytes"
	"strings"
	"testing"
)

// TestServerKeyRoundTrip: a fresh server key, handed over as id and seed,
// is the same identity on the other side; bad input is refused.
func TestServerKeyRoundTrip(t *testing.T) {
	a, err := NewServerKey()
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewServerKey()
	if err != nil {
		t.Fatal(err)
	}
	if a.ID() == b.ID() || a.PublicKey().Equal(b.PublicKey()) {
		t.Fatal("two server keys are the same")
	}
	seed := a.Seed()
	got, err := FromSeed(a.ID(), seed)
	if err != nil || got.ID() != a.ID() || !got.PublicKey().Equal(a.PublicKey()) {
		t.Fatalf("FromSeed = %v, %v", got, err)
	}
	seed[0] ^= 1
	if bytes.Equal(seed, a.Seed()) {
		t.Fatal("Seed returned the key's own bytes, not a copy")
	}
	if _, err := FromSeed("not-an-id", a.Seed()); err == nil {
		t.Fatal("a bad id passed")
	}
	if _, err := FromSeed(a.ID(), a.Seed()[:31]); err == nil {
		t.Fatal("a short seed passed")
	}
	if s := a.String(); strings.Contains(s, string(a.Seed())) {
		t.Fatal("String carries the seed")
	}
	if _, err := a.TLSCertificate(); err != nil {
		t.Fatal(err)
	}
}
