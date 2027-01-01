package identity

import (
	"crypto/ed25519"

	"github.com/stevegeek/lever/v2/internal/edkey"
)

// lowOrderY is edkey's table of low-order y encodings (sign bit cleared).
var lowOrderY = edkey.Table()

// LowOrderKey reports whether key is an encoding of a point of small order.
// Such a key is a valid Ed25519 encoding, but a signature under it can
// verify for many messages without any private key (the identity point
// verifies a signature of R = identity, s = 0 over anything), and it says
// nothing about who made it. Every accepted key is refused if it is one:
// a card, a pin, a verification.
func LowOrderKey(key ed25519.PublicKey) bool { return edkey.LowOrder(key) }
