// Package ids builds and validates every id that crosses an instance
// boundary: the instance UUID, agent and person names, party strings,
// message ids and room ids. No other code splits or builds one.
//
// Forms (instance is a lower-case version 4 UUID):
//
//	instance   8c1f0a52-3b7e-4c19-9a55-0d2f6b7e41aa
//	agent      <instance>/<slug>              slug: config's name rule
//	person     <instance>/<login>             login: lower case, split at the first "/"
//	party      agent:<agent> | user:<person> | system:<instance>
//	message    <instance>.<32 hex>
//	room       <owner instance>.r<32 hex>
//
// Every check is anchored and every length fixed or bounded, so an id with
// a path separator, a second UUID, odd case or a hidden character is refused
// before it reaches a path, a URL, a signature or a comparison. Agent names
// use "/" and ids use ".", so an id can sit in a URL path.
//
// Constructors return "" for input that would not validate, so a caller
// that forgets to check builds nothing that parses.
package ids

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// instanceLen is the length of a UUID in its canonical text form.
const instanceLen = 36

var (
	instanceRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	slugRE     = regexp.MustCompile(SlugPattern)
	hex32      = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// SlugPattern is an agent's local name: config's nameRE (config/validate.go).
// A config test pins that the two patterns are the same string.
const SlugPattern = `^[a-z0-9][a-z0-9-]{0,62}$`

// MaxLogin bounds a login in a person id (an email address is at most 254).
const MaxLogin = 254

// NewInstance returns a fresh random version 4 UUID, lower case.
func NewInstance() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("ids: instance: %w", err)
	}
	b[6] = b[6]&0x0f | 0x40 // version 4
	b[8] = b[8]&0x3f | 0x80 // RFC 4122 variant
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32], nil
}

// ValidInstance reports whether s is a lower-case version 4 UUID.
func ValidInstance(s string) bool { return len(s) == instanceLen && instanceRE.MatchString(s) }

// ValidSlug reports whether s is an agent's local name.
func ValidSlug(s string) bool { return slugRE.MatchString(s) }

// Agent is "<instance>/<slug>", or "" when either part is invalid.
func Agent(instance, slug string) string {
	if !ValidInstance(instance) || !ValidSlug(slug) {
		return ""
	}
	return instance + "/" + slug
}

// SplitAgent splits an agent name into its instance and slug.
func SplitAgent(s string) (instance, slug string, ok bool) {
	instance, slug, ok = splitInstance(s, "/")
	if !ok || !ValidSlug(slug) {
		return "", "", false
	}
	return instance, slug, true
}

// ValidLogin reports whether l can be the login part of a person id: lower
// case, valid UTF-8, at most MaxLogin bytes, and no "/", ":", ",", space,
// control character, line or paragraph separator, hidden character or
// zero-width joiner. Config
// applies the full login rule; this keeps a separator out of every id and
// out of a signed byte string.
func ValidLogin(l string) bool {
	if l == "" || len(l) > MaxLogin || !utf8.ValidString(l) || strings.ToLower(l) != l {
		return false
	}
	for _, r := range l {
		switch {
		case r == '/', r == ':', r == ',', r == 0x200C, r == 0x200D:
			return false
		case unicode.IsSpace(r), unicode.IsControl(r), Hidden(r):
			return false
		}
	}
	return true
}

// Person is "<instance>/<login>" with the login lower-cased, or "" when
// either part is invalid. It lower-cases because lever treats a login (an
// email address) without case: config refuses two allowed_users entries
// that differ only by case, so Alice@x and alice@x are one person, and one
// person must have one id and sign one byte string.
func Person(instance, login string) string {
	if !utf8.ValidString(login) { // ToLower would turn invalid bytes into U+FFFD
		return ""
	}
	login = strings.ToLower(login)
	if !ValidInstance(instance) || !ValidLogin(login) {
		return ""
	}
	return instance + "/" + login
}

// SplitPerson splits a person name at the first "/" into its instance and
// login.
func SplitPerson(s string) (instance, login string, ok bool) {
	instance, login, ok = splitInstance(s, "/")
	if !ok || !ValidLogin(login) {
		return "", "", false
	}
	return instance, login, true
}

// Party kinds.
const (
	KindAgent  = "agent"
	KindUser   = "user"
	KindSystem = "system"
)

