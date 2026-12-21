package identity

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testKey(fill byte) ed25519.PublicKey {
	return ed25519.NewKeyFromSeed(bytes.Repeat([]byte{fill}, ed25519.SeedSize)).Public().(ed25519.PublicKey)
}

// identityDir is a 0700 identity directory.
func identityDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), DirName)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestRetiredKeys(t *testing.T) {
	var r RetiredKeys
	r, err := r.Add(testKey(1), t0, at(time.Hour), false)
	if err != nil {
		t.Fatal(err)
	}
	r, err = r.Add(testKey(2), at(time.Hour), at(2*time.Hour), true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Add(testKey(1), at(3*time.Hour), at(4*time.Hour), false); err == nil {
		t.Fatal("a key retired twice")
	}
	if _, err := r.Add(lowOrder, t0, at(time.Hour), false); err == nil {
		t.Fatal("a low-order key")
	}
	if _, err := r.Add(testKey(3), at(time.Hour), at(time.Hour), false); err == nil {
		t.Fatal("first use equals rotation")
	}
	if k, ok := r.Lookup(testKey(1)); !ok || k.Forgotten || !k.Since.Equal(t0) || !k.Until.Equal(at(time.Hour)) {
		t.Fatalf("Lookup = %+v, %v", k, ok)
	}
	if k, ok := r.Lookup(testKey(2)); !ok || !k.Forgotten {
		t.Fatal("rotate --forget is not forgotten")
	}
	if _, ok := r.Lookup(testKey(3)); ok {
		t.Fatal("an unknown key")
	}
	f, ok := r.Forget(testKey(1))
	if !ok {
		t.Fatal("Forget")
	}
	if k, _ := f.Lookup(testKey(1)); !k.Forgotten {
		t.Fatal("not forgotten")
	}
	if k, _ := r.Lookup(testKey(1)); k.Forgotten {
		t.Fatal("Forget changed its receiver")
	}
	if _, ok := r.Forget(testKey(3)); ok {
		t.Fatal("Forget of an unknown key")
	}
	golden(t, "retired.json.golden", r.Marshal())
	p, err := ParseRetired(r.Marshal())
	if err != nil || !bytes.Equal(p.Marshal(), r.Marshal()) {
		t.Fatalf("round trip: %v", err)
	}
}

func TestRetiredKeysBound(t *testing.T) {
	var r RetiredKeys
	var err error
	for i := 0; i <= MaxRetiredKeys; i++ {
		start := at(time.Duration(i) * time.Hour)
		if r, err = r.Add(testKey(byte(i+1)), start, start.Add(time.Hour), false); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.Keys) != MaxRetiredKeys {
		t.Fatalf("%d keys", len(r.Keys))
	}
	if _, ok := r.Lookup(testKey(1)); ok {
		t.Fatal("the oldest rotation is kept past the bound")
	}
	if _, ok := r.Lookup(testKey(MaxRetiredKeys + 1)); !ok {
		t.Fatal("the newest rotation is gone")
	}
}

func TestPinHistory(t *testing.T) {
	a, b := peerUUID, thirdUUID
	h, err := PinHistory{}.Observe(t0, []Pin{{ID: a, Key: testKey(1)}, {ID: b, Key: testKey(2)}})
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Pins) != 2 || !h.Pins[0].Open() || !h.Pins[1].Open() {
		t.Fatalf("%+v", h.Pins)
	}
	// Reload with no change keeps the spans.
	same, _ := h.Observe(at(time.Hour), []Pin{{ID: b, Key: testKey(2)}, {ID: a, Key: testKey(1)}})
	if !bytes.Equal(same.Marshal(), h.Marshal()) {
		t.Fatal("an unchanged reload changed the history")
	}
	// a rotates its key, b is removed.
	h, err = h.Observe(at(2*time.Hour), []Pin{{ID: a, Key: testKey(3)}})
	if err != nil {
		t.Fatal(err)
	}
	want := []PinSpan{
		{Instance: a, Key: testKey(1), Span: Span{Since: t0, Until: at(2 * time.Hour)}},
		{Instance: a, Key: testKey(3), Span: Span{Since: at(2 * time.Hour)}},
		{Instance: b, Key: testKey(2), Span: Span{Since: t0, Until: at(2 * time.Hour)}},
	}
	if !bytes.Equal(h.Marshal(), PinHistory{Pins: want}.Marshal()) {
		t.Fatalf("history:\n%s", h.Marshal())
	}
	if !h.Known(a, testKey(1)) || !h.Known(a, testKey(3)) || !h.Known(b, testKey(2)) {
		t.Fatal("a key once pinned is not known")
	}
	if h.Known(a, testKey(2)) || h.Known(b, testKey(1)) {
		t.Fatal("a key is known for an instance it was never pinned for")
	}
	golden(t, "pins.json.golden", h.Marshal())
	if p, err := ParsePins(h.Marshal()); err != nil || !bytes.Equal(p.Marshal(), h.Marshal()) {
		t.Fatalf("round trip: %v", err)
	}
	// b pinned again with its old key: a new span, the closed one kept.
	h2, _ := h.Observe(at(3*time.Hour), []Pin{{ID: a, Key: testKey(3)}, {ID: b, Key: testKey(2)}})
	if n := len(h2.Pins); n != 4 || !h2.Pins[3].Open() || !h2.Pins[3].Since.Equal(at(3*time.Hour)) {
		t.Fatalf("pinned again:\n%s", h2.Marshal())
	}
	// --forget drops a's closed spans and keeps its current pin.
	f := h.Forget(a)
	if f.Known(a, testKey(1)) || !f.Known(a, testKey(3)) || !f.Known(b, testKey(2)) {
		t.Fatalf("forget:\n%s", f.Marshal())
	}
	// Invalid pins are refused.
	if _, err := h.Observe(at(4*time.Hour), []Pin{{ID: a, Key: lowOrder}}); err == nil {
		t.Fatal("a low-order pin")
	}
	if _, err := h.Observe(at(4*time.Hour), []Pin{{ID: a, Key: testKey(1)}, {ID: a, Key: testKey(2)}}); err == nil {
		t.Fatal("two pins of one instance")
	}
}

