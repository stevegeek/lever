package chatserver

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/stevegeek/lever/internal/fsutil"
	"github.com/stevegeek/lever/internal/identity"
)

// The registry is who a central server serves, and it can change while the
// server runs. Three sets:
//
//   - approved instances: the pins in chat-server.yaml (fixed, never revoked at
//     runtime) and the ones the operator approved;
//   - pending requests: an instance the server does not know that connected
//     (requests: true) and sent its identity card. It can read and post nothing
//     until the operator approves it after comparing its fingerprint with the
//     one its operator sent by another channel;
//   - refused keys: refused or revoked instances, kept so they do not queue
//     again until the operator forgets them.
//
// The registry file is <state>/registry.json (0600, atomic writes). Cards in
// it are the cards as they were received, parsed again at every load.

// Bounds on the registry.
const (
	// MaxInstances is how many instances one server serves (pins and
	// approved together); it is also the bound the store cache is shared by.
	MaxInstances = 64
	// MaxPending bounds the unanswered requests.
	MaxPending = 64
	// PendingTTL is how long an unanswered request is kept.
	PendingTTL = 7 * 24 * time.Hour
	// MaxRefused bounds the refused keys kept.
	MaxRefused = 256
	// MaxPendingPerAddr bounds the requests one address group may hold: past
	// it, its oldest request makes room for the new one, so one host cannot
	// fill the list.
	MaxPendingPerAddr = 4
	// refreshEvery is the least time between two writes for the same unchanged
	// request: a client asking again every few seconds costs no disk.
	refreshEvery = time.Minute
	// registryFile is the registry's file name in the state directory.
	registryFile = "registry.json"
)

// States of a key, as the registry reports them.
const (
	StateApproved = "approved"
	StatePending  = "pending"
	StateRefused  = "refused"
	StateRevoked  = "revoked"
	StateUnknown  = "unknown"
)

// Errors of registry operations.
var (
	ErrRegistryFull = errors.New("chatserver: the server holds as many requests as it keeps")
	ErrNoRequest    = errors.New("chatserver: no pending request from that instance")
	ErrNoInstance   = errors.New("chatserver: no approved instance by that id")
	ErrPinned       = errors.New("chatserver: that instance is pinned in chat-server.yaml; remove the pin there")
	ErrFingerprint  = errors.New("chatserver: the fingerprint is not the one of the request")
	ErrCardClaim    = errors.New("chatserver: the card does not match the connection or another instance holds its id or key")
)

// Pending is one request, as the operator sees it.
type Pending struct {
	ID          string
	Name        string
	Description string
	Fingerprint string
	First, Last time.Time
	Addr        string
}

// Member is one approved instance, as the operator sees it.
type Member struct {
	ID          string
	Name        string
	Description string
	Fingerprint string
	Pinned      bool // pinned in chat-server.yaml, so not revocable here
	At          time.Time
}

type record struct {
	Card  json.RawMessage `json:"card,omitempty"`
	ID    string          `json:"id,omitempty"`  // refused only
	Key   string          `json:"key,omitempty"` // refused only
	State string          `json:"state,omitempty"`
	At    time.Time       `json:"at"`
	Last  time.Time       `json:"last,omitempty"`
	Addr  string          `json:"addr,omitempty"`
}

type registryFileJSON struct {
	V        int      `json:"v"`
	Approved []record `json:"approved"`
	Pending  []record `json:"pending"`
	Refused  []record `json:"refused"`
}

// Registry is safe for concurrent use.
type Registry struct {
	mu     sync.RWMutex
	path   string
	static []identity.Pin
	now    func() time.Time

	approved []entry
	pending  []entry
	refused  []record

	// snap is the pins served now, read by every handshake without waiting
	// for a write to the registry file.
	snap atomic.Pointer[[]identity.Pin]
	// canServe, when set, refuses a pin the server could not serve (a store
	// of that id bound to another key).
	canServe func(identity.Pin) error
}

type entry struct {
	card identity.Card
	rec  record
}

