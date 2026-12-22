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
// Rotate makes a new key under the same UUID; the old private key is not
// kept, and its public key is recorded in retired.json (keyhist.go).
//
// One lock, <state>/identity/lock (Lock), serializes every writer. Rotate,
// Replace and Keep take it themselves and hold it across their check, read
// and write. Create and LoadOrCreate take its handle (Held). The broker takes it with Lock before it
// calls Load or LoadOrCreate and holds it for its whole life, so
// the identity verbs refuse while a broker runs and a running broker never
// sees its identity change under it.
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
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/stevegeek/lever/internal/hostledger"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/state"
)

// DirName is the identity directory's name in the state directory.
const DirName = "identity"

// fileName is the identity file's name in its directory.
const fileName = "identity.json"

// lockName is the lock file's name in the identity directory.
const lockName = "lock"

// tmpPrefix starts the name of write's temporary files.
const tmpPrefix = ".identity-"

// maxFile bounds the identity file; a real one is under 200 bytes.
const maxFile = 4 << 10

var (
	// ErrNone means there is no identity file yet.
	ErrNone = errors.New("identity: no identity file")
	// ErrOtherInstance means the identity was made for another
	// instance-id.json value: the state directory was moved or copied.
	ErrOtherInstance = errors.New("identity: made for another state directory")
	// ErrExists means Create found an identity already there.
	ErrExists = errors.New("identity: already exists")
	// ErrBusy means another process holds the identity lock: a broker runs
	// (or another identity verb does).
	ErrBusy = errors.New("identity: a broker is running: run `lever stop` first")
	// ErrOwn means Replace without force found an identity already made for
	// this instance id.
	ErrOwn = errors.New("identity: the identity is already this state directory's own")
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
	// keySince is when the key was made (the zero time when the file is
	// older than the field): the first use retired.json records at a
	// rotation.
	keySince time.Time
}

// record is the file form. Seed is the 32-byte Ed25519 seed; KeySince is
// when the key was made, in the signed time form.
type record struct {
	V          int    `json:"v"`
	ID         string `json:"id"`
	Seed       string `json:"seed"`
	InstanceID string `json:"instance_id"`
	KeySince   string `json:"key_since,omitempty"`
}

// unknownKeySince is the first use recorded for a key whose file does not
// say when it was made: the start of time, so no row it signed falls
// outside its retired span.
var unknownKeySince = time.Unix(0, 0).UTC()

// ServerDirName is the directory, inside the identity directory, of a
// hub's chat server key (lever hub serve with chat.serve): an identity file
// of the same form, made for the hub's instance id, with a UUID of its own.
const ServerDirName = "server"

// ServerDir is the server key's directory in the identity directory dir.
func ServerDir(dir string) string { return filepath.Join(dir, ServerDirName) }

// Drop overwrites the private key in memory; the identity signs nothing
// after it. A parent drops the key of a local chat server once its child
// has it.
func (i *Identity) Drop() { clear(i.priv) }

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

