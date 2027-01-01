//go:build unix

package host

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/testutil"
)

// lever identity check on a FIFO refuses at once instead of waiting for a
// writer.
func TestIdentityCheckFIFO(t *testing.T) {
	p := filepath.Join(t.TempDir(), "card.json")
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := runIdentity(t, "check", p); done <- err }()
	select {
	case err := <-done:
		testutil.WantErrContaining(t, err, "not a regular file")
	case <-time.After(5 * time.Second):
		t.Fatal("identity check hung on a FIFO")
	}
}
