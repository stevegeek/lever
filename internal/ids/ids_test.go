package ids

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

const inst = "8c1f0a52-3b7e-4c19-9a55-0d2f6b7e41aa"
const inst2 = "0b6e2f10-9d4c-4a8e-b1f3-77c2d9e05a61"
const goldenCoreRoom = "f4678a096bcbb5168fbe5bc6b335ed4b"
const hex32s = "5f0e1d2c3b4a59687766554433221100"

func TestNewInstance(t *testing.T) {
	seen := map[string]bool{}
	for range 200 {
		u, err := NewInstance()
		if err != nil {
			t.Fatal(err)
		}
		if !ValidInstance(u) {
			t.Fatalf("NewInstance gave %q, which does not validate", u)
		}
		if seen[u] {
			t.Fatalf("NewInstance repeated %q", u)
		}
		seen[u] = true
	}
}

func TestValidInstance(t *testing.T) {
	good := []string{inst, inst2, "00000000-0000-4000-8000-000000000000", "ffffffff-ffff-4fff-bfff-ffffffffffff"}
	for _, s := range good {
		if !ValidInstance(s) {
			t.Errorf("ValidInstance(%q) = false", s)
		}
	}
	bad := []string{
		"",
		strings.ToUpper(inst),                      // upper case
		"8C1f0a52-3b7e-4c19-9a55-0d2f6b7e41aa",     // one upper-case digit
		"8c1f0a52-3b7e-3c19-9a55-0d2f6b7e41aa",     // version 3
		"8c1f0a52-3b7e-5c19-9a55-0d2f6b7e41aa",     // version 5
		"8c1f0a52-3b7e-4c19-7a55-0d2f6b7e41aa",     // variant
		"8c1f0a52-3b7e-4c19-ca55-0d2f6b7e41aa",     // variant
		"8c1f0a523b7e4c199a550d2f6b7e41aa",         // no dashes
		"8c1f0a52-3b7e-4c19-9a55-0d2f6b7e41a",      // short
		"8c1f0a52-3b7e-4c19-9a55-0d2f6b7e41aaa",    // long
		"{8c1f0a52-3b7e-4c19-9a55-0d2f6b7e41aa}",   // braces
		"8c1f0a52-3b7e-4c19-9a55-0d2f6b7e41aa\n",   // trailing newline
		" 8c1f0a52-3b7e-4c19-9a55-0d2f6b7e41a",     // leading space
		"8c1f0a52_3b7e-4c19-9a55-0d2f6b7e41aa",     // wrong separator
		"8c1f0a52-3b7e-4c19-9a55-0d2f6b7e41ag",     // not hex
		"\uff18c1f0a52-3b7e-4c19-9a55-0d2f6b7e41a", // full-width digit
	}
	for _, s := range bad {
		if ValidInstance(s) {
			t.Errorf("ValidInstance(%q) = true", s)
		}
	}
}

func TestAgent(t *testing.T) {
	a := Agent(inst, "scheduler")
	if a != inst+"/scheduler" {
		t.Fatalf("Agent = %q", a)
	}
	gi, gs, ok := SplitAgent(a)
	if !ok || gi != inst || gs != "scheduler" {
		t.Fatalf("SplitAgent(%q) = %q, %q, %v", a, gi, gs, ok)
	}
	for _, c := range []struct{ inst, slug string }{
		{inst, ""}, {inst, "Scheduler"}, {inst, "-x"}, {inst, "a/b"}, {inst, "a.b"},
		{inst, strings.Repeat("a", 64)}, {strings.ToUpper(inst), "x"}, {"", "x"},
	} {
		if got := Agent(c.inst, c.slug); got != "" {
			t.Errorf("Agent(%q, %q) = %q, want \"\"", c.inst, c.slug, got)
		}
	}
	if Agent(inst, strings.Repeat("a", 63)) == "" {
		t.Error("a 63-character slug must be accepted")
	}
	bad := []string{
		"",
		inst,
		inst + "/",
		inst + "/Scheduler",
		inst + "/sched/uler",                     // a second separator
		inst + "/" + inst2 + "/x",                // a second UUID
		inst + "/../x",                           // a path
		inst + ".scheduler",                      // the id separator, not the name one
		strings.ToUpper(inst) + "/x",             // upper-case UUID
		"8c1f0a52-3b7e-3c19-9a55-0d2f6b7e41aa/x", // version 3
		inst + "/x\n",
		inst + "/x ",
		"x/" + inst,
	}
	for _, s := range bad {
		if _, _, ok := SplitAgent(s); ok {
			t.Errorf("SplitAgent(%q) ok", s)
		}
	}
}

