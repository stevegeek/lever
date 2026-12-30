package msgstore

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/stevegeek/lever/internal/hostledger"
)

// ConvertImported rewrites the imported rows of room as posted messages.
// convert is given each one and returns the message that takes its place:
// the same id, room and number, a kind, and a signature in the message
// form; false leaves the row as it is. Every other line stays byte for byte. The read mark of each of
// readers moves up to the newest converted row, so history nobody had
// marked does not become unread. It returns how many rows it converted.
//
// The room's files are first copied to the new directory backup/<the
// room's directory name>. No server may run on the store. A run that
// stopped part way is finished by the next: a converted row is no longer
// imported.
func (s *Store) ConvertImported(room, backup string, readers []string, convert func(Message) (Message, bool, error)) (int, error) {
	for _, r := range readers {
		if !validName(r) {
			return 0, fmt.Errorf("%w: reader", ErrInvalid)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	err := s.write(room, false, func(rs *roomState, d string) (*line, error) {
		repl, last := map[string]Message{}, -1
		for i, m := range rs.msgs {
			if !m.Imported {
				continue
			}
			c, ok, err := convert(m.clone())
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
			if c.Imported || c.ID != m.ID || c.Room != m.Room || c.Seq != m.Seq {
				return nil, fmt.Errorf("%w: a converted row keeps its id, room and number", ErrInvalid)
			}
			if err := checkPosted(c.Kind, c.To, c.States, c.Files, c.Sig); err != nil {
				return nil, err
			}
			repl[m.ID], last = c, i
		}
		if len(repl) == 0 {
			return nil, nil
		}
		if err := backupRoom(d, filepath.Join(backup, filepath.Base(d))); err != nil {
			return nil, err
		}
		var marks bytes.Buffer
		for _, r := range readers {
			if rs.markAt(r) >= last {
				continue
			}
			b, err := json.Marshal(line{K: "read", Room: room, By: r, Upto: rs.msgs[last].ID, Seq: rs.msgs[last].Seq, Top: rs.top})
			if err != nil {
				return nil, err
			}
			marks.Write(append(b, '\n'))
		}
		// The log goes first, with the marks: a stop before the rotated file
		// leaves imported rows only there, and a run again finds them.
		s.cache.drop(s, room)
		for _, f := range []struct {
			name string
			tail []byte
		}{{logFile, marks.Bytes()}, {rotatedFile, nil}} {
			if err := convertFile(filepath.Join(d, f.name), room, repl, f.tail); err != nil {
				return nil, err
			}
		}
		n = len(repl)
		return nil, nil
	})
	return n, err
}

// convertFile writes p again with the imported rows in repl replaced and
// tail added. A file that would not change is left alone.
func convertFile(p, room string, repl map[string]Message, tail []byte) error {
	var out bytes.Buffer
	changed := len(tail) != 0
	var bad error
	err := hostledger.ReadFileStrict(p, label, func(raw []byte) {
		var l line
		if json.Unmarshal(raw, &l) == nil && l.K == "msg" && l.Imported && l.Room == room {
			if m, ok := repl[l.ID]; ok && l.Seq == m.Seq {
				b, err := json.Marshal(msgLine(m))
				if err != nil {
					bad = err
					return
				}
				raw, changed = b, true
			}
		}
		out.Write(raw)
		out.WriteByte('\n')
	})
	if err == nil {
		err = bad
	}
	if err != nil || !changed {
		return err
	}
	out.Write(tail)
	return replaceFile(p, out.Bytes())
}

// backupRoom copies the files of the room directory d into the new
// directory to.
func backupRoom(d, to string) error {
	if err := os.Mkdir(to, 0o700); err != nil {
		return fmt.Errorf("%s: backup: %w", label, err)
	}
	for _, name := range stampFiles {
		b, err := os.ReadFile(filepath.Join(d, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("%s: backup: %w", label, err)
		}
		if err := writeOnce(filepath.Join(to, name), b); err != nil {
			return err
		}
	}
	return nil
}
