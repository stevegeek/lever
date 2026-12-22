//go:build !linux

package brokerctl

// closeOnExecInherited marks every descriptor above 2 close-on-exec (see
// the Linux file): here by a walk of /dev/fd.
func closeOnExecInherited() { closeOnExecWalk("/dev/fd") }
