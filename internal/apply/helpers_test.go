package apply

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/stevegeek/lever/v2/internal/config"
)

// helloApp is a minimal manager app named "hello".
func helloApp(tree string) *config.App {
	return &config.App{
		Name: "hello", Backend: "orbstack", Tree: tree,
		Manager: config.Manager{Image: "img"},
	}
}

// logSink is safe for the steps Run runs concurrently.
type logSink struct {
	mu    sync.Mutex
	lines []string
}

func (s *logSink) logf(format string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lines = append(s.lines, fmt.Sprintf(format, args...))
}

func fastRetry(n int) RetryBudget { return RetryBudget{Attempts: n, Interval: time.Millisecond} }

func countRearm(n *int) func(context.Context) error {
	return func(context.Context) error {
		*n++
		return nil
	}
}

// WaitManagerLive is the full gate (live, harness running, settle window)
// for a manager just resumed, with the default budget and the exit hint, as
// EnsureManager's gateResumed runs it. prog may be nil.
func WaitManagerLive(ctx context.Context, d Deps, name, project string, prog *Progress) error {
	err := gateManagerLive(ctx, d, d.ManagerLiveRetry.or(defaultManagerLiveRetry), name, project, "start", prog, gateOpts{})
	return withExitHint(ctx, d, err, name)
}

func logged(sink *logSink, sub string) bool {
	for _, l := range sink.lines {
		if strings.Contains(l, sub) {
			return true
		}
	}
	return false
}