// CheckNotSelf refuses a pin that carries this identity's UUID or key: the
// other party would then be this instance, or claim to be. The broker runs
// it on a central chat server's pin before it starts chat.
func (i *Identity) CheckNotSelf(p Pin) error {
	switch {
	case p.ID == i.id:
		return fmt.Errorf("identity: the pinned card carries this instance's own id %s", i.id)
	case p.Key.Equal(i.PublicKey()):
		return errors.New("identity: the pinned card carries this instance's own key")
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
//
// The returned tls.Certificate holds the private key (PrivateKey, and the
// seed in it): never log, print or format it.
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

// Create makes a new identity for instanceID, a fresh UUID and key, in the
// directory whose lock h holds. It never replaces one: an existing file is
// ErrExists. A nil or released h is refused: only the lock holder writes.
func Create(h *Held, instanceID string) (*Identity, error) {
	dir, err := h.held()
	if err != nil {
		return nil, err
	}
	return create(dir, instanceID)
}

func create(dir, instanceID string) (*Identity, error) {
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

// LoadOrCreate loads the identity made for instanceID in the directory whose
// lock h holds, or makes one when there is none. ErrOtherInstance and every
// other Load error are returned as they are: a moved or copied state
// directory never gets a new identity here.
func LoadOrCreate(h *Held, instanceID string) (*Identity, error) {
	dir, err := h.held()
	if err != nil {
		return nil, err
	}
	id, err := Load(dir, instanceID)
	if !errors.Is(err, ErrNone) {
		return id, err
	}
	return create(dir, instanceID)
}

// Held is the identity lock of one directory, held. Create and LoadOrCreate
// take it, so only its holder makes an identity. Unlock releases it.
type Held struct {
	dir    string
	mu     sync.Mutex
	unlock func()
}

// ErrNotHeld is a Create or LoadOrCreate without the lock.
var ErrNotHeld = errors.New("identity: the identity lock is not held")

func (h *Held) held() (string, error) {
	if h == nil {
		return "", ErrNotHeld
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.unlock == nil {
		return "", ErrNotHeld
	}
	return h.dir, nil
}

// Dir is the directory the lock is of.
func (h *Held) Dir() string { return h.dir }

// Unlock releases the lock. A second call does nothing.
func (h *Held) Unlock() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.unlock != nil {
		h.unlock()
		h.unlock = nil
	}
}

// Lock takes the identity lock, <state>/identity/lock, making the directory
// 0700 when missing. It does not wait: ErrBusy while another process holds
// it. Under the lock it removes temporary files a writer that died left
// behind. The caller releases it with Held.Unlock.
//
// Rotate, Replace and Keep take it themselves. The broker takes it before
// Load or LoadOrCreate and holds it for its lifetime. A second Lock in the
// same process also answers ErrBusy (flock locks an open file, not a
// process), so a holder never calls the verbs.
func Lock(dir string) (*Held, error) {
	unlock, err := lock(dir)
	if err != nil {
		return nil, err
	}
	return &Held{dir: dir, unlock: unlock}, nil
}

func lock(dir string) (func(), error) {
	if err := ensureDir(dir); err != nil {
		return nil, err
	}
	unlock, err := hostledger.TryLockFile(filepath.Join(dir, lockName))
	if errors.Is(err, hostledger.ErrLocked) {
		return nil, ErrBusy
	}
	if err != nil {
		return nil, fmt.Errorf("identity: lock: %w", err)
	}
	if err := sweep(dir); err != nil {
		unlock()
		return nil, err
	}
	return unlock, nil
}

// sweep removes write's leftover temporary files. Only a lock holder may:
// every writer holds the lock, so none is mid-write.
func sweep(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("identity: %w", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), tmpPrefix) {
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("identity: %w", err)
			}
		}
	}
	return nil
}

