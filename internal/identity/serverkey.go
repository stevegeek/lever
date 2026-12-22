package identity

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"

	"github.com/stevegeek/lever/internal/ids"
)

// A chat server's key lives in memory only (design 3.3): its parent makes
// or reads it and hands it to the server's child process over a pipe, as
// an id and a seed. Such an identity is bound to no state directory and is
// never written by this package.

// NewServerKey makes a fresh in-memory key for a chat server: a new UUID
// and Ed25519 key. A local chat server gets a new one at each start.
func NewServerKey() (*Identity, error) {
	uuid, err := ids.NewInstance()
	if err != nil {
		return nil, err
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("identity: key: %w", err)
	}
	return &Identity{id: uuid, priv: priv}, nil
}

// FromSeed is the in-memory identity of UUID id with the 32-byte Ed25519
// seed. A low-order key (which no real seed makes) is refused.
func FromSeed(id string, seed []byte) (*Identity, error) {
	if !ids.ValidInstance(id) {
		return nil, errors.New("identity: not an instance id")
	}
	if len(seed) != ed25519.SeedSize {
		return nil, errors.New("identity: a seed is 32 bytes")
	}
	i := &Identity{id: id, priv: ed25519.NewKeyFromSeed(seed)}
	if LowOrderKey(i.PublicKey()) {
		return nil, errors.New("identity: a low-order key")
	}
	return i, nil
}

// Seed is a copy of the identity's 32-byte private seed, for the one pipe
// that hands a chat server its key. Never log, print or store it.
func (i *Identity) Seed() []byte {
	return append([]byte(nil), i.priv.Seed()...)
}
