package identity

// Key history: the two files beside the identity file that tell a reader
// which keys it trusted in the past (section 1.5).
//
//	retired.json  this instance's own retired public keys: the span each
//	              signed in (first use to rotation) and whether it was
//	              forgotten (rotate --forget). No private key is kept.
//	pins.json     every (instance, key) config ever pinned, as spans: open
//	              while it is the current pin, closed (kept) once the pin
//	              is removed or its key replaced.
//
// Both are 0600 in the 0700 identity directory, written by rename, and read
// strictly: a file that is not exactly what Marshal would write is refused.
// The functions here take no lock: the caller holds the identity lock (the
// broker for its life, or an identity verb).

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/stevegeek/lever/internal/hostledger"
	"github.com/stevegeek/lever/internal/ids"
)

// File names in the identity directory.
const (
	RetiredFile = "retired.json"
	PinsFile    = "pins.json"
)

// Bounds of the key history.
const (
	// MaxRetiredKeys bounds retired.json; the oldest rotation goes first.
	MaxRetiredKeys = 64
	// MaxPinKeys bounds the keys kept per pinned instance; the oldest
	// closed span goes first.
	MaxPinKeys = 4
	// MaxPinSpans bounds pins.json; the closed span that ended first goes
	// first.
	MaxPinSpans = 1024
	// maxHistFile bounds either file on read.
	maxHistFile = 256 << 10
)

// historyVersion is the only version of either file.
const historyVersion = 1

// RetiredKey is one of this instance's retired public keys: Span runs from
// its first use to its rotation, and is always closed. Rows of a forgotten
// key are dropped; records that carry its span still verify.
type RetiredKey struct {
	Key ed25519.PublicKey
	Span
	Forgotten bool
}

// RetiredKeys is retired.json, oldest rotation first.
//
// The current key may be listed: a rotation that stopped after writing
// retired.json and before the new key leaves it there, until a rotation is
// run again (doctor's row chat keys says so). A reader tests the current
// key first, and W7's reconcile, which closes the old key spans in every
// own record (design 5.2), must skip an entry equal to the current key.
type RetiredKeys struct {
	Keys []RetiredKey
}

// Lookup returns the entry of key.
func (r RetiredKeys) Lookup(key ed25519.PublicKey) (RetiredKey, bool) {
	for _, k := range r.Keys {
		if bytes.Equal(k.Key, key) {
			return k, true
		}
	}
	return RetiredKey{}, false
}

// Add records a rotation: key signed from since to until. forgotten is
// rotate --forget. A key already listed is refused; the oldest entry goes
// when the list is full.
func (r RetiredKeys) Add(key ed25519.PublicKey, since, until time.Time, forgotten bool) (RetiredKeys, error) {
	k := RetiredKey{Key: slices.Clone(key), Span: Span{Since: since.UTC(), Until: until.UTC()}, Forgotten: forgotten}
	if err := k.check(); err != nil {
		return r, err
	}
	if _, ok := r.Lookup(key); ok {
		return r, fmt.Errorf("identity: %s: the key is already retired", RetiredFile)
	}
	keys := append(slices.Clone(r.Keys), k)
	if len(keys) > MaxRetiredKeys {
		keys = keys[len(keys)-MaxRetiredKeys:]
	}
	return RetiredKeys{Keys: keys}, nil
}

// without is r with key's entry removed.
func (r RetiredKeys) without(key ed25519.PublicKey) RetiredKeys {
	return RetiredKeys{Keys: slices.DeleteFunc(slices.Clone(r.Keys), func(k RetiredKey) bool { return bytes.Equal(k.Key, key) })}
}

// Forget marks a retired key forgotten. It reports whether the key is
// listed.
func (r RetiredKeys) Forget(key ed25519.PublicKey) (RetiredKeys, bool) {
	keys := slices.Clone(r.Keys)
	for i := range keys {
		if bytes.Equal(keys[i].Key, key) {
			keys[i].Forgotten = true
			return RetiredKeys{Keys: keys}, true
		}
	}
	return r, false
}

func (k RetiredKey) check() error {
	switch {
	case len(k.Key) != ed25519.PublicKeySize || LowOrderKey(k.Key):
		return fmt.Errorf("identity: %s: not a valid public key", RetiredFile)
	case !validTime(k.Since) || !validTime(k.Until) || !k.Since.Before(k.Until):
		return fmt.Errorf("identity: %s: a span must have a first use before its rotation", RetiredFile)
	}
	return nil
}

