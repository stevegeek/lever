package broker

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/hostledger"
	"github.com/stevegeek/lever/internal/ids"
)

// The operator record: the ids of the messages of other instances' people
// that this instance counted as its operator's, kept on disk
// (ChatConfig.OperatorSeenPath) for as long as such a message could be
// served again inside the skew window. The in-memory repeat check dies with
// the broker; this record does not, so a server that serves a pinned
// operator's message again after a restart, under a new sequence number,
// does not have it delivered twice as an operator's word.
//
// One record per message, written before any delivery of it. It fails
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
	n := 0
	var bad error
	err := hostledger.ReadFileStrict(path, "operator record", func(line []byte) {
		n++
		id, at, ok := bytes.Cut(line, []byte(" "))
		ns, err := strconv.ParseInt(string(at), 10, 64)
		switch {
		case !ok || err != nil || !ids.ValidMessage(string(id)):
			bad = cmpErr(bad, errors.New("operator record: a line does not parse"))
		case n > operatorSeenMax:
			bad = cmpErr(bad, errors.New("operator record: too many lines"))
		default:
			s.ids[string(id)] = time.Unix(0, ns).UTC()
		}
	})
	if err = cmpErr(err, bad); err != nil {
		s.bad, s.ids = err, map[string]time.Time{}
		return
	}
	s.prune(now)
}

// prune drops the ids whose signed time is older than operatorSeenKeep.
func (s *operatorSeen) prune(now time.Time) {
	for id, at := range s.ids {
		if now.Sub(at) > operatorSeenKeep {
			delete(s.ids, id)
		}
	}
}

// write replaces the file with the ids in memory: 0600, atomically.
func (s *operatorSeen) write() error {
	var buf bytes.Buffer
	for id, at := range s.ids {
		fmt.Fprintf(&buf, "%s %d\n", id, at.UnixNano())
	}
	return writeBookFile(filepath.Dir(s.path), s.path, buf.Bytes())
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
	if s.werr = s.write(); s.werr != nil {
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
