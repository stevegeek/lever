package broker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/rooms"
)

// A shared page room's id is kept in the book, read back, and given to the
// rooms table; an id that is not a room id is refused.
func TestBookSharedIDRoundTrip(t *testing.T) {
	const sid = "11111111-2222-4333-8444-555555555555.r0123456789abcdef0123456789abcdef"
	room := func(shared string) string {
		return `{"room":{"key":"page:0123456789abcdef0123456789abcdef","name":"talk","made_by":"op@x","made_at":"2026-12-01T00:00:00Z",` +
			`"members":[{"party":{"kind":"user","name":"op@x"},"added_by":"op@x","added_at":"2026-12-01T00:00:00Z"}]` + shared + `}}` + "\n"
	}
	dir := filepath.Join(t.TempDir(), "rooms")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, bookFileName), []byte(room(`,"shared_id":"`+sid+`"`)), 0o600); err != nil {
		t.Fatal(err)
	}
	k, err := openBook(dir)
	if err != nil {
		t.Fatal(err)
	}
	k.member = func(rooms.Party) (time.Time, string) { return time.Time{}, "" }
	check := func(k *roomBook) {
		t.Helper()
		prs := k.PageRooms()
		if len(prs) != 1 || prs[0].Shared == nil || prs[0].Shared.ID != sid {
			t.Fatalf("PageRooms = %+v", prs)
		}
	}
	check(k)
	// Written again by the broker, the id stays.
	k.mu.Lock()
	err = k.saveLocked(cloneRooms(k.rooms), k.joins)
	k.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, bookFileName))
	if !strings.Contains(string(b), `"shared_id":"`+sid+`"`) {
		t.Fatalf("book file: %s", b)
	}
	k2, err := openBook(dir)
	if err != nil {
		t.Fatal(err)
	}
	k2.member = k.member
	check(k2)
	// A local room has no shared_id in the file.
	k2.mu.Lock()
	rs := cloneRooms(k2.rooms)
	rs[0].SharedID = ""
	err = k2.saveLocked(rs, k2.joins)
	k2.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, bookFileName)); strings.Contains(string(b), "shared_id") {
		t.Fatalf("a local room wrote shared_id: %s", b)
	}
	if prs := k2.PageRooms(); len(prs) != 1 || prs[0].Shared != nil {
		t.Fatalf("a local room is shared: %+v", prs)
	}
	for _, bad := range []string{`,"shared_id":"nope"`, `,"shared_id":"` + strings.ToUpper(sid) + `"`} {
		p := filepath.Join(t.TempDir(), bookFileName)
		if err := os.WriteFile(p, []byte(room(bad)), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := readBook(p); err == nil || !strings.Contains(err.Error(), "shared id") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

// A hub room is named by the name derived from its key.
func TestRoomNameOfHubRoom(t *testing.T) {
	b := &Broker{}
	key := rooms.HubKey("11111111-2222-4333-8444-555555555555.r0123456789abcdef0123456789abcdef")
	if got := b.roomName(key); got != "hub-0123456789abcdef0123456789abcdef" {
		t.Fatalf("roomName = %q", got)
	}
}