func TestPinHistoryBounds(t *testing.T) {
	var h PinHistory
	var err error
	for i := 0; i < 2*MaxPinKeys; i++ {
		if h, err = h.Observe(at(time.Duration(i)*time.Hour), []Pin{{ID: peerUUID, Key: testKey(byte(i + 1))}}); err != nil {
			t.Fatal(err)
		}
	}
	if len(h.Pins) != MaxPinKeys {
		t.Fatalf("%d spans for one instance", len(h.Pins))
	}
	last := h.Pins[len(h.Pins)-1]
	if !last.Open() || !last.Key.Equal(testKey(2*MaxPinKeys)) {
		t.Fatal("the current pin is not the open span")
	}
	if h.Known(peerUUID, testKey(1)) {
		t.Fatal("the oldest key is kept past the bound")
	}
	// The whole file: the closed span that ended first goes first.
	var ps []PinSpan
	for i := 0; i < MaxPinSpans+5; i++ {
		inst := testInstance(i)
		ps = append(ps, PinSpan{Instance: inst, Key: testKey(1), Span: Span{Since: t0, Until: at(time.Duration(i+1) * time.Minute)}})
	}
	h, err = PinHistory{Pins: ps}.Observe(at(time.Hour*1000), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Pins) != MaxPinSpans || h.Known(testInstance(0), testKey(1)) || !h.Known(testInstance(MaxPinSpans+4), testKey(1)) {
		t.Fatalf("%d spans", len(h.Pins))
	}
	dir := identityDir(t)
	if err := WritePins(dir, h); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadPins(dir); err != nil || len(got.Pins) != MaxPinSpans {
		t.Fatalf("read back: %v", err)
	}
}

func testInstance(i int) string {
	return strings.Replace("00000000-0000-4000-8000-000000000000", "00000000", hex8(i), 1)
}

func hex8(i int) string {
	const digits = "0123456789abcdef"
	b := make([]byte, 8)
	for j := 7; j >= 0; j-- {
		b[j] = digits[i&15]
		i >>= 4
	}
	return string(b)
}

// TestPinHistoryClockBack: a clock that went back never makes overlapping
// spans.
func TestPinHistoryClockBack(t *testing.T) {
	h, _ := PinHistory{}.Observe(at(time.Hour), []Pin{{ID: peerUUID, Key: testKey(1)}})
	h, err := h.Observe(t0, []Pin{{ID: peerUUID, Key: testKey(2)}})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.check(); err != nil {
		t.Fatalf("%v:\n%s", err, h.Marshal())
	}
	if _, err := ParsePins(h.Marshal()); err != nil {
		t.Fatal(err)
	}
}

