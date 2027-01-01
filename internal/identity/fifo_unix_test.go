//go:build unix

package identity

import (
	"errors"
	"syscall"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/hostledger"
)

// An identity file swapped for a FIFO is refused, not waited on.
func TestReadFIFODoesNotHang(t *testing.T) {
	dir := newDir(t)
	if err := ensureDir(dir); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(Path(dir), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := Load(dir, instA); done <- err }()
	select {
	case err := <-done:
		if !errors.Is(err, hostledger.ErrUnsafe) {
			t.Fatalf("Load of a FIFO = %v, want ErrUnsafe", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Load hung on a FIFO")
	}
}