func (r RetiredKeys) check() error {
	if len(r.Keys) > MaxRetiredKeys {
		return fmt.Errorf("identity: %s: %d keys; at most %d", RetiredFile, len(r.Keys), MaxRetiredKeys)
	}
	for i, k := range r.Keys {
		if err := k.check(); err != nil {
			return err
		}
		for _, o := range r.Keys[:i] {
			if bytes.Equal(o.Key, k.Key) {
				return fmt.Errorf("identity: %s: a key is listed twice", RetiredFile)
			}
		}
	}
	return nil
}

// PinSpan is a span in which Key was config's pin for Instance. An open
// span is the current pin.
type PinSpan struct {
	Instance string
	Key      ed25519.PublicKey
	Span
}

// PinHistory is pins.json, in (instance, since) order.
type PinHistory struct {
	Pins []PinSpan
}

// Known reports whether key was ever pinned for instance.
func (h PinHistory) Known(instance string, key ed25519.PublicKey) bool {
	for _, p := range h.Pins {
		if p.Instance == instance && bytes.Equal(p.Key, key) {
			return true
		}
	}
	return false
}

// Observe records the current pins at now (the broker's start and each
// reload): a pin whose key has an open span keeps it; every other open span
// is closed at now; a new pin, or a key pinned again, gets a new open span.
// Then the bounds apply, oldest closed spans first.
func (h PinHistory) Observe(now time.Time, current []Pin) (PinHistory, error) {
	if err := CheckPins(current); err != nil {
		return h, fmt.Errorf("identity: %s: %w", PinsFile, err)
	}
	now = now.UTC()
	if !validTime(now) {
		return h, fmt.Errorf("identity: %s: a time is not in the signed form", PinsFile)
	}
	cur := map[string]ed25519.PublicKey{}
	for _, p := range current {
		cur[p.ID] = p.Key
	}
	out := make([]PinSpan, 0, len(h.Pins)+len(current))
	open := map[string]bool{}
	for _, p := range h.Pins {
		p.Key = slices.Clone(p.Key)
		if p.Open() {
			if k, ok := cur[p.Instance]; ok && bytes.Equal(k, p.Key) {
				open[p.Instance] = true
			} else {
				p.Until = now
				if !p.Until.After(p.Since) { // a clock that went back
					p.Until = p.Since.Add(time.Nanosecond)
				}
			}
		}
		out = append(out, p)
	}
	for _, p := range current {
		if !open[p.ID] {
			since := now
			// A span closed above at a clock that went back may end after
			// now: the new one starts at its end, so spans never overlap.
			for _, o := range out {
				if o.Instance == p.ID && o.Until.After(since) {
					since = o.Until
				}
			}
			out = append(out, PinSpan{Instance: p.ID, Key: slices.Clone(p.Key), Span: Span{Since: since}})
		}
	}
	return PinHistory{Pins: boundPins(out)}, nil
}

// Forget removes the closed spans of instance (lever identity pins
// --forget): its old keys are no longer trusted as past. A current pin
// stays.
func (h PinHistory) Forget(instance string) PinHistory {
	var out []PinSpan
	for _, p := range h.Pins {
		if p.Instance != instance || p.Open() {
			out = append(out, p)
		}
	}
	return PinHistory{Pins: out}
}

// boundPins applies MaxPinKeys and MaxPinSpans, dropping closed spans that
// ended first, and sorts by (instance, since).
func boundPins(ps []PinSpan) []PinSpan {
	byEnd := func(a, b PinSpan) int { return a.Until.Compare(b.Until) }
	var closed []PinSpan
	for _, p := range ps {
		if !p.Open() {
			closed = append(closed, p)
		}
	}
	slices.SortStableFunc(closed, byEnd)
	drop := map[int]bool{} // index into closed
	count := map[string]int{}
	for _, p := range ps {
		count[p.Instance]++
	}
	total := len(ps)
	for i, p := range closed {
		if count[p.Instance] > MaxPinKeys {
			count[p.Instance]--
			total--
			drop[i] = true
		}
	}
	for i := range closed {
		if total <= MaxPinSpans {
			break
		}
		if !drop[i] {
			drop[i] = true
			total--
		}
	}
	keep := make([]PinSpan, 0, total)
	for _, p := range ps {
		if p.Open() {
			keep = append(keep, p)
		}
	}
	for i, p := range closed {
		if !drop[i] {
			keep = append(keep, p)
		}
	}
	slices.SortFunc(keep, func(a, b PinSpan) int {
		if a.Instance != b.Instance {
			if a.Instance < b.Instance {
				return -1
			}
			return 1
		}
		return a.Since.Compare(b.Since)
	})
	return keep
}

