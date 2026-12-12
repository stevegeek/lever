package broker

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/hostledger"
	"github.com/stevegeek/lever/internal/termsafe"
)

// The broker event log: what podman agents reported and what lever saw
// happen to them, in place of scion's notifications. One JSON object a line
// in <dir>/events.jsonl, 0600, never through a link (hostledger). It rotates
// at eventLogCap to events.jsonl.1; one old file is kept. The keys are the
// ones the broker's readers use for hub events (eventsForAgent, eventTime,
// workerEventOf, agentrt.WorkerReported).
const (
	eventLogName  = "events.jsonl"
	eventReadName = "events.read.json"
	eventLogCap   = 4 << 20
	// maxEventMessage bounds an event's message on write, in bytes.
	maxEventMessage = 1024
	// maxEventField bounds the other text fields on write.
	maxEventField = 128
	// maxReadCursors bounds events.read.json: the oldest cursors go first.
	maxReadCursors = 4096
)

// Event statuses and sources the broker writes.
const (
	EventCompleted       = "COMPLETED"
	EventWaitingForInput = "WAITING_FOR_INPUT"
	EventBlocked         = "BLOCKED"
	EventIdle            = "IDLE"
	EventError           = "ERROR"
	EventDeleted         = "DELETED"
	EventDeliveryFailed  = "DELIVERY_FAILED"

	EventSourceTool  = "tool"
	EventSourceLever = "lever"
)

// AgentEvent is one line of the event log. AgentID is the record id, so a
// recycled agent's new record never shows its old record's events.
type AgentEvent struct {
	ID        string    `json:"id"`
	AgentID   string    `json:"agentId"`
	Agent     string    `json:"agent"`
	CreatedAt time.Time `json:"createdAt"`
	Status    string    `json:"status"`
	Message   string    `json:"message"`
	Source    string    `json:"source"`
}

// eventLog is safe for concurrent use. It opens its directory on first use,
// so a broker starts even when the directory is not there yet.
type eventLog struct {
	dir string
	// now and cap are test seams (nil: time.Now; 0: eventLogCap).
	now func() time.Time
	cap int64

	mu    sync.Mutex
	file  *hostledger.File
	ready bool
	// last is the newest createdAt in the log: each append is later, so a
	// time is a position and the unread cursor is one time.
	last time.Time
}

func newEventLog(dir string) *eventLog { return &eventLog{dir: dir} }

// openEventLog creates dir (0700) if needed and checks it and the log.
func openEventLog(dir string) (*eventLog, error) {
	l := newEventLog(dir)
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.readyLocked(); err != nil {
		return nil, err
	}
	return l, nil
}

func (l *eventLog) path() string { return filepath.Join(l.dir, eventLogName) }

// readyLocked checks the directory on every call; the first call also reads
// the log for its newest time. l.mu held.
func (l *eventLog) readyLocked() error {
	if l.dir == "" {
		return errors.New("event log: no directory")
	}
	if !l.ready {
		if err := os.MkdirAll(l.dir, 0o700); err != nil {
			return fmt.Errorf("event log: %w", err)
		}
	}
	if err := hostledger.CheckDir(l.dir, "event log"); err != nil {
		return err
	}
	if l.ready {
		return nil
	}
	var last time.Time
	err := l.eachLocked(func(e AgentEvent) {
		if e.CreatedAt.After(last) {
			last = e.CreatedAt
		}
	})
	if err != nil {
		return err
	}
	size := l.cap
	if size <= 0 {
		size = eventLogCap
	}
	l.file = &hostledger.File{Path: l.path(), Label: "event log", Cap: size}
	l.last, l.ready = last, true
	return nil
}

// eachLocked calls each with every event of the old file, then the current
// one. A line that is not an event (a torn last line) is skipped.
func (l *eventLog) eachLocked(each func(AgentEvent)) error {
	return l.eachMatchingLocked(nil, each)
}

