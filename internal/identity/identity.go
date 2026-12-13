// Package identity is an instance's identity: a version 4 UUID and an
// Ed25519 key, the signed identity card that shares them, the signatures
// over messages and imported rows, and the self-signed TLS certificate a
// central server pins.
//
// The key lives in <state>/identity/identity.json, 0600 in a 0700 directory
// outside the tree, with the UUID and the instance-id.json value it was made
// for. A state directory copied to another path carries another instance id,
// so Load answers ErrOtherInstance and chat stays off until the operator
// chooses: Replace (a copy: a new identity) or Keep (a move or a restore).
// Rotate makes a new key under the same UUID; the old key is not kept.
//
// The private key is never an argument, an environment value, a log field
// or part of an error.
package identity

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"time"

	"github.com/stevegeek/lever/internal/hostledger"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/state"
)

// DirName is the identity directory's name in the state directory.
const DirName = "identity"

// fileName is the identity file's name in its directory.
const fileName = "identity.json"

// maxFile bounds the identity file; a real one is under 200 bytes.
const maxFile = 4 << 10

var (
	// ErrNone means there is no identity file yet.
	ErrNone = errors.New("identity: none yet")
	// ErrOtherInstance means the identity was made for another
	// instance-id.json value: the state directory was moved or copied.
	ErrOtherInstance = errors.New("identity: made for another state directory")
	// ErrExists means Create found an identity already there.
	ErrExists = errors.New("identity: already exists")
)

// Dir is the identity directory of a state directory.
func Dir(stateDir string) string { return filepath.Join(stateDir, DirName) }

// Path is the identity file in an identity directory.
func Path(dir string) string { return filepath.Join(dir, fileName) }

// Identity is this instance's UUID and private key.
type Identity struct {
	id         string
	priv       ed25519.PrivateKey
	instanceID string
}

// record is the file form. Seed is the 32-byte Ed25519 seed.
type record struct {
	V          int    `json:"v"`
	ID         string `json:"id"`
	Seed       string `json:"seed"`
	InstanceID string `json:"instance_id"`
}

// String, GoString and Format print the UUID and fingerprint only, so a
// log line or a %+v never carries the private key. They take a value, so
// both an Identity and a *Identity are covered.
func (i Identity) String() string {
	if i.priv == nil {
		return "identity(" + i.id + ")"
	}
	return "identity(" + i.id + ", " + Fingerprint(i.id, i.priv.Public().(ed25519.PublicKey)) + ")"
}

// GoString: see String.
func (i Identity) GoString() string { return i.String() }

// Format: see String. Every verb prints String.
func (i Identity) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, i.String()) }

// ID is the instance UUID.
func (i *Identity) ID() string { return i.id }

// PublicKey is the identity's public key.
func (i *Identity) PublicKey() ed25519.PublicKey { return i.priv.Public().(ed25519.PublicKey) }

// Pin is the identity's own pair of UUID and key.
func (i *Identity) Pin() Pin { return Pin{ID: i.id, Key: i.PublicKey()} }

// Fingerprint is the identity's fingerprint (see Card.Fingerprint).
func (i *Identity) Fingerprint() string { return Fingerprint(i.id, i.PublicKey()) }

// CheckServerPin refuses a pinned server card that carries this identity's
// UUID or key: the server would then be this instance, or claim to be. The
// broker runs it before it starts chat.
func (i *Identity) CheckServerPin(p Pin) error {
	switch {
	case p.ID == i.id:
		return fmt.Errorf("identity: the pinned chat server card carries this instance's own id %s", i.id)
	case p.Key.Equal(i.PublicKey()):
		return errors.New("identity: the pinned chat server card carries this instance's own key")
	}
	return nil
}

// Card is the identity's signed card. Card text is the caller's; a name or
// description ParseCard would refuse makes a card ParseCard refuses.
func (i *Identity) Card(kind, name, description string) Card {
	c := Card{
		V:           1,
		Kind:        kind,
		ID:          i.id,
		Name:        name,
		Description: description,
		Alg:         Alg,
		Key:         base64.StdEncoding.EncodeToString(i.PublicKey()),
	}
	c.Sig = base64.StdEncoding.EncodeToString(ed25519.Sign(i.priv, c.canonical()))
	return c
}

// TLSCertificate is a self-signed certificate for the identity's key, for
// both ends of a central server's TLS: each side pins the other's key, so
// names and dates in it decide nothing.
func (i *Identity) TLSCertificate() (tls.Certificate, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("identity: certificate: %w", err)
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "lever " + i.id},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, i.PublicKey(), i.priv)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("identity: certificate: %w", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("identity: certificate: %w", err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: i.priv, Leaf: leaf}, nil
}

// Load reads the identity in dir, which must be the one made for
// instanceID. No file is ErrNone; one made for another instance id is
// ErrOtherInstance. A directory or file another user could write or read, a
// symlink, or a malformed file is an error.
func Load(dir, instanceID string) (*Identity, error) {
	if !state.ValidInstanceID(instanceID) {
		return nil, fmt.Errorf("identity: invalid instance id")
	}
	id, err := read(dir)
	if err != nil {
		return nil, err
	}
	if id.instanceID != instanceID {
		return nil, ErrOtherInstance
	}
	return id, nil
}

// Create makes a new identity in dir for instanceID: a fresh UUID and key.
// It never replaces one: an existing file is ErrExists, even when two
// callers race.
func Create(dir, instanceID string) (*Identity, error) {
	id, err := fresh(instanceID)
	if err != nil {
		return nil, err
	}
	if err := ensureDir(dir); err != nil {
		return nil, err
	}
	if err := write(dir, id, false); err != nil {
		return nil, err
	}
	return id, nil
}