// Party is a parsed party string. Name is the slug of an agent or the login
// of a person, and "" for system.
type Party struct {
	Kind     string
	Instance string
	Name     string
}

// String is the party string: "agent:<instance>/<slug>",
// "user:<instance>/<login>" or "system:<instance>". It is "" for a Party
// that would not parse.
func (p Party) String() string {
	var s string
	switch p.Kind {
	case KindAgent:
		if a := Agent(p.Instance, p.Name); a != "" {
			s = KindAgent + ":" + a
		}
	case KindUser:
		if p.Name == strings.ToLower(p.Name) {
			if u := Person(p.Instance, p.Name); u != "" {
				s = KindUser + ":" + u
			}
		}
	case KindSystem:
		if ValidInstance(p.Instance) && p.Name == "" {
			s = KindSystem + ":" + p.Instance
		}
	}
	return s
}

// ParseParty parses a party string. A party string holds no comma, newline
// or control character, so a comma-joined list of them is not ambiguous.
func ParseParty(s string) (Party, bool) {
	kind, rest, ok := strings.Cut(s, ":")
	if !ok {
		return Party{}, false
	}
	switch kind {
	case KindAgent:
		if inst, slug, ok := SplitAgent(rest); ok {
			return Party{Kind: KindAgent, Instance: inst, Name: slug}, true
		}
	case KindUser:
		if inst, login, ok := SplitPerson(rest); ok {
			return Party{Kind: KindUser, Instance: inst, Name: login}, true
		}
	case KindSystem:
		if ValidInstance(rest) {
			return Party{Kind: KindSystem, Instance: rest}, true
		}
	}
	return Party{}, false
}

// NewMessage returns a fresh message id of instance: "<instance>.<32 hex>",
// the hex random.
func NewMessage(instance string) (string, error) {
	if !ValidInstance(instance) {
		return "", fmt.Errorf("ids: message: invalid instance %q", instance)
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("ids: message: %w", err)
	}
	return instance + "." + hex.EncodeToString(b[:]), nil
}

// keyDomain separates a message key's hash from every other use of sha256
// here.
const keyDomain = "lever-msg-key-v1\n"

// keyTag is the 16 hex digits that tie a message id to the key it was
// posted under: the sender's party string, the room id and the key.
func keyTag(sender, room, key string) string {
	sum := sha256.Sum256([]byte(keyDomain + sender + "\n" + room + "\n" + key))
	return hex.EncodeToString(sum[:8])
}

// NewKeyedMessage is NewMessage for a message sender posts in room under
// key: the last 16 hex digits of the id are keyTag, the rest random. The id
// is signed and the key is not, so PostedUnder tells whether a stored
// message was posted under the key a server names for it.
func NewKeyedMessage(instance, sender, room, key string) (string, error) {
	id, err := NewMessage(instance)
	if err != nil {
		return "", err
	}
	return id[:len(id)-16] + keyTag(sender, room, key), nil
}

// PostedUnder reports whether the message id was made by NewKeyedMessage
// for this sender, room and key.
func PostedUnder(id, sender, room, key string) bool {
	return ValidMessage(id) && strings.HasSuffix(id, keyTag(sender, room, key))
}

// importDomain separates an imported row's id hash from every other use of
// sha256 here.
const importDomain = "lever-import-id-v1\n"

// ImportedMessage is the message id of a row the upgrade imports from the
// hub's history: "<instance>.<32 hex>", the hex the first 16 bytes of
// sha256 over the room id and the row's id at the source. The same row
// gets the same id on every run, so an import that stopped half way is run
// again without a second copy of any row. It is "" for an invalid instance
// or room, or an empty source.
func ImportedMessage(instance, room, source string) string {
	if !ValidInstance(instance) || !ValidRoom(room) || source == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(importDomain + room + "\n" + source))
	return instance + "." + hex.EncodeToString(sum[:16])
}

// MessageInstance returns the instance a message id carries.
func MessageInstance(id string) (string, bool) {
	inst, tail, ok := splitInstance(id, ".")
	if !ok || !hex32.MatchString(tail) {
		return "", false
	}
	return inst, true
}

// ValidMessage reports whether id is a message id.
func ValidMessage(id string) bool { _, ok := MessageInstance(id); return ok }