func TestPerson(t *testing.T) {
	p := Person(inst, "Alice@Example.com")
	if p != inst+"/alice@example.com" {
		t.Fatalf("Person = %q", p)
	}
	gi, gl, ok := SplitPerson(p)
	if !ok || gi != inst || gl != "alice@example.com" {
		t.Fatalf("SplitPerson(%q) = %q, %q, %v", p, gi, gl, ok)
	}
	badLogins := []string{
		"", "a/b", "a:b", "a,b", "a b", "a\tb", "a\nb", "a\x00b", "a\x7fb",
		"a\u2028b", "a\u2029b", "a\u200bb", "a\u202eb", "a\ufeffb", "a\u200db", "a\u200cb", "a\u3164b",
		"a\u0085b", "a\u00a0b", string([]byte{0xff, 0xfe}), strings.Repeat("a", MaxLogin+1),
	}
	for _, l := range badLogins {
		if ValidLogin(l) {
			t.Errorf("ValidLogin(%q) = true", l)
		}
		if got := Person(inst, l); got != "" {
			t.Errorf("Person(inst, %q) = %q, want \"\"", l, got)
		}
	}
	if ValidLogin("Alice@example.com") {
		t.Error("ValidLogin must refuse upper case")
	}
	if !ValidLogin(strings.Repeat("a", MaxLogin)) || !ValidLogin("op+tag@example.com") || !ValidLogin("jos\u00e9@example.com") {
		t.Error("ValidLogin refused a good login")
	}
	bad := []string{
		"",
		inst,
		inst + "/",
		inst + "/Alice@example.com", // upper case
		inst + "/a/b",               // the split is at the first "/": the login holds one
		inst + ".alice",
		strings.ToUpper(inst) + "/alice",
		inst + "/alice:x",
		inst + "/alice,bob",
	}
	for _, s := range bad {
		if _, _, ok := SplitPerson(s); ok {
			t.Errorf("SplitPerson(%q) ok", s)
		}
	}
}

func TestParty(t *testing.T) {
	good := []Party{
		{Kind: KindAgent, Instance: inst, Name: "scheduler"},
		{Kind: KindUser, Instance: inst, Name: "op@example.com"},
		{Kind: KindSystem, Instance: inst},
	}
	want := []string{
		"agent:" + inst + "/scheduler",
		"user:" + inst + "/op@example.com",
		"system:" + inst,
	}
	for i, p := range good {
		s := p.String()
		if s != want[i] {
			t.Errorf("String() = %q, want %q", s, want[i])
		}
		got, ok := ParseParty(s)
		if !ok || got != p {
			t.Errorf("ParseParty(%q) = %+v, %v", s, got, ok)
		}
	}
	badParties := []Party{
		{Kind: KindAgent, Instance: inst, Name: "Bad"},
		{Kind: KindUser, Instance: inst, Name: "Op@example.com"},
		{Kind: KindSystem, Instance: inst, Name: "x"},
		{Kind: "robot", Instance: inst, Name: "x"},
		{Kind: KindAgent, Instance: "nope", Name: "x"},
	}
	for _, p := range badParties {
		if s := p.String(); s != "" {
			t.Errorf("%+v.String() = %q, want \"\"", p, s)
		}
	}
	bad := []string{
		"", "agent", "agent:", "agent:" + inst, "agent:x/y", "AGENT:" + inst + "/x",
		"user:" + inst + "/a,b", "user:" + inst + "/a\nb", "user:" + inst + "/A",
		"system:", "system:" + inst + "/x", "system:" + strings.ToUpper(inst),
		"robot:" + inst + "/x", " agent:" + inst + "/x",
	}
	for _, s := range bad {
		if _, ok := ParseParty(s); ok {
			t.Errorf("ParseParty(%q) ok", s)
		}
	}
}

func TestMessage(t *testing.T) {
	id, err := NewMessage(inst)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(id, inst+".") || len(id) != 36+1+32 {
		t.Fatalf("NewMessage = %q", id)
	}
	if got, ok := MessageInstance(id); !ok || got != inst {
		t.Fatalf("MessageInstance(%q) = %q, %v", id, got, ok)
	}
	if !ValidMessage(id) {
		t.Fatal("ValidMessage refused a new id")
	}
	other, _ := NewMessage(inst)
	if other == id {
		t.Fatal("two message ids are equal")
	}
	if _, err := NewMessage("bad"); err == nil {
		t.Fatal("NewMessage accepted a bad instance")
	}
	bad := []string{
		"",
		inst,
		inst + ".",
		inst + "." + strings.ToUpper(hex32s),
		inst + "." + hex32s[:31],
		inst + "." + hex32s + "0",
		inst + "." + hex32s + "." + hex32s, // a second separator
		inst + "/" + hex32s,
		inst + ".r" + hex32s, // a room id is not a message id
		inst + ".r" + hex32s[:31],
		strings.ToUpper(inst) + "." + hex32s,
		"8c1f0a52-3b7e-3c19-9a55-0d2f6b7e41aa." + hex32s, // version 3
		inst + "." + hex32s + "\n",
	}
	for _, s := range bad {
		if _, ok := MessageInstance(s); ok {
			t.Errorf("MessageInstance(%q) ok", s)
		}
	}
}

