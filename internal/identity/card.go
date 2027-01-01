package identity

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/stevegeek/lever/v2/internal/ids"
)

// Card kinds.
const (
	KindInstance = "instance"
	KindServer   = "server"
)

// Alg is the only signature algorithm a card may name.
const Alg = "ed25519"

// Limits on the text a card carries. MaxCardBytes bounds the whole file.
const (
	MaxName        = 100
	MaxDescription = 500
	MaxCardBytes   = 16 << 10
)

// ErrCard wraps every reason ParseCard refuses a card.
var ErrCard = errors.New("identity card refused")

// Card is an instance's or a central server's identity card. It is
// self-signed: the signature proves the card is whole and that its maker
// held the key, nothing about who that is. The id in it is only a claim, so
// trust is always the pinned pair (Pin), never the name or the id alone.
type Card struct {
	V           int
	Kind        string
	ID          string
	Name        string
	Description string
	Alg         string
	Key         string // standard base64 with padding, 32 bytes
	Sig         string // standard base64 with padding, 64 bytes
}

// cardJSON is the wire form, in its fixed field order.
type cardJSON struct {
	V           int    `json:"v"`
	Kind        string `json:"kind"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Alg         string `json:"alg"`
	Key         string `json:"key"`
	Sig         string `json:"sig"`
}

// cardFields is every field of the wire form; each must appear exactly once.
var cardFields = []string{"v", "kind", "id", "name", "description", "alg", "key", "sig"}

// Marshal is the card's JSON, indented, with a trailing newline.
func (c Card) Marshal() []byte {
	b, _ := json.MarshalIndent(cardJSON(c), "", "  ")
	return append(b, '\n')
}

// ParseCard decodes a card strictly and verifies its signature. It refuses
// invalid UTF-8, anything but one JSON object, an unknown, missing,
// duplicated or differently cased field, a wrong type, a version other than
// 1, an unknown kind or algorithm, an id that is not a version 4 UUID, a
// name or description with a control or hidden character or over its
// limit, base64 that is not the standard padded form exactly, a key that is
// not 32 bytes, a signature that is not 64, and a signature that does not
// verify over the canonical bytes. Every error wraps ErrCard.
func ParseCard(b []byte) (Card, error) {
	if len(b) > MaxCardBytes {
		return Card{}, fmt.Errorf("%w: over %d bytes", ErrCard, MaxCardBytes)
	}
	if !utf8.Valid(b) {
		return Card{}, fmt.Errorf("%w: not valid UTF-8", ErrCard)
	}
	if err := checkFieldSet(b); err != nil {
		return Card{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var w cardJSON
	if err := dec.Decode(&w); err != nil {
		return Card{}, fmt.Errorf("%w: %v", ErrCard, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Card{}, fmt.Errorf("%w: data after the card", ErrCard)
	}
	c := Card(w)
	if err := c.check(); err != nil {
		return Card{}, err
	}
	key, _ := decodeB64(c.Key, ed25519.PublicKeySize)
	sig, _ := decodeB64(c.Sig, ed25519.SignatureSize)
	if !ed25519.Verify(ed25519.PublicKey(key), c.canonical(), sig) {
		return Card{}, fmt.Errorf("%w: the signature does not verify", ErrCard)
	}
	return c, nil
}

// checkFieldSet requires one JSON object whose keys are exactly cardFields,
// each once, spelled exactly and not null. encoding/json alone would match
// a key without case, keep the last of two, and ignore a missing or null one.
func checkFieldSet(b []byte) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return fmt.Errorf("%w: not a JSON object", ErrCard)
	}
	seen := map[string]bool{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return fmt.Errorf("%w: %v", ErrCard, err)
		}
		k, _ := t.(string)
		known := false
		for _, f := range cardFields {
			known = known || f == k
		}
		switch {
		case !known:
			return fmt.Errorf("%w: unknown field %q", ErrCard, k)
		case seen[k]:
			return fmt.Errorf("%w: field %q appears twice", ErrCard, k)
		}
		seen[k] = true
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return fmt.Errorf("%w: %v", ErrCard, err)
		}
		// encoding/json reads null into a string or int as no change.
		if string(raw) == "null" {
			return fmt.Errorf("%w: field %q is null", ErrCard, k)
		}
	}
	for _, f := range cardFields {
		if !seen[f] {
			return fmt.Errorf("%w: missing field %q", ErrCard, f)
		}
	}
	return nil
}

// check validates every field but the signature.
func (c Card) check() error {
	switch {
	case c.V != 1:
		return fmt.Errorf("%w: version %d (want 1)", ErrCard, c.V)
	case c.Kind != KindInstance && c.Kind != KindServer:
		return fmt.Errorf("%w: kind %q (want %s or %s)", ErrCard, c.Kind, KindInstance, KindServer)
	case !ids.ValidInstance(c.ID):
		return fmt.Errorf("%w: id is not a lower-case version 4 UUID", ErrCard)
	case c.Alg != Alg:
		return fmt.Errorf("%w: alg %q (want %s)", ErrCard, c.Alg, Alg)
	}
	if c.Name == "" {
		return fmt.Errorf("%w: name is empty", ErrCard)
	}
	if err := CheckText("name", c.Name, MaxName); err != nil {
		return fmt.Errorf("%w: %v", ErrCard, err)
	}
	if err := CheckText("description", c.Description, MaxDescription); err != nil {
		return fmt.Errorf("%w: %v", ErrCard, err)
	}
	key, err := decodeB64(c.Key, ed25519.PublicKeySize)
	if err != nil {
		return fmt.Errorf("%w: key: %v", ErrCard, err)
	}
	if LowOrderKey(key) {
		return fmt.Errorf("%w: key is a point of small order", ErrCard)
	}
	if _, err := decodeB64(c.Sig, ed25519.SignatureSize); err != nil {
		return fmt.Errorf("%w: sig: %v", ErrCard, err)
	}
	return nil
}

// CheckText is the one rule for card text (a name or a description, and
// config's description, which goes into the card): it refuses invalid
// UTF-8, a control character (newline and tab included), a hidden
// character, U+FFFD (what encoding/json makes of an escaped lone surrogate,
// and of invalid bytes), or more than max characters. The error names field.
func CheckText(field, s string, max int) error {
	if !utf8.ValidString(s) {
		return fmt.Errorf("%s is not valid UTF-8", field)
	}
	for _, r := range s {
		if unicode.IsControl(r) || ids.Hidden(r) || r == utf8.RuneError {
			return fmt.Errorf("%s holds a control, hidden or replacement character (newlines included); write it on one line", field)
		}
	}
	if n := utf8.RuneCountInString(s); n > max {
		return fmt.Errorf("%s is %d characters, over %d", field, n, max)
	}
	return nil
}

// decodeB64 decodes standard padded base64 strictly: the input must be
// exactly what encoding the result gives back (Go's decoder alone skips
// newlines), and the result exactly n bytes.
func decodeB64(s string, n int) ([]byte, error) {
	b, err := base64.StdEncoding.Strict().DecodeString(s)
	if err != nil || base64.StdEncoding.EncodeToString(b) != s {
		return nil, errors.New("not standard padded base64")
	}
	if len(b) != n {
		return nil, fmt.Errorf("%d bytes (want %d)", len(b), n)
	}
	return b, nil
}

// canonical is the byte string a card's signature covers. No value holds a
// newline: check refuses control characters before this is built.
func (c Card) canonical() []byte {
	var b strings.Builder
	b.WriteString("lever-card-v1\n")
	b.WriteString("kind=" + c.Kind + "\n")
	b.WriteString("id=" + c.ID + "\n")
	b.WriteString("name=" + c.Name + "\n")
	b.WriteString("description=" + c.Description + "\n")
	b.WriteString("alg=" + Alg + "\n")
	b.WriteString("key=" + c.Key + "\n")
	return []byte(b.String())
}

// PublicKey is the card's key. Only meaningful on a card ParseCard accepted
// or Identity.Card made; nil otherwise.
func (c Card) PublicKey() ed25519.PublicKey {
	b, err := decodeB64(c.Key, ed25519.PublicKeySize)
	if err != nil {
		return nil
	}
	return ed25519.PublicKey(b)
}

// Pin is the card's pinned pair.
func (c Card) Pin() Pin { return Pin{ID: c.ID, Key: c.PublicKey()} }

// Fingerprint is what an operator compares: the first 16 bytes of
// sha256(id + "\n" + key bytes), as eight groups of four hex digits.
func (c Card) Fingerprint() string { return Fingerprint(c.ID, c.PublicKey()) }

// Fingerprint of an id and key; see Card.Fingerprint.
func Fingerprint(id string, key ed25519.PublicKey) string {
	h := sha256.New()
	h.Write([]byte(id + "\n"))
	h.Write(key)
	x := hex.EncodeToString(h.Sum(nil)[:16])
	groups := make([]string, 0, 8)
	for i := 0; i < len(x); i += 4 {
		groups = append(groups, x[i:i+4])
	}
	return strings.Join(groups, " ")
}

// Pin is a pinned pair of UUID and key: the identity of another party, as
// the operator pinned it by fingerprint. Every lookup is by the pair (or by
// the key, the pins being unique), never by the UUID alone.
type Pin struct {
	ID  string
	Key ed25519.PublicKey
}

// Fingerprint of the pinned pair.
func (p Pin) Fingerprint() string { return Fingerprint(p.ID, p.Key) }

// Equal reports whether two pins are the same pair.
func (p Pin) Equal(q Pin) bool { return p.ID == q.ID && p.Key.Equal(q.Key) }

// CheckPins refuses a pin list with an invalid pin (a key of small order
// included), two pins with one UUID, or two with one key. A party is the
// pair, so neither half may be shared.
func CheckPins(pins []Pin) error {
	byID := map[string]bool{}
	keys := map[string]bool{}
	for _, p := range pins {
		if !ids.ValidInstance(p.ID) || len(p.Key) != ed25519.PublicKeySize {
			return fmt.Errorf("identity: a pin is not a UUID and a 32-byte key")
		}
		if LowOrderKey(p.Key) {
			return fmt.Errorf("identity: the pin for %s has a key of small order", p.ID)
		}
		if byID[p.ID] {
			return fmt.Errorf("identity: two pinned cards carry the id %s", p.ID)
		}
		if keys[string(p.Key)] {
			return fmt.Errorf("identity: two pinned cards carry one key (fingerprints differ only by id)")
		}
		byID[p.ID], keys[string(p.Key)] = true, true
	}
	return nil
}

// PinByKey returns the pin whose key is key: how a TLS peer's certificate
// key becomes the pinned pair. Callers pass a list CheckPins accepted.
func PinByKey(pins []Pin, key ed25519.PublicKey) (Pin, bool) {
	for _, p := range pins {
		if p.Key.Equal(key) {
			return p, true
		}
	}
	return Pin{}, false
}