// eachMatchingLocked is eachLocked for the lines that hold needle, a byte
// string an event's JSON line must contain: the others are never parsed, so
// a reader of one record pays the JSON work of that record's lines only.
// Lines are what Append wrote (encoding/json), so a needle built the same
// way matches every event it should.
func (l *eventLog) eachMatchingLocked(needle []byte, each func(AgentEvent)) error {
	for _, p := range []string{l.path() + ".1", l.path()} {
		err := hostledger.ReadFile(p, "event log", func(line []byte) {
			if needle != nil && !bytes.Contains(line, needle) {
				return
			}
			var e AgentEvent
			if json.Unmarshal(line, &e) != nil || e.ID == "" || e.AgentID == "" || e.CreatedAt.IsZero() {
				return
			}
			each(e)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// Append writes e. It fills ID and CreatedAt, makes CreatedAt later than
// every event already logged, and sanitizes and bounds the text, so a line
// holds no terminal control and no more than maxEventMessage of the agent's
// text.
func (l *eventLog) Append(e AgentEvent) error {
	if e.AgentID == "" {
		return errors.New("event log: an event needs the record id")
	}
	if e.ID == "" {
		var b [8]byte
		if _, err := rand.Read(b[:]); err != nil {
			return err
		}
		e.ID = hex.EncodeToString(b[:])
	}
	e.Message = boundedEventText(e.Message, maxEventMessage)
	e.Agent = boundedEventText(e.Agent, maxEventField)
	e.AgentID = boundedEventText(e.AgentID, maxEventField)
	e.Status = boundedEventText(e.Status, maxEventField)
	e.Source = boundedEventText(e.Source, maxEventField)
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.readyLocked(); err != nil {
		return err
	}
	if e.CreatedAt.IsZero() {
		e.CreatedAt = l.clock()
	}
	e.CreatedAt = e.CreatedAt.UTC()
	if !e.CreatedAt.After(l.last) {
		e.CreatedAt = l.last.Add(time.Nanosecond)
	}
	if err := l.file.Append(e); err != nil {
		return err
	}
	l.last = e.CreatedAt
	return nil
}

func (l *eventLog) clock() time.Time {
	if l.now != nil {
		return l.now()
	}
	return time.Now()
}

func boundedEventText(s string, limit int) string {
	s = termsafe.Sanitize(s)
	if len(s) > limit {
		return strings.ToValidUTF8(s[:limit-len("…")], "") + "…"
	}
	return s
}

// jsonField is the text encoding/json writes for the string field name with
// value v, as a line of the log holds it.
func jsonField(name, v string) []byte {
	b, _ := json.Marshal(v)
	return append([]byte(`"`+name+`":`), b...)
}

// For returns the events of the record agentID, oldest first. With unread
// and a reader, only those after reader's cursor for that record, and the
// cursor moves past them. An empty agentID has no events: what cannot be
// attributed is shown to no one.
func (l *eventLog) For(agentID, reader string, unread bool) ([]agentrt.Event, error) {
	return l.ForLimit(agentID, reader, unread, 0)
}

// ForLimit is For with at most limit events (0: no limit). An unread read
// answers the oldest unread ones and moves the cursor only past those, so
// the rest are still unread at the next read; any other read answers the
// newest.
func (l *eventLog) ForLimit(agentID, reader string, unread bool, limit int) ([]agentrt.Event, error) {
	out := []agentrt.Event{}
	if agentID == "" {
		return out, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.readyLocked(); err != nil {
		return nil, err
	}
	unread = unread && reader != ""
	var cursors map[string]time.Time
	var after time.Time
	key := reader + " " + agentID
	if unread {
		var err error
		if cursors, err = l.readCursorsLocked(); err != nil {
			return nil, err
		}
		after = cursors[key]
	}
	var newest time.Time
	err := l.eachMatchingLocked(jsonField("agentId", agentID), func(e AgentEvent) {
		if e.AgentID != agentID || !e.CreatedAt.After(after) {
			return
		}
		if unread && limit > 0 && len(out) == limit {
			return
		}
		newest = e.CreatedAt
		out = append(out, agentrt.Event{
			"id": e.ID, "agentId": e.AgentID, "agent": e.Agent,
			"createdAt": e.CreatedAt.UTC().Format(time.RFC3339Nano),
			"status":    e.Status, "message": e.Message, "source": e.Source,
		})
	})
	if err != nil {
		return nil, err
	}
	if !unread && limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	if unread && len(out) > 0 {
		cursors[key] = newest
		if err := l.writeCursorsLocked(cursors); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// LastDeleted is the record id of name's newest DELETED event that lever
// logged, or "": the record a deleted (or recycled) agent had, whose last
// events a reader may still be owed.
func (l *eventLog) LastDeleted(name string) (string, error) {
	if name == "" {
		return "", nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.readyLocked(); err != nil {
		return "", err
	}
	id := ""
	err := l.eachMatchingLocked(jsonField("status", EventDeleted), func(e AgentEvent) {
		if e.Agent == name && e.Status == EventDeleted && e.Source == EventSourceLever {
			id = e.AgentID
		}
	})
	return id, err
}

func (l *eventLog) readCursorsLocked() (map[string]time.Time, error) {
	cursors := map[string]time.Time{}
	err := hostledger.ReadFile(filepath.Join(l.dir, eventReadName), "event read cursors", func(line []byte) {
		var m map[string]time.Time
		if json.Unmarshal(line, &m) == nil {
			cursors = m
		}
	})
	if cursors == nil {
		cursors = map[string]time.Time{}
	}
	return cursors, err
}

// writeCursorsLocked writes the cursors as one line to a new 0600 file and
// renames it over the old one, so a link planted there is replaced, never
// followed.
func (l *eventLog) writeCursorsLocked(cursors map[string]time.Time) error {
	if len(cursors) > maxReadCursors {
		keys := make([]string, 0, len(cursors))
		for k := range cursors {
			keys = append(keys, k)
		}
		slices.SortFunc(keys, func(a, b string) int { return cursors[a].Compare(cursors[b]) })
		for _, k := range keys[:len(keys)-maxReadCursors] {
			delete(cursors, k)
		}
	}
	b, err := json.Marshal(cursors)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(l.dir, ".events.read-*")
	if err != nil {
		return fmt.Errorf("event read cursors: %w", err)
	}
	tmp := f.Name()
	_, werr := f.Write(append(b, '\n'))
	if err := errors.Join(werr, f.Close()); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("event read cursors: %w", err)
	}
	if err := os.Rename(tmp, filepath.Join(l.dir, eventReadName)); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("event read cursors: %w", err)
	}
	return nil
}
