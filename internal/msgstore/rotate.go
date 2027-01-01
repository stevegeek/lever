package msgstore

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/stevegeek/lever/v2/internal/ids"
)

// rotate makes room in a log past rotateCap: it writes the newest rows of
// both files, at most rotateCap bytes of them, to the rotated file and
// removes the log.
//
// The bytes are shared between the instances that posted (fairShare): one
// that holds no more than an equal share keeps every row, and the rest is
// taken from those that hold more, oldest first. So however much an
// instance posts, it pushes out its own rows and never another's below that
// share, and several together only make the equal share smaller. The rows
// left may skip sequence numbers.
//
// A row is written with its delivery states as they stand, and one mark is
// kept for each reader, so states and marks push out no row.
//
// The rotated file is replaced whole before the log is removed. A crash
// between the two leaves the log's rows in both: a reader skips a number it
// has passed, and marks and states applied twice end the same.
// Caller holds s.mu and the room's lock, and rs is the room as its files
// hold it.
func (s *Store) rotate(room, d string, rs *roomState) error {
	sizes := make([]int64, len(rs.msgs))
	held := map[string]int64{}
	for i, m := range rs.msgs {
		b, err := json.Marshal(msgLine(m))
		if err != nil {
			return err
		}
		sizes[i] = int64(len(b)) + 1
		held[poster(m.From)] += sizes[i]
	}
	share := fairShare(held, rotateCap)
	keep := make([]bool, len(rs.msgs))
	left := map[string]int64{}
	for p := range held {
		left[p] = share
	}
	for i := len(rs.msgs) - 1; i >= 0; i-- {
		p := poster(rs.msgs[i].From)
		if left[p] < sizes[i] {
			left[p] = 0 // an instance keeps its newest rows with no hole of its own
			continue
		}
		left[p] -= sizes[i]
		keep[i] = true
	}
	defer s.cache.reserve(s, rotateCap)()
	var out bytes.Buffer
	out.Grow(int(rotateCap))
	enc := json.NewEncoder(&out)
	first := -1
	for i, m := range rs.msgs {
		if !keep[i] {
			continue
		}
		if first < 0 {
			first = i
		}
		if err := enc.Encode(msgLine(m)); err != nil {
			return err
		}
	}
	// The lines that carry the top come after every row: a row numbered at
	// or below a top already read is skipped.
	for _, reader := range slices.Sorted(maps.Keys(rs.marks)) {
		mk := rs.marks[reader]
		if first < 0 || rs.markAt(reader) < first {
			continue // before every row left, as no mark is
		}
		if err := enc.Encode(line{K: "read", Room: room, By: reader, Upto: mk.id, Seq: mk.seq, Top: rs.top}); err != nil {
			return err
		}
	}
	if err := enc.Encode(line{K: topLine, Room: room, Top: rs.top}); err != nil {
		return err
	}
	if err := replaceFile(filepath.Join(d, rotatedFile), out.Bytes()); err != nil {
		return err
	}
	s.rotated[room] = true
	if err := os.Remove(filepath.Join(d, logFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s: %w", label, err)
	}
	return nil
}

// Rotated reports whether room was rotated since it was last asked, so
// messages, and the files only they named, may be gone.
func (s *Store) Rotated(room string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	was := s.rotated[room]
	delete(s.rotated, room)
	return was
}

// poster is who a row's bytes count to at rotation: the instance of its
// sender, so an instance with many agents has one share.
func poster(from string) string {
	if p, ok := ids.ParseParty(from); ok {
		return p.Instance
	}
	return from
}

// fairShare is the most one holder may keep so that all together keep at
// most budget: a holder of less keeps what it has, and what it leaves is
// shared equally among the others.
func fairShare(held map[string]int64, budget int64) int64 {
	sizes := slices.Sorted(maps.Values(held))
	for i, n := range sizes {
		equal := budget / int64(len(sizes)-i)
		if n > equal {
			return equal
		}
		budget -= n
	}
	return budget + slices.Max(append(sizes, 0)) // everything fits
}