// Replace makes a new identity in dir for instanceID, replacing any there
// (`lever identity new`: a copied state directory becomes an instance of its
// own). The old UUID and key are gone.
func Replace(dir, instanceID string) (*Identity, error) {
	id, err := fresh(instanceID)
	if err != nil {
		return nil, err
	}
	if err := ensureDir(dir); err != nil {
		return nil, err
	}
	if err := write(dir, id, true); err != nil {
		return nil, err
	}
	return id, nil
}

// Keep binds the identity in dir to instanceID (`lever identity keep`: the
// state directory was moved or restored, and is still this instance).
func Keep(dir, instanceID string) (*Identity, error) {
	if !state.ValidInstanceID(instanceID) {
		return nil, fmt.Errorf("identity: invalid instance id")
	}
	id, err := read(dir)
	if err != nil {
		return nil, err
	}
	id.instanceID = instanceID
	if err := write(dir, id, true); err != nil {
		return nil, err
	}
	return id, nil
}

// Rotate gives the identity in dir a new key under the same UUID and
// instance id. The old key is overwritten and kept nowhere, so nothing it
// signed verifies again.
func Rotate(dir string) (*Identity, error) {
	id, err := read(dir)
	if err != nil {
		return nil, err
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("identity: key: %w", err)
	}
	id.priv = priv
	if err := write(dir, id, true); err != nil {
		return nil, err
	}
	return id, nil
}

func fresh(instanceID string) (*Identity, error) {
	if !state.ValidInstanceID(instanceID) {
		return nil, fmt.Errorf("identity: invalid instance id")
	}
	uuid, err := ids.NewInstance()
	if err != nil {
		return nil, err
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("identity: key: %w", err)
	}
	return &Identity{id: uuid, priv: priv, instanceID: instanceID}, nil
}

// checkDir requires a real directory of this user's that no one else can
// write, read or search.
func checkDir(dir string) error {
	if err := hostledger.CheckDir(dir, "identity"); err != nil {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("identity: %w", err)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%w: %s is %v (want 0700)", hostledger.ErrUnsafe, dir, fi.Mode().Perm())
	}
	return nil
}

// ensureDir makes dir 0700 when missing, then checks it. An existing
// directory is never loosened or tightened: a wrong mode is refused.
func ensureDir(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("identity: %w", err)
	}
	return checkDir(dir)
}

// read opens the identity file without following a symlink and requires a
// regular file of this user's, mode 0600 or tighter, then decodes it
// strictly.
func read(dir string) (*Identity, error) {
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNone
	}
	if err := checkDir(dir); err != nil {
		return nil, err
	}
	p := Path(dir)
	f, err := os.OpenFile(p, os.O_RDONLY|hostledger.ONoFollow, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNone
	}
	if err != nil {
		return nil, fmt.Errorf("identity: %w", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("identity: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", hostledger.ErrUnsafe, p)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%w: %s is %v (want 0600)", hostledger.ErrUnsafe, p, fi.Mode().Perm())
	}
	if owner, ok := hostledger.FileOwner(fi); ok && owner != os.Getuid() {
		return nil, fmt.Errorf("%w: %s belongs to uid %d", hostledger.ErrUnsafe, p, owner)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil {
		return nil, fmt.Errorf("identity: %w", err)
	}
	if len(b) > maxFile {
		return nil, fmt.Errorf("identity: %s is over %d bytes", p, maxFile)
	}
	return decode(b, p)
}

// decode never puts the file's content in an error.
func decode(b []byte, p string) (*Identity, error) {
	bad := fmt.Errorf("identity: %s is malformed", p)
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var r record
	if err := dec.Decode(&r); err != nil {
		return nil, bad
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, bad
	}
	if r.V != 1 || !ids.ValidInstance(r.ID) || !state.ValidInstanceID(r.InstanceID) {
		return nil, bad
	}
	seed, err := decodeB64(r.Seed, ed25519.SeedSize)
	if err != nil {
		return nil, bad
	}
	return &Identity{id: r.ID, priv: ed25519.NewKeyFromSeed(seed), instanceID: r.InstanceID}, nil
}

// write publishes the identity file through a 0600 temporary file in dir:
// a hard link when it must not replace one (two creators cannot both win),
// else a rename. A reader sees the old file or the new one, never a torn
// one.
func write(dir string, id *Identity, replace bool) error {
	if err := checkDir(dir); err != nil {
		return err
	}
	b, err := json.Marshal(record{
		V:          1,
		ID:         id.id,
		Seed:       base64.StdEncoding.EncodeToString(id.priv.Seed()),
		InstanceID: id.instanceID,
	})
	if err != nil {
		return fmt.Errorf("identity: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".identity-*")
	if err != nil {
		return fmt.Errorf("identity: %w", err)
	}
	name := tmp.Name()
	defer os.Remove(name)
	werr := tmp.Chmod(0o600)
	if werr == nil {
		_, werr = tmp.Write(append(b, '\n'))
	}
	if werr == nil {
		werr = tmp.Sync()
	}
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return fmt.Errorf("identity: write: %w", werr)
	}
	p := Path(dir)
	if replace {
		if err := os.Rename(name, p); err != nil {
			return fmt.Errorf("identity: write: %w", err)
		}
	} else if err := os.Link(name, p); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return ErrExists
		}
		return fmt.Errorf("identity: write: %w", err)
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