// Replace makes a new identity in dir for instanceID, replacing any there
// (`lever identity new`: a copied state directory becomes an instance of its
// own). The old UUID and key are gone, and so is the old UUID's
// retired.json. A hub's chat server key (ServerDir) is replaced too: a copy
// must not serve with the original's key, so every instance it serves must
// pin the new server card. Without force, an identity that already loads for
// instanceID is ErrOwn and is kept. It holds Lock.
func Replace(dir, instanceID string, force bool) (*Identity, error) {
	id, err := fresh(instanceID)
	if err != nil {
		return nil, err
	}
	unlock, err := lock(dir)
	if err != nil {
		return nil, err
	}
	defer unlock()
	_, lerr := Load(dir, instanceID)
	switch {
	case lerr == nil && !force:
		return nil, ErrOwn
	case lerr != nil && !errors.Is(lerr, ErrNone) && !errors.Is(lerr, ErrOtherInstance):
		return nil, lerr
	}
	// The retired keys were the old UUID's: none of them is this one's.
	if err := os.Remove(filepath.Join(dir, RetiredFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("identity: %w", err)
	}
	if err := write(dir, id, true); err != nil {
		return nil, err
	}
	if _, err := os.Lstat(Path(ServerDir(dir))); err == nil {
		if _, err := Replace(ServerDir(dir), instanceID, true); err != nil {
			return nil, fmt.Errorf("identity: the chat server key: %w", err)
		}
	}
	return id, nil
}

// Keep binds the identity in dir to instanceID (`lever identity keep`: the
// state directory was moved or restored, and is still this instance), and a
// hub's chat server key (ServerDir) with it: the same key, so no served
// instance pins anything new. It holds Lock.
func Keep(dir, instanceID string) (*Identity, error) {
	if !state.ValidInstanceID(instanceID) {
		return nil, fmt.Errorf("identity: invalid instance id")
	}
	unlock, err := lock(dir)
	if err != nil {
		return nil, err
	}
	defer unlock()
	id, err := read(dir)
	if err != nil {
		return nil, err
	}
	id.instanceID = instanceID
	if err := write(dir, id, true); err != nil {
		return nil, err
	}
	if err := keepServer(ServerDir(dir), instanceID); err != nil {
		return nil, fmt.Errorf("identity: the chat server key: %w", err)
	}
	return id, nil
}

// keepServer binds the chat server key in sdir, if there is one, to
// instanceID. The caller holds the identity lock of sdir's parent.
func keepServer(sdir, instanceID string) error {
	if _, err := os.Lstat(Path(sdir)); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	unlock, err := lock(sdir)
	if err != nil {
		return err
	}
	defer unlock()
	key, err := read(sdir)
	if err != nil {
		return err
	}
	key.instanceID = instanceID
	return write(sdir, key, true)
}

// HasServerKey reports whether the identity directory dir holds a hub's
// chat server key.
func HasServerKey(dir string) bool {
	_, err := os.Lstat(Path(ServerDir(dir)))
	return err == nil
}

// Rotate gives the identity in dir made for instanceID a new key under the
// same UUID and instance id (lever identity rotate). The old private key is
// overwritten and kept nowhere; its public key, its first use and the
// rotation time are added to retired.json first, so rows and records it
// signed stay readable as past (design 5.2). It holds Lock, and loads under
// it, so the instance-id check and the writes see one file.
func Rotate(dir, instanceID string) (*Identity, error) { return rotate(dir, instanceID, false) }

// RotateForget is Rotate for a leaked key (lever identity rotate
// --forget): the old public key is recorded as forgotten, so records that
// carry its span still verify and every row it signed is dropped.
func RotateForget(dir, instanceID string) (*Identity, error) { return rotate(dir, instanceID, true) }

func rotate(dir, instanceID string, forget bool) (*Identity, error) {
	if !state.ValidInstanceID(instanceID) {
		return nil, fmt.Errorf("identity: invalid instance id")
	}
	unlock, err := lock(dir)
	if err != nil {
		return nil, err
	}
	defer unlock()
	id, err := Load(dir, instanceID)
	if err != nil {
		return nil, err
	}
	if err := retire(dir, id, time.Now(), forget); err != nil {
		return nil, err
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("identity: key: %w", err)
	}
	clear(id.priv)
	id.priv, id.keySince = priv, signedNow()
	if err := write(dir, id, true); err != nil {
		return nil, err
	}
	return id, nil
}

// retire records id's key in retired.json, from its first use to now. It
// runs before the new key is written, so a stop between the two leaves the
// live key listed with the time of that attempt; the broker goes on signing
// with it. A rotation run again finds the entry and replaces it with one
// that ends now (forgotten if either attempt said so), so the rows signed
// between the attempts stay inside the retired span.
func retire(dir string, id *Identity, now time.Time, forget bool) error {
	r, err := ReadRetired(dir)
	if err != nil {
		return err
	}
	key := id.PublicKey()
	until := now.UTC()
	since := id.keySince
	if old, ok := r.Lookup(key); ok {
		since, forget = old.Since, forget || old.Forgotten
		r = r.without(key)
	}
	if since.IsZero() || !since.Before(until) {
		since = unknownKeySince
	}
	if r, err = r.Add(key, since, until, forget); err != nil {
		return err
	}
	return WriteRetired(dir, r)
}

// signedNow is now in the signed time form's precision.
func signedNow() time.Time {
	t, _ := ParseSignedTime(FormatSignedTime(time.Now()))
	return t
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
	return &Identity{id: uuid, priv: priv, instanceID: instanceID, keySince: signedNow()}, nil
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
	// O_NONBLOCK: a FIFO in its place does not hang the open.
	f, err := os.OpenFile(p, os.O_RDONLY|hostledger.ONoFollow|syscall.O_NONBLOCK, 0)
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
	var since time.Time
	if r.KeySince != "" {
		if since, err = ParseSignedTime(r.KeySince); err != nil {
			return nil, bad
		}
	}
	return &Identity{id: r.ID, priv: ed25519.NewKeyFromSeed(seed), instanceID: r.InstanceID, keySince: since}, nil
}

// write publishes the identity file through a 0600 temporary file in dir:
// a hard link when it must not replace one (two creators cannot both win),
// else a rename. A reader sees the old file or the new one, never a torn
// one.
func write(dir string, id *Identity, replace bool) error {
	if err := checkDir(dir); err != nil {
		return err
	}
	rec := record{
		V:          1,
		ID:         id.id,
		Seed:       base64.StdEncoding.EncodeToString(id.priv.Seed()),
		InstanceID: id.instanceID,
	}
	if !id.keySince.IsZero() {
		rec.KeySince = FormatSignedTime(id.keySince)
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("identity: %w", err)
	}
	tmp, err := os.CreateTemp(dir, tmpPrefix+"*")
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
