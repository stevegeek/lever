package broker

// The reader's pins (design 1.5, 5.1): which key of another instance this
// broker trusts. A pin with a card (a hub's chat.serve.instances, or a
// chat.instances entry with a card) gives the key. A chat.instances entry
// with a fingerprint only gives a commitment to one key
// (identity.Fingerprint: the first 128 bits of SHA-256 over the id and the
// key), so the key is resolved here, never guessed:
//
//   - a candidate key comes from pins.json (a key a pin resolved before),
//     or from the instance's own entry in a room record the broker reads;
//   - it is accepted only when its fingerprint equals the pinned one in
//     full, and a low-order key never;
//   - until then the instance is not pinned: its rows are unverified and
//     nothing of it reaches an agent;
//   - a resolved key is written to pins.json (pin history needs the key);
//   - the reason for trust is the pin, never the record: a record only
//     offers a key that the operator's fingerprint already committed to.
//
// The trust is built at start and changes only by a resolution, which adds
// a key and never replaces one. A key rotation needs the identity lock,
// which the broker's process holds for its whole life, so it never runs
// under a running broker: the instance's own key and retired.json are
// read once, at start.

import (
	"bytes"
	"crypto/ed25519"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/stevegeek/lever/internal/identity"
)

// pinSet is the reader's trust with its fingerprint pins resolved.
type pinSet struct {
	cur atomic.Pointer[identity.Trust]
	// fps is every fingerprint-only pin, instance -> 32 hex digits.
	fps map[string]string
	// names is the local name config gives each pinned instance.
	names map[string]string

	mu   sync.Mutex // orders resolutions and the writes of pins.json
	hist identity.PinHistory
	save func(identity.PinHistory) error
	now  func() time.Time
	// note is told of each resolution, for the audit; warn of a key that
	// is refused or a pins.json that cannot be written.
	note func(instance, fingerprint string)
	warn func(line string)
	// resolved counts the resolutions: a record refused before one may
	// verify after it (joinFailure).
	resolved atomic.Uint64
	// startErr is why pins.json could not be written at the start, or nil:
	// newPinSet runs before warn is set, so its caller reports it.
	startErr error
}

// fingerprintHex is a fingerprint as 32 lower-case hex digits, or "".
func fingerprintHex(s string) string {
	s = strings.ToLower(strings.ReplaceAll(s, " ", ""))
	if len(s) != 32 || strings.Trim(s, "0123456789abcdef") != "" {
		return ""
	}
	return s
}

// keyMatches reports whether key is the one fingerprint fp (32 hex digits)
// commits to for instance: a valid, not low-order key whose fingerprint
// equals fp in full.
func keyMatches(instance string, key ed25519.PublicKey, fp string) bool {
	return fp != "" && len(key) == ed25519.PublicKeySize && !identity.LowOrderKey(key) &&
		fingerprintHex(identity.Fingerprint(instance, key)) == fp
}

// newPinSet builds the trust: base (the own key, retired keys) with the
// full pins, and each fingerprint pin whose key pins.json holds. It writes
// pins.json with the pins resolved now (identity.PinHistory.Observe), so a
// pin config dropped or changed closes its span there.
func newPinSet(base identity.Trust, full []identity.Pin, fps, names map[string]string, save func(identity.PinHistory) error, now func() time.Time) *pinSet {
	p := &pinSet{fps: map[string]string{}, names: maps.Clone(names), hist: base.PinHistory, save: save, now: now}
	t := base
	t.Pins = map[string]ed25519.PublicKey{}
	for _, pin := range full {
		t.Pins[pin.ID] = slices.Clone(pin.Key)
	}
	for inst, fp := range fps {
		if _, ok := t.Pins[inst]; ok || inst == t.Self {
			continue
		}
		h := fingerprintHex(fp)
		p.fps[inst] = h
	}
	// The newest key pins.json holds for each fingerprint pin that the
	// fingerprint commits to (at most one key can match), unless another
	// pin holds it already, in id order so the outcome does not depend on
	// the map's.
	for _, inst := range slices.Sorted(maps.Keys(p.fps)) {
		for _, ps := range base.PinHistory.Pins {
			if ps.Instance == inst && keyMatches(inst, ps.Key, p.fps[inst]) && keyTaken(t, inst, ps.Key) == "" {
				t.Pins[inst] = slices.Clone(ps.Key)
			}
		}
	}
	p.cur.Store(&t)
	p.startErr = p.observe(now())
	return p
}