// openRegistry reads the registry in dir and joins the static pins.
func openRegistry(dir string, static []identity.Pin, now func() time.Time) (*Registry, error) {
	r := &Registry{path: dir + "/" + registryFile, static: slices.Clone(static), now: now}
	b, err := fsutil.ReadRegularFile(r.path, 4<<20)
	switch {
	case errors.Is(err, os.ErrNotExist):
		r.publishLocked()
		return r, nil
	case err != nil:
		return nil, fmt.Errorf("chatserver: the registry: %w", err)
	}
	var f registryFileJSON
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil || f.V != 1 {
		return nil, fmt.Errorf("chatserver: the registry file %s is not one this server wrote", r.path)
	}
	load := func(recs []record) ([]entry, error) {
		out := make([]entry, 0, len(recs))
		for _, rec := range recs {
			c, err := identity.ParseCard(rec.Card)
			if err != nil || c.Kind != identity.KindInstance {
				return nil, fmt.Errorf("chatserver: the registry holds a card that does not parse: %w", err)
			}
			out = append(out, entry{card: c, rec: rec})
		}
		return out, nil
	}
	if r.approved, err = load(f.Approved); err != nil {
		return nil, err
	}
	if r.pending, err = load(f.Pending); err != nil {
		return nil, err
	}
	r.refused = f.Refused
	if len(r.approved) > MaxInstances || len(r.pending) > MaxPending || len(r.refused) > MaxRefused {
		return nil, fmt.Errorf("chatserver: the registry file %s holds more than the server keeps", r.path)
	}
	for _, x := range r.refused {
		if _, err := base64.StdEncoding.DecodeString(x.Key); err != nil || (x.State != StateRefused && x.State != StateRevoked) {
			return nil, fmt.Errorf("chatserver: the registry file %s holds a refused key it cannot read", r.path)
		}
	}
	if err := identity.CheckPins(r.pinsLocked()); err != nil {
		return nil, fmt.Errorf("chatserver: the registry and the pins disagree: %w", err)
	}
	// A request that is now a pin or an approved instance (a pin added since)
	// is answered: it is dropped, and so are two that name one id or key.
	served := r.pinsLocked()
	seenID, seenKey := map[string]bool{}, map[string]bool{}
	r.pending = slices.DeleteFunc(r.pending, func(e entry) bool {
		_, isPin := identity.PinByKey(served, e.card.PublicKey())
		idTaken := slices.ContainsFunc(served, func(p identity.Pin) bool { return p.ID == e.card.ID })
		dup := seenID[e.card.ID] || seenKey[string(e.card.PublicKey())]
		seenID[e.card.ID], seenKey[string(e.card.PublicKey())] = true, true
		return isPin || idTaken || dup
	})
	r.publishLocked()
	return r, nil
}

// publishLocked makes the pins served now visible to Pins.
func (r *Registry) publishLocked() {
	p := r.pinsLocked()
	r.snap.Store(&p)
}

func (r *Registry) pinsLocked() []identity.Pin {
	out := slices.Clone(r.static)
	for _, e := range r.approved {
		out = append(out, e.card.Pin())
	}
	return out
}

// Pins is every instance the server serves now. It never waits for a write
// of the registry file.
func (r *Registry) Pins() []identity.Pin {
	if p := r.snap.Load(); p != nil {
		return *p
	}
	return nil
}

// State is what the registry knows of key.
func (r *Registry) State(key ed25519.PublicKey) string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if _, ok := identity.PinByKey(r.pinsLocked(), key); ok {
		return StateApproved
	}
	for _, e := range r.pending {
		if e.card.PublicKey().Equal(key) {
			return StatePending
		}
	}
	enc := base64.StdEncoding.EncodeToString(key)
	for _, x := range r.refused {
		if x.Key == enc {
			return x.State
		}
	}
	return StateUnknown
}

