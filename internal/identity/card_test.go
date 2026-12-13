package identity

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite the golden files")

const testUUID = "8c1f0a52-3b7e-4c19-9a55-0d2f6b7e41aa"

// fixedIdentity is deterministic: Ed25519 signing is, so its cards are too.
func fixedIdentity(t testing.TB, fill byte, uuid string) *Identity {
	t.Helper()
	seed := bytes.Repeat([]byte{fill}, ed25519.SeedSize)
	return &Identity{id: uuid, priv: ed25519.NewKeyFromSeed(seed), instanceID: strings.Repeat("ab", 16)}
}

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	p := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("%v (run go test -update once to write it)", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s changed:\n got %q\nwant %q", name, got, want)
	}
}

func testCard(t testing.TB) Card {
	return fixedIdentity(t, 1, testUUID).Card(KindInstance, "home-lab", "Build and review agents for the example project")
}

// cardMap is a card's JSON as a map, to change one field at a time.
func cardMap(t *testing.T, c Card) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(c.Marshal(), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func wantRefused(t *testing.T, what string, b []byte) {
	t.Helper()
	if _, err := ParseCard(b); err == nil {
		t.Errorf("%s: ParseCard accepted %s", what, b)
	} else if !errors.Is(err, ErrCard) {
		t.Errorf("%s: error %v does not wrap ErrCard", what, err)
	}
}

func TestCardRoundTrip(t *testing.T) {
	c := testCard(t)
	got, err := ParseCard(c.Marshal())
	if err != nil {
		t.Fatal(err)
	}
	if got != c {
		t.Fatalf("round trip: got %+v, want %+v", got, c)
	}
	if !regexp.MustCompile(`^[0-9a-f]{4}( [0-9a-f]{4}){7}$`).MatchString(c.Fingerprint()) {
		t.Fatalf("fingerprint %q is not eight groups of four hex digits", c.Fingerprint())
	}
	if !c.Pin().Equal(Pin{ID: testUUID, Key: fixedIdentity(t, 1, testUUID).PublicKey()}) {
		t.Fatal("the card's pin is not the identity's pair")
	}
	server := fixedIdentity(t, 2, "0b6e2f10-9d4c-4a8e-b1f3-77c2d9e05a61").Card(KindServer, "relay", "")
	if _, err := ParseCard(server.Marshal()); err != nil {
		t.Fatalf("a server card with an empty description: %v", err)
	}
}

// The canonical bytes, the card file and the fingerprint are pinned: a
// change would orphan every pin an operator wrote.
func TestCardGolden(t *testing.T) {
	c := testCard(t)
	golden(t, "card-canonical.golden", c.canonical())
	golden(t, "card.json.golden", c.Marshal())
	golden(t, "card-fingerprint.golden", []byte(c.Fingerprint()+"\n"))
	want := "lever-card-v1\nkind=instance\nid=" + testUUID + "\nname=home-lab\n" +
		"description=Build and review agents for the example project\nalg=ed25519\nkey=" + c.Key + "\n"
	if string(c.canonical()) != want {
		t.Fatalf("canonical bytes:\n%q\nwant\n%q", c.canonical(), want)
	}
}

func TestCardChangedFieldFails(t *testing.T) {
	c := testCard(t)
	other := fixedIdentity(t, 9, testUUID)
	for field, v := range map[string]any{
		"kind":        KindServer,
		"id":          "0b6e2f10-9d4c-4a8e-b1f3-77c2d9e05a61",
		"name":        "home-lab2",
		"description": "something else",
		"key":         base64.StdEncoding.EncodeToString(other.PublicKey()),
		"sig":         base64.StdEncoding.EncodeToString(make([]byte, 64)),
	} {
		m := cardMap(t, c)
		m[field] = v
		wantRefused(t, "changed "+field, mustJSON(t, m))
	}
	// A whole card signed by another key, with this card's key put in.
	o := other.Card(KindInstance, "home-lab", c.Description)
	o.Key = c.Key
	wantRefused(t, "another key's signature", o.Marshal())
	// The signature of one card on another.
	o = other.Card(KindInstance, "home-lab", c.Description)
	o.Sig = c.Sig
	wantRefused(t, "another card's signature", o.Marshal())
}

func TestCardStrictDecoding(t *testing.T) {
	c := testCard(t)
	good := string(c.Marshal())
	for _, f := range cardFields {
		m := cardMap(t, c)
		delete(m, f)
		wantRefused(t, "missing "+f, mustJSON(t, m))

		m = cardMap(t, c)
		m[f] = nil
		wantRefused(t, "null "+f, mustJSON(t, m))
	}
	m := cardMap(t, c)
	m["extra"] = "x"
	wantRefused(t, "unknown field", mustJSON(t, m))
	m = cardMap(t, c)
	m["issued"] = 1
	wantRefused(t, "unknown field issued", mustJSON(t, m))

	for what, b := range map[string]string{
		"case variant":     strings.Replace(good, `"name"`, `"Name"`, 1),
		"duplicate name":   strings.Replace(good, `"name": "home-lab",`, `"name": "home-lab", "name": "trusted",`, 1),
		"duplicate v":      strings.Replace(good, `"v": 1,`, `"v": 1, "v": 1,`, 1),
		"v as string":      strings.Replace(good, `"v": 1`, `"v": "1"`, 1),
		"v as float":       strings.Replace(good, `"v": 1`, `"v": 1.0`, 1),
		"v is 2":           strings.Replace(good, `"v": 1`, `"v": 2`, 1),
		"v is 0":           strings.Replace(good, `"v": 1`, `"v": 0`, 1),
		"name as number":   strings.Replace(good, `"name": "home-lab"`, `"name": 7`, 1),
		"name as array":    strings.Replace(good, `"name": "home-lab"`, `"name": ["home-lab"]`, 1),
		"key as object":    strings.Replace(good, `"key": "`+c.Key+`"`, `"key": {}`, 1),
		"trailing data":    good + `{}`,
		"trailing garbage": good + `x`,
		"two cards":        good + good,
		"array":            "[" + good + "]",
		"empty":            "",
		"not json":         "lever card",
		"kind unknown":     strings.Replace(good, `"kind": "instance"`, `"kind": "peer"`, 1),
		"kind upper":       strings.Replace(good, `"kind": "instance"`, `"kind": "Instance"`, 1),
		"alg":              strings.Replace(good, `"alg": "ed25519"`, `"alg": "rsa"`, 1),
		"alg upper":        strings.Replace(good, `"alg": "ed25519"`, `"alg": "Ed25519"`, 1),
		"id upper":         strings.Replace(good, testUUID, strings.ToUpper(testUUID), 1),
		"id version 1":     strings.Replace(good, testUUID, "8c1f0a52-3b7e-1c19-9a55-0d2f6b7e41aa", 1),
		"id with path":     strings.Replace(good, testUUID, testUUID+"/x", 1),
	} {
		wantRefused(t, what, []byte(b))
	}
	for _, esc := range []string{`\u000a`, `\u0000`, `\u001b`, `\u202e`, `\ud800`, `\udc00`, `\ufffd`} {
		wantRefused(t, "escaped "+esc+" in name", []byte(strings.Replace(good, `"name": "home-lab"`, `"name": "home`+esc+`lab"`, 1)))
	}
	wantRefused(t, "invalid UTF-8", append([]byte(good[:len(good)-3]), 0xff, '}', '\n'))
	wantRefused(t, "too large", append([]byte(good), bytes.Repeat([]byte(" "), MaxCardBytes)...))
}

// Control and hidden characters are refused even under a valid signature,
// so a newline can never reach the canonical bytes or a terminal.
func TestCardTextRules(t *testing.T) {
	id := fixedIdentity(t, 1, testUUID)
	for _, s := range []string{
		"a\nb", "a\rb", "a\tb", "a\x00b", "a\x1b[31mb", "a\x7fb", "a\u0085b",
		"a\u2028b", "a\u2029b", "a\u200bb", "a\u202eb", "a\ufeffb", "a\U000e0041b", "a\u3164b",
	} {
		wantRefused(t, "name "+s, id.Card(KindInstance, s, "").Marshal())
		wantRefused(t, "description "+s, id.Card(KindInstance, "lab", s).Marshal())
	}
	wantRefused(t, "empty name", id.Card(KindInstance, "", "").Marshal())
	wantRefused(t, "long name", id.Card(KindInstance, strings.Repeat("n", MaxName+1), "").Marshal())
	wantRefused(t, "long description", id.Card(KindInstance, "lab", strings.Repeat("d", MaxDescription+1)).Marshal())
	for _, ok := range []Card{
		id.Card(KindInstance, strings.Repeat("n", MaxName), strings.Repeat("\u00e9", MaxDescription)),
		id.Card(KindInstance, "lab \U0001F468\u200d\U0001F469", "<b>markup is text</b>"),
	} {
		if _, err := ParseCard(ok.Marshal()); err != nil {
			t.Errorf("ParseCard refused %q / %q: %v", ok.Name, ok.Description, err)
		}
	}
}

func TestCardBase64Rules(t *testing.T) {
	c := testCard(t)
	key, _ := base64.StdEncoding.DecodeString(c.Key)
	sig, _ := base64.StdEncoding.DecodeString(c.Sig)
	id := fixedIdentity(t, 1, testUUID)
	for what, k := range map[string]string{
		"no padding":    base64.RawStdEncoding.EncodeToString(key),
		"url alphabet":  base64.URLEncoding.EncodeToString(append([]byte{0xfb, 0xff}, key[2:]...)),
		"embedded \\n":  c.Key[:20] + "\n" + c.Key[20:],
		"embedded \\r":  c.Key[:20] + "\r" + c.Key[20:],
		"space":         " " + c.Key,
		"31 bytes":      base64.StdEncoding.EncodeToString(key[:31]),
		"33 bytes":      base64.StdEncoding.EncodeToString(append(append([]byte{}, key...), 0)),
		"empty":         "",
		"non-zero bits": c.Key[:len(c.Key)-2] + "B=", // the last digit's unused bits set
	} {
		m := cardMap(t, c)
		m["key"] = k
		wantRefused(t, "key "+what, mustJSON(t, m))
		// The same key text under a valid signature over it.
		cc := id.Card(KindInstance, "home-lab", "")
		cc.Key = k
		cc.Sig = base64.StdEncoding.EncodeToString(ed25519.Sign(id.priv, cc.canonical()))
		wantRefused(t, "signed key "+what, cc.Marshal())
	}
	for what, s := range map[string]string{
		"no padding": base64.RawStdEncoding.EncodeToString(sig),
		"63 bytes":   base64.StdEncoding.EncodeToString(sig[:63]),
		"65 bytes":   base64.StdEncoding.EncodeToString(append(append([]byte{}, sig...), 0)),
		"newline":    c.Sig[:10] + "\n" + c.Sig[10:],
	} {
		m := cardMap(t, c)
		m["sig"] = s
		wantRefused(t, "sig "+what, mustJSON(t, m))
	}
}

func TestFingerprint(t *testing.T) {
	a := fixedIdentity(t, 1, testUUID)
	b := fixedIdentity(t, 1, "0b6e2f10-9d4c-4a8e-b1f3-77c2d9e05a61")
	if a.Fingerprint() == b.Fingerprint() {
		t.Fatal("the fingerprint must cover the id: one key under two ids must differ")
	}
	if a.Fingerprint() != testCard(t).Fingerprint() || a.Fingerprint() != a.Pin().Fingerprint() {
		t.Fatal("identity, card and pin fingerprints differ")
	}
}

func TestCheckPins(t *testing.T) {
	a := fixedIdentity(t, 1, testUUID).Pin()
	b := fixedIdentity(t, 2, "0b6e2f10-9d4c-4a8e-b1f3-77c2d9e05a61").Pin()
	if err := CheckPins([]Pin{a, b}); err != nil {
		t.Fatal(err)
	}
	if err := CheckPins(nil); err != nil {
		t.Fatal(err)
	}
	sameUUID := fixedIdentity(t, 3, testUUID).Pin()
	if err := CheckPins([]Pin{a, b, sameUUID}); err == nil {
		t.Error("two pins with one UUID were accepted")
	}
	sameKey := fixedIdentity(t, 1, "2d1f4b6a-0c3e-4f57-8a9b-1c2d3e4f5a6b").Pin()
	if err := CheckPins([]Pin{a, sameKey}); err == nil {
		t.Error("two pins with one key were accepted")
	}
	if err := CheckPins([]Pin{{ID: "x", Key: a.Key}}); err == nil {
		t.Error("a pin with a bad UUID was accepted")
	}
	if err := CheckPins([]Pin{{ID: testUUID, Key: a.Key[:31]}}); err == nil {
		t.Error("a pin with a short key was accepted")
	}
	if p, ok := PinByKey([]Pin{a, b}, b.Key); !ok || !p.Equal(b) {
		t.Error("PinByKey did not find the pair")
	}
	if _, ok := PinByKey([]Pin{a, b}, fixedIdentity(t, 7, testUUID).PublicKey()); ok {
		t.Error("PinByKey found an unpinned key")
	}
	if a.Equal(sameUUID) || a.Equal(sameKey) {
		t.Error("Pin.Equal must compare the pair")
	}
}

// A card claiming the local UUID is a valid card (it is only a claim) and
// is refused as the chat server's pin, as is one carrying the local key.
func TestCheckServerPin(t *testing.T) {
	self := fixedIdentity(t, 1, testUUID)
	claim := fixedIdentity(t, 5, testUUID).Card(KindServer, "home-lab", "")
	pc, err := ParseCard(claim.Marshal())
	if err != nil {
		t.Fatalf("a card claiming another's UUID still parses: %v", err)
	}
	if err := self.CheckServerPin(pc.Pin()); err == nil {
		t.Error("a server card with the local UUID was accepted")
	}
	sameKey := fixedIdentity(t, 1, "0b6e2f10-9d4c-4a8e-b1f3-77c2d9e05a61").Card(KindServer, "relay", "")
	if err := self.CheckServerPin(sameKey.Pin()); err == nil {
		t.Error("a server card with the local key was accepted")
	}
	other := fixedIdentity(t, 6, "0b6e2f10-9d4c-4a8e-b1f3-77c2d9e05a61").Card(KindServer, "relay", "")
	if err := self.CheckServerPin(other.Pin()); err != nil {
		t.Errorf("another server's card: %v", err)
	}
}
