package identity

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"math/big"
	"testing"
)

// The curve, to derive the small-order points independently of the table.
var (
	edP = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 255), big.NewInt(19))
	edD = func() *big.Int {
		inv := new(big.Int).ModInverse(big.NewInt(121666), edP)
		d := new(big.Int).Mul(big.NewInt(-121665), inv)
		return d.Mod(d, edP)
	}()
)

type edPoint struct{ x, y *big.Int }

func edMod(v *big.Int) *big.Int { return v.Mod(v, edP) }

func edInv(v *big.Int) *big.Int { return new(big.Int).ModInverse(v, edP) }

// edAdd is the twisted Edwards addition law with a = -1.
func edAdd(a, b edPoint) edPoint {
	x1x2 := edMod(new(big.Int).Mul(a.x, b.x))
	y1y2 := edMod(new(big.Int).Mul(a.y, b.y))
	dxy := edMod(new(big.Int).Mul(edD, edMod(new(big.Int).Mul(x1x2, y1y2))))
	xn := edMod(new(big.Int).Add(new(big.Int).Mul(a.x, b.y), new(big.Int).Mul(a.y, b.x)))
	yn := edMod(new(big.Int).Add(y1y2, x1x2))
	x := edMod(new(big.Int).Mul(xn, edInv(edMod(new(big.Int).Add(big.NewInt(1), dxy)))))
	y := edMod(new(big.Int).Mul(yn, edInv(edMod(new(big.Int).Sub(big.NewInt(1), dxy)))))
	return edPoint{x, y}
}

func (a edPoint) isIdentity() bool { return a.x.Sign() == 0 && a.y.Cmp(big.NewInt(1)) == 0 }

func leToInt(b []byte) *big.Int {
	r := make([]byte, len(b))
	for i := range b {
		r[len(b)-1-i] = b[i]
	}
	return new(big.Int).SetBytes(r)
}

func intToLE(v *big.Int) [32]byte {
	var out [32]byte
	be := v.FillBytes(make([]byte, 32))
	for i := range be {
		out[31-i] = be[i]
	}
	return out
}

// edDecode decodes y (sign bit cleared, reduced) and the x of the given
// parity, or false when y is on no point.
func edDecode(t *testing.T, enc [32]byte, odd bool) (edPoint, bool) {
	t.Helper()
	enc[31] &= 0x7f
	y := edMod(leToInt(enc[:]))
	yy := edMod(new(big.Int).Mul(y, y))
	num := edMod(new(big.Int).Sub(yy, big.NewInt(1)))
	den := edMod(new(big.Int).Add(new(big.Int).Mul(edD, yy), big.NewInt(1)))
	xx := edMod(new(big.Int).Mul(num, edInv(den)))
	x := new(big.Int).ModSqrt(xx, edP)
	if x == nil {
		return edPoint{}, false
	}
	if (x.Bit(0) == 1) != odd {
		x = edMod(new(big.Int).Sub(edP, x))
	}
	return edPoint{x, y}, true
}

// The table is exactly the small-order y values and their non-canonical
// spellings, derived from the curve: the eight multiples of an order-8
// point are the whole torsion subgroup (the group order is 8 times a prime).
func TestLowOrderTableIsComplete(t *testing.T) {
	var gen [32]byte
	copy(gen[:], mustHex(t, "c7176a703d4dd84fba3c0b760d10670f2a2053fa2c39ccc64ec7fd7792ac037a"))
	g, ok := edDecode(t, gen, false)
	if !ok {
		t.Fatal("the order-8 entry is not on the curve")
	}
	pts := []edPoint{{big.NewInt(0), big.NewInt(1)}}
	for k := 1; k < 8; k++ {
		pts = append(pts, edAdd(pts[k-1], g))
		if pts[k].isIdentity() {
			t.Fatalf("%d*P is the identity: P is not of order 8", k)
		}
	}
	if !edAdd(pts[7], g).isIdentity() {
		t.Fatal("8*P is not the identity")
	}
	want := map[[32]byte]bool{}
	two255 := new(big.Int).Lsh(big.NewInt(1), 255)
	for _, p := range pts {
		want[intToLE(p.y)] = true
		if alt := new(big.Int).Add(p.y, edP); alt.Cmp(two255) < 0 {
			want[intToLE(alt)] = true // the non-canonical spelling
		}
	}
	if len(want) != len(lowOrderY) {
		t.Fatalf("the curve gives %d y encodings, the table has %d", len(want), len(lowOrderY))
	}
	for _, l := range lowOrderY {
		if !want[l] {
			t.Errorf("table entry %x is not a small-order y", l)
		}
	}
	// Every point of the subgroup, in either sign spelling, is refused.
	for _, p := range pts {
		enc := intToLE(p.y)
		for _, sign := range []byte{0, 0x80} {
			e := enc
			e[31] |= sign
			if !LowOrderKey(ed25519.PublicKey(e[:])) {
				t.Errorf("LowOrderKey(%x) = false", e)
			}
		}
	}
}

func TestLowOrderKeyFalseForRealKeys(t *testing.T) {
	for fill := byte(1); fill < 32; fill++ {
		if k := fixedIdentity(t, fill, testUUID).PublicKey(); LowOrderKey(k) {
			t.Fatalf("a real key %x is called small order", k)
		}
	}
	near := make([]byte, 32)
	near[0] = 2
	if LowOrderKey(near) {
		t.Fatal("02 00..00 is not in the table")
	}
	if LowOrderKey(make([]byte, 31)) {
		t.Fatal("a short key is not a small-order point")
	}
}

// identityKey is 01 00..00, the identity point. With R = the identity and
// s = 0, crypto/ed25519 verifies it over any message: no private key needed.
func identityKey() (ed25519.PublicKey, []byte) {
	key := make([]byte, 32)
	key[0] = 1
	sig := make([]byte, 64)
	sig[0] = 1
	return key, sig
}

func TestLowOrderKeyRefusedEverywhere(t *testing.T) {
	key, sig := identityKey()
	if !ed25519.Verify(key, []byte("anything"), sig) {
		t.Fatal("expected crypto/ed25519 to accept the forged signature; the test premise changed")
	}
	// A card with the identity key and the forged signature: whole and
	// "signed", and refused.
	c := Card{V: 1, Kind: KindServer, ID: testUUID, Name: "relay", Alg: Alg,
		Key: base64.StdEncoding.EncodeToString(key), Sig: base64.StdEncoding.EncodeToString(sig)}
	_, err := ParseCard(c.Marshal())
	if err == nil {
		t.Fatal("ParseCard accepted a card with the identity key")
	}
	if !bytes.Contains([]byte(err.Error()), []byte("small order")) {
		t.Fatalf("ParseCard error %v does not name the small-order key", err)
	}
	// The same key with the sign bit set (a non-canonical x of zero).
	neg := append(ed25519.PublicKey(nil), key...)
	neg[31] |= 0x80
	c.Key = base64.StdEncoding.EncodeToString(neg)
	if _, err := ParseCard(c.Marshal()); err == nil {
		t.Fatal("ParseCard accepted the identity key with the sign bit set")
	}
	if err := CheckPins([]Pin{{ID: testUUID, Key: key}}); err == nil {
		t.Fatal("CheckPins accepted a small-order key")
	}
	m := testMessage()
	if Verify(key, MessageBytes(m), base64.StdEncoding.EncodeToString(sig)) {
		t.Fatal("Verify accepted a signature under a small-order key")
	}
	if VerifyMessage(key, m, base64.StdEncoding.EncodeToString(sig)) {
		t.Fatal("VerifyMessage accepted a signature under a small-order key")
	}
}

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
