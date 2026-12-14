package edkey

import (
	"crypto/ed25519"
	"testing"
)

// Every table entry is refused in both sign
// spellings; a generated key and a key of the wrong size are not.
func TestLowOrder(t *testing.T) {
	for _, l := range lowOrderY {
		for _, sign := range []byte{0, 0x80} {
			k := l
			k[31] |= sign
			if !LowOrder(ed25519.PublicKey(k[:])) {
				t.Errorf("LowOrder(%x) = false", k)
			}
		}
	}
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	if LowOrder(pub) || LowOrder(make([]byte, 31)) {
		t.Fatal("a real key, or a short one, read as low order")
	}
	if len(Table()) != 7 {
		t.Fatalf("%d entries", len(Table()))
	}
}