func (h PinHistory) check() error {
	if len(h.Pins) > MaxPinSpans {
		return fmt.Errorf("identity: %s: %d spans; at most %d", PinsFile, len(h.Pins), MaxPinSpans)
	}
	count := map[string]int{}
	for i, p := range h.Pins {
		switch {
		case !ids.ValidInstance(p.Instance):
			return fmt.Errorf("identity: %s: an instance is not a version 4 UUID", PinsFile)
		case len(p.Key) != ed25519.PublicKeySize || LowOrderKey(p.Key):
			return fmt.Errorf("identity: %s: not a valid public key", PinsFile)
		case !validTime(p.Since) || (!p.Open() && !validTime(p.Until)):
			return fmt.Errorf("identity: %s: a time is not in the signed form", PinsFile)
		case !p.Open() && !p.Since.Before(p.Until):
			return fmt.Errorf("identity: %s: since is not before until", PinsFile)
		}
		if count[p.Instance]++; count[p.Instance] > MaxPinKeys {
			return fmt.Errorf("identity: %s: over %d keys for one instance", PinsFile, MaxPinKeys)
		}
		if i > 0 {
			prev := h.Pins[i-1]
			switch {
			case prev.Instance > p.Instance:
				return fmt.Errorf("identity: %s: spans are not in order", PinsFile)
			case prev.Instance == p.Instance && (prev.Open() || prev.Until.After(p.Since)):
				return fmt.Errorf("identity: %s: spans of one instance overlap or are not in order", PinsFile)
			}
		}
	}
	return nil
}

// The file forms.
type retiredJSON struct {
	V    int              `json:"v"`
	Keys []retiredKeyJSON `json:"keys"`
}

type retiredKeyJSON struct {
	Key       string `json:"key"`
	Since     string `json:"since"`
	Until     string `json:"until"`
	Forgotten bool   `json:"forgotten"`
}

type pinsJSON struct {
	V    int           `json:"v"`
	Pins []pinSpanJSON `json:"pins"`
}

type pinSpanJSON struct {
	Instance string `json:"instance"`
	Key      string `json:"key"`
	Since    string `json:"since"`
	Until    string `json:"until"`
}

// Marshal is retired.json's bytes.
func (r RetiredKeys) Marshal() []byte {
	w := retiredJSON{V: historyVersion, Keys: []retiredKeyJSON{}}
	for _, k := range r.Keys {
		w.Keys = append(w.Keys, retiredKeyJSON{base64.StdEncoding.EncodeToString(k.Key), FormatSignedTime(k.Since), untilString(k.Until), k.Forgotten})
	}
	return marshalHist(w)
}

// Marshal is pins.json's bytes.
func (h PinHistory) Marshal() []byte {
	w := pinsJSON{V: historyVersion, Pins: []pinSpanJSON{}}
	for _, p := range h.Pins {
		w.Pins = append(w.Pins, pinSpanJSON{p.Instance, base64.StdEncoding.EncodeToString(p.Key), FormatSignedTime(p.Since), untilString(p.Until)})
	}
	return marshalHist(w)
}

func marshalHist(v any) []byte {
	b, _ := json.MarshalIndent(v, "", "  ") // strings, bools and ints only
	return append(b, '\n')
}

// ParseRetired decodes retired.json strictly.
func ParseRetired(b []byte) (RetiredKeys, error) {
	var w retiredJSON
	if err := decodeHist(b, &w, RetiredFile); err != nil {
		return RetiredKeys{}, err
	}
	bad := fmt.Errorf("identity: %s is malformed", RetiredFile)
	if w.V != historyVersion || len(w.Keys) > MaxRetiredKeys {
		return RetiredKeys{}, bad
	}
	var r RetiredKeys
	for _, kj := range w.Keys {
		key, err := decodeB64(kj.Key, ed25519.PublicKeySize)
		if err != nil {
			return RetiredKeys{}, bad
		}
		since, err1 := ParseSignedTime(kj.Since)
		until, err2 := ParseSignedTime(kj.Until)
		if err1 != nil || err2 != nil {
			return RetiredKeys{}, bad
		}
		r.Keys = append(r.Keys, RetiredKey{Key: key, Span: Span{Since: since, Until: until}, Forgotten: kj.Forgotten})
	}
	if err := r.check(); err != nil {
		return RetiredKeys{}, err
	}
	if !bytes.Equal(r.Marshal(), b) {
		return RetiredKeys{}, bad
	}
	return r, nil
}

