package rooms

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/stevegeek/lever/internal/ids"
)

// Policy is the config policy beside the rooms: who is an operator or a
// contact (Tier), how a login is named and mentioned (Handle), and the key
// config pins for another instance (Pin). It holds no room: the rooms of
// an instance are its standing set (Standing) and its room records. A
// broker with no rooms (chat is off) keeps its policy, so an operator
// stays one on the page.
type Policy struct {
	operators map[string]bool
	contacts  map[string]bool
	handles   map[string]string // lowercased login -> handle
	pins      map[string]string // Config.Pins
}

// NewPolicy checks the policy part of c and builds it. It refuses what New
// refuses of it: a malformed manager or worker, an agent listed twice, a
// malformed or repeated login, a login that is both operator and contact,
// a contact that lists an agent that is not the manager or a config worker
// (or one twice), a RoomContacts entry that is not a contact, a malformed
// shared server id or pin, and a handle that is malformed, repeated, an
// agent's name or for an unknown login. A hub (NoManager) names no
// manager, workers, contacts or rooms. The rooms themselves are
// Standing's to check.
func NewPolicy(c Config) (*Policy, error) {
	if c.NoManager {
		if err := checkNoManager(c); err != nil {
			return nil, err
		}
	} else if !nameRE.MatchString(c.Manager) {
		return nil, fmt.Errorf("rooms: manager %q must match %s", c.Manager, nameRE)
	}
	p := &Policy{operators: map[string]bool{}, contacts: map[string]bool{}, handles: map[string]string{}, pins: map[string]string{}}
	if c.SharedServer != "" && !ids.ValidInstance(c.SharedServer) {
		return nil, fmt.Errorf("rooms: shared server %q is not an instance id", c.SharedServer)
	}
	for inst, fp := range c.Pins {
		if !ids.ValidInstance(inst) || !hex32RE.MatchString(fp) {
			return nil, fmt.Errorf("rooms: pin of %q must be an instance id and 32 lower-case hex digits", inst)
		}
		p.pins[inst] = fp
	}
	isWorker := map[string]bool{}
	for _, w := range c.Workers {
		if !nameRE.MatchString(w) {
			return nil, fmt.Errorf("rooms: worker %q must match %s", w, nameRE)
		}
		if w == c.Manager || isWorker[w] {
			return nil, fmt.Errorf("rooms: agent %q is listed twice", w)
		}
		isWorker[w] = true
	}
	configAgent := func(name string) bool { return name != "" && (name == c.Manager || isWorker[name]) }
	seen := map[string]bool{}
	addLogin := func(login string) (string, error) {
		l := strings.ToLower(login)
		if !ids.ValidLogin(l) {
			return "", fmt.Errorf("rooms: login %q must be one login: not empty, no whitespace, control or hidden characters, comma, slash or colon", login)
		}
		if seen[l] {
			return "", fmt.Errorf("rooms: login %q is listed twice (logins are compared without case)", login)
		}
		seen[l] = true
		return l, nil
	}
	for _, login := range c.Operators {
		l, err := addLogin(login)
		if err != nil {
			return nil, err
		}
		p.operators[l] = true
	}
	// Sorted so the error for a bad config is the same on every run.
	for _, login := range slices.Sorted(maps.Keys(c.Contacts)) {
		l, err := addLogin(login)
		if err != nil {
			return nil, err
		}
		set := map[string]bool{}
		for _, a := range c.Contacts[login] {
			if !configAgent(a) {
				return nil, fmt.Errorf("rooms: contact %q lists agent %q, which is not the manager or a config worker", login, a)
			}
			if set[a] {
				return nil, fmt.Errorf("rooms: contact %q lists agent %q twice", login, a)
			}
			set[a] = true
		}
		p.contacts[l] = true
	}
	roomContacts := map[string]bool{}
	for _, login := range c.RoomContacts {
		l := strings.ToLower(login)
		if !p.contacts[l] {
			return nil, fmt.Errorf("rooms: room contact %q is not a contact login", login)
		}
		if roomContacts[l] {
			return nil, fmt.Errorf("rooms: room contact %q is listed twice", login)
		}
		roomContacts[l] = true
	}
	owner := map[string]string{} // handle -> login
	for _, login := range slices.Sorted(maps.Keys(c.Handles)) {
		h, l := c.Handles[login], strings.ToLower(login)
		switch {
		case !seen[l]:
			return nil, fmt.Errorf("rooms: handle %q is for %q, which is not a login of this instance", h, login)
		case !nameRE.MatchString(h):
			return nil, fmt.Errorf("rooms: handle %q of %q must match %s", h, login, nameRE)
		case configAgent(h):
			return nil, fmt.Errorf("rooms: handle %q of %q is an agent's name", h, login)
		case owner[h] != "":
			return nil, fmt.Errorf("rooms: handle %q is given to %q and %q", h, owner[h], login)
		case p.handles[l] != "":
			return nil, fmt.Errorf("rooms: login %q has two handles (logins are compared without case)", login)
		}
		owner[h] = login
		p.handles[l] = h
	}
	return p, nil
}

// Tier is the login's tier from config: TierOperator, TierContact or "".
// The broker derives it here, never from a request. A nil Policy has none.
func (p *Policy) Tier(login string) string {
	if p == nil {
		return ""
	}
	l := strings.ToLower(login)
	switch {
	case p.operators[l]:
		return TierOperator
	case p.contacts[l]:
		return TierContact
	}
	return ""
}

// Handle is how a party is named in a room and mentioned: an agent's name,
// or a person's handle from config; "" for a person with no handle, who
// cannot be mentioned.
func (p *Policy) Handle(q Party) string {
	if p == nil {
		return ""
	}
	q = norm(q)
	switch q.Kind {
	case KindAgent:
		return q.Name
	case KindUser:
		return p.handles[q.Name]
	}
	return ""
}

// Pin is the fingerprint config pins for instance (chat.instances).
func (p *Policy) Pin(instance string) (fingerprint string, ok bool) {
	if p == nil {
		return "", false
	}
	fp, ok := p.pins[instance]
	return fp, ok
}
