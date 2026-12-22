//go:build !linux

package chatserver

// Outside Linux (macOS) the chat server child has no sandbox: Landlock and
// seccomp are Linux's. Everything here is a documented no-op.
// SandboxSupport and the child's GET /v1/status both say "unavailable",
// which doctor's row `chat sandbox` shows, and a child told to require a
// sandbox refuses to serve, so a parent here chooses SandboxBest and says
// so. Without one, a fault in the child reaches what its user can reach
// (design 8, threat 2). Nor is the child made not dumpable, or its
// descriptors listed.

const noSandbox = "no sandbox on this system"

// SandboxSupport is what a chat server child would get here: nothing.
func SandboxSupport() SandboxStatus { return SandboxStatus{Missing: noSandbox} }

// SetNotDumpable does nothing outside Linux.
func SetNotDumpable() error { return nil }

// harden does nothing outside Linux.
func harden() error { return nil }

// applySandbox applies nothing and says so.
func applySandbox(string) (SandboxStatus, error) { return SandboxStatus{Missing: noSandbox}, nil }

// probeThread has nothing to test outside Linux.
func probeThread(SandboxStatus) error { return nil }

// checkChildFDs lists nothing outside Linux.
func checkChildFDs(bool) error { return nil }