// ParsePins decodes pins.json strictly.
func ParsePins(b []byte) (PinHistory, error) {
	var w pinsJSON
	if err := decodeHist(b, &w, PinsFile); err != nil {
		return PinHistory{}, err
	}
	bad := fmt.Errorf("identity: %s is malformed", PinsFile)
	if w.V != historyVersion || len(w.Pins) > MaxPinSpans {
		return PinHistory{}, bad
	}
	var h PinHistory
	for _, pj := range w.Pins {
		key, err := decodeB64(pj.Key, ed25519.PublicKeySize)
		if err != nil {
			return PinHistory{}, bad
		}
		since, err1 := ParseSignedTime(pj.Since)
		until, err2 := parseUntil(pj.Until)
		if err1 != nil || err2 != nil {
			return PinHistory{}, bad
		}
		h.Pins = append(h.Pins, PinSpan{Instance: pj.Instance, Key: key, Span: Span{Since: since, Until: until}})
	}
	if err := h.check(); err != nil {
		return PinHistory{}, err
	}
	if !bytes.Equal(h.Marshal(), b) {
		return PinHistory{}, bad
	}
	return h, nil
}

// decodeHist decodes one JSON object with no unknown field and nothing
// after it. The error never holds the file's content.
func decodeHist(b []byte, v any, name string) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("identity: %s is malformed", name)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("identity: %s is malformed", name)
	}
	return nil
}

// ReadRetired reads retired.json from the identity directory dir. A
// missing file (or directory) is an empty list.
func ReadRetired(dir string) (RetiredKeys, error) {
	b, err := readPrivate(dir, RetiredFile)
	if errors.Is(err, fs.ErrNotExist) {
		return RetiredKeys{}, nil
	}
	if err != nil {
		return RetiredKeys{}, err
	}
	return ParseRetired(b)
}

// WriteRetired writes retired.json to dir.
func WriteRetired(dir string, r RetiredKeys) error {
	if err := r.check(); err != nil {
		return err
	}
	return writePrivate(dir, RetiredFile, r.Marshal())
}

// ReadPins reads pins.json from the identity directory dir. A missing file
// (or directory) is an empty history.
func ReadPins(dir string) (PinHistory, error) {
	b, err := readPrivate(dir, PinsFile)
	if errors.Is(err, fs.ErrNotExist) {
		return PinHistory{}, nil
	}
	if err != nil {
		return PinHistory{}, err
	}
	return ParsePins(b)
}

// WritePins writes pins.json to dir.
func WritePins(dir string, h PinHistory) error {
	if err := h.check(); err != nil {
		return err
	}
	return writePrivate(dir, PinsFile, h.Marshal())
}

// readPrivate reads dir/name without following a symlink: a regular file
// of this user's, 0600 or tighter, at most maxHistFile bytes, in a checked
// identity directory. A missing directory or file wraps fs.ErrNotExist.
func readPrivate(dir, name string) ([]byte, error) {
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("identity: %w", fs.ErrNotExist)
	}
	if err := checkDir(dir); err != nil {
		return nil, err
	}
	p := filepath.Join(dir, name)
	f, err := os.OpenFile(p, os.O_RDONLY|hostledger.ONoFollow|syscall.O_NONBLOCK, 0)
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
	b, err := io.ReadAll(io.LimitReader(f, maxHistFile+1))
	if err != nil {
		return nil, fmt.Errorf("identity: %w", err)
	}
	if len(b) > maxHistFile {
		return nil, fmt.Errorf("identity: %s is over %d bytes", p, maxHistFile)
	}
	return b, nil
}

// writePrivate replaces dir/name through a 0600 temporary file in dir and a
// rename: a reader sees the old file or the new one, never a torn one.
func writePrivate(dir, name string, b []byte) error {
	if err := checkDir(dir); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, tmpPrefix+"*")
	if err != nil {
		return fmt.Errorf("identity: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	werr := tmp.Chmod(0o600)
	if werr == nil {
		_, werr = tmp.Write(b)
	}
	if werr == nil {
		werr = tmp.Sync()
	}
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return fmt.Errorf("identity: write %s: %w", name, werr)
	}
	if err := os.Rename(tmpName, filepath.Join(dir, name)); err != nil {
		return fmt.Errorf("identity: write %s: %w", name, err)
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
