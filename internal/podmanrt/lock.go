package podmanrt

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/stevegeek/lever/v2/internal/hostledger"
)

// lockWait is how long a lifecycle verb waits for another one on the same
// agent before it gives up with ErrBusy; lockPoll is how often it retries.
var (
	lockWait = 5 * time.Second
	lockPoll = 50 * time.Millisecond
)

// lockAgent takes agent's lifecycle lock, <LockDir>/<agent>.lock, an
// exclusive flock shared with every process that drives agents (the broker,
// lever stop, apply). Podman's unique container name is the second layer.
// The name is checked first: it is a path component.
func (r *Runtime) lockAgent(ctx context.Context, agent string) (func(), error) {
	if err := CheckName(agent); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(r.c.LockDir, 0o700); err != nil {
		return nil, fmt.Errorf("podmanrt: lock directory: %w", err)
	}
	p := filepath.Join(r.c.LockDir, agent+".lock")
	deadline := time.Now().Add(lockWait)
	for {
		unlock, err := hostledger.TryLockFile(p)
		if err == nil {
			return unlock, nil
		}
		if !errors.Is(err, hostledger.ErrLocked) {
			return nil, fmt.Errorf("podmanrt: lock agent %q: %w", agent, err)
		}
		if !time.Now().Before(deadline) {
			return nil, fmt.Errorf("%w (agent %q)", ErrBusy, agent)
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("%w (agent %q): %w", ErrBusy, agent, ctx.Err())
		case <-time.After(lockPoll):
		}
	}
}
