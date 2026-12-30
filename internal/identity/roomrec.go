package identity

// A room record names a room's member instances and, under each, its keys,
// agents and people, each with the time span of its membership. The room's
// owner (the instance whose UUID starts the room id) signs it with its
// instance key. This file is the record's wire form, its signed bytes and
// the verification rules; it holds no state and reads no file: every key a
// rule needs is an argument (Trust).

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
	"regexp"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/stevegeek/lever/internal/ids"
)

// roomRecDomain starts a record's signed bytes. It is distinct from every
// other signed or hashed domain (lever-msg-v1, lever-msg-v2, lever-import-v1,
// lever-card-v1, and the room id hash lever-room-v1).
const roomRecDomain = "lever-roomrec-v1\n"

// RecordVersion is the only record version.
const RecordVersion = 1

// Bounds of a record.
const (
	MaxRecordBytes    = 16 << 10 // the whole JSON form
	MaxRev            = 1 << 62  // a higher rev is refused; the id is then closed
	MaxEntries        = 16       // member entries, open or closed
	MaxOpenInstances  = 8        // entries with an open instance span
	MaxKeySpans       = 4        // key spans per entry
	MaxPartySpans     = 128      // agent and people spans of all entries
	MaxOpenPartySpans = 64       // of which open
	MaxRoomNameBytes  = 64
)

// Times of the record rules.
const (
	// RecordSkew is how far a record's time may be ahead of the verifier's
	// clock (rule 7; the broker's sharedMaxSkew).
	RecordSkew = 10 * time.Minute
	// RecordMaxAge is how old another owner's record may be at a reader
	// (rule 9).
	RecordMaxAge = 72 * time.Hour
	// RecordResign is how often an owner signs a new rev of a room with
	// another member instance, so readers never see it stale.
	RecordResign = 24 * time.Hour
)

// roomNameRE is a record's name: empty, or the characters config allows in
// a room's name, at most MaxRoomNameBytes.
var roomNameRE = regexp.MustCompile(`^(?:[a-z0-9][a-z0-9-]{0,63})?$`)

// ErrRecord wraps every reason a record is refused.
var ErrRecord = errors.New("room record refused")

// ErrEqualRev marks a record at the floor's rev with other content (rule
// 8). The caller counts it; errors.Is matches it and ErrRecord.
var ErrEqualRev = errors.New("room record: equal rev with other content")

// RecordError is a refusal, with the number of the record rule that
// refused it. The rules, checked in this order:
//
//  1. shape and bounds: size, version, counts, encodings, names;
//  2. canonical form: field order, entry order, spans that fit;
//  3. a valid room id whose owner has an open entry and open key;
//  4. the owner is pinned here and the signature verifies with its key;
//  5. the owner's open key is that key;
//  6. every open key of an entry is that instance's pin (or own key);
//  7. the record's time is not ahead of the verifier's clock;
//  8. rev and cut never move back past the last verified record;
//  9. at a reader, another owner's record is not stale.
type RecordError struct {
	Rule     int
	Reason   string
	equalRev bool
}

func (e *RecordError) Error() string {
	return fmt.Sprintf("room record refused (rule %d): %s", e.Rule, e.Reason)
}

// Is matches ErrRecord, and ErrEqualRev for an equal-rev refusal.
func (e *RecordError) Is(target error) bool {
	return target == ErrRecord || (e.equalRev && target == ErrEqualRev)
}

func refuse(rule int, format string, a ...any) error {
	return &RecordError{Rule: rule, Reason: fmt.Sprintf(format, a...)}
}

// RecordRule returns the rule that refused a record, or 0 when err is not a
// record refusal.
func RecordRule(err error) int {
	var re *RecordError
	if errors.As(err, &re) {
		return re.Rule
	}
	return 0
}

// Span is a time span [Since, Until). A zero Until is open.
type Span struct {
	Since time.Time
	Until time.Time
}

// CarriedFrom reports whether s is old moved up by a raised cut: the
// record's cut is where s starts, and old held that instant. The party was
// a member all along, so what it had read, or may read, does not start
// again.
func (s Span) CarriedFrom(old Span, cut time.Time) bool {
	return s.Since.Equal(cut) && old.Since.Before(cut) && (old.Open() || old.Until.After(cut))
}

