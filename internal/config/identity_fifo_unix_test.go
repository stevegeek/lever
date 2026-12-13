//go:build unix

package config

import (
	"syscall"
	"testing"
	"time"
)

// A card path that is a FIFO is refused at once, not waited on.
func TestReadCardFileFIFO(t *testing.T) {
	p := t.TempDir() + "/relay.card.json"
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := readCardFile(p); done <- err }()
	select {
	case err := <-done:
		if err == nil || err.Error() != "is not a regular file" {
			t.Fatalf("readCardFile of a FIFO = %v, want not a regular file", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("readCardFile hung on a FIFO")
	}
}
