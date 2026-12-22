package chatserver

import "testing"

// TestSandboxStatus: what the status says of each layer, and that a cgo
// build below Landlock ABI 8 is offered no domain.
func TestSandboxStatus(t *testing.T) {
	for _, tc := range []struct {
		st   SandboxStatus
		want string
	}{
		{supportFor(8, true, true), "landlock 8: the store only, no TCP bind or connect, no new sockets or processes, signals scoped"},
		{supportFor(3, true, false), "landlock 3: the store only, network open, signals not scoped (no seccomp filter)"},
		{supportFor(7, false, true), "unavailable, no new sockets or processes (this build uses cgo, and Landlock below ABI 8 cannot restrict every thread)"},
		{supportFor(8, false, true), "landlock 8: the store only, no TCP bind or connect, no new sockets or processes, signals scoped"},
		{supportFor(0, true, false), "unavailable (no Landlock; no seccomp filter)"},
	} {
		if got := tc.st.String(); got != tc.want {
			t.Errorf("got  %q\nwant %q", got, tc.want)
		}
	}
}
