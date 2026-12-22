package brokerctl

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/state"
)

// writeQueued writes one queue file as the broker does, for agent slug; a
// room post when room is not "".
func writeQueued(t *testing.T, st state.State, slug string, n int, room string) {
	t.Helper()
	dir := filepath.Join(st.MessageQueue(), slug)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("%016x", 0xe0+n)
	body := `{"v":1,"id":"` + id + `","recipient":"` + slug + `","slug":"` + slug + `","sender":"user:op@x","to":"` + slug +
		`","kind":"operator","phase":"suspended","body":"text","queued_at":"2026-12-01T10:00:00Z"`
	if room != "" {
		body += `,"room":{"room":"` + room + `","msg_id":"m","from":"user:op@x","marker":"[x]","post":{}}`
	}
	body += "}"
	if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%020d-%s.msg", n, id)), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func instanceApp(t *testing.T) (*config.App, state.State) {
	t.Helper()
	return &config.App{Name: "hello", Tree: t.TempDir()}, state.State{Dir: filepath.Join(t.TempDir(), state.DirName)}
}

// Design 5.3: chat state of an earlier 2.0 pre-release refuses with one
// line that names what to move and counts the queued room posts the first
// start drops; a note with no room and an entry of this version are not
// counted.
func TestCheckChatStateEarlier(t *testing.T) {
	for _, what := range []string{"store", "book"} {
		t.Run(what, func(t *testing.T) {
			app, st := instanceApp(t)
			p := st.ChatStore()
			if what == "book" {
				p = st.RoomBook()
			}
			if err := os.MkdirAll(p, 0o700); err != nil {
				t.Fatal(err)
			}
			writeQueued(t, st, "scratch", 1, "dm:scratch/op@x")
			writeQueued(t, st, "scratch", 2, "room:core")
			writeQueued(t, st, "worker", 3, "")
			writeQueued(t, st, "worker", 4, "00000000-0000-4000-8000-000000000001.r0123456789abcdef0123456789abcdef")
			err := CheckChatState(app, st)
			want := ".lever-state holds chat state of an earlier 2.0 pre-release (chat/store, rooms/), which this version does not read; " +
				"2 queued chat messages will be dropped: move both away (for example to chat.old and rooms.old) and run again"
			if what == "book" {
				// No chat/ at all: only rooms/ is named (N7 of gate C).
				want = ".lever-state holds rooms/, the room book of an earlier 2.0 pre-release, which this version does not read " +
					"(rooms made on the page are room records now); 2 queued chat messages will be dropped: move it away (for example to rooms.old) and run again"
			}
			if err == nil || err.Error() != want {
				t.Fatalf("got %v\nwant %s", err, want)
			}
			if strings.Contains(err.Error(), "\n") {
				t.Fatal("not one line")
			}
			// The broker refuses too, and writes no format file.
			if err := markChatFormat(app, st); err == nil {
				t.Fatal("markChatFormat passed")
			}
			if _, err := os.Lstat(st.ChatFormat()); err == nil {
				t.Fatal("a format file was written")
			}
		})
	}
}

func TestCheckChatStateOtherFormat(t *testing.T) {
	app, st := instanceApp(t)
	if err := os.MkdirAll(st.ChatDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.ChatFormat(), []byte("3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := CheckChatState(app, st)
	want := `.lever-state/chat/format says format "3" and this version reads format 2 only: run the lever version that wrote it, ` +
		"or move chat and rooms away (for example to chat.old and rooms.old) and run again"
	if err == nil || err.Error() != want {
		t.Fatalf("got %v\nwant %s", err, want)
	}
}

// A new state directory passes; the broker writes chat/format before any
// store exists, and the next start passes with it, never with a room book.
func TestMarkChatFormatOrder(t *testing.T) {
	app, st := instanceApp(t)
	if err := CheckChatState(app, st); err != nil {
		t.Fatal(err)
	}
	if err := markChatFormat(app, st); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(st.ChatFormat()); err != nil || string(b) != "2\n" {
		t.Fatalf("format %q %v", b, err)
	}
	if _, err := os.Lstat(st.ChatStore()); err == nil {
		t.Fatal("the store was made by the format write")
	}
	if err := os.MkdirAll(st.ChatStore(), 0o700); err != nil {
		t.Fatal(err)
	}
	writeQueued(t, st, "scratch", 1, "dm:scratch/op@x")
	if err := CheckChatState(app, st); err != nil {
		t.Fatalf("a current directory: %v", err)
	}
	if err := markChatFormat(app, st); err != nil {
		t.Fatal(err)
	}
	// A room book beside a current store is an earlier pre-release's: this
	// version keeps rooms made on the page as records and makes no book.
	if err := os.MkdirAll(st.RoomBook(), 0o700); err != nil {
		t.Fatal(err)
	}
	want := ".lever-state holds rooms/, the room book of an earlier 2.0 pre-release, which this version does not read " +
		"(rooms made on the page are room records now): move it away (for example to rooms.old) and run again"
	if err := CheckChatState(app, st); err == nil || err.Error() != want {
		t.Fatalf("got %v\nwant %s", err, want)
	}
	if err := markChatFormat(app, st); err == nil {
		t.Fatal("markChatFormat passed with a room book")
	}
}

// A state directory inside the tree has no chat state, and gets no format
// file.
func TestChatStateInsideTree(t *testing.T) {
	tree := t.TempDir()
	app := &config.App{Name: "hello", Tree: tree}
	st := state.State{Dir: filepath.Join(tree, state.DirName)}
	if err := os.MkdirAll(st.ChatStore(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := CheckChatState(app, st); err != nil {
		t.Fatal(err)
	}
	if err := markChatFormat(app, st); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(st.ChatFormat()); err == nil {
		t.Fatal("format file inside the tree")
	}
}

// A hub on another's server keeps no chat/, and keeps its rooms on
// records (W9): its room book is refused; a hub with chat.serve refuses an
// earlier store and its room book, with advice that keeps its state
// directory to what a hub holds.
func TestCheckChatStateHub(t *testing.T) {
	app, st := hubTestApp(t)
	if err := CheckChatState(app, st); err != nil {
		t.Fatalf("a hub on another's server: %v", err)
	}
	if err := markChatFormat(app, st); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(st.ChatDir()); err == nil {
		t.Fatal("chat/ made on a hub on another's server")
	}
	if err := os.MkdirAll(st.RoomBook(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := CheckChatState(app, st); err == nil || !strings.Contains(err.Error(), "rooms/, the room book") || !strings.Contains(err.Error(), "out of the state directory") {
		t.Fatalf("a room book on a hub on another's server: %v", err)
	}
	app.Chat.Serve = &config.ChatServe{}
	err := CheckChatState(app, st)
	if err == nil || !strings.Contains(err.Error(), "earlier 2.0 pre-release") || !strings.Contains(err.Error(), "out of the state directory") {
		t.Fatalf("a hub with chat.serve: %v", err)
	}
}

// ServeHub refuses an earlier chat store before it writes anything.
func TestServeHubRefusesAnEarlierStore(t *testing.T) {
	app, st := hubTestApp(t)
	app.Chat.Serve = &config.ChatServe{}
	if err := os.MkdirAll(st.ChatStore(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(st.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	err := ServeHub(context.Background(), app, st, "test", func(context.Context) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "earlier 2.0 pre-release") {
		t.Fatalf("ServeHub: %v", err)
	}
	ents, _ := os.ReadDir(st.Dir)
	if len(ents) != 1 || ents[0].Name() != "chat" {
		t.Fatalf("state directory now holds %v", ents)
	}
}