func (r *Registry) save() error {
	f := registryFileJSON{V: 1, Approved: []record{}, Pending: []record{}, Refused: r.refused}
	if f.Refused == nil {
		f.Refused = []record{}
	}
	for _, e := range r.approved {
		f.Approved = append(f.Approved, e.rec)
	}
	for _, e := range r.pending {
		f.Pending = append(f.Pending, e.rec)
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(r.path, append(b, '\n'), 0o600)
}

func (r *Registry) expireLocked() {
	cut := r.now().Add(-PendingTTL)
	r.pending = slices.DeleteFunc(r.pending, func(e entry) bool { return e.rec.Last.Before(cut) })
}

// Request records a connection request from the holder of key, which sent
// card (raw, as received). It returns the key's state after it: approved
// (nothing recorded), refused or revoked (nothing recorded), or pending.
// The card must be an instance card whose key is the connection's, and
// neither its id nor its key may belong to another instance or request.
func (r *Registry) Request(raw []byte, key ed25519.PublicKey, addr string) (string, identity.Card, error) {
	card, err := identity.ParseCard(raw)
	if err != nil || card.Kind != identity.KindInstance || !card.PublicKey().Equal(key) {
		return "", identity.Card{}, ErrCardClaim
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.expireLocked()
	if _, ok := identity.PinByKey(r.pinsLocked(), key); ok {
		return StateApproved, card, nil
	}
	enc := base64.StdEncoding.EncodeToString(key)
	for _, x := range r.refused {
		if x.Key == enc {
			return x.State, card, nil
		}
	}
	for i, e := range r.pending {
		if e.card.PublicKey().Equal(key) {
			// The same key again: the card may have changed its text, never its id.
			if e.card.ID != card.ID {
				return "", card, ErrCardClaim
			}
			// The same card again, soon: nothing to write.
			if bytes.Equal(e.rec.Card, raw) && r.now().Sub(e.rec.Last) < refreshEvery {
				return StatePending, card, nil
			}
			prev := r.pending[i]
			r.pending[i] = entry{card: card, rec: record{Card: slices.Clone(raw), At: e.rec.At, Last: r.now(), Addr: addr}}
			if err := r.save(); err != nil {
				r.pending[i] = prev
				return "", card, err
			}
			return StatePending, card, nil
		}
	}
	// A new key may not take the id or the key of an instance or a request.
	for _, p := range r.pinsLocked() {
		if p.ID == card.ID {
			return "", card, ErrCardClaim
		}
	}
	for _, e := range r.pending {
		if e.card.ID == card.ID {
			return "", card, ErrCardClaim
		}
	}
	if identity.LowOrderKey(key) {
		return "", card, ErrCardClaim
	}
	if r.canServe != nil {
		if err := r.canServe(card.Pin()); err != nil {
			return "", card, ErrCardClaim
		}
	}
	prev := slices.Clone(r.pending)
	// One address holds a few requests: past that its oldest makes room.
	mine := 0
	oldest := -1
	for i, e := range r.pending {
		if e.rec.Addr == addr {
			mine++
			if oldest < 0 {
				oldest = i
			}
		}
	}
	if mine >= MaxPendingPerAddr && oldest >= 0 {
		r.pending = slices.Delete(r.pending, oldest, oldest+1)
	}
	if len(r.pending) >= MaxPending {
		r.pending = prev
		return "", card, ErrRegistryFull
	}
	now := r.now()
	r.pending = append(r.pending, entry{card: card, rec: record{Card: slices.Clone(raw), At: now, Last: now, Addr: addr}})
	if err := r.save(); err != nil {
		r.pending = prev
		return "", card, err
	}
	return StatePending, card, nil
}

// Pending lists the requests, oldest first.
func (r *Registry) Pending() []Pending {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.expireLocked()
	out := make([]Pending, 0, len(r.pending))
	for _, e := range r.pending {
		out = append(out, Pending{ID: e.card.ID, Name: e.card.Name, Description: e.card.Description,
			Fingerprint: e.card.Fingerprint(), First: e.rec.At, Last: e.rec.Last, Addr: e.rec.Addr})
	}
	return out
}

// pendingCards are the cards of the requests.
func (r *Registry) pendingCards() []identity.Card {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]identity.Card, 0, len(r.pending))
	for _, e := range r.pending {
		out = append(out, e.card)
	}
	return out
}

// Refused is the keys refused or revoked, newest last.
func (r *Registry) Refused() []record {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.Clone(r.refused)
}

// Members lists the instances served: the pinned ones, then the approved.
func (r *Registry) Members() []Member {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []Member
	for _, p := range r.static {
		out = append(out, Member{ID: p.ID, Fingerprint: p.Fingerprint(), Pinned: true})
	}
	for _, e := range r.approved {
		out = append(out, Member{ID: e.card.ID, Name: e.card.Name, Description: e.card.Description,
			Fingerprint: e.card.Fingerprint(), At: e.rec.At})
	}
	return out
}

