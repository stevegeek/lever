// Package edkey refuses Ed25519 public keys of small order. It is a leaf
// (the standard library only), so in-jail code can use it without linking
// the identity package.
package edkey

import (
	"crypto/ed25519"
	"encoding/hex"
)

// lowOrderY is every encoding, sign bit cleared, of the y coordinate of an
// Ed25519 point of small order (dividing 8). It is libsodium's blocklist:
//
//	0 (order 4), 1 (order 1), the two y values of the order-8 points,
//	p-1 (order 2), p (0 again) and p+1 (1 again),
//
// where p = 2^255-19. The last two are non-canonical: a y of 19 or more
// below 2^255 has a second spelling y+p, and only 0 and 1 among these y
// values are that small. crypto/ed25519 decodes a non-canonical y, and an
// x of zero with the sign bit set, so each entry stands for two encodings
// (sign bit clear and set): 14 in all. A test derives the set from the
// curve.
var lowOrderY = func() [][32]byte {
	hexes := []string{
		"0000000000000000000000000000000000000000000000000000000000000000",
		"0100000000000000000000000000000000000000000000000000000000000000",
		"26e8958fc2b227b045c3f489f2ef98f0d5dfac05d3c63339b13802886d53fc05",
		"c7176a703d4dd84fba3c0b760d10670f2a2053fa2c39ccc64ec7fd7792ac037a",
		"ecffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f",
		"edffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f",
		"eeffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f",
	}
	out := make([][32]byte, len(hexes))
	for i, h := range hexes {
		b, err := hex.DecodeString(h)
		if err != nil || len(b) != 32 {
			panic("edkey: bad low-order table entry")
		}
		copy(out[i][:], b)
	}
	return out
}()

// LowOrder reports whether key is an encoding of a point of small order.
// Such a key is a valid Ed25519 encoding, but a signature under it can
// verify for many messages without any private key (the identity point
// verifies a signature of R = identity, s = 0 over anything), and it says
// nothing about who made it. Every accepted key is refused if it is one:
// a card, a pin, a verification.
func LowOrder(key ed25519.PublicKey) bool {
	if len(key) != ed25519.PublicKeySize {
		return false
	}
	var y [32]byte
	copy(y[:], key)
	y[31] &= 0x7f
	for _, l := range lowOrderY {
		if y == l {
			return true
		}
	}
	return false
}

// Table is a copy of the low-order y encodings (sign bit cleared), for
// tests that derive the set from the curve.
func Table() [][32]byte {
	return append([][32]byte(nil), lowOrderY...)
}