// keyTaken is who already holds key in t other than instance ("this
// instance", or "instance <id>"), or "": two pins never share a key
// (identity.CheckPins), and no pin is this instance's own key. A
// fingerprint commits to an id and a key, so another instance can pin
// itself to a key it does not hold; it would sign nothing with it, but
// the pin history would refuse every later write (S6 of the W9 review).
func keyTaken(t identity.Trust, instance string, key ed25519.PublicKey) string {
	if bytes.Equal(key, t.SelfKey) {
		return "this instance"
	}
	for id, k := range t.Pins {
		if id != instance && bytes.Equal(k, key) {
			return "instance " + id
		}
	}
	return ""
}

// observe records the pins resolved now in pins.json. A pin not resolved
// yet is left out: its earlier span closes, which only makes its old rows
// past, never current. It returns why pins.json was not written.
func (p *pinSet) observe(now time.Time) error {
	t := p.trust()
	cur := make([]identity.Pin, 0, len(t.Pins))
	for _, id := range slices.Sorted(maps.Keys(t.Pins)) {
		cur = append(cur, identity.Pin{ID: id, Key: t.Pins[id]})
	}
	h, err := p.hist.Observe(now, cur)
	if err != nil {
		return err
	}
	p.hist = h
	t.PinHistory = h
	p.cur.Store(&t)
	if p.save != nil {
		return p.save(h)
	}
	return nil
}

// trust is the trust now: a copy whose maps the caller must not change.
func (p *pinSet) trust() identity.Trust { return *p.cur.Load() }

// pinned reports whether instance is pinned by config, resolved or not.
func (p *pinSet) pinned(instance string) bool {
	if _, ok := p.fps[instance]; ok {
		return true
	}
	_, ok := p.trust().Pins[instance]
	return ok
}

// unresolved reports a fingerprint pin whose key has not been seen yet.
func (p *pinSet) unresolved(instance string) bool {
	if _, ok := p.fps[instance]; !ok {
		return false
	}
	_, ok := p.trust().Pins[instance]
	return !ok
}

// all is every instance config pins, sorted.
func (p *pinSet) all() []string {
	set := map[string]bool{}
	for id := range p.trust().Pins {
		set[id] = true
	}
	for id := range p.fps {
		set[id] = true
	}
	return slices.Sorted(maps.Keys(set))
}

// learn offers key as instance's key, taken from instance's own entry in a
// record. It is accepted only for a fingerprint pin not resolved yet whose
// fingerprint commits to key in full; it then joins the trust and
// pins.json. It reports whether instance's pin is key now.
func (p *pinSet) learn(instance string, key ed25519.PublicKey) bool {
	if have, ok := p.trust().Pins[instance]; ok {
		return bytes.Equal(have, key)
	}
	fp, ok := p.fps[instance]
	if !ok || !keyMatches(instance, key, fp) {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	t := p.trust()
	if have, ok := t.Pins[instance]; ok {
		return bytes.Equal(have, key)
	}
	if who := keyTaken(t, instance, key); who != "" {
		if p.warn != nil {
			p.warn("chat pins: instance " + instance + " has a fingerprint pin that commits to the key of " + who + "; not pinned")
		}
		return false
	}
	pins := maps.Clone(t.Pins)
	pins[instance] = slices.Clone(key)
	t.Pins = pins
	p.cur.Store(&t)
	p.resolved.Add(1)
	if err := p.observe(p.now()); err != nil && p.warn != nil {
		p.warn("chat pins: " + identity.PinsFile + " not written after the key of instance " + instance + " was resolved: " + err.Error())
	}
	if p.note != nil {
		p.note(instance, fp)
	}
	return true
}

// learnFrom offers the open key of every entry of rec for a fingerprint pin
// not resolved yet (learn). rec has passed identity.ParseRecord; it need
// not have been verified, since only the fingerprint decides.
func (p *pinSet) learnFrom(rec *identity.Record) {
	for _, m := range rec.Members {
		if _, pending := p.fps[m.Instance]; !pending {
			continue
		}
		if _, done := p.trust().Pins[m.Instance]; done {
			continue
		}
		if k := m.OpenKey(); k != nil {
			p.learn(m.Instance, k)
		}
	}
}

// name is the local name config gives instance, or its id's digits: never
// the other instance's own word.
func (p *pinSet) name(instance string) string {
	if n := p.names[instance]; n != "" {
		return n
	}
	return instanceDigits(instance)
}