// Approve moves the request of instance id to the approved instances. The
// operator types the fingerprint they compared, so an approval is of the key
// they looked at, not of an id that another request could have taken.
func (r *Registry) Approve(id, fingerprint string) (identity.Pin, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.expireLocked()
	i := slices.IndexFunc(r.pending, func(e entry) bool { return e.card.ID == id })
	if i < 0 {
		return identity.Pin{}, ErrNoRequest
	}
	e := r.pending[i]
	if normalizeFingerprint(fingerprint) != normalizeFingerprint(e.card.Fingerprint()) {
		return identity.Pin{}, ErrFingerprint
	}
	if len(r.pinsLocked()) >= MaxInstances {
		return identity.Pin{}, fmt.Errorf("chatserver: the server serves as many instances as it may (%d)", MaxInstances)
	}
	next := slices.Delete(slices.Clone(r.pending), i, i+1)
	prevP, prevA := r.pending, r.approved
	e.rec.At = r.now()
	r.pending, r.approved = next, append(slices.Clone(r.approved), e)
	// The new set must still be a set of distinct ids and keys (a pin added
	// since the request was made may have taken either).
	if err := identity.CheckPins(r.pinsLocked()); err != nil {
		r.pending, r.approved = prevP, prevA
		return identity.Pin{}, ErrCardClaim
	}
	if err := r.save(); err != nil {
		r.pending, r.approved = prevP, prevA
		return identity.Pin{}, err
	}
	r.publishLocked()
	return e.card.Pin(), nil
}

// unapprove puts an instance Approve served back among the requests, for a
// caller that could not serve it after all.
func (r *Registry) unapprove(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	i := slices.IndexFunc(r.approved, func(e entry) bool { return e.card.ID == id })
	if i < 0 {
		return
	}
	e := r.approved[i]
	r.approved = slices.Delete(slices.Clone(r.approved), i, i+1)
	r.pending = append(slices.Clone(r.pending), e)
	_ = r.save()
	r.publishLocked()
}

// Refuse drops the request of instance id and remembers its key as refused.
func (r *Registry) Refuse(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	i := slices.IndexFunc(r.pending, func(e entry) bool { return e.card.ID == id })
	if i < 0 {
		return ErrNoRequest
	}
	e := r.pending[i]
	prevP, prevR := r.pending, r.refused
	r.pending = slices.Delete(slices.Clone(r.pending), i, i+1)
	r.rememberLocked(e.card, StateRefused)
	if err := r.save(); err != nil {
		r.pending, r.refused = prevP, prevR
		return err
	}
	return nil
}

// Revoke removes an approved instance and remembers its key as revoked. A
// pinned instance is not the registry's to remove.
func (r *Registry) Revoke(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range r.static {
		if p.ID == id {
			return ErrPinned
		}
	}
	i := slices.IndexFunc(r.approved, func(e entry) bool { return e.card.ID == id })
	if i < 0 {
		return ErrNoInstance
	}
	e := r.approved[i]
	prevA, prevR := r.approved, r.refused
	r.approved = slices.Delete(slices.Clone(r.approved), i, i+1)
	r.rememberLocked(e.card, StateRevoked)
	if err := r.save(); err != nil {
		r.approved, r.refused = prevA, prevR
		return err
	}
	r.publishLocked()
	return nil
}

// Forget removes a refused or revoked key, so the instance may ask again.
func (r *Registry) Forget(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	i := slices.IndexFunc(r.refused, func(x record) bool { return x.ID == id })
	if i < 0 {
		return ErrNoInstance
	}
	prev := r.refused
	r.refused = slices.Delete(slices.Clone(r.refused), i, i+1)
	if err := r.save(); err != nil {
		r.refused = prev
		return err
	}
	return nil
}

func (r *Registry) rememberLocked(c identity.Card, state string) {
	enc := base64.StdEncoding.EncodeToString(c.PublicKey())
	r.refused = slices.DeleteFunc(r.refused, func(x record) bool { return x.Key == enc })
	r.refused = append(slices.Clone(r.refused), record{ID: c.ID, Key: enc, State: state, At: r.now()})
	// Past the bound the oldest refused key goes first, then the oldest
	// revoked one: a flood of refusals does not make a revoked key forgotten.
	for len(r.refused) > MaxRefused {
		i := slices.IndexFunc(r.refused, func(x record) bool { return x.State == StateRefused })
		if i < 0 {
			i = 0
		}
		r.refused = slices.Delete(r.refused, i, i+1)
	}
}

// normalizeFingerprint compares what an operator typed with a fingerprint:
// case and spaces do not matter.
func normalizeFingerprint(s string) string {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '-':
		case c >= 'A' && c <= 'F':
			out = append(out, c+'a'-'A')
		default:
			out = append(out, c)
		}
	}
	return string(out)
}
