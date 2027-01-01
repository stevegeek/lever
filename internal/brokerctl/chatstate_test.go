package brokerctl

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/state"
)

func instanceApp(t *testing.T) (*config.App, state.State) {
	t.Helper()
	return &config.App{Name: "hello", Tree: t.TempDir()}, state.State{Dir: filepath.Join(t.TempDir(), state.DirName)}
}

// A store with no format file is refused with one line, and the broker
// refuses it too and writes no format file.
func TestCheckChatStateStoreWithoutFormat(t *testing.T) {
	app, st := instanceApp(t)
	if err := os.MkdirAll(st.ChatStore(), 0o700); err != nil {
		t.Fatal(err)
	}
	err := CheckChatState(app, st)
	want := ".lever-state/chat/store has no format in chat/format and this version reads format 2 only: run the lever version that wrote it, " +
		"or move chat away (for example to chat.old) and run again"
	if err == nil || err.Error() != want {
		t.Fatalf("got %v\nwant %s", err, want)
	}
	if err := markChatFormat(app, st); err == nil {
		t.Fatal("markChatFormat passed")
	}
	if _, err := os.Lstat(st.ChatFormat()); err == nil {
		t.Fatal("a format file was written")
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
		"or move chat away (for example to chat.old) and run again"
	if err == nil || err.Error() != want {
		t.Fatalf("got %v\nwant %s", err, want)
	}
}

// A new state directory passes; the broker writes chat/format before any
// store exists, and the next start passes with it.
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
	if err := CheckChatState(app, st); err != nil {
		t.Fatalf("a current directory: %v", err)
	}
	if err := markChatFormat(app, st); err != nil {
		t.Fatal(err)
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

// A hub on another's server keeps no chat/; a hub with chat.serve refuses a
// store with no format, with advice that keeps its state directory to what a
// hub holds.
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
	if err := os.MkdirAll(st.ChatStore(), 0o700); err != nil {
		t.Fatal(err)
	}
	app.Chat.Serve = &config.ChatServe{}
	err := CheckChatState(app, st)
	if err == nil || !strings.Contains(err.Error(), "chat/store has no format") || !strings.Contains(err.Error(), "out of the state directory") {
		t.Fatalf("a hub with chat.serve: %v", err)
	}
}

// ServeHub refuses a chat store with no format before it writes anything.
func TestServeHubRefusesAStoreWithoutFormat(t *testing.T) {
	app, st := hubTestApp(t)
	app.Chat.Serve = &config.ChatServe{}
	if err := os.MkdirAll(st.ChatStore(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(st.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	err := ServeHub(context.Background(), app, st, "test", func(context.Context) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "chat/store has no format") {
		t.Fatalf("ServeHub: %v", err)
	}
	ents, _ := os.ReadDir(st.Dir)
	if len(ents) != 1 || ents[0].Name() != "chat" {
		t.Fatalf("state directory now holds %v", ents)
	}
}