func TestRoom(t *testing.T) {
	key := "room:core"
	id := Room(inst, key)
	sum := sha256.Sum256([]byte("lever-room-v1\n" + key))
	if want := inst + ".r" + hex.EncodeToString(sum[:16]); id != want {
		t.Fatalf("Room = %q, want %q", id, want)
	}
	if got, ok := RoomOwner(id); !ok || got != inst {
		t.Fatalf("RoomOwner(%q) = %q, %v", id, got, ok)
	}
	if !ValidRoom(id) {
		t.Fatal("ValidRoom refused a room id")
	}
	if Room(inst, key) != id {
		t.Fatal("Room is not stable")
	}
	if Room(inst, "room:docs") == id || Room(inst2, key)[len(inst2):] != id[len(inst):] {
		t.Fatal("another key must give another id, and the hash must not depend on the owner")
	}
	if strings.Contains(Room(inst, "dm:scheduler:alice@example.com"), "alice") {
		t.Fatal("a login appears in a room id")
	}
	if Room("bad", key) != "" || Room(inst, "") != "" {
		t.Fatal("Room built an id from bad input")
	}
	bad := []string{
		"",
		inst + ".r",
		inst + ".r" + strings.ToUpper(hex32s),
		inst + ".r" + hex32s[:31],
		inst + ".r" + hex32s + "0",
		inst + "." + hex32s, // a message id is not a room id
		inst + ".R" + hex32s,
		inst + ".r" + hex32s + ".r" + hex32s,
		strings.ToUpper(inst) + ".r" + hex32s,
		"8c1f0a52-3b7e-4c19-9a55-0d2f6b7e41a.r" + hex32s,
		inst + "/r" + hex32s,
	}
	for _, s := range bad {
		if _, ok := RoomOwner(s); ok {
			t.Errorf("RoomOwner(%q) ok", s)
		}
	}
}

// A golden room id: changing the domain line or the hash cut would silently
// orphan every room's history.
func TestRoomGolden(t *testing.T) {
	got := Room("00000000-0000-4000-8000-000000000000", "room:core")
	sum := sha256.Sum256([]byte("lever-room-v1\nroom:core"))
	want := "00000000-0000-4000-8000-000000000000.r" + hex.EncodeToString(sum[:16])
	if got != want {
		t.Fatalf("Room = %q, want %q", got, want)
	}
	if got != "00000000-0000-4000-8000-000000000000.r"+goldenCoreRoom {
		t.Fatalf("room id changed: %q", got)
	}
}

func TestHidden(t *testing.T) {
	for _, r := range []rune{0x200b, 0x202e, 0xfeff, 0x2028, 0x2029, 0x3164, 0xe0041} {
		if !Hidden(r) {
			t.Errorf("Hidden(%U) = false", r)
		}
	}
	for _, r := range []rune{'a', ' ', 0x200c, 0x200d, '\u00e9'} {
		if Hidden(r) {
			t.Errorf("Hidden(%U) = true", r)
		}
	}
}

// A page slot holds 32 lower-case hex digits and nothing else, and its id
// is no earlier page key's.
func TestPageSlot(t *testing.T) {
	if got := PageSlot(hex32s); got != "page/"+hex32s {
		t.Fatalf("PageSlot = %q", got)
	}
	for _, bad := range []string{"", hex32s[:31], strings.ToUpper(hex32s), hex32s + "0", "../" + hex32s[3:]} {
		if PageSlot(bad) != "" {
			t.Errorf("PageSlot(%q) built a slot", bad)
		}
	}
	if Room(inst, PageSlot(hex32s)) == Room(inst, "page:"+hex32s) {
		t.Fatal("a page slot's id equals an earlier page key's")
	}
}

// A keyed message id is a message id, fresh each time, and names the sender,
// room and key it was made for and no other.
func TestKeyedMessage(t *testing.T) {
	sender, room := "user:"+inst+"/a@x.org", Room(inst, "named/core")
	a, err := NewKeyedMessage(inst, sender, room, "k1")
	if err != nil || !ValidMessage(a) {
		t.Fatalf("NewKeyedMessage = %q, %v", a, err)
	}
	if b, _ := NewKeyedMessage(inst, sender, room, "k1"); a == b {
		t.Fatal("two ids for one key are equal")
	}
	if !PostedUnder(a, sender, room, "k1") {
		t.Fatal("not posted under its own key")
	}
	plain, _ := NewMessage(inst)
	for name, ok := range map[string]bool{
		"another key":    PostedUnder(a, sender, room, "k2"),
		"another sender": PostedUnder(a, "user:"+inst+"/b@x.org", room, "k1"),
		"another room":   PostedUnder(a, sender, Room(inst, "named/other"), "k1"),
		"a plain id":     PostedUnder(plain, sender, room, "k1"),
		"no message id":  PostedUnder(a[1:], sender, room, "k1"),
	} {
		if ok {
			t.Errorf("%s: PostedUnder = true", name)
		}
	}
	if _, err := NewKeyedMessage("x", sender, room, "k1"); err == nil {
		t.Fatal("an invalid instance was taken")
	}
}
