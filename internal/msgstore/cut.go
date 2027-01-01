package msgstore

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/stevegeek/lever/v2/internal/hostledger"
)

// The calls a chat server with room records needs: the
// room's top number, one message by id, the files its messages name, the
// rows before a raised cut deleted, and the bytes each party's lines hold.

// Top is the highest sequence number room has handed out (0 for a room
// with none). A number at or below it is never handed out again.
func (s *Store) Top(room string) (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rs, err := s.view(room)
	if err != nil {
		return 0, err
	}
	return rs.top, nil
}

// Message is the message id of room, and whether the room holds it.
func (s *Store) Message(room, id string) (Message, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rs, err := s.view(room)
	if err != nil {
		return Message{}, false, err
	}
	i, ok := rs.index[id]
	if !ok {
		return Message{}, false, nil
	}
	return rs.msgs[i].clone(), true, nil
}

// NamedFile is one file a poster's messages name: the poster's instance and
// the file's SHA-256.
type NamedFile struct{ Poster, SHA256 string }

// NamedFiles is every file the messages of room dated from cut on name,
// each with the time of the newest message of that poster that names it.
func (s *Store) NamedFiles(room string, cut time.Time) (map[NamedFile]time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rs, err := s.view(room)
	if err != nil {
		return nil, err
	}
	out := map[NamedFile]time.Time{}
	for _, m := range rs.msgs {
		if m.Time.Before(cut) {
			continue
		}
		for _, f := range m.Files {
			k := NamedFile{poster(m.From), f.SHA256}
			if m.Time.After(out[k]) {
				out[k] = m.Time
			}
		}
	}
	return out, nil
}

// topLine carries a room's top number in a log that may hold no msg line
// that names it. apply reads the top of any line that is not a msg line,
// and no case takes this kind, so it changes nothing else.
const topLine = "top"

// DeleteBefore removes the messages of room dated before cut, with their
// delivery lines, and answers how many it removed. Read marks stay (a mark
// on a removed message keeps its place among those left). The room's top
// number is kept, so a number is never handed out again.
//
// Each of the two log files is replaced whole (a synced temporary file
// renamed over it). A crash between the two leaves rows before cut in one
// file; a reader that filters by cut never sees them, and the next call
// removes them.
func (s *Store) DeleteBefore(room string, cut time.Time) (int, error) {
	if !ValidRoom(room) {
		return 0, fmt.Errorf("%w: room", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := hostledger.CheckDir(s.dir, label); err != nil {
		return 0, err
	}
	d := s.roomDir(room)
	if _, err := os.Lstat(d); errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	} else if err != nil {
		return 0, fmt.Errorf("%s: %w", label, err)
	}
	if err := hostledger.CheckDir(d, label); err != nil {
		return 0, err
	}
	unlock, err := lockRoom(d)
	if err != nil {
		return 0, err
	}
	defer unlock()
	s.cache.drop(s, room)
	if _, err := os.Lstat(filepath.Join(d, roomFile)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("%s: %w", label, err)
	}
	if err := checkRoomFile(d, room); err != nil {
		return 0, err
	}
	// The lines and the rows of both files are in memory at once.
	st, err := statFiles(d)
	if err != nil {
		return 0, err
	}
	defer s.cache.reserve(s, 4*(st[1].size+st[2].size))()
	// Read both files: the top, and the ids of the messages to remove.
	names := []string{rotatedFile, logFile}
	raws := make([][][]byte, len(names))
	all := newRoomState()
	gone := map[string]bool{}
	for i, name := range names {
		err := hostledger.ReadFile(filepath.Join(d, name), label, func(raw []byte) {
			raws[i] = append(raws[i], append([]byte(nil), raw...))
			var l line
			if json.Unmarshal(raw, &l) != nil || l.Room != room {
				return
			}
			all.apply(room, l)
			if l.K == "msg" && l.Time != nil && l.Time.Before(cut) {
				gone[l.ID] = true
			}
		})
		if err != nil {
			return 0, err
		}
	}
	if len(gone) == 0 {
		return 0, nil
	}
	top, err := json.Marshal(line{K: topLine, Room: room, Top: all.top})
	if err != nil {
		return 0, err
	}
	removed := 0
	for i, name := range names {
		var out []byte
		dropped := 0
		for _, raw := range raws[i] {
			var l line
			if json.Unmarshal(raw, &l) != nil || l.Room != room {
				dropped++ // a torn or foreign line: apply skips it anyway
				continue
			}
			if (l.K == "msg" || l.K == "delivery") && gone[l.ID] {
				if l.K == "msg" {
					removed++
				}
				dropped++
				continue
			}
			out = append(append(out, raw...), '\n')
		}
		if dropped == 0 {
			continue
		}
		// The top goes with every file written, so it outlives a crash
		// between the two and the rotation of either.
		out = append(append(out, top...), '\n')
		if err := replaceFile(filepath.Join(d, name), out); err != nil {
			return 0, err
		}
	}
	return removed, nil
}

// replaceFile writes data to a private temporary file in p's directory and
// renames it over p.
func replaceFile(p string, data []byte) error {
	var rnd [16]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	tmp := p + ".tmp-" + hex.EncodeToString(rnd[:])
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY|hostledger.ONoFollow, 0o600)
	if err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	defer os.Remove(tmp)
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, p)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	if dir, err := os.Open(filepath.Dir(p)); err == nil {
		_ = dir.Sync()
		dir.Close()
	}
	return nil
}

// PartyBytes is the bytes of the lines of room on disk, each counted to the
// party it names: a message to its sender, a delivery line to its
// recipient, a read mark to its reader. Every line holds store bytes, a
// mark as much as a message, so a share counted from this misses none.
func (s *Store) PartyBytes(room string) (map[string]int64, error) {
	if !ValidRoom(room) {
		return nil, fmt.Errorf("%w: room", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := hostledger.CheckDir(s.dir, label); err != nil {
		return nil, err
	}
	out := map[string]int64{}
	d := s.roomDir(room)
	if _, err := os.Lstat(d); errors.Is(err, fs.ErrNotExist) {
		return out, nil
	} else if err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	if err := hostledger.CheckDir(d, label); err != nil {
		return nil, err
	}
	unlock, err := lockRoom(d)
	if err != nil {
		return nil, err
	}
	defer unlock()
	for _, name := range []string{rotatedFile, logFile} {
		err := hostledger.ReadFile(filepath.Join(d, name), label, func(raw []byte) {
			var l struct {
				K     string `json:"k"`
				From  string `json:"from"`
				Party string `json:"party"`
				By    string `json:"by"`
			}
			if json.Unmarshal(raw, &l) != nil {
				return
			}
			var p string
			switch l.K {
			case "msg":
				p = l.From
			case "delivery":
				p = l.Party
			case "read":
				p = l.By
			}
			if p != "" {
				out[p] += int64(len(raw)) + 1
			}
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
