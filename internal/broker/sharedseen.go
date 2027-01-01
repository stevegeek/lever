package broker

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/stevegeek/lever/v2/internal/hostledger"
	"github.com/stevegeek/lever/v2/internal/ids"
)

// The operator record: the ids of the messages of other instances' people
// that this instance counted as its operator's, kept on disk
// (ChatConfig.OperatorSeenPath) for as long as such a message could be
// served again inside the skew window. The in-memory repeat check dies with
// the broker; this record does not, so a server that serves a pinned
// operator's message again after a restart, under a new sequence number,
// does not have it delivered twice as an operator's word.
//
// One record per message, appended and synced before any delivery of it; the
// file is written whole again only once most of its lines are past the
// window (operatorSeenSlack). It fails
// closed: a record that cannot be read or written, or that is full of ids
// still inside the window, makes no message an operator's; it arrives as a
// person's information, and the status says why. Nothing is evicted inside
// the window.

const (
	// operatorSeenKeep is how long an id is kept after its signed time. A
	// message is delivered only within sharedMaxSkew of its signed time, so
	// this outlasts every chance to serve it again.
	operatorSeenKeep = 2 * sharedMaxSkew
	// operatorSeenMax bounds the record. An id is kept at most
	// sharedMaxSkew + operatorSeenKeep (30 minutes) after its delivery, and
	// each pinned operator has its own window of sharedPeerPerMin messages
	// a minute (operatorOK): the 32 operators one join block may list, each at its
	// full rate, keep 32 * 30 * 30 = 28,800 ids. Past this the record is
	// full and further messages arrive as information.
	operatorSeenMax = 32768
	// operatorSeenSlack is how many lines the file may hold past twice the
	// live ids before it is written whole again, so that cost is spread over
	// as many appends.
	operatorSeenSlack = 1024
	// operatorSeenLines bounds the lines of a file this broker reads.
	operatorSeenLines = 2*operatorSeenMax + operatorSeenSlack
)

// Answers of (*operatorSeen).admit.
const (
	seenNew    = iota // recorded: the message may count as the operator's
	seenRepeat        // already recorded: the message is dropped
	seenNot           // no record: the message counts as information only
)

// operatorSeen is the record in memory, over its file.
type operatorSeen struct {
	mu     sync.Mutex
	loaded bool
	path   string
	// bad is why the file cannot be used at all (read once, at the first
	// use); werr the last write's failure, cleared by the next good write.
	bad  error
	werr error
	full bool
	ids  map[string]time.Time // message id -> its signed time
	// lines is how many lines the file holds. whole is whether it ends in a
	// complete line of this record: false makes the next write a whole one
	// (no file yet, or an append that failed part way).
	lines int
	whole bool
}

// use loads the record from path once. The broker holds s.mu.
func (s *operatorSeen) use(path string, now time.Time) {
	if s.loaded {
		return
	}
	s.loaded, s.path, s.ids = true, path, map[string]time.Time{}
	if path == "" {
		s.bad = errors.New("no operator record file is set")
		return
	}
	if err := hostledger.CheckDir(filepath.Dir(path), "operator record"); err != nil {
		s.bad = err
		return
	}
	n, unparsed := 0, 0 // unparsed: the number of the first line that does not parse
	err := hostledger.ReadFileStrict(path, "operator record", func(line []byte) {
		n++
		id, at, ok := bytes.Cut(line, []byte(" "))
		ns, err := strconv.ParseInt(string(at), 10, 64)
		switch {
		case !ok || err != nil || !ids.ValidMessage(string(id)):
			if unparsed == 0 {
				unparsed = n
			}
		case n <= operatorSeenLines:
			s.ids[string(id)] = time.Unix(0, ns).UTC()
		}
	})
	// A crash in an append leaves a last line cut short, with no newline:
	// its message was not delivered, so it is left out, and the next message
	// writes the file whole. Any other line that does not parse is refused.
	ended := err == nil && n > 0 && endsInNewline(path)
	switch {
	case err != nil:
	case n > operatorSeenLines:
		err = errors.New("operator record: too many lines")
	case unparsed != 0 && (ended || unparsed != n):
		err = errors.New("operator record: a line does not parse")
	}
	if err != nil {
		s.bad, s.ids = err, map[string]time.Time{}
		return
	}
	s.lines, s.whole = n, ended
	s.prune(now)
}

// endsInNewline reports whether the file at path (one ReadFileStrict read)
// ends in a newline.
func endsInNewline(path string) bool {
	f, err := os.OpenFile(path, os.O_RDONLY|hostledger.ONoFollow, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.Size() == 0 {
		return false
	}
	var b [1]byte
	_, err = f.ReadAt(b[:], fi.Size()-1)
	return err == nil && b[0] == '\n'
}

// prune drops the ids whose signed time is older than operatorSeenKeep.
func (s *operatorSeen) prune(now time.Time) {
	for id, at := range s.ids {
		if now.Sub(at) > operatorSeenKeep {
			delete(s.ids, id)
		}
	}
}

// write puts id, already in s.ids, in the file before it returns: one line
// appended and synced, or the whole file when it cannot be appended to or
// holds too many lines past the window.
func (s *operatorSeen) write(id string, at time.Time) error {
	if s.whole && s.lines < 2*len(s.ids)+operatorSeenSlack {
		if err := appendBookLine(s.path, seenLine(id, at)); err == nil {
			s.lines++
			return nil
		}
		s.whole = false // perhaps part of a line is in it
	}
	return s.rewrite()
}

func seenLine(id string, at time.Time) string { return fmt.Sprintf("%s %d\n", id, at.UnixNano()) }

// rewrite replaces the file with the ids in memory: 0600, atomically.
func (s *operatorSeen) rewrite() error {
	var buf bytes.Buffer
	for id, at := range s.ids {
		buf.WriteString(seenLine(id, at))
	}
	if err := writeBookFile(filepath.Dir(s.path), s.path, buf.Bytes()); err != nil {
		return err
	}
	s.lines, s.whole = len(s.ids), true
	return nil
}

// operatorAdmit records message id, signed at signed, as delivered as an
// operator's, before any delivery: seenNew when it was not there and the
// record holds it now, seenRepeat when it was, seenNot when the record
// cannot hold it (unusable or full). An id is in memory even when the
// write failed, so it is not delivered twice in this run either way.
func (b *Broker) operatorAdmit(id string, signed time.Time) int {
	s := &b.shared.opSeen
	s.mu.Lock()
	defer s.mu.Unlock()
	now := b.now()
	s.use(b.operatorSeenPath, now)
	if s.bad != nil {
		return seenNot
	}
	s.prune(now)
	if _, dup := s.ids[id]; dup {
		return seenRepeat
	}
	if s.full = len(s.ids) >= operatorSeenMax; s.full {
		return seenNot
	}
	s.ids[id] = signed
	if s.werr = s.write(id, signed); s.werr != nil {
		return seenNot
	}
	return seenNew
}

// operatorRecordStatus is the record's state for the status answer.
func (b *Broker) operatorRecordStatus() *ChatOperatorRecord {
	s := &b.shared.opSeen
	s.mu.Lock()
	defer s.mu.Unlock()
	s.use(b.operatorSeenPath, b.now())
	st := &ChatOperatorRecord{Entries: len(s.ids), Full: s.full}
	switch {
	case s.bad != nil:
		st.Error = s.bad.Error()
	case s.werr != nil:
		st.Error = s.werr.Error()
	}
	return st
}
