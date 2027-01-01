package broker

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
)

func TestEventLogAppendAndRead(t *testing.T) {
	l, err := openEventLog(filepath.Join(t.TempDir(), "runtime"))
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 12, 10, 0, 0, 123456789, time.UTC)
	if err := l.Append(AgentEvent{AgentID: "rec-a", Agent: "a", CreatedAt: at, Status: EventCompleted, Message: "done", Source: EventSourceTool}); err != nil {
		t.Fatal(err)
	}
	// The same time again is moved after the first.
	if err := l.Append(AgentEvent{AgentID: "rec-a", Agent: "a", CreatedAt: at, Status: EventIdle, Source: EventSourceTool}); err != nil {
		t.Fatal(err)
	}
	_ = l.Append(AgentEvent{AgentID: "rec-b", Agent: "b", Status: EventBlocked})
	got, err := l.For("rec-a", "", false)
	if err != nil || len(got) != 2 {
		t.Fatalf("%v: %v", got, err)
	}
	e := got[0]
	if id, _ := e["id"].(string); len(id) != 16 {
		t.Fatalf("id %q", id)
	}
	if e["agentId"] != "rec-a" || e["agent"] != "a" || e["status"] != EventCompleted || e["message"] != "done" ||
		e["source"] != "tool" || e["createdAt"] != "2026-12-12T10:00:00.123456789Z" {
		t.Fatalf("event %+v", e)
	}
	if t0, _ := eventTime(got[0]); !func() bool { t1, _ := eventTime(got[1]); return t1.After(t0) }() {
		t.Fatalf("times not increasing: %v %v", got[0]["createdAt"], got[1]["createdAt"])
	}
	fi, err := os.Stat(filepath.Join(l.dir, eventLogName))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("log file: %v %v", fi.Mode(), err)
	}
	if got, _ := l.For("", "", false); len(got) != 0 {
		t.Fatal("an empty id has events")
	}
	// A reopened log carries on after the newest time.
	l2, err := openEventLog(l.dir)
	if err != nil || !l2.last.Equal(l.last) {
		t.Fatalf("reopened last %v, want %v (%v)", l2.last, l.last, err)
	}
}

func TestEventLogUnreadCursor(t *testing.T) {
	l, _ := openEventLog(t.TempDir())
	_ = l.Append(AgentEvent{AgentID: "rec-a", Status: EventCompleted})
	_ = l.Append(AgentEvent{AgentID: "rec-b", Status: EventCompleted})
	read := func(id, reader string) int {
		t.Helper()
		got, err := l.For(id, reader, true)
		if err != nil {
			t.Fatal(err)
		}
		return len(got)
	}
	if read("rec-a", "manager") != 1 || read("rec-a", "manager") != 0 {
		t.Fatal("the cursor did not move")
	}
	if read("rec-a", "a") != 1 || read("rec-b", "manager") != 1 {
		t.Fatal("cursors are not per reader and subject")
	}
	_ = l.Append(AgentEvent{AgentID: "rec-a", Status: EventBlocked})
	if read("rec-a", "manager") != 1 || read("rec-a", "manager") != 0 {
		t.Fatal("a new event is not unread")
	}
	// The cursor survives a reopen.
	l2, _ := openEventLog(l.dir)
	if got, _ := l2.For("rec-a", "manager", true); len(got) != 0 {
		t.Fatalf("after reopen: %v", got)
	}
	if fi, err := os.Stat(filepath.Join(l.dir, eventReadName)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("cursor file %v %v", fi, err)
	}
}

func TestEventLogRotationKeepsOneOldFile(t *testing.T) {
	l, _ := openEventLog(t.TempDir())
	l.cap = 2 << 10
	l.ready = false // pick up the cap
	if err := l.Append(AgentEvent{AgentID: "rec-a", Message: "first"}); err != nil {
		t.Fatal(err)
	}
	for i := range 60 {
		if err := l.Append(AgentEvent{AgentID: "rec-a", Message: fmt.Sprintf("%03d %s", i, strings.Repeat("x", 200))}); err != nil {
			t.Fatal(err)
		}
	}
	matches, _ := filepath.Glob(filepath.Join(l.dir, eventLogName+"*"))
	if len(matches) != 2 {
		t.Fatalf("files %v", matches)
	}
	got, _ := l.For("rec-a", "", false)
	if len(got) == 0 || len(got) >= 61 || !strings.HasPrefix(got[len(got)-1]["message"].(string), "059 ") {
		t.Fatalf("%d events after rotation", len(got))
	}
	for _, e := range got {
		if e["message"] == "first" {
			t.Fatal("more than one old file kept")
		}
	}
}