// Open reports whether the span has no end.
func (s Span) Open() bool { return s.Until.IsZero() }

// Holds reports whether t lies in the span: at or after Since, and before
// Until when it is closed.
func (s Span) Holds(t time.Time) bool {
	return !t.Before(s.Since) && (s.Open() || t.Before(s.Until))
}

// inside reports whether s lies in outer.
func (s Span) inside(outer Span) bool {
	if s.Since.Before(outer.Since) {
		return false
	}
	return outer.Open() || (!s.Open() && !s.Until.After(outer.Until))
}

// KeySpan is a span in which Key signed for its instance.
type KeySpan struct {
	Key ed25519.PublicKey
	Span
}

// PartySpan is a span of an agent (Name is its slug) or a person (Name is
// the lower-case login).
type PartySpan struct {
	Name string
	Span
}

// Member is one instance's entry.
type Member struct {
	Instance string
	Span
	Keys   []KeySpan
	Agents []PartySpan
	People []PartySpan
}

// Record is a room record. Sig is the owner's signature over SigningBytes;
// it is nil before SignRoom.
type Record struct {
	V       int
	ID      string
	Rev     uint64
	Time    time.Time
	Cut     time.Time
	Name    string
	Deleted bool
	Members []Member
	Sig     []byte
}

// The wire form, in its fixed field order.
type recordJSON struct {
	V       int          `json:"v"`
	ID      string       `json:"id"`
	Rev     uint64       `json:"rev"`
	Time    string       `json:"time"`
	Cut     string       `json:"cut"`
	Name    string       `json:"name"`
	Deleted bool         `json:"deleted"`
	Members []memberJSON `json:"members"`
	Sig     string       `json:"sig"`
}

type memberJSON struct {
	Instance string       `json:"instance"`
	Since    string       `json:"since"`
	Until    string       `json:"until"`
	Keys     []keyJSON    `json:"keys"`
	Agents   []agentJSON  `json:"agents"`
	People   []personJSON `json:"people"`
}

type keyJSON struct {
	Key   string `json:"key"`
	Since string `json:"since"`
	Until string `json:"until"`
}

type agentJSON struct {
	Name  string `json:"name"`
	Since string `json:"since"`
	Until string `json:"until"`
}

type personJSON struct {
	Login string `json:"login"`
	Since string `json:"since"`
	Until string `json:"until"`
}

// FormatSignedTime is a time in the signed form: UTC, nine fraction digits.
func FormatSignedTime(t time.Time) string { return t.UTC().Format(signedTime) }

// ParseSignedTime parses a time in the signed form. It refuses any other
// spelling of an instant (formatting the result in UTC must give s back, so
// an offset such as +01:00 is refused) and the zero time.
func ParseSignedTime(s string) (time.Time, error) {
	t, err := time.Parse(signedTime, s)
	if err != nil || t.UTC().Format(signedTime) != s || t.IsZero() {
		return time.Time{}, fmt.Errorf("time %q is not in the signed form", s)
	}
	return t.UTC(), nil
}

// validTime reports whether t survives the signed form unchanged.
func validTime(t time.Time) bool {
	if t.IsZero() {
		return false
	}
	p, err := ParseSignedTime(FormatSignedTime(t))
	return err == nil && p.Equal(t)
}

func untilString(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return FormatSignedTime(t)
}

func parseUntil(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	return ParseSignedTime(s)
}

