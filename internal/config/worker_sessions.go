package config

import (
	"fmt"
	"time"

	"github.com/stevegeek/lever/v2/internal/workersession"
)

// Defaults and bounds of a worker's named sessions (WorkerSessions).
const (
	DefaultMaxSessions    = 500
	DefaultSessionMaxSize = 256 << 20
	DefaultSessionExpiry  = 30 * 24 * time.Hour
	DefaultSessionsTotal  = 20 << 30

	maxMaxSessions = 10_000
	// maxSessionMaxSize is the most a capture of the home may print
	// (convbackup's limit on the compressed archive).
	maxSessionMaxSize = 512 << 20
	maxSessionsTotal  = 100 << 40
	minSessionExpiry  = time.Hour
	maxSessionExpiry  = 10 * 365 * 24 * time.Hour
)

// SessionLimits is the worker's sessions block with the defaults filled in,
// or an error naming the field out of bounds.
func (w Worker) SessionLimits() (workersession.Limits, error) {
	s := w.Sessions
	l := workersession.Limits{MaxSessions: DefaultMaxSessions, MaxSize: DefaultSessionMaxSize, MaxTotal: DefaultSessionsTotal, Expiry: DefaultSessionExpiry}
	none := workersession.Limits{}
	if s.MaxSessions != 0 {
		if s.MaxSessions < 1 || s.MaxSessions > maxMaxSessions {
			return none, fmt.Errorf("max_sessions %d must be 1 to %d", s.MaxSessions, maxMaxSessions)
		}
		l.MaxSessions = s.MaxSessions
	}
	if s.MaxSize != "" {
		n, ok := sizeBytes(s.MaxSize)
		if !ok || n < 1<<20 || n > maxSessionMaxSize {
			return none, fmt.Errorf("max_size %q must be a size from 1MiB to %dMiB (like 256MiB)", s.MaxSize, maxSessionMaxSize>>20)
		}
		l.MaxSize = n
	}
	if s.MaxTotal != "" {
		n, ok := sizeBytes(s.MaxTotal)
		if !ok || n < 1<<20 || n > maxSessionsTotal {
			return none, fmt.Errorf("max_total %q must be a size from 1MiB to %dGiB (like 20GiB)", s.MaxTotal, int64(maxSessionsTotal>>30))
		}
		l.MaxTotal = n
	}
	// Two saves of a session are kept.
	if l.MaxTotal < 2*l.MaxSize {
		return none, fmt.Errorf("max_total (%d MiB) must be at least twice max_size (%d MiB): two saves of a session are kept", l.MaxTotal>>20, l.MaxSize>>20)
	}
	if s.Expiry != 0 {
		if s.Expiry < minSessionExpiry || s.Expiry > maxSessionExpiry {
			return none, fmt.Errorf("expiry %v must be from 1h to 10 years", s.Expiry)
		}
		l.Expiry = s.Expiry
	}
	return l, nil
}