func TestEventLogSkipsATornLine(t *testing.T) {
	l, _ := openEventLog(t.TempDir())
	_ = l.Append(AgentEvent{AgentID: "rec-a", Status: EventCompleted})
	f, err := os.OpenFile(filepath.Join(l.dir, eventLogName), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"id":"0123456789abcdef","agentId":"rec-a","createdAt":"2026-`)
	f.Close()
	if got, err := l.For("rec-a", "", false); err != nil || len(got) != 1 {
		t.Fatalf("%v %v", got, err)
	}
	// The next append starts on a new line.
	_ = l.Append(AgentEvent{AgentID: "rec-a", Status: EventIdle})
	if got, err := l.For("rec-a", "", false); err != nil || len(got) != 2 {
		t.Fatalf("%v %v", got, err)
	}
}

func TestEventLogConcurrentAppends(t *testing.T) {
	l, _ := openEventLog(t.TempDir())
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := l.Append(AgentEvent{AgentID: "rec-a", Message: fmt.Sprint(i)}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	got, err := l.For("rec-a", "", false)
	if err != nil || len(got) != 40 {
		t.Fatalf("%d events: %v", len(got), err)
	}
	ids := map[string]bool{}
	var last time.Time
	for _, e := range got {
		ids[e["id"].(string)] = true
		at, _ := eventTime(e)
		if !at.After(last) {
			t.Fatal("times not strictly increasing")
		}
		last = at
	}
	if len(ids) != 40 {
		t.Fatal("ids not unique")
	}
}

func TestEventLogRefusesASymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, eventLogName)); err != nil {
		t.Fatal(err)
	}
	l := newEventLog(dir)
	if err := l.Append(AgentEvent{AgentID: "rec-a"}); err == nil {
		t.Fatal("appended through a symlink")
	}
	if _, err := l.For("rec-a", "", false); err == nil {
		t.Fatal("read through a symlink")
	}
	if b, _ := os.ReadFile(target); len(b) != 0 {
		t.Fatal("wrote to the link's target")
	}
}

// A recycled agent's new record never shows the old record's events.
func TestEventLogKeysOnTheRecordID(t *testing.T) {
	l, _ := openEventLog(t.TempDir())
	_ = l.Append(AgentEvent{AgentID: "rec-old", Agent: "a", Status: EventCompleted})
	_ = l.Append(AgentEvent{AgentID: "rec-old", Agent: "a", Status: EventDeleted, Source: EventSourceLever})
	if got, _ := l.For("rec-new", "", false); len(got) != 0 {
		t.Fatalf("the successor sees %v", got)
	}
	if got, _ := l.For("rec-new", "manager", true); len(got) != 0 {
		t.Fatalf("the successor sees %v unread", got)
	}
}

// An unread read past the limit answers the oldest unread events and keeps
// the rest unread; any other read answers the newest.
func TestEventLogForLimit(t *testing.T) {
	l := newEventLog(t.TempDir())
	for i := 0; i < 5; i++ {
		if err := l.Append(AgentEvent{AgentID: "r1", Agent: "w", Status: EventIdle, Message: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
	}
	_ = l.Append(AgentEvent{AgentID: "r2", Agent: "x", Status: EventIdle, Message: "other"})
	msgs := func(es []agentrt.Event) string {
		var out []string
		for _, e := range es {
			out = append(out, e["message"].(string))
		}
		return strings.Join(out, ",")
	}
	for _, want := range []string{"0,1", "2,3", "4", ""} {
		got, err := l.ForLimit("r1", "m", true, 2)
		if err != nil || msgs(got) != want {
			t.Fatalf("unread page = %q, %v; want %q", msgs(got), err, want)
		}
	}
	if got, _ := l.ForLimit("r1", "m", false, 2); msgs(got) != "3,4" {
		t.Fatalf("all, limited = %q", msgs(got))
	}
}

// LastDeleted names the record of an agent's newest DELETED that lever
// logged; an agent's own report of that status does not count.
func TestEventLogLastDeleted(t *testing.T) {
	l := newEventLog(t.TempDir())
	if id, err := l.LastDeleted("w"); err != nil || id != "" {
		t.Fatalf("empty log: %q, %v", id, err)
	}
	_ = l.Append(AgentEvent{AgentID: "r1", Agent: "w", Status: EventDeleted, Source: EventSourceLever})
	_ = l.Append(AgentEvent{AgentID: "r2", Agent: "w", Status: EventDeleted, Source: EventSourceLever})
	_ = l.Append(AgentEvent{AgentID: "r9", Agent: "w", Status: EventDeleted, Source: EventSourceTool})
	_ = l.Append(AgentEvent{AgentID: "r3", Agent: "x", Status: EventDeleted, Source: EventSourceLever})
	if id, err := l.LastDeleted("w"); err != nil || id != "r2" {
		t.Fatalf("LastDeleted = %q, %v", id, err)
	}
}
