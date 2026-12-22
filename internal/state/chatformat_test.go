package state

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestChatStateNewThenCurrent(t *testing.T) {
	s := State{Dir: t.TempDir()}
	if got := s.ReadChatState(true); got.Kind != ChatStateNew {
		t.Fatalf("empty: %+v", got)
	}
	if err := s.WriteChatFormat(); err != nil {
		t.Fatal(err)
	}
	if got := s.ReadChatState(true); got.Kind != ChatStateCurrent {
		t.Fatalf("after write: %+v", got)
	}
	b, err := os.ReadFile(s.ChatFormat())
	if err != nil || string(b) != "2\n" {
		t.Fatalf("format file %q %v", b, err)
	}
	for _, p := range []string{s.ChatFormat(), s.ChatDir()} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		want := os.FileMode(0o600)
		if fi.IsDir() {
			want = 0o700
		}
		if fi.Mode().Perm() != want {
			t.Errorf("%s is %v", p, fi.Mode().Perm())
		}
	}
	// A store made after the format is this version's.
	if err := os.MkdirAll(s.ChatStore(), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := s.ReadChatState(true); got.Kind != ChatStateCurrent {
		t.Fatalf("with store: %+v", got)
	}
	if err := s.WriteChatFormat(); err != nil {
		t.Fatalf("again: %v", err)
	}
	// A room book is an earlier pre-release's even beside the format file:
	// this version keeps no room book (page rooms are records).
	if err := os.MkdirAll(s.RoomBook(), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := s.ReadChatState(true); got.Kind != ChatStateEarlier || !slices.Equal(got.Found, []string{"rooms/"}) {
		t.Fatalf("with a room book: %+v", got)
	}
	// A hub on another's server still reads its book.
	if got := s.ReadChatState(false); got.Kind != ChatStateCurrent {
		t.Fatalf("a hub on another's server: %+v", got)
	}
}

func TestChatStateEarlier(t *testing.T) {
	for _, c := range []struct {
		name     string
		make     func(s State) string
		withBook bool
		want     ChatStateKind
		found    []string
	}{
		{"store", func(s State) string { return s.ChatStore() }, true, ChatStateEarlier, []string{"chat/store"}},
		{"book", func(s State) string { return s.RoomBook() }, true, ChatStateEarlier, []string{"rooms/"}},
		{"book of a hub on another's server", func(s State) string { return s.RoomBook() }, false, ChatStateNew, nil},
		{"chat dir only", func(s State) string { return s.ChatDir() }, true, ChatStateNew, nil},
		{"store and book", func(s State) string {
			_ = os.MkdirAll(s.ChatStore(), 0o700)
			return s.RoomBook()
		}, true, ChatStateEarlier, []string{"chat/store", "rooms/"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := State{Dir: t.TempDir()}
			if err := os.MkdirAll(c.make(s), 0o700); err != nil {
				t.Fatal(err)
			}
			got := s.ReadChatState(c.withBook)
			if got.Kind != c.want || !slices.Equal(got.Found, c.found) {
				t.Fatalf("%+v", got)
			}
			if c.want == ChatStateEarlier && c.found[0] == "chat/store" {
				if err := s.WriteChatFormat(); err == nil {
					t.Fatal("an earlier store was marked as this format")
				}
				if _, err := os.Lstat(s.ChatFormat()); err == nil {
					t.Fatal("format file written")
				}
			}
		})
	}
}

func TestChatStateOtherFormat(t *testing.T) {
	s := State{Dir: t.TempDir()}
	if err := os.MkdirAll(s.ChatDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.ChatFormat(), []byte("3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := s.ReadChatState(true)
	if got.Kind != ChatStateOther || got.Format != "3" {
		t.Fatalf("%+v", got)
	}
	if err := s.WriteChatFormat(); err == nil {
		t.Fatal("another format was overwritten")
	}
	if b, _ := os.ReadFile(s.ChatFormat()); string(b) != "3\n" {
		t.Fatalf("format file now %q", b)
	}
}

// The order of design 5.3: chat/, then the format file by rename, then the
// store. A crash at each point leaves a directory a start accepts and
// that never holds a store without its format.
func TestChatFormatCrashPoints(t *testing.T) {
	s := State{Dir: t.TempDir()}
	// After chat/ only, and with a temporary file of a write cut short.
	if err := os.Mkdir(s.ChatDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.ChatDir(), ".tmp-1"), []byte("2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := s.ReadChatState(true); got.Kind != ChatStateNew {
		t.Fatalf("after chat/: %+v", got)
	}
	if err := s.WriteChatFormat(); err != nil {
		t.Fatal(err)
	}
	// After the format file, before the store.
	if got := s.ReadChatState(true); got.Kind != ChatStateCurrent {
		t.Fatalf("after the format: %+v", got)
	}
	if _, err := os.Lstat(s.ChatStore()); err == nil {
		t.Fatal("store made")
	}
}

func TestWriteChatFormatRefusesAnOpenChatDir(t *testing.T) {
	s := State{Dir: t.TempDir()}
	if err := os.Mkdir(s.ChatDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(s.ChatDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteChatFormat(); err == nil {
		t.Fatal("an open chat/ was written")
	}
}
