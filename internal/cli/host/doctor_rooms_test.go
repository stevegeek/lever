package host

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/state"
)

// lever up names a page room of an earlier room book that a room of
// lever.yaml hides.
func TestHiddenPageRoomsNotice(t *testing.T) {
	st := state.State{Dir: t.TempDir()}
	app := &config.App{Name: "assistant", Tree: t.TempDir()}
	if err := os.Mkdir(st.RoomBook(), 0o700); err != nil {
		t.Fatal(err)
	}
	book := `{"room":{"key":"page:0123456789abcdef0123456789abcdef","name":"plans","made_by":"op@x","made_at":"2026-12-01T00:00:00Z","members":[]}}` + "\n"
	if err := os.WriteFile(filepath.Join(st.RoomBook(), "book.json"), []byte(book), 0o600); err != nil {
		t.Fatal(err)
	}
	app.Rooms = []config.Room{{Name: "plans", Members: []string{"assistant"}}}
	if n := hiddenPageRoomsNotice(app, st); !strings.Contains(n, "page room plans") {
		t.Fatalf("up notice %q", n)
	}
}
