//go:build !linux

package chatserver

// Outside Linux (macOS) the chat server child has no sandbox: Landlock is
// Linux's. Everything here is a documented no-op. SandboxSupport and the
// child's GET /v1/status both say "unavailable", which doctor's row
// `chat sandbox` shows, and a child told to require a sandbox refuses to
// serve. Without one, a fault in the child reaches what its user can reach
// (design 8, threat 2).

// SandboxSupport is what a chat server child would get here: nothing.
func SandboxSupport() SandboxStatus { return SandboxStatus{} }

// SetNotDumpable does nothing outside Linux.
func SetNotDumpable() error { return nil }

// harden does nothing outside Linux.
func harden() error { return nil }

// applySandbox applies nothing and says so.
func applySandbox(string) (SandboxStatus, error) { return SandboxStatus{}, nil }
