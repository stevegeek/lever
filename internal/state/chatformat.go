package state

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/stevegeek/lever/internal/fsutil"
)

// ChatFormatVersion is the chat state format this version writes and
// reads (design 5.3): rooms on owner-signed records. Chat state of an
// earlier 2.0 pre-release (the room model of chat/store before records,
// with no format file; the room book in rooms/, at any time) is not read.
const ChatFormatVersion = "2"

// chatFormatMax bounds the read of the format file.
const chatFormatMax = 64

// ChatFormat is the file that says which format the chat state in this
// directory is: ChatFormatVersion and a newline, 0600. It is written by
// rename before chat/store is first made, so a store never exists without
// it (a crash leaves no store, or a store with its format).
func (s State) ChatFormat() string { return filepath.Join(s.ChatDir(), "format") }

// ChatStateKind is what ReadChatState found.
type ChatStateKind int

const (
	// ChatStateNew: no chat state yet (no format file, no chat/store, no
	// rooms/).
	ChatStateNew ChatStateKind = iota
	// ChatStateCurrent: the format file holds ChatFormatVersion.
	ChatStateCurrent
	// ChatStateEarlier: chat/store with no format file, or rooms/ (the room
	// book, which this version never makes), left by an earlier 2.0
	// pre-release.
	ChatStateEarlier
	// ChatStateOther: the format file holds another value, or cannot be
	// read.
	ChatStateOther
)

// ChatState is the chat state of a state directory, as ReadChatState found
// it.
type ChatState struct {
	Kind ChatStateKind
	// Format is the format file's first line (ChatStateOther), cut short.
	Format string
	// Found lists what ChatStateEarlier found, relative to the state
	// directory: "chat/store", "rooms/".
	Found []string
	// Err is why the format file or a path could not be read
	// (ChatStateOther), and Path names it, relative to the state
	// directory: "rooms/", "chat/format" or "chat/store".
	Err  error
	Path string
}

// ReadChatState says which chat state the directory holds. withBook says
// whether rooms/ counts as chat state: true for every instance but a hub on
// another's chat server, whose room book is still read until its rooms move
// to records. This version keeps no room book (rooms made on the page are
// records), so rooms/ is an earlier pre-release's whether or not the format
// file is there. It reads and writes nothing else.
func (s State) ReadChatState(withBook bool) ChatState {
	if withBook {
		switch _, err := os.Lstat(s.RoomBook()); {
		case err == nil:
			return ChatState{Kind: ChatStateEarlier, Found: s.earlierFound()}
		case !errors.Is(err, fs.ErrNotExist):
			return ChatState{Kind: ChatStateOther, Err: err, Path: "rooms/"}
		}
	}
	b, err := fsutil.ReadRegularFile(s.ChatFormat(), chatFormatMax+1)
	switch {
	case err == nil:
		line, _, _ := strings.Cut(string(b), "\n")
		if len(b) > chatFormatMax {
			line = line[:min(len(line), chatFormatMax)]
		}
		if line == ChatFormatVersion && len(b) <= chatFormatMax {
			return ChatState{Kind: ChatStateCurrent}
		}
		return ChatState{Kind: ChatStateOther, Format: line}
	case !errors.Is(err, fs.ErrNotExist):
		return ChatState{Kind: ChatStateOther, Err: err, Path: "chat/format"}
	}
	switch _, err := os.Lstat(s.ChatStore()); {
	case err == nil:
		return ChatState{Kind: ChatStateEarlier, Found: []string{"chat/store"}}
	case !errors.Is(err, fs.ErrNotExist):
		return ChatState{Kind: ChatStateOther, Err: err, Path: "chat/store"}
	}
	return ChatState{Kind: ChatStateNew}
}

// earlierFound is what ReadChatState names when rooms/ is there: rooms/,
// after chat/store when a store with no format file is there too.
func (s State) earlierFound() []string {
	if _, err := os.Lstat(s.ChatFormat()); errors.Is(err, fs.ErrNotExist) {
		if _, err := os.Lstat(s.ChatStore()); err == nil {
			return []string{"chat/store", "rooms/"}
		}
	}
	return []string{"rooms/"}
}

// WriteChatFormat makes chat/ (0700) and writes the format file by rename
// when it does not hold ChatFormatVersion yet. The caller checked
// ReadChatState first and calls this before chat/store is made: the store
// is never made without its format. It refuses a chat/ that is not a
// private directory of this user's.
func (s State) WriteChatFormat() error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return fmt.Errorf("state: state directory: %w", err)
	}
	if err := os.Mkdir(s.ChatDir(), 0o700); err == nil {
		syncDir(s.Dir)
	} else if !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("state: chat directory: %w", err)
	}
	fi, err := os.Lstat(s.ChatDir())
	if err != nil {
		return fmt.Errorf("state: chat directory: %w", err)
	}
	if !fi.IsDir() || fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("state: %s is not a private directory (want a directory, mode 0700)", s.ChatDir())
	}
	switch cs := s.ReadChatState(false); cs.Kind {
	case ChatStateCurrent:
		return nil
	case ChatStateEarlier:
		// Never mark a store of an earlier pre-release as this format.
		return fmt.Errorf("state: %s holds a chat store with no format file", s.ChatDir())
	case ChatStateOther:
		return fmt.Errorf("state: the chat format file %s does not hold format %s", s.ChatFormat(), ChatFormatVersion)
	}
	if err := fsutil.WriteFileAtomic(s.ChatFormat(), []byte(ChatFormatVersion+"\n"), 0o600); err != nil {
		return fmt.Errorf("state: write the chat format file: %w", err)
	}
	return nil
}

// syncDir is best effort: some file systems refuse to sync a directory.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
}