// roomDomain separates a room id's hash from every other use of sha256 here.
const roomDomain = "lever-room-v1\n"

// Room is the id of the room whose local form is key (a slot of a standing
// room, see DirectSlot; earlier: "dm:<agent>:<login>", "agent:<name>",
// "room:<name>" or "page:<32 hex>"), owned by owner:
// "<owner>.r" and the first 16 bytes of sha256("lever-room-v1\n" + key) in
// hex. It is derived, not stored, and no login appears in it. It is "" for
// an invalid owner or an empty key.
func Room(owner, key string) string {
	if !ValidInstance(owner) || key == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(roomDomain + key))
	return owner + ".r" + hex.EncodeToString(sum[:16])
}

// Slots of the standing rooms: the keys Room hashes for the rooms config
// wants. Each part is validated and none may hold a "/", so a slot splits
// one way only; ":" never appears, so no slot equals an earlier key form
// ("dm:...", "agent:...", "room:...", "page:..."), and no slot id equals an
// earlier room id. Each returns "" for a part that would not validate.
const (
	SlotDirect = "direct/" // direct/<agent>/<login>: an agent and one person of this instance
	SlotAgents = "agents/" // agents/<worker>: the manager and one worker
	SlotNamed  = "named/"  // named/<name>: a rooms[] entry
	SlotRemote = "remote/" // remote/<agent>/<instance>: an agent and the operators of a pinned instance
	SlotPage   = "page/"   // page/<32 hex>: a room an operator made on the page, the hex drawn at random
)

// DirectSlot is "direct/<agent>/<login>", the login lower-cased.
func DirectSlot(agent, login string) string {
	if !utf8.ValidString(login) {
		return ""
	}
	login = strings.ToLower(login)
	if !ValidSlug(agent) || !ValidLogin(login) {
		return ""
	}
	return SlotDirect + agent + "/" + login
}

// AgentsSlot is "agents/<worker>".
func AgentsSlot(worker string) string {
	if !ValidSlug(worker) {
		return ""
	}
	return SlotAgents + worker
}

// NamedSlot is "named/<name>"; a room's name follows the slug rule.
func NamedSlot(name string) string {
	if !ValidSlug(name) {
		return ""
	}
	return SlotNamed + name
}

// RemoteSlot is "remote/<agent>/<instance>": the agent is this instance's,
// the instance the pinned one whose operators it talks to.
func RemoteSlot(agent, instance string) string {
	if !ValidSlug(agent) || !ValidInstance(instance) {
		return ""
	}
	return SlotRemote + agent + "/" + instance
}

// PageSlot is "page/<32 hex>": a room made on the page, the hex 128 random
// bits the caller drew (never reused).
func PageSlot(random string) string {
	if !hex32.MatchString(random) {
		return ""
	}
	return SlotPage + random
}

// RoomOwner returns the instance that owns a room id.
func RoomOwner(id string) (string, bool) {
	inst, tail, ok := splitInstance(id, ".r")
	if !ok || !hex32.MatchString(tail) {
		return "", false
	}
	return inst, true
}

// ValidRoom reports whether id is a room id.
func ValidRoom(id string) bool { _, ok := RoomOwner(id); return ok }

// splitInstance splits s into a leading UUID and what follows sep.
func splitInstance(s, sep string) (instance, rest string, ok bool) {
	if len(s) < instanceLen+len(sep) || s[instanceLen:instanceLen+len(sep)] != sep {
		return "", "", false
	}
	instance = s[:instanceLen]
	if !ValidInstance(instance) {
		return "", "", false
	}
	return instance, s[instanceLen+len(sep):], true
}

// Hidden reports a character that shows nothing: a format character (Cf:
// zero-width spaces, bidirectional controls, the BOM, tag characters), a
// line or paragraph separator, or a Hangul filler. The zero-width joiner and
// non-joiner are allowed: emoji and some scripts need them. It is the rule
// msgstore applies to chat text.
func Hidden(r rune) bool {
	switch {
	case r == 0x200C, r == 0x200D:
		return false
	case unicode.Is(unicode.Cf, r),
		r == 0x2028, r == 0x2029,
		r == 0x115F, r == 0x1160, r == 0x3164, r == 0xFFA0:
		return true
	}
	return false
}
