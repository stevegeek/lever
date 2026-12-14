package host

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/state"
)

// Doctor warns of a page room that a room of lever.yaml hides, and refuses
// a book that is not private.
func TestCheckRoomBook(t *testing.T) {
	st := state.State{Dir: t.TempDir()}
	app := &config.App{Name: "assistant", Tree: t.TempDir()}
	if r := checkRoomBook(app, st); !r.ok || !strings.Contains(r.detail, "0 page rooms") {
		t.Fatalf("no book: %+v", r)
	}
	if err := os.Mkdir(st.RoomBook(), 0o700); err != nil {
		t.Fatal(err)
	}
	book := `{"room":{"key":"page:0123456789abcdef0123456789abcdef","name":"plans","made_by":"op@x","made_at":"2026-12-01T00:00:00Z","members":[]}}` + "\n"
	if err := os.WriteFile(filepath.Join(st.RoomBook(), "book.json"), []byte(book), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := checkRoomBook(app, st); !r.ok || !strings.Contains(r.detail, "1 page room") {
		t.Fatalf("one room: %+v", r)
	}
	app.Rooms = []config.Room{{Name: "plans", Members: []string{"assistant"}}}
	// A warning, not a failure; lever up prints the same line.
	if r := checkRoomBook(app, st); !r.ok || r.fix == "" || !strings.Contains(r.detail, "page room plans") || !strings.Contains(r.detail, "hidden") {
		t.Fatalf("hidden: %+v", r)
	}
	if n := hiddenPageRoomsNotice(app, st); !strings.Contains(n, "page room plans") {
		t.Fatalf("up notice %q", n)
	}
	if err := os.Chmod(filepath.Join(st.RoomBook(), "book.json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := checkRoomBook(app, st); r.ok || !strings.Contains(r.detail, "cannot be read") {
		t.Fatalf("unsafe: %+v", r)
	}
}
