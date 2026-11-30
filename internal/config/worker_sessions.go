package config

import (
	"fmt"
	"time"
)

// Defaults and bounds of a worker's named sessions (WorkerSessions).
const (
	DefaultMaxSessions    = 500
	DefaultSessionMaxSize = 256 << 20
	DefaultSessionExpiry  = 30 * 24 * time.Hour

	maxMaxSessions = 10_000
	// maxSessionMaxSize is the most a capture of the home may print
	// (convbackup's limit on the compressed archive).
	maxSessionMaxSize = 512 << 20
	minSessionExpiry  = time.Hour
	maxSessionExpiry  = 10 * 365 * 24 * time.Hour
)

// SessionLimits is the worker's sessions block with the defaults filled in,
// or an error naming the field out of bounds.
func (w Worker) SessionLimits() (maxSessions int, maxSize int64, expiry time.Duration, err error) {
	s := w.Sessions
	maxSessions, maxSize, expiry = DefaultMaxSessions, DefaultSessionMaxSize, DefaultSessionExpiry
	if s.MaxSessions != 0 {
		if s.MaxSessions < 1 || s.MaxSessions > maxMaxSessions {
			return 0, 0, 0, fmt.Errorf("max_sessions %d must be 1 to %d", s.MaxSessions, maxMaxSessions)
		}
		maxSessions = s.MaxSessions
	}
	if s.MaxSize != "" {
		n, ok := sizeBytes(s.MaxSize)
		if !ok || n < 1<<20 || n > maxSessionMaxSize {
			return 0, 0, 0, fmt.Errorf("max_size %q must be a size from 1MiB to %dMiB (like 256MiB)", s.MaxSize, maxSessionMaxSize>>20)
		}
		maxSize = n
	}
	if s.Expiry != 0 {
		if s.Expiry < minSessionExpiry || s.Expiry > maxSessionExpiry {
			return 0, 0, 0, fmt.Errorf("expiry %v must be from 1h to 10 years", s.Expiry)
		}
		expiry = s.Expiry
	}
	return maxSessions, maxSize, expiry, nil
}