func TestKeyHistoryFiles(t *testing.T) {
	dir := identityDir(t)
	// Missing files (and a missing directory) are an empty history.
	if r, err := ReadRetired(dir); err != nil || len(r.Keys) != 0 {
		t.Fatalf("missing retired.json: %v", err)
	}
	if h, err := ReadPins(filepath.Join(dir, "none")); err != nil || len(h.Pins) != 0 {
		t.Fatalf("missing directory: %v", err)
	}
	r, _ := RetiredKeys{}.Add(testKey(1), t0, at(time.Hour), true)
	if err := WriteRetired(dir, r); err != nil {
		t.Fatal(err)
	}
	h, _ := PinHistory{}.Observe(t0, []Pin{{ID: peerUUID, Key: testKey(2)}})
	if err := WritePins(dir, h); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{RetiredFile, PinsFile} {
		fi, err := os.Lstat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s is %v", name, fi.Mode().Perm())
		}
	}
	if got, err := ReadRetired(dir); err != nil || !bytes.Equal(got.Marshal(), r.Marshal()) {
		t.Fatalf("retired read back: %v", err)
	}
	if got, err := ReadPins(dir); err != nil || !bytes.Equal(got.Marshal(), h.Marshal()) {
		t.Fatalf("pins read back: %v", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Fatalf("temporary files left: %v", entries)
	}

	// A loose mode is refused, not read.
	if err := os.Chmod(filepath.Join(dir, PinsFile), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadPins(dir); err == nil {
		t.Fatal("a 0644 pins.json is read")
	}
	// A symlink is not followed.
	other := filepath.Join(t.TempDir(), "x")
	if err := os.WriteFile(other, r.Marshal(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, RetiredFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(dir, RetiredFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadRetired(dir); err == nil {
		t.Fatal("a symlinked retired.json is read")
	}
	// A loose directory is refused for both read and write.
	loose := filepath.Join(t.TempDir(), "id")
	if err := os.Mkdir(loose, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteRetired(loose, r); err == nil {
		t.Fatal("written into a 0755 directory")
	}
	// An oversized file is refused.
	big := identityDir(t)
	if err := os.WriteFile(filepath.Join(big, PinsFile), bytes.Repeat([]byte(" "), maxHistFile+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadPins(big); err == nil {
		t.Fatal("an oversized pins.json is read")
	}
}

// TestKeyHistoryStrict: anything but exactly what Marshal writes is
// refused.
func TestKeyHistoryStrict(t *testing.T) {
	r, _ := RetiredKeys{}.Add(testKey(1), t0, at(time.Hour), false)
	rb := r.Marshal()
	h, _ := PinHistory{}.Observe(t0, []Pin{{ID: peerUUID, Key: testKey(2)}})
	pb := h.Marshal()
	k1 := base64.StdEncoding.EncodeToString(testKey(1))
	k2 := base64.StdEncoding.EncodeToString(testKey(2))
	retiredBad := map[string][]byte{
		"unknown field":     bytes.Replace(rb, []byte(`"v": 1,`), []byte(`"v": 1, "x": 1,`), 1),
		"data after":        append(append([]byte{}, rb...), "{}"...),
		"version 2":         bytes.Replace(rb, []byte(`"v": 1`), []byte(`"v": 2`), 1),
		"compact":           []byte(`{"v":1,"keys":[{"key":"` + k1 + `","since":"2026-12-21T10:00:00.000000000Z","until":"2026-12-21T11:00:00.000000000Z","forgotten":false}]}`),
		"non-canonical key": bytes.Replace(rb, []byte(k1), []byte(nonCanonical(k1)), 1),
		"open span":         bytes.Replace(rb, []byte(`"until": "2026-12-21T11:00:00.000000000Z"`), []byte(`"until": ""`), 1),
		"time with offset":  bytes.Replace(rb, []byte(`"since": "2026-12-21T10:00:00.000000000Z"`), []byte(`"since": "2026-12-21T10:00:00.000000000+00:00"`), 1),
		"forgotten missing": bytes.Replace(rb, []byte(",\n      \"forgotten\": false"), nil, 1),
		"not an object":     []byte("[]\n"),
		"invalid UTF-8":     bytes.Replace(rb, []byte(`"v"`), []byte("\"v\xff\""), 1),
	}
	for name, b := range retiredBad {
		if bytes.Equal(b, rb) {
			t.Fatalf("%s: no change", name)
		}
		if _, err := ParseRetired(b); err == nil {
			t.Errorf("retired.json, %s: accepted", name)
		}
	}
	twice := RetiredKeys{Keys: []RetiredKey{r.Keys[0], r.Keys[0]}}
	if _, err := ParseRetired(twice.Marshal()); err == nil {
		t.Error("retired.json with a key twice: accepted")
	}
	pinsBad := map[string][]byte{
		"unknown field":      bytes.Replace(pb, []byte(`"v": 1,`), []byte(`"v": 1, "x": 1,`), 1),
		"bad instance":       bytes.Replace(pb, []byte(peerUUID), []byte(strings.ToUpper(peerUUID)), 1),
		"low-order key":      bytes.Replace(pb, []byte(k2), []byte(base64.StdEncoding.EncodeToString(lowOrder)), 1),
		"until before since": bytes.Replace(pb, []byte(`"until": ""`), []byte(`"until": "2026-12-21T09:00:00.000000000Z"`), 1),
	}
	for name, b := range pinsBad {
		if bytes.Equal(b, pb) {
			t.Fatalf("%s: no change", name)
		}
		if _, err := ParsePins(b); err == nil {
			t.Errorf("pins.json, %s: accepted", name)
		}
	}
	overlap := PinHistory{Pins: []PinSpan{
		{Instance: peerUUID, Key: testKey(1), Span: Span{Since: t0}},
		{Instance: peerUUID, Key: testKey(2), Span: Span{Since: at(time.Hour)}},
	}}
	if _, err := ParsePins(overlap.Marshal()); err == nil {
		t.Error("pins.json with two open spans of one instance: accepted")
	}
	unsorted := PinHistory{Pins: []PinSpan{
		{Instance: thirdUUID, Key: testKey(1), Span: Span{Since: t0}},
		{Instance: peerUUID, Key: testKey(2), Span: Span{Since: t0}},
	}}
	if _, err := ParsePins(unsorted.Marshal()); err == nil {
		t.Error("pins.json out of order: accepted")
	}
	if err := WritePins(identityDir(t), overlap); err == nil {
		t.Error("an invalid history is written")
	}
}
