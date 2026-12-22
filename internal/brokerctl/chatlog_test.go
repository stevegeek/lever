package brokerctl

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// The child's log is 0600 and bounded: at its limit it moves to .1 and a
// new one starts, so at most twice the limit is kept.
func TestBoundedLog(t *testing.T) {
	p := filepath.Join(t.TempDir(), "chat.log")
	l := newBoundedLog(p)
	l.max = 100
	line := bytes.Repeat([]byte("x"), 39)
	line = append(line, '\n')
	for range 10 {
		if n, err := l.Write(line); n != len(line) || err != nil {
			t.Fatalf("write %d %v", n, err)
		}
	}
	l.Close()
	fi, err := os.Stat(p)
	if err != nil || fi.Mode().Perm() != 0o600 || fi.Size() > 100 {
		t.Fatalf("log %v %v", fi, err)
	}
	old, err := os.Stat(p + ".1")
	if err != nil || old.Size() > 100 || old.Size() == 0 {
		t.Fatalf("rotated log %v %v", old, err)
	}
	// A log already at its limit moves aside when it is opened again.
	if err := os.WriteFile(p, bytes.Repeat([]byte("y"), 100), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Write(line); err != nil {
		t.Fatal(err)
	}
	l.Close()
	if fi, err := os.Stat(p); err != nil || fi.Size() != int64(len(line)) {
		t.Fatalf("log after reopen %v %v", fi, err)
	}
	// A log that cannot be opened does not fail the child's write.
	bad := newBoundedLog(filepath.Join(t.TempDir(), "missing", "chat.log"))
	if n, err := bad.Write(line); n != len(line) || err != nil {
		t.Fatalf("write to an unopenable log: %d %v", n, err)
	}
}