// Marshal is the record's canonical JSON: compact, fields in the fixed
// order, lists in the canonical order the record already has, no trailing
// newline. ParseRecord accepts only these bytes.
func (r *Record) Marshal() []byte {
	w := recordJSON{
		V: r.V, ID: r.ID, Rev: r.Rev, Time: FormatSignedTime(r.Time), Cut: FormatSignedTime(r.Cut),
		Name: r.Name, Deleted: r.Deleted, Members: make([]memberJSON, 0, len(r.Members)),
	}
	if r.Sig != nil {
		w.Sig = base64.StdEncoding.EncodeToString(r.Sig)
	}
	for _, m := range r.Members {
		mj := memberJSON{
			Instance: m.Instance, Since: FormatSignedTime(m.Since), Until: untilString(m.Until),
			Keys: []keyJSON{}, Agents: []agentJSON{}, People: []personJSON{},
		}
		for _, k := range m.Keys {
			mj.Keys = append(mj.Keys, keyJSON{base64.StdEncoding.EncodeToString(k.Key), FormatSignedTime(k.Since), untilString(k.Until)})
		}
		for _, a := range m.Agents {
			mj.Agents = append(mj.Agents, agentJSON{a.Name, FormatSignedTime(a.Since), untilString(a.Until)})
		}
		for _, p := range m.People {
			mj.People = append(mj.People, personJSON{p.Name, FormatSignedTime(p.Since), untilString(p.Until)})
		}
		w.Members = append(w.Members, mj)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(w) // strings and numbers only: cannot fail
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

// SigningBytes is the byte string the owner's signature covers:
//
//	lever-roomrec-v1\n<v>\n<id>\n<rev>\n<time>\n<cut>\n<0|1 deleted>\n<hex sha256 of name>\n<n members>\n
//	per member:  m\n<instance>\n<since>\n<until or ->\n<n keys>\n<n agents>\n<n people>\n
//	  per key:     k\n<key base64>\n<since>\n<until or ->\n
//	  per agent:   a\n<name>\n<since>\n<until or ->\n
//	  per person:  p\n<login>\n<since>\n<until or ->\n
//
// Each member's keys, agents and people follow its own line, in the
// record's (canonical) order. It does not validate: ParseRecord and
// SignRoom refuse every field that could hold a newline first.
func (r *Record) SigningBytes() []byte {
	var b bytes.Buffer
	line := func(s string) { b.WriteString(s); b.WriteByte('\n') }
	span := func(s Span) {
		line(FormatSignedTime(s.Since))
		if s.Open() {
			line("-")
		} else {
			line(FormatSignedTime(s.Until))
		}
	}
	b.WriteString(roomRecDomain)
	line(strconv.Itoa(r.V))
	line(r.ID)
	line(strconv.FormatUint(r.Rev, 10))
	line(FormatSignedTime(r.Time))
	line(FormatSignedTime(r.Cut))
	if r.Deleted {
		line("1")
	} else {
		line("0")
	}
	line(textHash(r.Name))
	line(strconv.Itoa(len(r.Members)))
	for _, m := range r.Members {
		line("m")
		line(m.Instance)
		span(m.Span)
		line(strconv.Itoa(len(m.Keys)))
		line(strconv.Itoa(len(m.Agents)))
		line(strconv.Itoa(len(m.People)))
		for _, k := range m.Keys {
			line("k")
			line(base64.StdEncoding.EncodeToString(k.Key))
			span(k.Span)
		}
		for _, a := range m.Agents {
			line("a")
			line(a.Name)
			span(a.Span)
		}
		for _, p := range m.People {
			line("p")
			line(p.Name)
			span(p.Span)
		}
	}
	return b.Bytes()
}

// Digest is SHA-256 over the signed bytes and the decoded signature: two
// records at one rev are the same record exactly when their digests are
// equal (rule 8). The server lists it beside the id and rev.
func (r *Record) Digest() [32]byte {
	h := sha256.New()
	h.Write(r.SigningBytes())
	h.Write(r.Sig)
	var d [32]byte
	h.Sum(d[:0])
	return d
}

// DigestHex is Digest in lower-case hex.
func (r *Record) DigestHex() string { d := r.Digest(); return hex.EncodeToString(d[:]) }

// Owner is the instance whose UUID starts the id, or "".
func (r *Record) Owner() string { o, _ := ids.RoomOwner(r.ID); return o }

// Entry returns the entry of instance.
func (r *Record) Entry(instance string) (Member, bool) {
	for _, m := range r.Members {
		if m.Instance == instance {
			return m, true
		}
	}
	return Member{}, false
}

// OpenInstances lists the instances with an open span, in record order.
func (r *Record) OpenInstances() []string {
	var out []string
	for _, m := range r.Members {
		if m.Open() {
			out = append(out, m.Instance)
		}
	}
	return out
}

// OpenKey is the entry's open key, or nil.
func (m Member) OpenKey() ed25519.PublicKey {
	for _, k := range m.Keys {
		if k.Open() {
			return k.Key
		}
	}
	return nil
}

// KeyAt returns the key span of instance's entry that holds t.
func (r *Record) KeyAt(instance string, t time.Time) (KeySpan, bool) {
	m, ok := r.Entry(instance)
	if !ok {
		return KeySpan{}, false
	}
	for _, k := range m.Keys {
		if k.Holds(t) {
			return k, true
		}
	}
	return KeySpan{}, false
}

// partyList is the list of p's kind in m, or nil for a system party.
func (m Member) partyList(kind string) []PartySpan {
	switch kind {
	case ids.KindAgent:
		return m.Agents
	case ids.KindUser:
		return m.People
	}
	return nil
}

// PartySpans lists p's spans (an agent or a person; a system party has
// none). A party reads only rows inside its own spans.
func (r *Record) PartySpans(p ids.Party) []Span {
	m, ok := r.Entry(p.Instance)
	if !ok {
		return nil
	}
	var out []Span
	for _, s := range m.partyList(p.Kind) {
		if s.Name == p.Name {
			out = append(out, s.Span)
		}
	}
	return out
}

// PartyAt reports whether p has a span that holds t.
func (r *Record) PartyAt(p ids.Party, t time.Time) bool {
	for _, s := range r.PartySpans(p) {
		if s.Holds(t) {
			return true
		}
	}
	return false
}

// PartyOpen reports whether p has an open span.
func (r *Record) PartyOpen(p ids.Party) bool {
	for _, s := range r.PartySpans(p) {
		if s.Open() {
			return true
		}
	}
	return false
}

// SystemRowAllowed reports whether the system party of instance may have a
// row at t: instance is the owner, the record is not a tombstone, no
// instance but the owner has an open span, t is not before cut, and t lies
// in the owner's instance span and one of its key spans. A room with other
// instances has no system rows.
func (r *Record) SystemRowAllowed(instance string, t time.Time) bool {
	owner := r.Owner()
	if instance != owner || r.Deleted || t.Before(r.Cut) {
		return false
	}
	for _, m := range r.Members {
		if m.Instance != owner && m.Open() {
			return false
		}
	}
	m, ok := r.Entry(owner)
	if !ok || !m.Holds(t) {
		return false
	}
	_, ok = r.KeyAt(owner, t)
	return ok
}

// NewTombstone is the deletion record of id at rev: no name, one entry (the
// owner's, open from at, with key as its one open key span), no agents, no
// people, cut at its own time. Sign it with SignRoom.
func NewTombstone(id string, rev uint64, at time.Time, key ed25519.PublicKey) Record {
	at = at.UTC()
	owner, _ := ids.RoomOwner(id)
	return Record{
		V: RecordVersion, ID: id, Rev: rev, Time: at, Cut: at, Deleted: true,
		Members: []Member{{
			Instance: owner, Span: Span{Since: at},
			Keys: []KeySpan{{Key: key, Span: Span{Since: at}}},
		}},
	}
}

// ParseRecord decodes a record and applies record rules 1 to 3:
// size, counts, characters and encodings; canonical order and shape; the id
// and the owner's open entry. It checks no signature: use VerifyRoom for
// that. Every error wraps ErrRecord and names its rule (RecordRule).
func ParseRecord(b []byte) (*Record, error) {
	if len(b) > MaxRecordBytes {
		return nil, refuse(1, "over %d bytes", MaxRecordBytes)
	}
	if !utf8.Valid(b) {
		return nil, refuse(1, "not valid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var w recordJSON
	if err := dec.Decode(&w); err != nil {
		return nil, refuse(1, "%v", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, refuse(1, "data after the record")
	}
	r, err := fromJSON(w)
	if err != nil {
		return nil, err
	}
	if err := r.check1(true); err != nil {
		return nil, err
	}
	if err := r.check2(); err != nil {
		return nil, err
	}
	// Every other spelling of the same values (whitespace, escapes, field
	// order or case, duplicated or null fields) is refused here.
	if !bytes.Equal(r.Marshal(), b) {
		return nil, refuse(2, "not in canonical form")
	}
	if err := r.check3(); err != nil {
		return nil, err
	}
	return r, nil
}

// fromJSON decodes the strings of the wire form (rule 1's encodings).
func fromJSON(w recordJSON) (*Record, error) {
	r := &Record{V: w.V, ID: w.ID, Rev: w.Rev, Name: w.Name, Deleted: w.Deleted}
	var err error
	if r.Time, err = ParseSignedTime(w.Time); err != nil {
		return nil, refuse(1, "time: %v", err)
	}
	if r.Cut, err = ParseSignedTime(w.Cut); err != nil {
		return nil, refuse(1, "cut: %v", err)
	}
	if r.Sig, err = decodeB64(w.Sig, ed25519.SignatureSize); err != nil {
		return nil, refuse(1, "sig: %v", err)
	}
	if len(w.Members) > MaxEntries {
		return nil, refuse(1, "%d entries; at most %d", len(w.Members), MaxEntries)
	}
	span := func(what, since, until string) (Span, error) {
		s, err := ParseSignedTime(since)
		if err != nil {
			return Span{}, refuse(1, "%s since: %v", what, err)
		}
		u, err := parseUntil(until)
		if err != nil {
			return Span{}, refuse(1, "%s until: %v", what, err)
		}
		return Span{Since: s, Until: u}, nil
	}
	for _, mj := range w.Members {
		if len(mj.Keys) > MaxKeySpans {
			return nil, refuse(1, "entry %q: %d key spans; at most %d", mj.Instance, len(mj.Keys), MaxKeySpans)
		}
		if len(mj.Agents)+len(mj.People) > MaxPartySpans {
			return nil, refuse(1, "over %d party spans", MaxPartySpans)
		}
		m := Member{Instance: mj.Instance}
		if m.Span, err = span("entry", mj.Since, mj.Until); err != nil {
			return nil, err
		}
		for _, k := range mj.Keys {
			key, kerr := decodeB64(k.Key, ed25519.PublicKeySize)
			if kerr != nil {
				return nil, refuse(1, "key: %v", kerr)
			}
			s, err := span("key", k.Since, k.Until)
			if err != nil {
				return nil, err
			}
			m.Keys = append(m.Keys, KeySpan{Key: key, Span: s})
		}
		for _, a := range mj.Agents {
			s, err := span("agent", a.Since, a.Until)
			if err != nil {
				return nil, err
			}
			m.Agents = append(m.Agents, PartySpan{Name: a.Name, Span: s})
		}
		for _, p := range mj.People {
			s, err := span("person", p.Since, p.Until)
			if err != nil {
				return nil, err
			}
			m.People = append(m.People, PartySpan{Name: p.Login, Span: s})
		}
		r.Members = append(r.Members, m)
	}
	return r, nil
}

// check1 is rule 1 on a decoded or built record: version, rev, times,
// name, counts, and the character and key rules. signed requires a
// signature of the right size.
func (r *Record) check1(signed bool) error {
	switch {
	case r.V != RecordVersion:
		return refuse(1, "version %d (want %d)", r.V, RecordVersion)
	case r.Rev == 0:
		return refuse(1, "rev 0")
	case r.Rev > MaxRev:
		return refuse(1, "rev above 2^62: the id is closed; make the room again")
	case !validTime(r.Time):
		return refuse(1, "time is not in the signed form")
	case !validTime(r.Cut):
		return refuse(1, "cut is not in the signed form")
	case len(r.Name) > MaxRoomNameBytes || !roomNameRE.MatchString(r.Name):
		return refuse(1, "name is not a room name")
	case len(r.Members) > MaxEntries:
		return refuse(1, "%d entries; at most %d", len(r.Members), MaxEntries)
	case signed && len(r.Sig) != ed25519.SignatureSize:
		return refuse(1, "sig is not %d bytes", ed25519.SignatureSize)
	}
	open, parties, openParties := 0, 0, 0
	spanOK := func(s Span) bool { return validTime(s.Since) && (s.Open() || validTime(s.Until)) }
	for _, m := range r.Members {
		if !ids.ValidInstance(m.Instance) {
			return refuse(1, "entry instance is not a version 4 UUID")
		}
		if !spanOK(m.Span) {
			return refuse(1, "entry %s: a time is not in the signed form", m.Instance)
		}
		if m.Open() {
			open++
		}
		if len(m.Keys) > MaxKeySpans {
			return refuse(1, "entry %s: %d key spans; at most %d", m.Instance, len(m.Keys), MaxKeySpans)
		}
		for _, k := range m.Keys {
			if len(k.Key) != ed25519.PublicKeySize {
				return refuse(1, "entry %s: a key is not %d bytes", m.Instance, ed25519.PublicKeySize)
			}
			if LowOrderKey(k.Key) {
				return refuse(1, "entry %s: a key is a point of small order", m.Instance)
			}
			if !spanOK(k.Span) {
				return refuse(1, "entry %s: a key time is not in the signed form", m.Instance)
			}
		}
		for _, a := range m.Agents {
			if !ids.ValidSlug(a.Name) {
				return refuse(1, "entry %s: an agent name is not a slug", m.Instance)
			}
			if !spanOK(a.Span) {
				return refuse(1, "entry %s: an agent time is not in the signed form", m.Instance)
			}
		}
		for _, p := range m.People {
			if !ids.ValidLogin(p.Name) {
				return refuse(1, "entry %s: a login is not valid (lower case, no separator)", m.Instance)
			}
			if !spanOK(p.Span) {
				return refuse(1, "entry %s: a login time is not in the signed form", m.Instance)
			}
		}
		parties += len(m.Agents) + len(m.People)
		for _, l := range [][]PartySpan{m.Agents, m.People} {
			for _, s := range l {
				if s.Open() {
					openParties++
				}
			}
		}
	}
	switch {
	case open > MaxOpenInstances:
		return refuse(1, "%d entries with an open span; at most %d", open, MaxOpenInstances)
	case parties > MaxPartySpans:
		return refuse(1, "%d party spans; at most %d", parties, MaxPartySpans)
	case openParties > MaxOpenPartySpans:
		return refuse(1, "%d open party spans; at most %d", openParties, MaxOpenPartySpans)
	}
	return nil
}

// check2 is rule 2: canonical order, no duplicate instance, no overlapping
// spans, since before until, every span inside its instance span and not
// before cut, cut not after time, and the tombstone shape.
func (r *Record) check2() error {
	if r.Cut.After(r.Time) {
		return refuse(2, "cut is after time")
	}
	for i, m := range r.Members {
		if i > 0 && r.Members[i-1].Instance >= m.Instance {
			return refuse(2, "entries are not in instance order, or an instance is listed twice")
		}
		if !m.Open() && !m.Since.Before(m.Until) {
			return refuse(2, "entry %s: since is not before until", m.Instance)
		}
		if m.Since.Before(r.Cut) {
			return refuse(2, "entry %s: a span starts before cut", m.Instance)
		}
		for j, k := range m.Keys {
			if !k.Open() && !k.Since.Before(k.Until) {
				return refuse(2, "entry %s: a key's since is not before its until", m.Instance)
			}
			if !k.inside(m.Span) {
				return refuse(2, "entry %s: a key span lies outside the instance span", m.Instance)
			}
			// Sorted by since, no overlap: every key but the last is
			// closed and ends at or before the next starts.
			if j > 0 {
				prev := m.Keys[j-1]
				if prev.Open() || prev.Until.After(k.Since) {
					return refuse(2, "entry %s: key spans overlap or are not in order", m.Instance)
				}
			}
		}
		for _, l := range []struct {
			what string
			list []PartySpan
		}{{"agent", m.Agents}, {"person", m.People}} {
			for j, s := range l.list {
				if !s.Open() && !s.Since.Before(s.Until) {
					return refuse(2, "entry %s: an %s's since is not before its until", m.Instance, l.what)
				}
				if !s.inside(m.Span) {
					return refuse(2, "entry %s: an %s span lies outside the instance span", m.Instance, l.what)
				}
				if j == 0 {
					continue
				}
				prev := l.list[j-1]
				switch {
				case prev.Name > s.Name:
					return refuse(2, "entry %s: %s spans are not in order", m.Instance, l.what)
				case prev.Name == s.Name && (prev.Open() || prev.Until.After(s.Since)):
					return refuse(2, "entry %s: %s spans of one name overlap or are not in order", m.Instance, l.what)
				}
			}
		}
	}
	if r.Deleted {
		ok := r.Name == "" && len(r.Members) == 1 && r.Cut.Equal(r.Time)
		if ok {
			m := r.Members[0]
			ok = m.Open() && len(m.Keys) == 1 && m.Keys[0].Open() && len(m.Agents) == 0 && len(m.People) == 0
		}
		if !ok {
			return refuse(2, "a tombstone holds no name, only the owner's entry with one open key span, and cut equal to time")
		}
	}
	return nil
}

// check3 is rule 3: a valid room id whose owner has an entry with an open
// instance span and an open key span.
func (r *Record) check3() error {
	owner, ok := ids.RoomOwner(r.ID)
	if !ok {
		return refuse(3, "id is not a room id")
	}
	m, ok := r.Entry(owner)
	if !ok || !m.Open() || m.OpenKey() == nil {
		return refuse(3, "the owner has no entry with an open span and an open key")
	}
	return nil
}

// SignRoom signs r with the identity's key and returns its canonical JSON.
// It sets the version, applies rules 1 to 3, and refuses a record this
// identity does not own or whose owner entry's open key is not this key.
func (i *Identity) SignRoom(r Record) ([]byte, error) {
	r.V = RecordVersion
	r.Sig = nil
	if err := r.check1(false); err != nil {
		return nil, err
	}
	if err := r.check2(); err != nil {
		return nil, err
	}
	if err := r.check3(); err != nil {
		return nil, err
	}
	if r.Owner() != i.id {
		return nil, refuse(3, "this instance does not own the room")
	}
	m, _ := r.Entry(i.id)
	if !m.OpenKey().Equal(i.PublicKey()) {
		return nil, refuse(5, "the owner's open key is not this instance's key")
	}
	r.Sig = ed25519.Sign(i.priv, r.SigningBytes())
	b := r.Marshal()
	if len(b) > MaxRecordBytes {
		return nil, refuse(1, "over %d bytes", MaxRecordBytes)
	}
	return b, nil
}

// Trust is what a verifier knows of keys. The record is
// never the reason to trust a key.
type Trust struct {
	// Self is the verifier's own instance, and SelfKey its key in memory.
	// A server leaves both empty.
	Self    string
	SelfKey ed25519.PublicKey
	// Pins are the current pins by instance: a broker's chat.instances,
	// the server's served list.
	Pins map[string]ed25519.PublicKey
	// Retired is retired.json: the verifier's own retired keys.
	Retired RetiredKeys
	// PinHistory is pins.json: every key config ever pinned.
	PinHistory PinHistory
}

// VerifyCheck is the verifier's state for one record.
type VerifyCheck struct {
	Now time.Time
	// Floor is the last verified record of this id, or nil.
	Floor *Record
	// Reader applies rule 9 (freshness) to records of another owner. The
	// server leaves it false.
	Reader bool
}

// VerifyRoom parses b and applies every record rule, in order; the
// first failure refuses the record. Every error wraps ErrRecord and names
// its rule (RecordRule); an equal rev with other content also wraps
// ErrEqualRev.
func VerifyRoom(b []byte, t Trust, c VerifyCheck) (*Record, error) {
	r, err := ParseRecord(b)
	if err != nil {
		return nil, err
	}
	if err := r.verifyKeys(t, c); err != nil {
		return nil, err
	}
	return r, nil
}

// verifyKeys is rules 4 to 9 on a record that passed rules 1 to 3.
func (r *Record) verifyKeys(t Trust, c VerifyCheck) error {
	if c.Now.IsZero() {
		return refuse(7, "no clock")
	}
	owner := r.Owner()
	// Rule 4: the owner's key as the verifier knows it.
	var key ed25519.PublicKey
	if t.Self != "" && owner == t.Self {
		key = t.SelfKey
	} else {
		key = t.Pins[owner]
	}
	if len(key) != ed25519.PublicKeySize || LowOrderKey(key) {
		return refuse(4, "the owner %s is not pinned here", owner)
	}
	if !ed25519.Verify(key, r.SigningBytes(), r.Sig) {
		return refuse(4, "the signature does not verify with the owner's key")
	}
	// Rule 5.
	m, _ := r.Entry(owner)
	if !bytes.Equal(m.OpenKey(), key) {
		return refuse(5, "the owner's open key is not its key")
	}
	// Rule 6.
	for _, m := range r.Members {
		if t.Self != "" && m.Instance == t.Self {
			for _, k := range m.Keys {
				switch {
				case k.Open() && !bytes.Equal(k.Key, t.SelfKey):
					return refuse(6, "the open key of this instance's entry is not its key")
				case k.Open(), bytes.Equal(k.Key, t.SelfKey):
				default:
					if _, ok := t.Retired.Lookup(k.Key); !ok {
						return refuse(6, "a closed key of this instance's entry was never its key")
					}
				}
			}
			continue
		}
		pin, ok := t.Pins[m.Instance]
		if !ok {
			continue // its rows are unverified (SenderClass)
		}
		if open := m.OpenKey(); open != nil && !bytes.Equal(open, pin) {
			return refuse(6, "the open key of entry %s is not its pin", m.Instance)
		}
	}
	// Rule 7.
	if r.Time.After(c.Now.Add(RecordSkew)) {
		return refuse(7, "time is more than %v ahead", RecordSkew)
	}
	// Rule 8.
	if f := c.Floor; f != nil {
		switch {
		case f.ID != r.ID:
			return refuse(8, "the floor is of another id")
		case r.Rev < f.Rev:
			return refuse(8, "rev %d is below the floor's %d", r.Rev, f.Rev)
		case r.Rev == f.Rev && r.Digest() != f.Digest():
			return &RecordError{Rule: 8, Reason: fmt.Sprintf("rev %d is the floor's with other content", r.Rev), equalRev: true}
		case r.Cut.Before(f.Cut):
			return refuse(8, "cut moves back")
		}
	}
	// Rule 9.
	if c.Reader && owner != t.Self && r.Time.Before(c.Now.Add(-RecordMaxAge)) {
		return refuse(9, "stale: older than %v", RecordMaxAge)
	}
	return nil
}

// Class is how far a reader trusts a row's sender key. The
// zero value is ClassDropped.
type Class int

const (
	// ClassDropped: not shown, counted. A forgotten own key, no span, a
	// time before cut.
	ClassDropped Class = iota
	// ClassUnverified: a key of another instance the reader never pinned.
	// Shown to people with a mark, never to an agent.
	ClassUnverified
	// ClassPast: an own retired key, another instance's key in pin history
	// but not its current pin, or a closed span of a trusted key. Shown in
	// history, never to an agent.
	ClassPast
	// ClassCurrent: the reader's own key or another instance's current pin,
	// in an open span.
	ClassCurrent
)

func (c Class) String() string {
	switch c {
	case ClassUnverified:
		return "unverified"
	case ClassPast:
		return "past"
	case ClassCurrent:
		return "current"
	}
	return "dropped"
}

// SenderClass finds the key span of instance's entry that holds t and
// classes it by what the reader trusts. It checks no signature: the caller
// verifies the row with the returned key, and drops the row if that fails.
// The record must have passed VerifyRoom with the same Trust.
func (r *Record) SenderClass(t Trust, instance string, at time.Time) (ed25519.PublicKey, Class) {
	if at.Before(r.Cut) {
		return nil, ClassDropped
	}
	ks, ok := r.KeyAt(instance, at)
	if !ok {
		return nil, ClassDropped
	}
	if t.Self != "" && instance == t.Self {
		if bytes.Equal(ks.Key, t.SelfKey) {
			if ks.Open() {
				return ks.Key, ClassCurrent
			}
			return ks.Key, ClassPast
		}
		if rk, ok := t.Retired.Lookup(ks.Key); ok && !rk.Forgotten {
			return ks.Key, ClassPast
		}
		return nil, ClassDropped
	}
	if pin, ok := t.Pins[instance]; ok && bytes.Equal(ks.Key, pin) {
		if ks.Open() {
			return ks.Key, ClassCurrent
		}
		return ks.Key, ClassPast
	}
	if t.PinHistory.Known(instance, ks.Key) {
		return ks.Key, ClassPast
	}
	return ks.Key, ClassUnverified
}
